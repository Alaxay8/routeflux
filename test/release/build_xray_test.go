package release_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBuildXrayCanSkipCompression(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	commands := filepath.Join(root, "commands")
	output := filepath.Join(root, "output")
	if err := os.MkdirAll(filepath.Join(source, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(commands, "go"), `#!/bin/sh
while [ "$#" -gt 0 ]; do
 if [ "$1" = "-o" ]; then shift; printf 'test binary' > "$1"; exit 0; fi
 shift
done
exit 1
`)
	writeExecutable(t, filepath.Join(commands, "upx"), "#!/bin/sh\necho 'UPX must not run for an uncompressed test build' >&2\nexit 1\n")
	cmd := exec.Command("sh", filepath.Join(repoRoot(t), "scripts", "build-xray.sh"))
	cmd.Env = append(os.Environ(), "PATH="+commands+string(os.PathListSeparator)+os.Getenv("PATH"), "XRAY_SOURCE_DIR="+source, "OUTPUT_DIR="+output, "XRAY_COMPRESS=0", "GOOS=darwin", "GOARCH=arm64")
	if result, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("uncompressed native build failed: %v\n%s", err, result)
	}
	if _, err := os.Stat(filepath.Join(output, "xray")); err != nil {
		t.Fatal(err)
	}
}
