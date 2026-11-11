package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alaxay8/routeflux/internal/backend"
	"github.com/Alaxay8/routeflux/internal/backend/xray"
	"github.com/Alaxay8/routeflux/internal/domain"
)

type validationController struct{ stops, reloads int }

func (c *validationController) Start(context.Context) error  { return nil }
func (c *validationController) Stop(context.Context) error   { c.stops++; return nil }
func (c *validationController) Reload(context.Context) error { c.reloads++; return nil }
func (c *validationController) Status(context.Context) (backend.RuntimeStatus, error) {
	return backend.RuntimeStatus{Running: true, ServiceState: "running"}, nil
}

func TestRejectedXHTTPConfigKeepsExistingConnection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport domain.TransportMode
		connected bool
	}{{"proxy", domain.TransportModeProxy, true}, {"zapret", domain.TransportModeZapret, true}, {"idle runtime", domain.TransportModeProxy, false}} {
		t.Run(tc.name, func(t *testing.T) {
			transport := tc.transport
			dir := t.TempDir()
			binary := filepath.Join(dir, "xray")
			configPath := filepath.Join(dir, "config.json")
			live := []byte(`{"existing":"working-config"}`)
			if err := os.WriteFile(binary, []byte("#!/bin/sh\necho 'unsupported encryption'\nexit 1\n"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(configPath, live, 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("ROUTEFLUX_XRAY_BINARY", binary)
			state := domain.DefaultRuntimeState()
			state.Connected = tc.connected
			state.Mode = domain.SelectionModeManual
			state.ActiveSubscriptionID = "sub"
			state.ActiveNodeID = "old"
			state.ActiveTransport = transport
			fs := &memoryStore{settings: domain.DefaultSettings(), state: state, subs: []domain.Subscription{{ID: "sub", Nodes: []domain.Node{
				{ID: "old", Name: "old", Address: "127.0.0.1", Port: 443, Protocol: domain.ProtocolVLESS, UUID: "11111111-1111-4111-8111-111111111111"},
				{ID: "new", Name: "new", Address: "127.0.0.1", Port: 443, Protocol: domain.ProtocolVLESS, UUID: "11111111-1111-4111-8111-111111111111", Transport: "xhttp", Encryption: "unsupported-test-encryption"},
			}}}}
			controller := &validationController{}
			firewall := &recordingFirewaller{}
			dns := &recordingDNSManager{}
			zapret := &recordingZapretManager{}
			runtime := xray.NewRuntimeBackend(configPath, controller)
			service := NewService(Dependencies{Store: fs, Backend: runtime, Firewaller: firewall, DNSManager: dns, ZapretManager: zapret})
			if err := service.ConnectManual(context.Background(), "sub", "new"); err == nil {
				t.Fatal("expected config validation error")
			}
			if controller.stops != 0 || controller.reloads != 0 || firewall.disableCalls != 0 || dns.disableCalls != 0 || zapret.disableCalls != 0 {
				t.Fatalf("validation failure disturbed working transport: stops=%d reloads=%d firewall=%d dns=%d zapret=%d", controller.stops, controller.reloads, firewall.disableCalls, dns.disableCalls, zapret.disableCalls)
			}
			if fs.state.Connected != tc.connected || fs.state.ActiveNodeID != "old" || fs.state.ActiveTransport != transport {
				t.Fatal("validation failure replaced current connection state")
			}
			got, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(live) {
				t.Fatal("working configuration changed")
			}
		})
	}
}
