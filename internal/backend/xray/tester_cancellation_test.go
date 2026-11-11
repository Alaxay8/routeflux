//go:build linux || darwin

package xray

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCommandTesterCancelsRunningProcess(t *testing.T) {
	dir := t.TempDir()
	openFIFO := func(name string) *os.File {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	ready := openFIFO("ready")
	blocked := openFIFO("blocked")
	t.Setenv("ROUTEFLUX_TEST_READY_FIFO", ready.Name())
	t.Setenv("ROUTEFLUX_TEST_BLOCKED_FIFO", blocked.Name())
	binary := writeExecutable(t, filepath.Join(dir, "xray"), "#!/bin/sh\nprintf R > \"$ROUTEFLUX_TEST_READY_FIFO\"\nexec cat \"$ROUTEFLUX_TEST_BLOCKED_FIFO\"\n")
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var result error
	go func() { result = (CommandTester{BinaryPath: binary}).Test(ctx, path); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("validation process did not exit after cancellation")
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		remaining := int(time.Until(deadline).Milliseconds())
		if remaining <= 0 {
			t.Fatal("process did not signal readiness")
		}
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(ready.Fd()), Events: unix.POLLIN}}, remaining)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Fatal("process did not signal readiness")
		}
		break
	}

	signal := make([]byte, 1)
	if _, err := io.ReadFull(ready, signal); err != nil {
		t.Fatalf("wait for process readiness: %v", err)
	}
	cancel()
	select {
	case <-done:
		if !errors.Is(result, context.Canceled) {
			t.Fatalf("lost running-process cancellation: %v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("running process ignored cancellation")
	}
}
