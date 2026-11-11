package openwrt_test

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	openWrtVersion             = "24.10.5"
	openWrtImageURL            = "https://downloads.openwrt.org/releases/24.10.5/targets/x86/64/openwrt-24.10.5-x86-64-generic-ext4-combined.img.gz"
	xrayVersion                = "v26.7.28"
	xrayLinuxAMD64URL          = "https://github.com/XTLS/Xray-core/releases/download/" + xrayVersion + "/Xray-linux-64.zip"
	integrationRawVLESSFixture = "vless://11111111-1111-1111-1111-111111111111@203.0.113.10:443?encryption=none&security=tls&sni=edge.example.com&type=ws&path=%2Fproxy&host=cdn.example.com#OpenWrt%20Integration"
	routefluxRemoteBinary      = "/usr/bin/routeflux"
	xrayRemoteBinary           = "/usr/bin/xray"
	xrayRemoteService          = "/etc/init.d/xray"
	routefluxRemoteService     = "/etc/init.d/routeflux"
	xrayRemoteConfigDir        = "/etc/xray"
	luciTestPassword           = "routeflux-smoke"
	consoleLoginPrompt         = "login:"
	consoleRootPrompt          = ":~# "
	openWrtBootTimeout         = 10 * time.Minute
	sshRetryDelay              = 2 * time.Second
	sshRetryAttempts           = 5
)

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

func TestOpenWrtEndToEnd(t *testing.T) {
	if os.Getenv("ROUTEFLUX_RUN_OPENWRT_INTEGRATION") != "1" {
		t.Skip("set ROUTEFLUX_RUN_OPENWRT_INTEGRATION=1 to run OpenWrt/QEMU integration tests")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	harness, err := newOpenWRTHarness(t)
	if err != nil {
		t.Fatalf("create integration harness: %v", err)
	}
	defer harness.Close()
	defer func() {
		if t.Failed() {
			diagnosticCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			output, err := harness.sshOutput(diagnosticCtx, "ps; logread | tail -60; /usr/bin/routeflux --json status")
			t.Logf("guest failure diagnostics (error=%v):\n%s", err, output)
		}
	}()

	if err := harness.Start(ctx); err != nil {
		t.Fatalf("start OpenWrt VM: %v", err)
	}
	t.Log("Guest booted and SSH is ready")
	if err := harness.InstallLuCI(ctx); err != nil {
		t.Fatalf("install LuCI: %v", err)
	}
	// The fixture copies files directly, so provision the routing dependencies
	// that the production installer normally installs.
	if err := harness.sshCommand(ctx, "opkg install kmod-nft-tproxy && { opkg install dnsmasq-full || { opkg remove dnsmasq && opkg install dnsmasq-full; }; } && /etc/init.d/dnsmasq restart"); err != nil {
		t.Fatalf("install routing prerequisites: %v", err)
	}
	t.Log("LuCI and routing prerequisites installed")
	if err := harness.InstallRouteFlux(ctx); err != nil {
		t.Fatalf("install routeflux: %v", err)
	}
	if err := harness.InstallXray(ctx); err != nil {
		t.Fatalf("install xray: %v", err)
	}
	t.Log("RouteFlux and bundled Xray installed")
	if err := harness.AssertLuCISubscriptionsPage(ctx, "RouteFlux - Subscriptions", "Add Subscription", "No subscriptions imported yet."); err != nil {
		t.Fatalf("browser smoke subscriptions empty state: %v", err)
	}
	if err := harness.AssertLuCIRoutingPage(ctx, "RouteFlux - Routing", "System DNS", "Recommended DNS preset", "Keep Direct"); err != nil {
		t.Fatalf("browser smoke routing page: %v", err)
	}

	subID, nodeID, err := harness.AddSubscription(ctx, integrationRawVLESSFixture)
	if err != nil {
		t.Fatalf("add subscription: %v", err)
	}
	if err := harness.AssertLuCISubscriptionsPage(ctx, "RouteFlux - Subscriptions", "Server List", "OpenWrt Integration", "Connect Auto", "203.0.113.10:443"); err != nil {
		t.Fatalf("browser smoke subscriptions populated state: %v", err)
	}
	t.Log("LuCI empty, routing, and populated subscription pages passed")
	if err := harness.Connect(ctx, subID, nodeID); err != nil {
		t.Fatalf("connect routeflux: %v", err)
	}
	if err := harness.AssertXrayRunning(ctx); err != nil {
		t.Fatalf("assert xray running after connect: %v", err)
	}
	if err := harness.ApplyDefaultDNS(ctx); err != nil {
		t.Fatalf("apply default dns: %v", err)
	}
	if err := harness.AssertDNSRuntimeActive(ctx); err != nil {
		t.Fatalf("assert dns runtime active: %v", err)
	}
	if err := harness.EnableFirewallTargets(ctx, "1.1.1.1"); err != nil {
		t.Fatalf("enable firewall targets: %v", err)
	}
	if err := harness.AssertFirewallTableContains(ctx, "ip daddr @proxy_target_v4"); err != nil {
		t.Fatalf("assert firewall table: %v", err)
	}
	if err := harness.EnableFirewallAntiTargets(ctx, "youtube.com"); err != nil {
		t.Fatalf("enable firewall anti-targets: %v", err)
	}
	for _, needle := range []string{
		"chain prerouting_mangle",
		"tproxy ip to :12345",
	} {
		if err := harness.AssertFirewallTableContains(ctx, needle); err != nil {
			t.Fatalf("assert anti-target firewall table: %v", err)
		}
	}

	t.Log("Proxy, DNS, and transparent-routing checks passed")
	if err := harness.RebootAndWait(ctx); err != nil {
		t.Fatalf("reboot and wait: %v", err)
	}
	if err := harness.AssertRouteFluxRestore(ctx, "tproxy ip to :12345"); err != nil {
		t.Fatalf("assert restore after reboot: %v", err)
	}

	if err := harness.Disconnect(ctx); err != nil {
		t.Fatalf("disconnect routeflux: %v", err)
	}
	if err := harness.AssertDNSRuntimeDisabled(ctx); err != nil {
		t.Fatalf("assert dns runtime disabled: %v", err)
	}
	if err := harness.AssertFirewallTableRemoved(ctx); err != nil {
		t.Fatalf("assert firewall table removed: %v", err)
	}
}

type openWRTHarness struct {
	t              *testing.T
	repoRoot       string
	workDir        string
	cacheDir       string
	sshPort        int
	httpPort       int
	qemuImagePath  string
	routefluxBin   string
	xrayBin        string
	sshKeyPath     string
	qemuCmd        *exec.Cmd
	console        *consoleLog
	consoleStdin   io.WriteCloser
	luciTunnel     *exec.Cmd
	luciTunnelPort int
}

func newOpenWRTHarness(t *testing.T) (*openWRTHarness, error) {
	t.Helper()

	repoRoot, err := repoRoot()
	if err != nil {
		return nil, err
	}

	workDir := t.TempDir()
	cacheDir := filepath.Join(repoRoot, ".cache", "openwrt-integration")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create cache dir: %w", err)
	}

	sshPort, err := freeTCPPort()
	if err != nil {
		return nil, err
	}
	httpPort, err := freeTCPPort()
	if err != nil {
		return nil, err
	}

	routefluxBin, err := buildRouteFluxLinuxAMD64(t, repoRoot, workDir)
	if err != nil {
		return nil, err
	}

	xrayBin, err := ensureXrayLinuxAMD64(cacheDir)
	if err != nil {
		return nil, err
	}

	qemuImagePath, err := ensureOpenWrtImage(cacheDir, workDir)
	if err != nil {
		return nil, err
	}

	sshKeyPath := filepath.Join(workDir, "integration-key")
	if err := generateSSHKeyPair(sshKeyPath); err != nil {
		return nil, err
	}

	return &openWRTHarness{
		t:             t,
		repoRoot:      repoRoot,
		workDir:       workDir,
		cacheDir:      cacheDir,
		sshPort:       sshPort,
		httpPort:      httpPort,
		qemuImagePath: qemuImagePath,
		routefluxBin:  routefluxBin,
		xrayBin:       xrayBin,
		sshKeyPath:    sshKeyPath,
	}, nil
}

func (h *openWRTHarness) Start(ctx context.Context) error {
	qemuPath, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		return fmt.Errorf("find qemu-system-x86_64: %w", err)
	}

	stdoutReader, stdoutWriter := io.Pipe()
	cmd := exec.CommandContext(ctx, qemuPath,
		"-accel", "tcg",
		"-m", "512",
		// Supply entropy for Dropbear host-key generation on first boot.
		"-object", "rng-random,id=rng0,filename=/dev/urandom",
		"-device", "virtio-rng-pci,rng=rng0",
		"-display", "none",
		"-monitor", "none",
		"-serial", "stdio",
		"-drive", fmt.Sprintf("file=%s,format=raw", h.qemuImagePath),
		"-nic", fmt.Sprintf("user,model=e1000,hostfwd=tcp::%d-:22,hostfwd=tcp::%d-:80", h.sshPort, h.httpPort),
	)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open qemu stdin: %w", err)
	}
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stdoutWriter

	h.console = newConsoleLog(stdoutReader)
	h.consoleStdin = stdin
	h.qemuCmd = cmd

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start qemu: %w", err)
	}

	bootCtx, cancel := context.WithTimeout(ctx, openWrtBootTimeout)
	defer cancel()

	if err := h.ensureConsoleRoot(bootCtx, 0); err != nil {
		return fmt.Errorf("wait for initial OpenWrt console shell: %w", err)
	}

	// The serial shell appears before first-boot network configuration and
	// service initialization finish. Wait for both objects before changing UCI.
	if err := h.ConsoleCommand(bootCtx, "ubus -t 30 wait_for service network.interface.lan"); err != nil {
		return err
	}

	if err := h.ConsoleCommand(bootCtx, "if [ -x /etc/init.d/firewall ]; then /etc/init.d/firewall stop; fi"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "mkdir -p /etc/dropbear"); err != nil {
		return err
	}
	publicKey, err := os.ReadFile(h.sshKeyPath + ".pub")
	if err != nil {
		return fmt.Errorf("read ssh public key: %w", err)
	}
	if err := h.ConsoleCommand(bootCtx, "printf '%s\n' "+shellQuote(strings.TrimSpace(string(publicKey)))+" > /etc/dropbear/authorized_keys"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, fmt.Sprintf("printf '%%s\\n%%s\\n' %s %s | passwd root", shellQuote(luciTestPassword), shellQuote(luciTestPassword))); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "/etc/init.d/dropbear restart"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "uci set network.lan.proto='dhcp'"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "uci -q delete network.lan.ipaddr || true"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "uci -q delete network.lan.netmask || true"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "uci -q delete network.lan.gateway || true"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "uci -q delete network.lan.dns || true"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "uci commit network"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "service network restart"); err != nil {
		return err
	}
	if err := h.ConsoleCommand(bootCtx, "/etc/init.d/dropbear restart"); err != nil {
		return err
	}

	if err := h.waitForSSH(bootCtx); err != nil {
		return err
	}
	// Browser traffic uses an SSH channel to the guest's HTTP server. This
	// isolates it from resets observed on direct QEMU HTTP host forwarding.
	tunnelPort, err := freeTCPPort()
	if err != nil {
		return err
	}
	tunnel := exec.CommandContext(ctx, "ssh", "-N", "-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:80", tunnelPort),
		"-i", h.sshKeyPath, "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "ExitOnForwardFailure=yes",
		"-o", "LogLevel=ERROR", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-p", fmt.Sprint(h.sshPort), "root@127.0.0.1")
	if err := tunnel.Start(); err != nil {
		return fmt.Errorf("start LuCI SSH tunnel: %w", err)
	}
	h.luciTunnel = tunnel
	h.luciTunnelPort = tunnelPort
	readyCtx, cancelReady := context.WithTimeout(ctx, 10*time.Second)
	defer cancelReady()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		connection, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", tunnelPort), time.Second)
		if err == nil {
			_ = connection.Close()
			break
		}
		select {
		case <-readyCtx.Done():
			return fmt.Errorf("wait for LuCI SSH tunnel: %w", readyCtx.Err())
		case <-ticker.C:
		}
	}
	return nil
}

func (h *openWRTHarness) InstallLuCI(ctx context.Context) error {
	if err := h.sshCommand(ctx, "opkg update"); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "opkg install luci"); err != nil {
		return err
	}
	return nil
}

func (h *openWRTHarness) InstallRouteFlux(ctx context.Context) error {
	if err := h.sshCommand(ctx, "mkdir -p /usr/bin /etc/routeflux /usr/share/luci/menu.d /usr/share/rpcd/acl.d /www/luci-static/resources/routeflux /www/luci-static/resources/view/routeflux"); err != nil {
		return err
	}
	if err := h.scpFile(ctx, h.routefluxBin, routefluxRemoteBinary); err != nil {
		return err
	}
	if err := h.scpFile(ctx, filepath.Join(h.repoRoot, "openwrt", "root", "etc", "init.d", "routeflux"), routefluxRemoteService); err != nil {
		return err
	}
	if err := h.scpFile(ctx, filepath.Join(h.repoRoot, "luci-app-routeflux", "root", "usr", "share", "luci", "menu.d", "luci-app-routeflux.json"), "/usr/share/luci/menu.d/luci-app-routeflux.json"); err != nil {
		return err
	}
	if err := h.scpFile(ctx, filepath.Join(h.repoRoot, "luci-app-routeflux", "root", "usr", "share", "rpcd", "acl.d", "luci-app-routeflux.json"), "/usr/share/rpcd/acl.d/luci-app-routeflux.json"); err != nil {
		return err
	}
	for _, pattern := range []struct {
		glob      string
		remoteDir string
	}{
		{
			glob:      filepath.Join(h.repoRoot, "luci-app-routeflux", "htdocs", "luci-static", "resources", "routeflux", "*.js"),
			remoteDir: "/www/luci-static/resources/routeflux",
		},
		{
			glob:      filepath.Join(h.repoRoot, "luci-app-routeflux", "htdocs", "luci-static", "resources", "view", "routeflux", "*.js"),
			remoteDir: "/www/luci-static/resources/view/routeflux",
		},
	} {
		matches, err := filepath.Glob(pattern.glob)
		if err != nil {
			return fmt.Errorf("glob LuCI assets %q: %w", pattern.glob, err)
		}
		for _, match := range matches {
			if err := h.scpFile(ctx, match, pattern.remoteDir+"/"+filepath.Base(match)); err != nil {
				return err
			}
		}
	}
	if err := h.sshCommand(ctx, "chmod 0755 "+routefluxRemoteBinary+" "+routefluxRemoteService); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "rm -f /tmp/luci-indexcache /tmp/luci-indexcache.* && rm -rf /tmp/luci-modulecache"); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "killall rpcd || true"); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "/etc/init.d/rpcd start"); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "/etc/init.d/uhttpd restart"); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, routefluxRemoteService+" enable"); err != nil {
		return err
	}
	return nil
}

func (h *openWRTHarness) InstallXray(ctx context.Context) error {
	if err := h.sshCommand(ctx, "mkdir -p "+xrayRemoteConfigDir+" /var/log"); err != nil {
		return err
	}
	if err := h.scpFile(ctx, h.xrayBin, xrayRemoteBinary); err != nil {
		return err
	}
	if err := h.scpFile(ctx, filepath.Join(h.repoRoot, "openwrt", "root", "etc", "init.d", "xray"), xrayRemoteService); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "chmod 0755 "+xrayRemoteBinary+" "+xrayRemoteService); err != nil {
		return err
	}
	return nil
}

func (h *openWRTHarness) AddSubscription(ctx context.Context, raw string) (string, string, error) {
	output, err := h.sshOutput(ctx, routefluxRemoteBinary+" --json add --raw "+shellQuote(raw))
	if err != nil {
		return "", "", err
	}

	var response struct {
		ID    string `json:"id"`
		Nodes []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(output, &response); err != nil {
		return "", "", fmt.Errorf("decode routeflux add response: %w: %s", err, strings.TrimSpace(string(output)))
	}
	if response.ID == "" || len(response.Nodes) == 0 || response.Nodes[0].ID == "" {
		return "", "", fmt.Errorf("unexpected routeflux add response: %s", strings.TrimSpace(string(output)))
	}

	return response.ID, response.Nodes[0].ID, nil
}

func (h *openWRTHarness) Connect(ctx context.Context, subscriptionID, nodeID string) error {
	if err := h.sshCommand(ctx, fmt.Sprintf("%s connect --subscription %s --node %s", routefluxRemoteBinary, shellQuote(subscriptionID), shellQuote(nodeID))); err != nil {
		return err
	}
	return nil
}

func (h *openWRTHarness) EnableFirewallTargets(ctx context.Context, target string) error {
	return h.sshCommand(ctx, fmt.Sprintf("%s firewall set targets %s", routefluxRemoteBinary, shellQuote(target)))
}

func (h *openWRTHarness) EnableFirewallAntiTargets(ctx context.Context, target string) error {
	return h.sshCommand(ctx, fmt.Sprintf("%s firewall set anti-target %s", routefluxRemoteBinary, shellQuote(target)))
}

func (h *openWRTHarness) Disconnect(ctx context.Context) error {
	if err := h.sshCommand(ctx, routefluxRemoteBinary+" disconnect"); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, routefluxRemoteBinary+" firewall disable"); err != nil {
		return err
	}
	return nil
}

func (h *openWRTHarness) AssertXrayRunning(ctx context.Context) error {
	output, err := h.sshOutput(ctx, xrayRemoteService+" status")
	if err != nil {
		return err
	}
	if !strings.Contains(strings.ToLower(string(output)), "running") {
		return fmt.Errorf("unexpected xray status: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

func (h *openWRTHarness) ApplyDefaultDNS(ctx context.Context) error {
	return h.sshCommand(ctx, routefluxRemoteBinary+" dns default")
}

func (h *openWRTHarness) AssertDNSRuntimeActive(ctx context.Context) error {
	diagnostics, err := h.sshOutput(ctx, routefluxRemoteBinary+" --json diagnostics")
	if err != nil {
		return err
	}

	var snapshot struct {
		DNS struct {
			Active              bool   `json:"active"`
			LocalDNSListen      string `json:"local_dns_listen"`
			LocalDNSPort        int    `json:"local_dns_port"`
			DNSMasqSnippetFound bool   `json:"dnsmasq_snippet_found"`
		} `json:"dns"`
	}
	if err := json.Unmarshal(diagnostics, &snapshot); err != nil {
		return fmt.Errorf("decode diagnostics dns status: %w", err)
	}
	if !snapshot.DNS.Active || !snapshot.DNS.DNSMasqSnippetFound || snapshot.DNS.LocalDNSListen != "127.0.0.1" || snapshot.DNS.LocalDNSPort != 1053 {
		return fmt.Errorf("unexpected active dns runtime status: %s", strings.TrimSpace(string(diagnostics)))
	}
	if err := h.sshCommand(ctx, "netstat -lnp | grep -q '127.0.0.1:1053'"); err != nil {
		return fmt.Errorf("local dns listener not found: %w", err)
	}
	return nil
}

func (h *openWRTHarness) AssertDNSRuntimeDisabled(ctx context.Context) error {
	diagnostics, err := h.sshOutput(ctx, routefluxRemoteBinary+" --json diagnostics")
	if err != nil {
		return err
	}

	var snapshot struct {
		DNS struct {
			Active              bool `json:"active"`
			DNSMasqSnippetFound bool `json:"dnsmasq_snippet_found"`
		} `json:"dns"`
	}
	if err := json.Unmarshal(diagnostics, &snapshot); err != nil {
		return fmt.Errorf("decode diagnostics dns status: %w", err)
	}
	if snapshot.DNS.Active || snapshot.DNS.DNSMasqSnippetFound {
		return fmt.Errorf("unexpected disabled dns runtime status: %s", strings.TrimSpace(string(diagnostics)))
	}
	if err := h.sshCommand(ctx, "! netstat -lnp | grep -q '127.0.0.1:1053'"); err != nil {
		return fmt.Errorf("local dns listener still present: %w", err)
	}
	return nil
}

func (h *openWRTHarness) AssertFirewallTableContains(ctx context.Context, needle string) error {
	output, err := h.sshOutput(ctx, "nft list table inet routeflux")
	if err != nil {
		return err
	}
	if !strings.Contains(string(output), needle) {
		return fmt.Errorf("firewall table missing %q\n%s", needle, strings.TrimSpace(string(output)))
	}
	return nil
}

func (h *openWRTHarness) AssertFirewallTableRemoved(ctx context.Context) error {
	output, err := h.sshOutput(ctx, "nft list table inet routeflux")
	if err == nil {
		return fmt.Errorf("expected routeflux nft table to be removed, got:\n%s", strings.TrimSpace(string(output)))
	}
	return nil
}

func (h *openWRTHarness) RebootAndWait(ctx context.Context) error {
	before, err := h.sshOutput(ctx, "cat /proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "sync"); err != nil {
		return err
	}

	// Reboot is not idempotent. Send it once, then observe the new kernel boot
	// instead of retrying a command whose SSH connection normally disappears.
	issueCtx, cancelIssue := context.WithTimeout(ctx, 30*time.Second)
	command := exec.CommandContext(issueCtx, "ssh", "-i", h.sshKeyPath,
		"-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "LogLevel=ERROR",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-p", fmt.Sprint(h.sshPort), "root@127.0.0.1", "reboot")
	_, rebootErr := command.CombinedOutput()
	cancelIssue()

	pollCtx, cancelPoll := context.WithTimeout(ctx, 5*time.Minute)
	defer cancelPoll()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		after, err := h.sshOutput(pollCtx, "cat /proc/sys/kernel/random/boot_id")
		if err == nil && strings.TrimSpace(string(after)) != "" && strings.TrimSpace(string(after)) != strings.TrimSpace(string(before)) {
			return nil
		}
		lastErr = err
		select {
		case <-pollCtx.Done():
			return fmt.Errorf("wait for a new OpenWrt boot: %w; last SSH error: %v; reboot command error: %v", pollCtx.Err(), lastErr, rebootErr)
		case <-ticker.C:
		}
	}
}

func (h *openWRTHarness) AssertRouteFluxRestore(ctx context.Context, firewallNeedle string) error {
	pollCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	for {
		if pollCtx.Err() != nil {
			return fmt.Errorf("wait for routeflux restore: %w", pollCtx.Err())
		}

		diagnostics, err := h.sshOutput(pollCtx, routefluxRemoteBinary+" --json diagnostics")
		if err == nil {
			var snapshot struct {
				Status struct {
					State struct {
						Connected         bool   `json:"connected"`
						LastFailureReason string `json:"last_failure_reason"`
					} `json:"state"`
				} `json:"status"`
				Runtime struct {
					Running      bool   `json:"running"`
					ServiceState string `json:"service_state"`
				} `json:"runtime"`
			}
			if json.Unmarshal(diagnostics, &snapshot) == nil &&
				snapshot.Status.State.Connected &&
				snapshot.Runtime.Running &&
				snapshot.Status.State.LastFailureReason == "" {
				if err := h.AssertFirewallTableContains(pollCtx, firewallNeedle); err == nil {
					return nil
				}
			}
		}

		time.Sleep(3 * time.Second)
	}
}

func (h *openWRTHarness) ConsoleCommand(ctx context.Context, command string) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	start := h.console.Len()
	marker := fmt.Sprintf("__ROUTEFLUX_DONE_%d__", start)
	if _, err := io.WriteString(h.consoleStdin, "\n"+command+"; routeflux_command_status=$?; printf '\\n%s:%s\\n' "+shellQuote(marker)+" \"$routeflux_command_status\"\n"); err != nil {
		return fmt.Errorf("write console command %q: %w", command, err)
	}
	if err := h.console.waitForCommand(ctx, start, marker); err != nil {
		return fmt.Errorf("run console command %q: %w; console tail: %s", command, err, tail(h.console.SliceFrom(start), 1000))
	}
	return nil
}

func (h *openWRTHarness) ensureConsoleRoot(ctx context.Context, offset int) error {
	if err := h.waitForConsolePrompt(ctx, offset); err != nil {
		return err
	}
	if strings.Contains(h.console.SliceFrom(offset), consoleRootPrompt) {
		return nil
	}

	loginStart := h.console.Len()
	if _, err := io.WriteString(h.consoleStdin, "root\n"); err != nil {
		return fmt.Errorf("log into OpenWrt console: %w", err)
	}
	if err := h.console.WaitForAny(ctx, loginStart, consoleRootPrompt, "Password:"); err != nil {
		return fmt.Errorf("wait for OpenWrt login response: %w", err)
	}
	if !strings.Contains(h.console.SliceFrom(loginStart), consoleRootPrompt) {
		passwordStart := h.console.Len()
		if _, err := io.WriteString(h.consoleStdin, luciTestPassword+"\n"); err != nil {
			return fmt.Errorf("authenticate OpenWrt console: %w", err)
		}
		if err := h.console.WaitFor(ctx, passwordStart, consoleRootPrompt); err != nil {
			return fmt.Errorf("wait for authenticated OpenWrt shell: %w", err)
		}
	}
	return nil
}

func (h *openWRTHarness) waitForConsolePrompt(ctx context.Context, offset int) error {
	if err := h.console.WaitForAny(ctx, offset, consoleLoginPrompt, consoleRootPrompt, "Please press Enter to activate this console."); err != nil {
		return fmt.Errorf("wait for OpenWrt console prompt: %w", err)
	}

	if !strings.Contains(h.console.SliceFrom(offset), "Please press Enter to activate this console.") {
		return nil
	}

	activateStart := h.console.Len()
	if _, err := io.WriteString(h.consoleStdin, "\n"); err != nil {
		return fmt.Errorf("activate OpenWrt console: %w", err)
	}
	if err := h.console.WaitForAny(ctx, activateStart, consoleLoginPrompt, consoleRootPrompt); err != nil {
		return fmt.Errorf("wait for OpenWrt login state: %w", err)
	}
	return nil
}

func (h *openWRTHarness) waitForSSH(ctx context.Context) error {
	var lastErr error
	for {
		if ctx.Err() != nil {
			if lastErr != nil {
				return fmt.Errorf("wait for ssh: %w; last error: %v", ctx.Err(), lastErr)
			}
			return fmt.Errorf("wait for ssh: %w", ctx.Err())
		}
		if err := h.sshCommand(ctx, "true"); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *openWRTHarness) sshCommand(ctx context.Context, remoteCommand string) error {
	var lastErr error
	for attempt := 1; attempt <= sshRetryAttempts; attempt++ {
		cmd := exec.CommandContext(ctx, "ssh",
			"-i", h.sshKeyPath,
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=5",
			"-o", "LogLevel=ERROR",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-p", fmt.Sprintf("%d", h.sshPort),
			"root@127.0.0.1",
			remoteCommand,
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			lastErr = fmt.Errorf("ssh %q: %w: %s", remoteCommand, err, strings.TrimSpace(string(output)))
			if !isRetryableSSHError(lastErr) || attempt == sshRetryAttempts || ctx.Err() != nil {
				return lastErr
			}
			time.Sleep(sshRetryDelay)
			continue
		}
		return nil
	}
	return lastErr
}

func (h *openWRTHarness) sshOutput(ctx context.Context, remoteCommand string) ([]byte, error) {
	var lastErr error
	for attempt := 1; attempt <= sshRetryAttempts; attempt++ {
		cmd := exec.CommandContext(ctx, "ssh",
			"-i", h.sshKeyPath,
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=5",
			"-o", "LogLevel=ERROR",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-p", fmt.Sprintf("%d", h.sshPort),
			"root@127.0.0.1",
			remoteCommand,
		)
		output, err := cmd.CombinedOutput()
		if err != nil {
			lastErr = fmt.Errorf("ssh %q: %w: %s", remoteCommand, err, strings.TrimSpace(string(output)))
			if !isRetryableSSHError(lastErr) || attempt == sshRetryAttempts || ctx.Err() != nil {
				return nil, lastErr
			}
			time.Sleep(sshRetryDelay)
			continue
		}
		return output, nil
	}
	return nil, lastErr
}

func (h *openWRTHarness) scpFile(ctx context.Context, localPath, remotePath string) error {
	var lastErr error
	for attempt := 1; attempt <= sshRetryAttempts; attempt++ {
		cmd := exec.CommandContext(ctx, "scp",
			"-O",
			"-i", h.sshKeyPath,
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=5",
			"-o", "LogLevel=ERROR",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-P", fmt.Sprintf("%d", h.sshPort),
			localPath,
			"root@127.0.0.1:"+remotePath,
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			lastErr = fmt.Errorf("scp %s -> %s: %w: %s", localPath, remotePath, err, strings.TrimSpace(string(output)))
			if !isRetryableSSHError(lastErr) || attempt == sshRetryAttempts || ctx.Err() != nil {
				return lastErr
			}
			time.Sleep(sshRetryDelay)
			continue
		}
		return nil
	}
	return lastErr
}

func (h *openWRTHarness) Close() {
	if h.luciTunnel != nil && h.luciTunnel.Process != nil {
		_ = h.luciTunnel.Process.Kill()
		_ = h.luciTunnel.Wait()
	}
	if h.consoleStdin != nil {
		_ = h.consoleStdin.Close()
	}
	if h.qemuCmd != nil && h.qemuCmd.Process != nil {
		_ = h.qemuCmd.Process.Kill()
		_, _ = h.qemuCmd.Process.Wait()
	}
}

type consoleLog struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	changed chan struct{}
}

func newConsoleLog(reader io.Reader) *consoleLog {
	log := &consoleLog{}
	go func() {
		_, _ = io.Copy(log, reader)
	}()
	return log
}

func (c *consoleLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, err := c.buf.Write(p)
	if c.changed != nil {
		close(c.changed)
	}
	c.changed = make(chan struct{})
	return n, err
}

// waitForCommand matches an actual result line, never the terminal echo of
// the submitted command, and waits on writes rather than arbitrary sleeps.
func (c *consoleLog) waitForCommand(ctx context.Context, offset int, marker string) error {
	completion := regexp.MustCompile(`(?:\r?\n)` + regexp.QuoteMeta(marker) + `:(\d+)\r?\n`)
	for {
		c.mu.Lock()
		if c.changed == nil {
			c.changed = make(chan struct{})
		}
		changed := c.changed
		output := string(c.buf.Bytes()[offset:])
		c.mu.Unlock()
		if match := completion.FindStringSubmatchIndex(output); match != nil {
			status := output[match[2]:match[3]]
			if status != "0" {
				return fmt.Errorf("command exited with status %s", status)
			}
			// Ash can print the result before its next interactive prompt.
			// Sending input during that transition can lose the first byte.
			if strings.Contains(output[match[1]:], consoleRootPrompt) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for command result: %w", ctx.Err())
		case <-changed:
		}
	}
}

func (c *consoleLog) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Len()
}

func (c *consoleLog) SliceFrom(offset int) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if offset < 0 {
		offset = 0
	}
	data := c.buf.Bytes()
	if offset >= len(data) {
		return ""
	}
	return string(data[offset:])
}

func (c *consoleLog) WaitFor(ctx context.Context, offset int, needle string) error {
	for {
		if strings.Contains(c.SliceFrom(offset), needle) {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("wait for %q: %w\nconsole tail:\n%s", needle, ctx.Err(), tail(c.SliceFrom(0), 4000))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (c *consoleLog) WaitForAny(ctx context.Context, offset int, needles ...string) error {
	for {
		chunk := c.SliceFrom(offset)
		for _, needle := range needles {
			if strings.Contains(chunk, needle) {
				return nil
			}
		}
		if ctx.Err() != nil {
			return fmt.Errorf("wait for any of %q: %w\nconsole tail:\n%s", strings.Join(needles, ", "), ctx.Err(), tail(c.SliceFrom(0), 4000))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func buildRouteFluxLinuxAMD64(t *testing.T, repoRoot, workDir string) (string, error) {
	t.Helper()

	if path := os.Getenv("ROUTEFLUX_OPENWRT_ROUTEFLUX_BIN"); path != "" {
		return path, nil
	}

	outputPath := filepath.Join(workDir, "routeflux-linux-amd64")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", outputPath, "./cmd/routeflux")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS=linux",
		"GOARCH=amd64",
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build routeflux linux/amd64 binary: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return outputPath, nil
}

func ensureOpenWrtImage(cacheDir, workDir string) (string, error) {
	gzipPath := filepath.Join(cacheDir, filepath.Base(openWrtImageURL))
	rawCachePath := strings.TrimSuffix(gzipPath, ".gz")
	if err := downloadFile(openWrtImageURL, gzipPath); err != nil {
		return "", err
	}
	if err := gunzipFile(gzipPath, rawCachePath); err != nil {
		_ = os.Remove(gzipPath)
		_ = os.Remove(rawCachePath)
		if retryErr := downloadFile(openWrtImageURL, gzipPath); retryErr != nil {
			return "", retryErr
		}
		if retryErr := gunzipFile(gzipPath, rawCachePath); retryErr != nil {
			return "", retryErr
		}
	}

	workingPath := filepath.Join(workDir, filepath.Base(rawCachePath))
	if err := copyFile(rawCachePath, workingPath); err != nil {
		return "", err
	}
	return workingPath, nil
}

func ensureXrayLinuxAMD64(cacheDir string) (string, error) {
	if binary := os.Getenv("ROUTEFLUX_OPENWRT_XRAY_BIN"); binary != "" {
		return binary, nil
	}
	cacheDir = filepath.Join(cacheDir, xrayVersion)
	zipPath := filepath.Join(cacheDir, filepath.Base(xrayLinuxAMD64URL))
	binaryPath := filepath.Join(cacheDir, "xray-linux-64", "xray")

	if _, err := os.Stat(binaryPath); err == nil {
		return binaryPath, nil
	}

	if err := downloadFile(xrayLinuxAMD64URL, zipPath); err != nil {
		return "", err
	}
	if err := unzipSingleBinary(zipPath, "xray", binaryPath); err != nil {
		return "", err
	}
	return binaryPath, nil
}

func generateSSHKeyPair(path string) error {
	cmd := exec.Command("ssh-keygen", "-q", "-N", "", "-f", path)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("generate ssh key pair: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func downloadFile(url, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create download dir: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create download temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	curlCmd := exec.CommandContext(ctx, "curl", "-fsSL", url)
	curlCmd.Stdout = tmp
	curlCmd.Stderr = os.Stderr
	if err := curlCmd.Run(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download %s: %w", url, err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close download temp file: %w", err)
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return fmt.Errorf("rename download temp file: %w", err)
	}
	return nil
}

func gunzipFile(src, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create gunzip dir: %w", err)
	}

	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open gzip file %s: %w", src, err)
	}
	defer in.Close()

	reader, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("open gzip reader %s: %w", src, err)
	}
	defer reader.Close()
	reader.Multistream(false)

	out, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("create decompressed file %s: %w", dest, err)
	}
	defer out.Close()

	if _, err := io.Copy(out, reader); err != nil {
		return fmt.Errorf("decompress %s: %w", src, err)
	}
	return nil
}

func isRetryableSSHError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, needle := range []string{
		"connection reset by peer",
		"connection refused",
		"connection closed by remote host",
		"kex_exchange_identification",
		"operation timed out",
		"connection timed out",
		"broken pipe",
	} {
		if strings.Contains(message, needle) {
			return true
		}
	}
	return false
}

func unzipSingleBinary(zipPath, binaryName, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create unzip dir: %w", err)
	}

	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer reader.Close()

	for _, file := range reader.File {
		if filepath.Base(file.Name) != binaryName {
			continue
		}

		src, err := file.Open()
		if err != nil {
			return fmt.Errorf("open %s from %s: %w", binaryName, zipPath, err)
		}
		defer src.Close()

		out, err := os.Create(dest)
		if err != nil {
			return fmt.Errorf("create %s: %w", dest, err)
		}
		if _, err := io.Copy(out, src); err != nil {
			_ = out.Close()
			return fmt.Errorf("extract %s: %w", binaryName, err)
		}
		if err := out.Close(); err != nil {
			return fmt.Errorf("close %s: %w", dest, err)
		}
		if err := os.Chmod(dest, 0o755); err != nil {
			return fmt.Errorf("chmod %s: %w", dest, err)
		}
		return nil
	}

	return fmt.Errorf("binary %s not found in %s", binaryName, zipPath)
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer in.Close()

	out, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("create %s: %w", dest, err)
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("copy %s -> %s: %w", src, dest, err)
	}
	return nil
}

func repoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory: %w", err)
	}
	return filepath.Clean(filepath.Join(wd, "..", "..", "..")), nil
}

func freeTCPPort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("reserve tcp port: %w", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func tail(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[len(value)-limit:]
}
