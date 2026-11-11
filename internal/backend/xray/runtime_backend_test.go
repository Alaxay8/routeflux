package xray

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alaxay8/routeflux/internal/backend"
	"github.com/Alaxay8/routeflux/internal/domain"
	"github.com/Alaxay8/routeflux/internal/store"
)

func TestRuntimeBackendApplyConfigValidationFailureKeepsLiveConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	livePath := filepath.Join(dir, "config.json")
	liveConfig := []byte("{\"log\":{\"loglevel\":\"warning\"}}\n")
	if err := os.WriteFile(livePath, liveConfig, 0o644); err != nil {
		t.Fatalf("write live config: %v", err)
	}

	tester := &recordingConfigTester{err: errors.New("invalid config")}
	controller := &scriptedController{}
	runtimeBackend := NewRuntimeBackend(livePath, controller)
	runtimeBackend.tester = tester

	err := runtimeBackend.ApplyConfig(context.Background(), testConfigRequest())
	if err == nil {
		t.Fatal("expected validation failure")
	}
	if !strings.Contains(err.Error(), "test xray config") {
		t.Fatalf("unexpected error: %v", err)
	}
	if controller.reloadCalls != 0 {
		t.Fatalf("expected no reloads, got %d", controller.reloadCalls)
	}
	if len(tester.configPaths) != 1 {
		t.Fatalf("expected one validation attempt, got %d", len(tester.configPaths))
	}
	if got := tester.configPaths[0]; filepath.Ext(got) != ".json" {
		t.Fatalf("expected candidate config to keep .json extension, got %q", got)
	}
	if len(tester.configModes) != 1 {
		t.Fatalf("expected one candidate config mode, got %d", len(tester.configModes))
	}
	if got := tester.configModes[0]; got != store.SecretFilePerm {
		t.Fatalf("unexpected candidate config mode: got %o want %o", got, store.SecretFilePerm)
	}

	got, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live config: %v", err)
	}
	if string(got) != string(liveConfig) {
		t.Fatalf("live config changed on validation failure\nwant:\n%s\ngot:\n%s", liveConfig, got)
	}
}

func TestCandidateConfigPatternKeepsExtension(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want string
	}{
		{name: "config.json", want: "config.candidate-*.json"},
		{name: "config", want: "config.candidate-*"},
		{name: "config.generated.json", want: "config.generated.candidate-*.json"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := candidateConfigPattern(tt.name); got != tt.want {
				t.Fatalf("candidateConfigPattern(%q) = %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

func TestRuntimeBackendApplyConfigReloadFailureRollsBack(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	livePath := filepath.Join(dir, "config.json")
	liveConfig := []byte("{\"log\":{\"loglevel\":\"warning\"}}\n")
	if err := os.WriteFile(livePath, liveConfig, 0o644); err != nil {
		t.Fatalf("write live config: %v", err)
	}

	tester := &recordingConfigTester{}
	controller := &scriptedController{
		reloadErrs: []error{
			errors.New("reload failed"),
			nil,
		},
	}
	runtimeBackend := NewRuntimeBackend(livePath, controller)
	runtimeBackend.tester = tester

	err := runtimeBackend.ApplyConfig(context.Background(), testConfigRequest())
	if err == nil {
		t.Fatal("expected reload failure")
	}
	if !strings.Contains(err.Error(), "reload xray service") {
		t.Fatalf("unexpected error: %v", err)
	}
	if controller.reloadCalls != 2 {
		t.Fatalf("expected two reload attempts, got %d", controller.reloadCalls)
	}

	got, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live config: %v", err)
	}
	if !jsonEqual(t, got, liveConfig) {
		t.Fatalf("expected rollback to restore live config\nwant:\n%s\ngot:\n%s", liveConfig, got)
	}

	backup, err := os.ReadFile(runtimeBackend.backupPath)
	if err != nil {
		t.Fatalf("read backup config: %v", err)
	}
	if !jsonEqual(t, backup, liveConfig) {
		t.Fatalf("unexpected backup config\nwant:\n%s\ngot:\n%s", liveConfig, backup)
	}
	assertPerm(t, livePath, store.SecretFilePerm)
	assertPerm(t, runtimeBackend.backupPath, store.SecretFilePerm)
}

func TestRuntimeBackendApplyConfigRollbackReloadFailureIncludesRollbackError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	livePath := filepath.Join(dir, "config.json")
	liveConfig := []byte("{\"log\":{\"loglevel\":\"warning\"}}\n")
	if err := os.WriteFile(livePath, liveConfig, 0o644); err != nil {
		t.Fatalf("write live config: %v", err)
	}

	controller := &scriptedController{
		reloadErrs: []error{
			errors.New("reload failed"),
			errors.New("rollback reload failed"),
		},
	}
	runtimeBackend := NewRuntimeBackend(livePath, controller)
	runtimeBackend.tester = &recordingConfigTester{}

	err := runtimeBackend.ApplyConfig(context.Background(), testConfigRequest())
	if err == nil {
		t.Fatal("expected rollback reload failure")
	}
	if !strings.Contains(err.Error(), "rollback xray service reload") {
		t.Fatalf("unexpected error: %v", err)
	}

	got, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live config: %v", err)
	}
	if !jsonEqual(t, got, liveConfig) {
		t.Fatalf("expected rollback to restore live config\nwant:\n%s\ngot:\n%s", liveConfig, got)
	}
	assertPerm(t, livePath, store.SecretFilePerm)
}

func TestRuntimeBackendApplyConfigSuccessUpdatesLastKnownGood(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	livePath := filepath.Join(dir, "config.json")

	controller := &scriptedController{}
	runtimeBackend := NewRuntimeBackend(livePath, controller)
	runtimeBackend.tester = &recordingConfigTester{}

	if err := runtimeBackend.ApplyConfig(context.Background(), testConfigRequest()); err != nil {
		t.Fatalf("apply config: %v", err)
	}
	if controller.reloadCalls != 1 {
		t.Fatalf("expected one reload, got %d", controller.reloadCalls)
	}

	liveConfig, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live config: %v", err)
	}
	backup, err := os.ReadFile(runtimeBackend.backupPath)
	if err != nil {
		t.Fatalf("read backup config: %v", err)
	}
	if string(backup) != string(liveConfig) {
		t.Fatalf("expected backup to track last known good config\nwant:\n%s\ngot:\n%s", liveConfig, backup)
	}
	assertPerm(t, livePath, store.SecretFilePerm)
	assertPerm(t, runtimeBackend.backupPath, store.SecretFilePerm)
}

func TestRuntimeBackendApplyConfigReloadFailureWithoutRollbackRemovesBrokenConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	livePath := filepath.Join(dir, "config.json")
	controller := &scriptedController{
		reloadErrs: []error{
			errors.New("reload failed"),
			nil,
		},
	}
	runtimeBackend := NewRuntimeBackend(livePath, controller)
	runtimeBackend.tester = &recordingConfigTester{}

	err := runtimeBackend.ApplyConfig(context.Background(), testConfigRequest())
	if err == nil {
		t.Fatal("expected reload failure")
	}

	if _, statErr := os.Stat(livePath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected failed config to be removed, got %v", statErr)
	}
	if _, statErr := os.Stat(runtimeBackend.backupPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected no backup file, got %v", statErr)
	}
}

func TestRuntimeBackendRollbackConfigRestoresCapturedSnapshot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	livePath := filepath.Join(dir, "config.json")
	liveConfig := []byte("{\"log\":{\"loglevel\":\"warning\"}}\n")
	if err := os.WriteFile(livePath, liveConfig, 0o644); err != nil {
		t.Fatalf("write live config: %v", err)
	}

	controller := &scriptedController{}
	runtimeBackend := NewRuntimeBackend(livePath, controller)
	runtimeBackend.tester = &recordingConfigTester{}

	snapshot, err := runtimeBackend.CaptureRollback()
	if err != nil {
		t.Fatalf("capture rollback: %v", err)
	}
	if !snapshot.Available {
		t.Fatal("expected rollback snapshot to be available")
	}
	if !jsonEqual(t, snapshot.Config, liveConfig) {
		t.Fatalf("unexpected rollback snapshot\nwant:\n%s\ngot:\n%s", liveConfig, snapshot.Config)
	}

	if err := runtimeBackend.ApplyConfig(context.Background(), testConfigRequest()); err != nil {
		t.Fatalf("apply config: %v", err)
	}
	if err := runtimeBackend.RollbackConfig(context.Background(), snapshot); err != nil {
		t.Fatalf("rollback config: %v", err)
	}

	got, err := os.ReadFile(livePath)
	if err != nil {
		t.Fatalf("read live config: %v", err)
	}
	if !jsonEqual(t, got, liveConfig) {
		t.Fatalf("expected rollback to restore captured config\nwant:\n%s\ngot:\n%s", liveConfig, got)
	}
	backup, err := runtimeBackend.CaptureRollback()
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, backup.Config, liveConfig) {
		t.Fatal("rollback left a failed candidate as last-known-good")
	}
	if controller.reloadCalls != 2 {
		t.Fatalf("expected apply reload plus rollback reload, got %d", controller.reloadCalls)
	}
}

func testConfigRequest() backend.ConfigRequest {
	return backend.ConfigRequest{
		Mode: domain.SelectionModeManual,
		Nodes: []domain.Node{
			{
				ID:       "node-1",
				Name:     "Edge",
				Protocol: domain.ProtocolVLESS,
				Address:  "203.0.113.10",
				Port:     443,
				UUID:     "11111111-1111-1111-1111-111111111111",
			},
		},
		SelectedNodeID: "node-1",
		LogLevel:       "warning",
		SOCKSPort:      10808,
		HTTPPort:       10809,
	}
}

type recordingConfigTester struct {
	configPaths []string
	configModes []os.FileMode
	err         error
}

func (t *recordingConfigTester) Test(_ context.Context, configPath string) error {
	t.configPaths = append(t.configPaths, configPath)
	if info, err := os.Stat(configPath); err == nil {
		t.configModes = append(t.configModes, info.Mode().Perm())
	}
	return t.err
}

type scriptedController struct {
	reloadErrs  []error
	reloadCalls int
}

func (c *scriptedController) Start(context.Context) error { return nil }
func (c *scriptedController) Stop(context.Context) error  { return nil }

func (c *scriptedController) Reload(context.Context) error {
	call := c.reloadCalls
	c.reloadCalls++
	if call < len(c.reloadErrs) && c.reloadErrs[call] != nil {
		return c.reloadErrs[call]
	}
	return nil
}

func (c *scriptedController) Status(context.Context) (backend.RuntimeStatus, error) {
	return backend.RuntimeStatus{Running: true, ServiceState: "running"}, nil
}

func jsonEqual(t *testing.T, got, want []byte) bool {
	t.Helper()

	var gotValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("unmarshal got json: %v", err)
	}

	var wantValue any
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatalf("unmarshal want json: %v", err)
	}

	gotNormalized, err := json.Marshal(gotValue)
	if err != nil {
		t.Fatalf("marshal got json: %v", err)
	}

	wantNormalized, err := json.Marshal(wantValue)
	if err != nil {
		t.Fatalf("marshal want json: %v", err)
	}

	return string(gotNormalized) == string(wantNormalized)
}

func assertPerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("unexpected mode for %s: got %o want %o", path, got, want)
	}
}

func TestXHTTPValidationFailurePreservesWorkingRuntime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	live := []byte(`{"working":true}`)
	if err := os.WriteFile(path, live, 0600); err != nil {
		t.Fatal(err)
	}
	controller := &scriptedController{}
	runtime := NewRuntimeBackend(path, controller)
	runtime.tester = CommandTester{BinaryPath: writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\necho 'unsupported encryption mlkem768x25519plus.native.0rtt.test-key'\nexit 1\n")}
	request := testConfigRequest()
	request.Nodes[0].Transport = "xhttp"
	request.Nodes[0].Encryption = "mlkem768x25519plus.native.0rtt.test-key"
	err := runtime.ApplyConfig(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "installed Xray") {
		t.Fatalf("expected compatibility context: %v", err)
	}
	if strings.Contains(err.Error(), request.Nodes[0].Encryption) {
		t.Fatal("leaked encryption parameters")
	}
	if !errors.Is(err, backend.ErrConfigValidation) {
		t.Fatal("validation rejection lost its pre-activation classification")
	}
	if controller.reloadCalls != 0 {
		t.Fatal("reloaded rejected config")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(live) {
		t.Fatal("overwrote working config")
	}
	if _, err := os.Stat(path + ".last-known-good"); !os.IsNotExist(err) {
		t.Fatal("changed backup before validation")
	}
}
