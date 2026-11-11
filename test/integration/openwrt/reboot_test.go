package openwrt_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRebootWaitsForNewBootWithoutRepeatingCommand(t *testing.T) {
	tools := t.TempDir()
	state := filepath.Join(tools, "rebooted")
	log := filepath.Join(tools, "commands")
	script := `#!/bin/sh
for argument do command="$argument"; done
printf '%s\n' "$command" >> "$ROUTEFLUX_REBOOT_LOG"
case "$command" in
 'cat /proc/sys/kernel/random/boot_id')
  if [ -f "$ROUTEFLUX_REBOOT_STATE" ]; then echo new-boot; else echo old-boot; fi ;;
 sync|true) exit 0 ;;
 reboot) : > "$ROUTEFLUX_REBOOT_STATE"; echo 'connection reset by peer' >&2; exit 255 ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(tools, "ssh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ROUTEFLUX_REBOOT_LOG", log)
	t.Setenv("ROUTEFLUX_REBOOT_STATE", state)
	h := &openWRTHarness{console: &consoleLog{}, sshPort: 12345, sshKeyPath: "unused-test-key"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := h.RebootAndWait(ctx); err != nil {
		t.Fatalf("fast reboot with an expected SSH disconnect failed: %v", err)
	}
	commands, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, command := range strings.Split(string(commands), "\n") {
		if command == "reboot" {
			count++
		}
		if strings.Contains(command, "network restart") {
			t.Fatal("reboot check modified the network after boot")
		}
	}
	if count != 1 {
		t.Fatalf("reboot sent %d times, want exactly once", count)
	}
}
