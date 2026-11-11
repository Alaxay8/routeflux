package release_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func packageHook(t *testing.T, name, root string) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "package-openwrt.sh"))
	if err != nil {
		t.Fatal(err)
	}
	marker := `cat > "${CONTROL_DIR}/` + name + `" <<'EOF'` + "\n"
	_, body, ok := strings.Cut(string(source), marker)
	if !ok {
		t.Fatalf("package has no %s hook", name)
	}
	body, _, ok = strings.Cut(body, "\nEOF")
	if !ok {
		t.Fatal("unterminated package hook")
	}
	return strings.NewReplacer("/etc/", root+"/etc/", "/var/run/", root+"/var/run/", "/usr/", root+"/usr/", "/tmp/", root+"/tmp/").Replace(body)
}

func TestIPKLegacyMigrationHooks(t *testing.T) {
	for _, tc := range []struct {
		name                                                                  string
		legacy, offline, failStop, failStart, inactiveDaemon, failDaemonStart bool
		wantStop, wantError, wantPostError                                    bool
	}{
		{name: "active legacy", legacy: true, wantStop: true},
		{name: "existing procd"},
		{name: "inactive procd daemon", inactiveDaemon: true},
		{name: "offline image", legacy: true, offline: true},
		{name: "failed legacy stop", legacy: true, failStop: true, wantStop: true, wantError: true},
		{name: "failed new service start", legacy: true, failStart: true, wantStop: true, wantPostError: true},
		{name: "retry failed daemon restart", failDaemonStart: true, wantPostError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			preinst := packageHook(t, "preinst", root)
			postinst := packageHook(t, "postinst", root)
			log := filepath.Join(root, "actions")
			// A real child PID lets the hook verify that the legacy process exits.
			child := exec.Command("cat")
			input, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- child.Wait() }()
			t.Cleanup(func() { _ = input.Close(); _ = child.Process.Kill(); <-done })
			writeFile(t, filepath.Join(root, "var/run/xray.pid"), fmt.Sprint(child.Process.Pid)+"\n", 0600)
			xray := "#!/bin/sh\nUSE_PROCD=1\n"
			if tc.legacy {
				xray = "#!/bin/sh\nPIDFILE=\"" + filepath.Join(root, "var/run/xray.pid") + "\"\nBIN=\"${ROUTEFLUX_XRAY_BINARY:-/usr/bin/xray}\"\n"
			}
			xray += "echo xray:$1 >> '" + log + "'\n"
			if tc.failStart {
				xray += "[ \"$1\" != start ] || exit 1\n"
			}
			if tc.failStop {
				xray += "[ \"$1\" != stop ] || exit 1\n"
			} else {
				xray += fmt.Sprintf("if [ \"$1\" = stop ]; then kill %d; fi\n", child.Process.Pid)
			}
			writeExecutable(t, filepath.Join(root, "etc/init.d/xray"), xray)
			daemonScript := "#!/bin/sh\necho routeflux:$1 >> '" + log + "'\n"
			if tc.failDaemonStart {
				daemonScript += "case \"$1\" in restart|start) exit 1;; esac\n"
			}
			if tc.inactiveDaemon {
				daemonScript += "[ \"$1\" != status ] || exit 3\n"
			}
			writeExecutable(t, filepath.Join(root, "etc/init.d/routeflux"), daemonScript)
			run := func(body string, offline bool) error {
				path := filepath.Join(root, "hook.sh")
				writeExecutable(t, path, body)
				cmd := exec.Command("sh", path)
				cmd.Env = append(os.Environ(), "IPKG_INSTROOT=")
				if offline {
					cmd.Env = append(os.Environ(), "IPKG_INSTROOT=/offline")
				}
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Logf("hook output: %s", output)
				}
				return err
			}
			err = run(preinst, tc.offline)
			if (err != nil) != tc.wantError {
				t.Fatalf("preinst error=%v, want error=%v", err, tc.wantError)
			}
			if !tc.wantError {
				err := run(postinst, tc.offline)
				if (err != nil) != tc.wantPostError {
					t.Fatalf("postinst error=%v, want error=%v", err, tc.wantPostError)
				}
				marker := filepath.Join(root, "var/run/routeflux-ipk-restart-needed")
				_, markerErr := os.Stat(marker)
				if tc.wantPostError && markerErr != nil {
					t.Fatal("failed postinst lost its retry marker")
				}
				if !tc.wantPostError && markerErr == nil {
					t.Fatal("successful postinst left a stale migration marker")
				}
				if tc.failDaemonStart {
					writeExecutable(t, filepath.Join(root, "etc/init.d/routeflux"), "#!/bin/sh\necho routeflux:$1 >> '"+log+"'\n[ \"$1\" != status ] || exit 3\n")
					if err := run(postinst, false); err != nil {
						t.Fatalf("postinst could not retry the stopped daemon: %v", err)
					}
					if _, err := os.Stat(marker); !os.IsNotExist(err) {
						t.Fatal("successful retry left a migration marker")
					}
				}
			}
			actions, _ := os.ReadFile(log)
			text := string(actions)
			if strings.Contains(text, "xray:stop") != tc.wantStop {
				t.Fatalf("unexpected service actions: %s", text)
			}
			if !tc.legacy && !tc.offline && !tc.failDaemonStart {
				if strings.Contains(text, "routeflux:restart") == tc.inactiveDaemon {
					t.Fatalf("daemon restart did not preserve active/inactive state: %s", text)
				}
			}
			if tc.wantStop {
				if strings.Index(text, "routeflux:stop") < 0 || strings.Index(text, "routeflux:stop") > strings.Index(text, "xray:stop") {
					t.Fatalf("daemon must stop before legacy Xray: %s", text)
				}
				if !tc.wantError && !tc.wantPostError && (!strings.Contains(text, "xray:start") || !strings.Contains(text, "routeflux:restart")) {
					t.Fatalf("migration did not restore services: %s", text)
				}
				if tc.wantError && !strings.Contains(text, "routeflux:start") {
					t.Fatal("failed preinst did not restore the daemon")
				}
			}
		})
	}
}
