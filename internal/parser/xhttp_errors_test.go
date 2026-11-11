package parser_test

import (
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/Alaxay8/routeflux/internal/parser"
)

func TestVLESSImportErrorsDoNotExposeCredentials(t *testing.T) {
	const uuid = "11111111-1111-4111-8111-111111111111"
	const key = "test-public-key-that-must-not-appear-in-errors"
	const encryption = "mlkem768x25519plus.native.0rtt." + key
	query := url.Values{"type": {"xhttp"}, "encryption": {encryption}, "extra": {"[]"}}
	link := "vless://" + uuid + "@edge.example.test:443?" + query.Encode()
	multiline := "# fixture\n" + link
	rawJSON := `{"protocol":"vless","settings":{"vnext":[{"address":"edge.example.test","port":443,"users":[{"id":"` + uuid + `","encryption":"` + encryption + `"}]}]},"streamSettings":{"network":"xhttp","xhttpSettings":{"extra":[]}}}`
	for _, tc := range []struct{ name, input, context string }{
		{"single link", link, "XHTTP extra"},
		{"multiline", multiline, "line 2: XHTTP extra"},
		{"base64", base64.StdEncoding.EncodeToString([]byte(multiline)), "line 2: XHTTP extra"},
		{"malformed URL", strings.Replace(link, "edge.example.test", "bad%zz.example.test", 1), "parse vless link"},
		{"JSON", rawJSON, "XHTTP extra"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parser.ParseNodes(tc.input, "test")
			if err == nil {
				t.Fatal("invalid XHTTP input was accepted")
			}
			if !strings.Contains(err.Error(), tc.context) {
				t.Errorf("missing useful error context: %v", err)
			}
			if tc.name == "malformed URL" {
				var parseErr *url.Error
				var escapeErr url.EscapeError
				if !errors.As(err, &parseErr) || !errors.As(err, &escapeErr) {
					t.Fatal("sanitization lost the original URL error types")
				}
			}
			for _, secret := range []string{uuid, key, encryption} {
				if strings.Contains(err.Error(), secret) {
					t.Error("import diagnostic exposes credentials")
				}
			}
		})
	}
}
