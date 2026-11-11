package openwrt_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/chromedp/cdproto/network"
)

func TestResolveBrowserBinaryPrefersEnvOverride(t *testing.T) {
	t.Parallel()

	path, err := resolveBrowserBinary(
		func(name string) (string, bool) {
			if name == "ROUTEFLUX_OPENWRT_BROWSER_BIN" {
				return "/custom/chrome", true
			}
			return "", false
		},
		func(name string) (string, error) {
			t.Fatalf("unexpected LookPath call for %q", name)
			return "", nil
		},
	)
	if err != nil {
		t.Fatalf("resolve browser binary: %v", err)
	}
	if path != "/custom/chrome" {
		t.Fatalf("got %q, want /custom/chrome", path)
	}
}

func TestResolveBrowserBinaryResolvesEnvCommandName(t *testing.T) {
	t.Parallel()

	path, err := resolveBrowserBinary(
		func(name string) (string, bool) {
			if name == "CHROME_BIN" {
				return "chromium-browser", true
			}
			return "", false
		},
		func(name string) (string, error) {
			if name == "chromium-browser" {
				return "/usr/bin/chromium-browser", nil
			}
			return "", errors.New("not found")
		},
	)
	if err != nil {
		t.Fatalf("resolve browser binary: %v", err)
	}
	if path != "/usr/bin/chromium-browser" {
		t.Fatalf("got %q, want /usr/bin/chromium-browser", path)
	}
}

func TestResolveBrowserBinaryFindsSnapChromium(t *testing.T) {
	t.Parallel()

	path, err := resolveBrowserBinary(
		func(string) (string, bool) { return "", false },
		func(name string) (string, error) {
			if name == "/snap/bin/chromium" {
				return "/snap/bin/chromium", nil
			}
			return "", errors.New("not found")
		},
	)
	if err != nil {
		t.Fatalf("resolve browser binary: %v", err)
	}
	if path != "/snap/bin/chromium" {
		t.Fatalf("got %q, want /snap/bin/chromium", path)
	}
}

func TestResolveBrowserBinaryErrorsWhenNoBrowserFound(t *testing.T) {
	t.Parallel()

	_, err := resolveBrowserBinary(
		func(string) (string, bool) { return "", false },
		func(string) (string, error) { return "", errors.New("not found") },
	)
	if err == nil {
		t.Fatal("expected resolve browser binary to fail")
	}
}

func TestCDPBindingsSupportLoopbackIPAddressSpace(t *testing.T) {
	t.Parallel()

	if got := network.IPAddressSpaceLoopback.String(); got != "Loopback" {
		t.Fatalf("got %q, want Loopback", got)
	}
}

func TestBrowserCookieParamsUsesPageURLAndPath(t *testing.T) {
	t.Parallel()

	params, err := browserCookieParams("http://127.0.0.1:8080/cgi-bin/luci/", []*http.Cookie{
		{
			Name:     "sysauth_http",
			Value:    "token",
			Path:     "/cgi-bin/luci/",
			HttpOnly: true,
		},
	})
	if err != nil {
		t.Fatalf("browserCookieParams: %v", err)
	}
	if len(params) != 1 {
		t.Fatalf("got %d params, want 1", len(params))
	}
	if params[0].Name != "sysauth_http" {
		t.Fatalf("got cookie name %q, want sysauth_http", params[0].Name)
	}
	if params[0].URL != "http://127.0.0.1:8080/cgi-bin/luci/" {
		t.Fatalf("got cookie URL %q", params[0].URL)
	}
	if params[0].Path != "/cgi-bin/luci/" {
		t.Fatalf("got cookie path %q", params[0].Path)
	}
	if !params[0].HTTPOnly {
		t.Fatal("expected cookie to stay HTTPOnly")
	}
}

func TestRenderedTextIgnoresCSSCaseButRequiresContent(t *testing.T) {
	body := "ROUTING MODE\nOnly Selected Devices\nSystem DNS"
	if !containsAllText(body, []string{"Routing Mode", "System DNS"}) {
		t.Fatal("presentation case was treated as missing content")
	}
	missing := missingText(body, []string{"Routing Mode", "Keep Direct"})
	if len(missing) != 1 || missing[0] != "Keep Direct" {
		t.Fatalf("missing content was not detected: %v", missing)
	}
}
