package domain

import (
	"encoding/json"
	"net/url"
	"testing"
)

func TestResolvedXHTTPSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		node Node
		want map[string]string
		fail bool
	}{
		{name: "optional fields absent", node: Node{Host: "cdn.example.com", Path: "/test"}, want: map[string]string{"host": `"cdn.example.com"`, "path": `"/test"`}},
		{name: "padding query alias", node: Node{RawQuery: "x_padding_bytes=100-1000"}, want: map[string]string{"xPaddingBytes": `"100-1000"`}},
		{name: "saved settings take precedence", node: Node{RawQuery: "mode=auto", XHTTPSettings: map[string]json.RawMessage{"mode": json.RawMessage(`"stream-one"`)}}, want: map[string]string{"mode": `"stream-one"`}},
		{name: "extra mode fallback", node: Node{RawQuery: url.Values{"extra": {`{"mode":"stream-one"}`}}.Encode()}, want: map[string]string{"mode": `"stream-one"`}},
		{name: "JSON extra mode does not override outer defaults", node: Node{XHTTPSettings: map[string]json.RawMessage{"extra": json.RawMessage(`{"mode":"stream-one"}`)}}, want: map[string]string{"mode": ""}},
		{name: "padding alias with extra", node: Node{RawQuery: url.Values{"extra": {`{"xmux":{"maxConnections":6}}`}, "x_padding_bytes": {"100-1000"}}.Encode()}, want: map[string]string{"extra": `{"xPaddingBytes":"100-1000","xmux":{"maxConnections":6}}`}},
		{name: "malformed query", node: Node{RawQuery: "extra=%zz"}, fail: true},
		{name: "invalid saved extra", node: Node{XHTTPSettings: map[string]json.RawMessage{"extra": json.RawMessage(`[]`)}}, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.node.ResolvedXHTTPSettings()
			if tc.fail {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range tc.want {
				if string(got[key]) != want {
					t.Errorf("%s: got %s want %s", key, got[key], want)
				}
			}
			if _, ok := tc.node.XHTTPSettings["mode"]; ok {
				got["mode"][0] = 'x'
				if string(tc.node.XHTTPSettings["mode"]) != `"stream-one"` {
					t.Fatal("modified saved settings")
				}
			}
		})
	}
}

func FuzzResolvedXHTTPQuery(f *testing.F) {
	for _, query := range []string{"", "mode=stream-one&path=%2Ftest", "extra=%7B%22xmux%22%3A%7B%22maxConnections%22%3A6%7D%7D", "extra=null", "extra=%zz"} {
		f.Add(query)
	}
	f.Fuzz(func(t *testing.T, query string) {
		settings, err := (Node{RawQuery: query}).ResolvedXHTTPSettings()
		if err != nil {
			return
		}
		encoded, err := json.Marshal(settings)
		if err != nil || !json.Valid(encoded) {
			t.Fatalf("successful normalization produced invalid JSON: %v", err)
		}
	})
}
