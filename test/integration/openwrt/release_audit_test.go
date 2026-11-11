package openwrt_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Alaxay8/routeflux/internal/domain"
	"github.com/Alaxay8/routeflux/internal/parser"
)

// This opt-in audit runs the real CLI, rpcd and procd inside a disposable VM.
// Its encrypted peer and HTTP target both live in the same guest.
func TestOpenWrtReleaseAudit(t *testing.T) {
	if os.Getenv("ROUTEFLUX_RUN_OPENWRT_AUDIT") != "1" {
		t.Skip("set ROUTEFLUX_RUN_OPENWRT_AUDIT=1 for the disposable OpenWrt release audit")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	h, err := newOpenWRTHarness(t)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	defer func() {
		if !t.Failed() {
			return
		}
		diagnosticContext, cancelDiagnostic := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancelDiagnostic()
		diagnostic, diagnosticErr := h.sshOutput(diagnosticContext, `netstat -lntp; /etc/init.d/xray status; curl -v --max-time 3 http://127.0.0.1:18080/ 2>&1; curl -v --max-time 3 --noproxy '' --proxy http://127.0.0.1:10809 http://127.0.0.1:18080/ 2>&1; tail -40 /var/log/xray.log; logread -e routeflux | tail -25`)
		t.Logf("guest audit diagnostics (error=%v):\n%s", diagnosticErr, diagnostic)
	}()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(h.Start(ctx))
	must(h.InstallLuCI(ctx))
	must(h.InstallRouteFlux(ctx))
	must(h.InstallXray(ctx))
	must(h.sshCommand(ctx, "opkg install curl"))
	version, err := h.sshOutput(ctx, "xray version")
	must(err)
	if !strings.Contains(string(version), strings.TrimPrefix(xrayVersion, "v")) {
		t.Fatal("guest is not using pinned Xray")
	}
	t.Log("OpenWrt and pinned Xray installed")
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	must(err)
	encryption := "mlkem768x25519plus.native.0rtt." + base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
	decryption := "mlkem768x25519plus.native.600s." + base64.RawURLEncoding.EncodeToString(key.Bytes())
	const uuid = "11111111-1111-4111-8111-111111111111"
	const extra = `{"mode":"stream-one","xPaddingBytes":"100-1000","xmux":{"cMaxReuseTimes":0,"hKeepAlivePeriod":0,"hMaxRequestTimes":"600-900","hMaxReusableSecs":"1800-3000","maxConcurrency":"","maxConnections":6}}`
	upstream := fmt.Sprintf(`{"log":{"loglevel":"warning"},"inbounds":[{"listen":"127.0.0.1","port":19090,"protocol":"vless","settings":{"clients":[{"id":"%s"}],"decryption":"%s"},"streamSettings":{"network":"xhttp","security":"none","xhttpSettings":{"host":"front.example.test","path":"/audit","mode":"stream-one","extra":%s}}}],"outbounds":[{"protocol":"freedom","settings":{"finalRules":[{"action":"allow","ip":["127.0.0.1"]}]}}]}`, uuid, decryption, extra)
	must(h.sshCommand(ctx, "mkdir -p /etc/routeflux-audit/www"))
	upload := func(name, remote string, data []byte) {
		t.Helper()
		local := filepath.Join(t.TempDir(), name)
		must(os.WriteFile(local, data, 0600))
		must(h.scpFile(ctx, local, remote))
	}
	targetBinary := filepath.Join(h.workDir, "http-target")
	buildTarget := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", targetBinary, filepath.Join(h.repoRoot, "test", "integration", "openwrt", "testdata", "http-target", "main.go"))
	buildTarget.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if output, err := buildTarget.CombinedOutput(); err != nil {
		t.Fatalf("build local HTTP target: %v: %s", err, output)
	}
	must(h.scpFile(ctx, targetBinary, "/etc/routeflux-audit/http-target"))
	must(h.sshCommand(ctx, "chmod 0755 /etc/routeflux-audit/http-target"))
	upload("upstream.json", "/etc/routeflux-audit/upstream.json", []byte(upstream))
	upload("index.html", "/etc/routeflux-audit/www/index.html", []byte("encrypted-openwrt-audit-ok"))
	must(h.sshCommand(ctx, "chmod 0644 /etc/routeflux-audit/www/index.html"))
	upload("fixture-service", "/etc/init.d/routeflux-audit-fixture", []byte(`#!/bin/sh /etc/rc.common
USE_PROCD=1
START=89
start_service() {
 procd_open_instance upstream
 procd_set_param command /usr/bin/xray run -config /etc/routeflux-audit/upstream.json
 procd_set_param stdout 1
 procd_set_param stderr 1
 procd_close_instance
 procd_open_instance target
 procd_set_param command /etc/routeflux-audit/http-target -listen 127.0.0.1:18080 -root /etc/routeflux-audit/www
 procd_set_param stdout 1
 procd_set_param stderr 1
 procd_close_instance
}
`))
	must(h.sshCommand(ctx, "chmod 0755 /etc/init.d/routeflux-audit-fixture && xray -test -config /etc/routeflux-audit/upstream.json && /etc/init.d/routeflux-audit-fixture enable && /etc/init.d/routeflux-audit-fixture start"))
	awaitAudit(t, ctx, "local guest peer", func(ctx context.Context) error { return h.sshCommand(ctx, "netstat -lnt | grep -q '127.0.0.1:19090'") })
	query := url.Values{"type": {"xhttp"}, "security": {"none"}, "mode": {"stream-one"}, "encryption": {encryption}, "host": {"front.example.test"}, "path": {"/audit"}, "extra": {extra}, "x_padding_bytes": {"100-1000"}}
	link := fmt.Sprintf("vless://%s@127.0.0.1:19090?%s#OpenWrt-Audit", uuid, query.Encode())
	subID, nodeID, err := h.AddSubscription(ctx, link)
	must(err)
	must(h.Connect(ctx, subID, nodeID))
	checkTarget := func(ctx context.Context) error {
		body, err := h.sshOutput(ctx, "curl --fail --silent --show-error --max-time 5 --noproxy '' --proxy http://127.0.0.1:10809 http://127.0.0.1:18080/")
		if err != nil {
			return err
		}
		if string(body) != "encrypted-openwrt-audit-ok" {
			return fmt.Errorf("unexpected local target response")
		}
		return nil
	}
	awaitAudit(t, ctx, "encrypted CLI connection", checkTarget)
	t.Log("CLI-imported encrypted XHTTP connection delivered local HTTP data")
	invalidQuery := url.Values{"type": {"xhttp"}, "encryption": {encryption}, "extra": {"[]"}}
	invalidImport := fmt.Sprintf("# fixture\nvless://%s@127.0.0.1:19090?%s", uuid, invalidQuery.Encode())
	upload("invalid-import.txt", "/tmp/routeflux-audit-invalid-import", []byte(invalidImport))
	must(h.sshCommand(ctx, "if cat /tmp/routeflux-audit-invalid-import | /usr/bin/routeflux --json add > /tmp/routeflux-audit-import-error 2>&1; then exit 1; fi"))
	importDiagnostic, err := h.sshOutput(ctx, "cat /tmp/routeflux-audit-import-error")
	must(err)
	if !strings.Contains(string(importDiagnostic), "line 2: XHTTP extra") {
		t.Fatal("malformed import lost useful error context")
	}
	for _, secret := range []string{uuid, encryption, base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())} {
		if strings.Contains(string(importDiagnostic), secret) {
			t.Fatal("malformed import diagnostic exposed credentials")
		}
	}
	must(checkTarget(ctx))
	t.Log("Malformed XHTTP import preserved traffic and returned a sanitized CLI error")
	before, err := h.auditXrayPID(ctx)
	must(err)
	must(h.sshCommand(ctx, fmt.Sprintf("kill -KILL %d", before)))
	awaitAudit(t, ctx, "procd crash recovery", func(ctx context.Context) error {
		pid, err := h.auditXrayPID(ctx)
		if err != nil {
			return err
		}
		if pid == before {
			return fmt.Errorf("waiting for a replacement process")
		}
		return checkTarget(ctx)
	})
	before, err = h.auditXrayPID(ctx)
	must(err)
	must(h.sshCommand(ctx, "/etc/init.d/xray reload"))
	awaitAudit(t, ctx, "procd reload", func(ctx context.Context) error {
		pid, err := h.auditXrayPID(ctx)
		if err != nil {
			return err
		}
		if pid == before {
			return fmt.Errorf("waiting for reload")
		}
		return checkTarget(ctx)
	})
	t.Log("Bundled service recovered from SIGKILL and reloaded successfully")
	rawState, err := h.sshOutput(ctx, "cat /etc/routeflux/state.json")
	must(err)
	var state domain.RuntimeState
	must(json.Unmarshal(rawState, &state))
	state.Health = map[string]domain.NodeHealth{nodeID: {NodeID: nodeID, Healthy: true, SuccessCount: 12}}
	for i := range 13000 {
		id := fmt.Sprintf("obsolete-%d", i)
		state.Health[id] = domain.NodeHealth{NodeID: id}
	}
	stale, err := json.Marshal(state)
	must(err)
	upload("state.json", "/etc/routeflux/state.json", stale)
	rpc, err := h.sshOutput(ctx, `ubus call file exec '{"command":"/usr/bin/routeflux","params":["--json","status"]}'`)
	must(err)
	var response struct {
		Code   int    `json:"code"`
		Stdout string `json:"stdout"`
	}
	must(json.Unmarshal(rpc, &response))
	if response.Code != 0 || len(response.Stdout) > 65536 {
		t.Fatalf("status RPC failed or oversized: code=%d bytes=%d", response.Code, len(response.Stdout))
	}
	var status struct {
		State domain.RuntimeState `json:"state"`
	}
	must(json.Unmarshal([]byte(response.Stdout), &status))
	if len(status.State.Health) != 1 || !status.State.Connected {
		t.Fatal("status did not retain the current connection and prune historical metrics")
	}
	must(h.sshCommand(ctx, "/etc/init.d/routeflux start"))
	awaitAudit(t, ctx, "persistent metric compaction", func(ctx context.Context) error {
		data, err := h.sshOutput(ctx, "cat /etc/routeflux/state.json")
		if err != nil {
			return err
		}
		if len(data) > 65536 {
			return fmt.Errorf("historical state has not been compacted")
		}
		return checkTarget(ctx)
	})
	t.Logf("rpcd accepted status with 13000 historical entries: %d response bytes", len(response.Stdout))
	before, err = h.auditXrayPID(ctx)
	must(err)
	live, err := h.sshOutput(ctx, "sha256sum /etc/xray/config.json")
	must(err)
	query.Set("encryption", "mlkem768x25519plus.native.0rtt.invalid-key")
	badLink := fmt.Sprintf("vless://%s@127.0.0.1:19090?%s#Rejected-Audit", uuid, query.Encode())
	badSub, _, err := h.AddSubscription(ctx, badLink)
	must(err)
	badNode, err := parser.ParseVLESS(badLink, "")
	must(err)
	if err := h.Connect(ctx, badSub, badNode.ID); err == nil {
		t.Fatal("invalid encryption configuration was accepted")
	}
	after, err := h.auditXrayPID(ctx)
	must(err)
	current, err := h.sshOutput(ctx, "sha256sum /etc/xray/config.json")
	must(err)
	if before != after || string(live) != string(current) {
		t.Fatal("configuration rejection changed the running service or config")
	}
	must(checkTarget(ctx))
	t.Log("Rejected candidate preserved the active encrypted connection")
	must(h.auditLegacyServiceUpgrade(ctx, checkTarget, "ipk"))
	t.Log("IPK installation migrated a running legacy PID-file Xray to procd without an orphan process")
	must(h.auditLegacyServiceUpgrade(ctx, checkTarget, "tar"))
	t.Log("Installer migrated a running legacy PID-file Xray to procd without an orphan process")

	must(h.RebootAndWait(ctx))
	awaitAudit(t, ctx, "encrypted connection after reboot", checkTarget)
	must(h.AssertXrayRunning(ctx))
	t.Log("Encrypted runtime restored after OpenWrt reboot")
}

func (h *openWRTHarness) auditXrayPID(ctx context.Context) (int, error) {
	return h.auditServicePID(ctx, "xray")
}

func (h *openWRTHarness) auditServicePID(ctx context.Context, name string) (int, error) {
	request, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return 0, err
	}
	data, err := h.sshOutput(ctx, "ubus call service list "+shellQuote(string(request)))
	if err != nil {
		return 0, err
	}
	var services map[string]struct {
		Instances map[string]struct {
			Running bool `json:"running"`
			PID     int  `json:"pid"`
		} `json:"instances"`
	}
	if err := json.Unmarshal(data, &services); err != nil {
		return 0, err
	}
	for _, instance := range services[name].Instances {
		if instance.Running && instance.PID > 0 {
			return instance.PID, nil
		}
	}
	return 0, fmt.Errorf("%s has no running procd instance", name)
}

func awaitAudit(t *testing.T, parent context.Context, label string, check func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := check(ctx)
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v (last check: %v)", label, ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

func (h *openWRTHarness) auditLegacyServiceUpgrade(ctx context.Context, checkTarget func(context.Context) error, format string) error {
	const version = "0.0.0-openwrt-audit"
	packageCommand := exec.CommandContext(ctx, "sh", filepath.Join(h.repoRoot, "scripts", "package-openwrt.sh"))
	packageCommand.Dir = h.repoRoot
	packageCommand.Env = append(os.Environ(), "VERSION="+version, "ARCH=x86_64", "BINARY_PATH="+h.routefluxBin, "PKG_DIR="+filepath.Join(h.workDir, "package"))
	if output, err := packageCommand.CombinedOutput(); err != nil {
		return fmt.Errorf("package upgrade fixture: %w: %s", err, output)
	}
	installer := filepath.Join(h.workDir, "install.sh")
	render := exec.CommandContext(ctx, "sh", filepath.Join(h.repoRoot, "scripts", "render-install.sh"), version, installer, "x86_64")
	if output, err := render.CombinedOutput(); err != nil {
		return fmt.Errorf("render upgrade fixture: %w: %s", err, output)
	}
	archiveName := "routeflux_" + version + "_x86_64.tar.gz"
	if err := h.scpFile(ctx, filepath.Join(h.repoRoot, "dist", archiveName), "/etc/routeflux-audit/www/"+archiveName); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "chmod 0644 /etc/routeflux-audit/www/"+archiveName); err != nil {
		return err
	}
	if err := h.scpFile(ctx, installer, "/tmp/routeflux-audit-install.sh"); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "/etc/init.d/routeflux stop && /etc/init.d/xray stop"); err != nil {
		return err
	}
	if err := h.scpFile(ctx, filepath.Join(h.repoRoot, "test", "integration", "openwrt", "testdata", "xray-legacy.init"), xrayRemoteService); err != nil {
		return err
	}
	if err := h.sshCommand(ctx, "chmod 0755 /etc/init.d/xray && /etc/init.d/xray start"); err != nil {
		return err
	}
	// The legacy script backgrounds Xray and returns before it listens.
	awaitAudit(h.t, ctx, "legacy service fixture readiness", checkTarget)
	pidData, err := h.sshOutput(ctx, "cat /var/run/xray.pid")
	if err != nil {
		return err
	}
	legacyPID, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil || legacyPID <= 0 {
		return fmt.Errorf("invalid legacy PID file")
	}
	if format == "ipk" {
		packageName := strings.TrimSuffix(archiveName, ".tar.gz") + ".ipk"
		if err := h.scpFile(ctx, filepath.Join(h.repoRoot, "dist", packageName), "/tmp/"+packageName); err != nil {
			return err
		}
		if err := h.sshCommand(ctx, "opkg install /tmp/"+packageName); err != nil {
			return fmt.Errorf("install IPK over legacy service: %w", err)
		}
		if err := h.sshCommand(ctx, fmt.Sprintf("if kill -0 %d 2>/dev/null; then exit 1; fi", legacyPID)); err != nil {
			return fmt.Errorf("IPK left the legacy Xray process alive: %w", err)
		}
	} else {
		if err := h.sshCommand(ctx, "sh /tmp/routeflux-audit-install.sh --arch x86_64 --base-url http://127.0.0.1:18080 --without-deps --without-zapret"); err != nil {
			return fmt.Errorf("install over legacy service: %w", err)
		}
	}
	awaitAudit(h.t, ctx, "legacy-to-procd migration", func(ctx context.Context) error {
		pid, err := h.auditXrayPID(ctx)
		if err != nil {
			return err
		}
		if pid == legacyPID {
			return fmt.Errorf("old PID was reused")
		}
		if err := h.sshCommand(ctx, fmt.Sprintf("if kill -0 %d 2>/dev/null; then exit 1; fi", legacyPID)); err != nil {
			return fmt.Errorf("legacy process still present: %w", err)
		}
		return checkTarget(ctx)
	})
	if format == "ipk" {
		before, err := h.auditServicePID(ctx, "routeflux")
		if err != nil {
			return err
		}
		previousXray, err := h.auditXrayPID(ctx)
		if err != nil {
			return err
		}
		packageName := strings.TrimSuffix(archiveName, ".tar.gz") + ".ipk"
		if err := h.sshCommand(ctx, "opkg --force-reinstall install /tmp/"+packageName); err != nil {
			return err
		}
		awaitAudit(h.t, ctx, "IPK daemon replacement", func(ctx context.Context) error {
			after, err := h.auditServicePID(ctx, "routeflux")
			if err != nil {
				return err
			}
			if before == after {
				return fmt.Errorf("IPK retained the old daemon process")
			}
			currentXray, err := h.auditXrayPID(ctx)
			if err != nil {
				return err
			}
			if currentXray == previousXray {
				return fmt.Errorf("updated daemon has not restored its runtime yet")
			}
			return checkTarget(ctx)
		})
	}
	return nil
}
