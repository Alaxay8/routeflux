package release_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerMigratesLegacyXrayBeforeReplacingService(t *testing.T) {
	for _, tc := range []struct {
		name                                              string
		legacy, withService, failStop, corrupt, failStart bool
		wantStop, wantFail                                bool
	}{
		{name: "legacy to procd", legacy: true, withService: true, wantStop: true},
		{name: "existing procd", withService: true},
		{name: "no replacement service", legacy: true},
		{name: "failed legacy stop", legacy: true, withService: true, failStop: true, wantStop: true, wantFail: true},
		{name: "corrupt asset", legacy: true, withService: true, corrupt: true, wantFail: true},
		{name: "failed new daemon startup restores legacy service", legacy: true, withService: true, failStart: true, wantStop: true, wantFail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version := "1.2.3"
			installer := renderInstallScript(t, version, supportedReleaseArches()...)
			downloads := t.TempDir()
			root := t.TempDir()
			commands := t.TempDir()
			logPath := filepath.Join(t.TempDir(), "services.log")
			archive := filepath.Join(downloads, "routeflux_"+version+"_mipsel_24kc.tar.gz")
			newService := "#!/bin/sh\nUSE_PROCD=1\nexit 0\n"
			if tc.withService {
				if tc.failStart {
					writeTestTarball(t, archive, newService, "#!/bin/sh\ncase \"$1\" in restart|start) exit 1;; esac\nexit 0\n")
				} else {
					writeTestTarball(t, archive, newService)
				}
			} else {
				writeTestTarball(t, archive)
			}
			if tc.corrupt {
				if err := os.WriteFile(archive, []byte("not an archive"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			legacyService := "#!/bin/sh\nPIDFILE=\"/var/run/xray.pid\"\nBIN=\"${ROUTEFLUX_XRAY_BINARY:-/usr/bin/xray}\"\nprintf 'legacy:%s\\n' \"$1\" >> \"$ROUTEFLUX_TEST_SERVICE_LOG\"\n"
			if tc.failStop {
				legacyService += "[ \"$1\" != stop ]\n"
			}
			oldService := newService
			if tc.legacy {
				oldService = legacyService
			}
			path := filepath.Join(root, "etc", "init.d", "xray")
			writeExecutable(t, path, oldService)
			writeExecutable(t, filepath.Join(root, "usr", "bin", "xray"), "#!/bin/sh\nexit 0\n")
			writeServiceStub(t, filepath.Join(root, "etc", "init.d", "routeflux"))
			writeServiceStub(t, filepath.Join(root, "etc", "init.d", "rpcd"))
			writeServiceStub(t, filepath.Join(root, "etc", "init.d", "cron"))
			writeExecutable(t, filepath.Join(commands, "wget"), `#!/bin/sh
while [ "$#" -gt 0 ];do
 case "$1" in -O) out="$2"; shift 2;; *) url="$1";shift;; esac
done
cp "$ROUTEFLUX_TEST_DOWNLOAD_DIR/${url##*/}" "$out"
`)
			stdout, stderr, err := runInstallScript(t, installer, root, commands, downloads, logPath, "--arch", "mipsel_24kc")
			if tc.wantFail {
				if err == nil {
					t.Fatal("expected failed upgrade")
				}
			} else if err != nil {
				t.Fatalf("upgrade failed: %v\n%s\n%s", err, stdout, stderr)
			}
			log, err := os.ReadFile(logPath)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			stopped := strings.Contains(string(log), "legacy:stop")
			if stopped != tc.wantStop {
				t.Fatalf("legacy stop=%v, want %v; log=%s", stopped, tc.wantStop, log)
			}
			if tc.wantStop {
				daemonStop := strings.Index(string(log), "routeflux:stop")
				legacyStop := strings.Index(string(log), "legacy:stop")
				if daemonStop < 0 || daemonStop > legacyStop {
					t.Fatal("daemon was not stopped before legacy Xray")
				}
			}
			if tc.failStart && !strings.Contains(string(log), "legacy:start") {
				t.Fatal("failed startup did not restart the legacy Xray service")
			}
			if tc.wantFail {
				current, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if string(current) != oldService {
					t.Fatal("failed migration replaced the existing service")
				}
			}
		})
	}
}
