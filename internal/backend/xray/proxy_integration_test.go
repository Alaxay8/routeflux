package xray

import (
	"bufio"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Alaxay8/routeflux/internal/backend"
	"github.com/Alaxay8/routeflux/internal/domain"
	"github.com/Alaxay8/routeflux/internal/parser"
	"github.com/Alaxay8/routeflux/internal/store"
)

// This integration test uses two local Xray instances and local echo servers only.
func TestProxyProtocolsIntegration(t *testing.T) {
	if os.Getenv("ROUTEFLUX_RUN_XRAY_INTEGRATION") != "1" {
		t.Skip("set ROUTEFLUX_RUN_XRAY_INTEGRATION=1 to run local Xray protocol tests")
	}
	binary := os.Getenv("ROUTEFLUX_XRAY_BINARY")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("xray")
		if err != nil {
			t.Fatal(err)
		}
	}
	upstreamPort := reserveProxyPorts(t, 1)[0]
	upstream := fmt.Sprintf(`{"log":{"loglevel":"info"},"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"socks","settings":{"udp":true}}],"outbounds":[{"protocol":"freedom"}]}`, upstreamPort)
	startProxyXray(t, binary, []byte(upstream))
	ports := reserveProxyPorts(t, 2)
	req := backend.ConfigRequest{LogLevel: "info", AllowLAN: true, SOCKSPort: ports[0], HTTPPort: ports[1], Nodes: []domain.Node{{ID: "upstream", Protocol: domain.ProtocolSocks, Address: "127.0.0.1", Port: upstreamPort}}, SelectedNodeID: "upstream"}
	config, err := NewGenerator().Generate(req)
	if err != nil {
		t.Fatal(err)
	}
	startProxyXray(t, binary, config)
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "proxy-ok") }))
	defer target.Close()
	for _, scheme := range []string{"http", "socks5"} {
		t.Run(scheme, func(t *testing.T) {
			port := ports[1]
			if scheme == "socks5" {
				port = ports[0]
			}
			proxyURL, _ := url.Parse(fmt.Sprintf("%s://127.0.0.1:%d", scheme, port))
			// Only the local test server's self-signed certificate is accepted in this fixture.
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			resp, err := client.Get(target.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != "proxy-ok" {
				t.Fatalf("body: %q", body)
			}
		})
	}
	t.Run("socks5-udp", func(t *testing.T) {
		echo, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer echo.Close()
		done := make(chan error, 1)
		go func() {
			buf := make([]byte, 4096)
			n, addr, err := echo.ReadFromUDP(buf)
			if err == nil {
				_, err = echo.WriteToUDP(buf[:n], addr)
			}
			done <- err
		}()
		defer func() { _ = echo.Close(); <-done }()
		tcp, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", ports[0]), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer tcp.Close()
		if err = tcp.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err = tcp.Write([]byte{5, 1, 0}); err != nil {
			t.Fatal(err)
		}
		hello := make([]byte, 2)
		if _, err = io.ReadFull(tcp, hello); err != nil {
			t.Fatal(err)
		}
		if hello[1] != 0 {
			t.Fatal("SOCKS authentication failed")
		}
		if _, err = tcp.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
			t.Fatal(err)
		}
		reply := make([]byte, 10)
		if _, err = io.ReadFull(tcp, reply); err != nil {
			t.Fatal(err)
		}
		if reply[1] != 0 || reply[3] != 1 {
			t.Fatalf("UDP associate reply: %v", reply)
		}
		relay := &net.UDPAddr{IP: net.IP(reply[4:8]), Port: int(binaryPort(reply[8:10]))}
		if relay.IP.IsUnspecified() {
			relay.IP = net.IPv4(127, 0, 0, 1)
		}
		udp, err := net.DialUDP("udp4", nil, relay)
		if err != nil {
			t.Fatal(err)
		}
		defer udp.Close()
		if err = udp.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		dst := echo.LocalAddr().(*net.UDPAddr)
		packet := []byte{0, 0, 0, 1, 127, 0, 0, 1, byte(dst.Port >> 8), byte(dst.Port)}
		packet = append(packet, []byte("udp-ok")...)
		if _, err = udp.Write(packet); err != nil {
			t.Fatal(err)
		}
		response := make([]byte, 4096)
		n, err := udp.Read(response)
		if err != nil {
			t.Fatal(err)
		}
		if n < 10 || string(response[10:n]) != "udp-ok" {
			t.Fatalf("UDP response: %v", response[:n])
		}
	})
}

func binaryPort(b []byte) uint16 { return binary.BigEndian.Uint16(b) }

func reserveProxyPorts(t *testing.T, count int) []int {
	t.Helper()
	var sockets []net.Listener
	var udpSockets []*net.UDPConn
	var ports []int
	defer func() {
		for _, s := range sockets {
			_ = s.Close()
		}
		for _, s := range udpSockets {
			_ = s.Close()
		}
	}()
	for attempts := 0; len(ports) < count && attempts < count*100; attempts++ {
		s, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sockets = append(sockets, s)
		port := s.Addr().(*net.TCPAddr).Port
		u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if errors.Is(err, syscall.EADDRINUSE) {
			// TCP and UDP have separate port spaces. Keep this TCP port
			// reserved while trying another candidate for both protocols.
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		udpSockets = append(udpSockets, u)
		ports = append(ports, port)
	}
	if len(ports) != count {
		t.Fatal("could not reserve matching TCP and UDP ports")
	}
	return ports
}

func startProxyXray(t *testing.T, binary string, config []byte) {
	t.Helper()
	if !json.Valid(config) {
		t.Fatal("invalid fixture config")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, config, 0600); err != nil {
		t.Fatal(err)
	}
	validationContext, validationCancel := context.WithTimeout(context.Background(), 10*time.Second)
	err := (CommandTester{BinaryPath: binary}).Test(validationContext, path)
	validationCancel()
	if err != nil {
		t.Fatalf("validate local Xray config: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "run", "-config", path)
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	cmd.Stderr = writer
	ready := make(chan struct{})
	scanDone := make(chan struct{})
	var output strings.Builder
	go func() {
		defer close(scanDone)
		scanner := bufio.NewScanner(reader)
		started := false
		for scanner.Scan() {
			line := scanner.Text()
			output.WriteString(line + "\n")
			if !started && strings.Contains(line, "started") {
				close(ready)
				started = true
			}
		}
	}()
	if err := cmd.Start(); err != nil {
		cancel()
		_ = writer.Close()
		<-scanDone
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { err := cmd.Wait(); _ = writer.Close(); exited <- err }()
	t.Cleanup(func() {
		cancel()
		<-scanDone
		_ = reader.Close()
		if t.Failed() {
			detail, _ := safeConfigTestOutput(path, output.String())
			t.Logf("local Xray output:\n%s", detail)
		}
	})
	select {
	case <-ready:
	case err := <-exited:
		<-scanDone
		detail, _ := safeConfigTestOutput(path, output.String())
		t.Fatalf("Xray exited: %v\n%s", err, detail)
	case <-time.After(10 * time.Second):
		cancel()
		<-scanDone
		detail, _ := safeConfigTestOutput(path, output.String())
		t.Fatalf("Xray startup timed out\n%s", detail)
	}
}

// TestVLESSEncryptionXHTTPIntegration exercises the import-to-runtime path using
// local Xray peers and a local HTTP target. No provider endpoint is contacted.
func TestVLESSEncryptionXHTTPIntegration(t *testing.T) {
	if os.Getenv("ROUTEFLUX_RUN_XRAY_INTEGRATION") != "1" {
		t.Skip("set ROUTEFLUX_RUN_XRAY_INTEGRATION=1 to run local Xray protocol tests")
	}
	binary := os.Getenv("ROUTEFLUX_XRAY_BINARY")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("xray")
		if err != nil {
			t.Fatal(err)
		}
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encryption := "mlkem768x25519plus.native.0rtt." + base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	decryption := "mlkem768x25519plus.native.600s." + base64.RawURLEncoding.EncodeToString(key.Bytes())
	const uuid = "11111111-1111-4111-8111-111111111111"
	const extra = `{"mode":"stream-one","xPaddingBytes":"100-1000","xmux":{"cMaxReuseTimes":0,"hKeepAlivePeriod":0,"hMaxRequestTimes":"600-900","hMaxReusableSecs":"1800-3000","maxConcurrency":"","maxConnections":6}}`
	ports := reserveProxyPorts(t, 3)
	upstream := fmt.Sprintf(`{"log":{"loglevel":"info"},"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vless","settings":{"clients":[{"id":"%s"}],"decryption":"%s"},"streamSettings":{"network":"xhttp","security":"none","xhttpSettings":{"host":"front.example.test","path":"/test","mode":"stream-one","extra":%s}}}],"outbounds":[{"protocol":"freedom","settings":{"finalRules":[{"action":"allow","ip":["127.0.0.1"]}]}}]}`, ports[0], uuid, decryption, extra)
	startProxyXray(t, binary, []byte(upstream))

	query := url.Values{"host": {"front.example.test"}, "type": {"xhttp"}, "security": {"none"}, "mode": {"stream-one"}, "encryption": {encryption}, "path": {"/test"}, "extra": {extra}, "x_padding_bytes": {"100-1000"}}
	link := fmt.Sprintf("vless://%s@127.0.0.1:%d?%s#local-test", uuid, ports[0], query.Encode())
	rawJSON := fmt.Sprintf(`{"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":"%s","encryption":"%s"}]}]},"streamSettings":{"network":"xhttp","security":"none","xhttpSettings":{"host":"front.example.test","path":"/test","mode":"stream-one","extra":%s}}}`, ports[0], uuid, encryption, extra)
	wrongKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongEncryption := "mlkem768x25519plus.native.0rtt." + base64.RawURLEncoding.EncodeToString(wrongKey.PublicKey().Bytes())
	for _, fixture := range []struct {
		name, input, encryptionOverride string
		deny                            bool
		legacyTransport                 bool
		recoverLegacy                   bool
	}{
		{name: "link", input: link}, {name: "JSON", input: rawJSON},
		{name: "legacy-stored-link", input: link, recoverLegacy: true},
		{name: "wrong-encryption-key", input: link, encryptionOverride: wrongEncryption, deny: true},
		{name: "encryption-disabled", input: link, encryptionOverride: "none", deny: true},
		{name: "legacy-dropped-transport-settings", input: link, legacyTransport: true, deny: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			nodes, err := parser.ParseNodes(fixture.input, "local-test")
			if err != nil {
				t.Fatal(err)
			}
			node := nodes[0]
			if fixture.recoverLegacy {
				node.XHTTPSettings = nil
			}
			if fixture.legacyTransport {
				node.XHTTPSettings = nil
				node.RawQuery = ""
			}
			if fixture.encryptionOverride != "" {
				node.Encryption = fixture.encryptionOverride
			}

			fs := store.NewFileStore(t.TempDir())
			if err := fs.SaveSubscriptions([]domain.Subscription{{ID: "local-test", Nodes: []domain.Node{node}}}); err != nil {
				t.Fatal(err)
			}
			subscriptions, err := fs.LoadSubscriptions()
			if err != nil {
				t.Fatal(err)
			}
			node = subscriptions[0].Nodes[0]
			config, err := NewGenerator().Generate(backend.ConfigRequest{LogLevel: "info", SOCKSPort: ports[1], HTTPPort: ports[2], Nodes: []domain.Node{node}, SelectedNodeID: node.ID})
			if err != nil {
				t.Fatal(err)
			}
			startProxyXray(t, binary, config)
			var delivered atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				delivered.Add(1)
				_, _ = io.WriteString(w, "encrypted-xhttp-ok")
			}))
			defer target.Close()
			proxyURL, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", ports[2]))
			if err != nil {
				t.Fatal(err)
			}
			transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
			defer transport.CloseIdleConnections()
			timeout := 10 * time.Second
			if fixture.deny {
				timeout = 2 * time.Second
			}
			client := &http.Client{Transport: transport, Timeout: timeout}
			response, err := client.Get(target.URL)
			if fixture.deny {
				if response != nil {
					defer response.Body.Close()
				}
				if delivered.Load() != 0 {
					t.Fatal("invalid encryption reached the target; the encrypted path was bypassed")
				}
				if err == nil && response.StatusCode == http.StatusOK {
					t.Fatal("invalid encryption unexpectedly succeeded")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusOK || string(body) != "encrypted-xhttp-ok" {
				t.Fatalf("unexpected local response: status=%d", response.StatusCode)
			}

		})
	}
}
