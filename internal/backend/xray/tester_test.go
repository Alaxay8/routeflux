package xray

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandTesterRejectsEmptyConfigPath(t *testing.T) {
	t.Parallel()

	tester := CommandTester{}
	if err := tester.Test(context.Background(), ""); err == nil {
		t.Fatal("expected empty config path to fail")
	}
}

func TestCommandTesterRunsConfiguredBinary(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	binaryPath := writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\nif [ \"$1\" = \"-test\" ] && [ \"$2\" = \"-config\" ] && [ -f \"$3\" ]; then\n  exit 0\nfi\nexit 1\n")
	tester := CommandTester{BinaryPath: binaryPath}

	if err := tester.Test(context.Background(), configPath); err != nil {
		t.Fatalf("test config: %v", err)
	}
}

func TestCommandTesterReturnsCommandOutputOnFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	binaryPath := writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\necho 'invalid xray config'\nexit 1\n")
	tester := CommandTester{BinaryPath: binaryPath}

	err := tester.Test(context.Background(), configPath)
	if err == nil {
		t.Fatal("expected test config to fail")
	}
	if !strings.Contains(err.Error(), "invalid xray config") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNewCommandTesterUsesEnvironmentBinaryPath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	binaryPath := writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\nexit 0\n")

	old := os.Getenv("ROUTEFLUX_XRAY_BINARY")
	t.Cleanup(func() {
		if old == "" {
			_ = os.Unsetenv("ROUTEFLUX_XRAY_BINARY")
		} else {
			_ = os.Setenv("ROUTEFLUX_XRAY_BINARY", old)
		}
	})
	if err := os.Setenv("ROUTEFLUX_XRAY_BINARY", binaryPath); err != nil {
		t.Fatalf("set env: %v", err)
	}

	tester := NewCommandTester()
	if tester.BinaryPath != binaryPath {
		t.Fatalf("unexpected binary path: %q", tester.BinaryPath)
	}
}

func TestFileWriterWritePersistsRawJSON(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writer := FileWriter{Path: path}
	want := []byte("{\"log\":{\"loglevel\":\"warning\"}}\n")

	if err := writer.Write(want); err != nil {
		t.Fatalf("write config: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !jsonEqual(t, got, want) {
		t.Fatalf("unexpected config\nwant:\n%s\ngot:\n%s", want, got)
	}
}

func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()

	return writeTestExecutable(t, path, body)
}

func TestCommandTesterExplainsXHTTPRejectionWithoutSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	config := `{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"users":[{"id":"test-private-uuid","encryption":"mlkem768x25519plus.native.0rtt.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}]}]},"streamSettings":{"network":"xhttp"}}]}`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	binary := writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\necho 'unsupported encryption mlkem768x25519plus.native.0rtt.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA test-private-uuid AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'\nexit 1\n")
	err := (CommandTester{BinaryPath: binary}).Test(context.Background(), path)
	if err == nil {
		t.Fatal("expected rejection")
	}
	for _, want := range []string{"installed Xray", "configuration", "unsupported encryption"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in error", want)
		}
	}
	for _, secret := range []string{"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "test-private-uuid", "mlkem768x25519plus.native.0rtt.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"} {
		if strings.Contains(err.Error(), secret) {
			t.Error("error leaked a configuration secret")
		}
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatal("lost process error")
	}
}

func TestCommandTesterPreservesCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := (CommandTester{BinaryPath: writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\nexit 0\n")}).Test(ctx, path)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestConfigDiagnosticsHideXHTTPHeadersAndLimitSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	config := `{"outbounds":[{"streamSettings":{"network":"xhttp","xhttpSettings":{"headers":{"Authorization":"Bearer test-authorization","Cookie":"session=test-cookie","X-Custom-Key":"test-custom-secret"},"extra":{"downloadSettings":{"headers":{"X-Download-Token":"test-download-secret"}}}}}}]}`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	output := "invalid XHTTP: Bearer test-authorization session=test-cookie test-custom-secret test-download-secret " + strings.Repeat("x", 65536)
	detail, specialized := safeConfigTestOutput(path, output)
	if !specialized {
		t.Fatal("missing XHTTP classification")
	}
	for _, secret := range []string{"test-authorization", "test-cookie", "test-custom-secret", "test-download-secret"} {
		if strings.Contains(detail, secret) {
			t.Errorf("diagnostic leaked %s", secret)
		}
	}
	if len(detail) > 8192 {
		t.Fatalf("unbounded diagnostic: %d bytes", len(detail))
	}
}

func TestMissingXrayIsNotConfigurationRejection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"streamSettings":{"network":"xhttp"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := (CommandTester{BinaryPath: filepath.Join(dir, "missing-xray")}).Test(context.Background(), path)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost missing executable error: %v", err)
	}
	if strings.Contains(err.Error(), "rejected") {
		t.Fatal("missing executable was misreported as configuration rejection")
	}
}

func TestCommandTesterBoundsCapturedOutput(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	output := filepath.Join(dir, "output.txt")
	if err := os.WriteFile(config, []byte(`{"streamSettings":{"network":"xhttp"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, []byte(strings.Repeat("invalid-configuration ", 65536)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROUTEFLUX_TEST_XRAY_OUTPUT", output)
	binary := writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\ncat \"$ROUTEFLUX_TEST_XRAY_OUTPUT\"\nexit 1\n")
	err := (CommandTester{BinaryPath: binary}).Test(context.Background(), config)
	if err == nil {
		t.Fatal("expected rejection")
	}
	if !strings.Contains(err.Error(), "output withheld") {
		t.Fatal("oversized subprocess diagnostics were not withheld")
	}
	if len(err.Error()) > 8192 {
		t.Fatal("oversized validation error")
	}
}
