package xray

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/Alaxay8/routeflux/internal/backend"
	"github.com/Alaxay8/routeflux/internal/domain"
	"github.com/Alaxay8/routeflux/internal/parser"
	"github.com/Alaxay8/routeflux/internal/store"
)

func TestXHTTPImportRoundTrip(t *testing.T) {
	const encryption = "mlkem768x25519plus.native.0rtt.test-public-key"
	const extra = `{"mode":"stream-one","xPaddingBytes":"100-1000","xmux":{"cMaxReuseTimes":0,"hKeepAlivePeriod":0,"hMaxRequestTimes":"600-900","hMaxReusableSecs":"1800-3000","maxConcurrency":"","maxConnections":6},"downloadSettings":{"address":"download.example.test","port":443,"network":"xhttp","security":"tls","tlsSettings":{"serverName":"download.example.test"}},"futureNumber":9007199254740993}`
	query := url.Values{"type": {"xhttp"}, "security": {"none"}, "encryption": {encryption}, "host": {"cdn.example.com"}, "path": {"/test"}, "mode": {"stream-one"}, "x_padding_bytes": {"100-1000"}, "extra": {extra}}
	link := "vless://11111111-1111-4111-8111-111111111111@edge.example.com:15905?" + query.Encode() + "#test"
	raw := `{"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"edge.example.com","port":15905,"users":[{"id":"11111111-1111-4111-8111-111111111111","encryption":"` + encryption + `"}]}]},"streamSettings":{"network":"xhttp","security":"none","xhttpSettings":{"host":"cdn.example.com","path":"/test","mode":"stream-one","xPaddingBytes":"100-1000","extra":` + extra + `}}}]}`
	for _, tc := range []struct {
		name, input string
		legacy      bool
	}{{"link", link, false}, {"json", raw, false}, {"legacy-link", link, true}} {
		t.Run(tc.name, func(t *testing.T) {
			nodes, err := parser.ParseNodes(tc.input, "test")
			if err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				data, err := json.Marshal(nodes[0])
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				delete(fields, "xhttp_settings")
				data, err = json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				nodes[0] = domain.Node{}
				if err := json.Unmarshal(data, &nodes[0]); err != nil {
					t.Fatal(err)
				}
			}
			fs := store.NewFileStore(t.TempDir())
			if err := fs.SaveSubscriptions([]domain.Subscription{{ID: "test", Nodes: nodes}}); err != nil {
				t.Fatal(err)
			}
			subs, err := fs.LoadSubscriptions()
			if err != nil {
				t.Fatal(err)
			}
			node := subs[0].Nodes[0]
			config, err := NewGenerator().Generate(backend.ConfigRequest{Nodes: []domain.Node{node}, SelectedNodeID: node.ID})
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Outbounds []struct {
					Protocol string          `json:"protocol"`
					Settings json.RawMessage `json:"settings"`
					Stream   struct {
						XHTTP map[string]json.RawMessage `json:"xhttpSettings"`
					} `json:"streamSettings"`
				} `json:"outbounds"`
			}
			if err := json.Unmarshal(config, &result); err != nil {
				t.Fatal(err)
			}
			for _, out := range result.Outbounds {
				if out.Protocol != "vless" {
					continue
				}
				x := out.Stream.XHTTP
				for key, want := range map[string]string{"host": `"cdn.example.com"`, "path": `"/test"`, "mode": `"stream-one"`, "xPaddingBytes": `"100-1000"`} {
					if string(x[key]) != want {
						t.Errorf("%s: got %s, want %s", key, x[key], want)
					}
				}
				if !jsonEqual(t, x["extra"], []byte(extra)) {
					t.Fatal("lost or modified nested XHTTP extra settings")
				}
				var gotExtra map[string]json.RawMessage
				if err := json.Unmarshal(x["extra"], &gotExtra); err != nil {
					t.Fatal(err)
				}
				if string(gotExtra["futureNumber"]) != "9007199254740993" {
					t.Fatal("lost numeric precision")
				}
				var settings struct {
					VNext []struct {
						Users []struct {
							Encryption string `json:"encryption"`
						} `json:"users"`
					} `json:"vnext"`
				}
				if err := json.Unmarshal(out.Settings, &settings); err != nil {
					t.Fatal(err)
				}
				if settings.VNext[0].Users[0].Encryption != encryption {
					t.Fatal("encryption changed")
				}
				return
			}
			t.Fatal("missing VLESS outbound")
		})
	}
}

func TestXHTTPRejectsInvalidExtra(t *testing.T) {
	for _, extra := range []string{"{", `[]`, `null`, `"text"`} {
		t.Run(extra, func(t *testing.T) {
			_, err := parser.ParseVLESS("vless://11111111-1111-4111-8111-111111111111@edge.example.com:443?type=xhttp&extra="+url.QueryEscape(extra), "test")
			if err == nil {
				t.Fatal("expected invalid XHTTP extra error")
			}
		})
	}
}

func TestVLESSXHTTPWithoutEncryptionAndExtra(t *testing.T) {
	node, err := parser.ParseVLESS("vless://11111111-1111-4111-8111-111111111111@edge.example.com:443?type=xhttp&encryption=none", "test")
	if err != nil {
		t.Fatal(err)
	}
	outbound, err := outboundForNode(node)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(outbound)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"encryption":"none"`) {
		t.Fatal("lost encryption=none")
	}
	if strings.Contains(string(data), `"extra"`) {
		t.Fatal("invented optional XHTTP settings")
	}
}
