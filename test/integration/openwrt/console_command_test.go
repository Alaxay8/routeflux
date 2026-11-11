package openwrt_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"
)

type commandEchoWriter struct {
	log    *consoleLog
	cancel context.CancelFunc
	status string
}

func (w commandEchoWriter) Write(p []byte) (int, error) {
	_, err := w.log.Write(p)
	if err != nil {
		return 0, err
	}
	if w.cancel != nil {
		w.cancel()
	} else {
		marker := regexp.MustCompile(`__ROUTEFLUX_DONE(?:_[0-9]+)?__`).Find(p)
		if _, err := w.log.Write([]byte("\r\n" + string(marker) + ":" + w.status + "\r\nroot@OpenWrt" + consoleRootPrompt)); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
func (commandEchoWriter) Close() error { return nil }

func TestConsoleCommandDoesNotTreatEchoAsCompletion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := &consoleLog{}
	harness := &openWRTHarness{console: log, consoleStdin: commandEchoWriter{log: log, cancel: cancel}}
	if err := harness.ConsoleCommand(ctx, "service network restart"); !errors.Is(err, context.Canceled) {
		t.Fatalf("echoed input was treated as completed command: %v", err)
	}
}

func TestConsoleCommandChecksExitStatus(t *testing.T) {
	for _, status := range []string{"0", "7"} {
		t.Run(status, func(t *testing.T) {
			log := &consoleLog{}
			harness := &openWRTHarness{console: log, consoleStdin: commandEchoWriter{log: log, status: status}}
			err := harness.ConsoleCommand(context.Background(), "test command")
			if status == "0" && err != nil {
				t.Fatal(err)
			}
			if status != "0" && err == nil {
				t.Fatal("nonzero command exit was ignored")
			}
		})
	}
}

// Rebooted guests ask for the password configured during bootstrap.
type consoleLoginWriter struct {
	log      *consoleLog
	password bool
}

func (w consoleLoginWriter) Close() error { return nil }
func (w consoleLoginWriter) Write(p []byte) (int, error) {
	switch string(p) {
	case "root\n":
		if w.password {
			_, _ = w.log.Write([]byte("Password:"))
		} else {
			_, _ = w.log.Write([]byte(consoleRootPrompt))
		}
	case luciTestPassword + "\n":
		_, _ = w.log.Write([]byte(consoleRootPrompt))
	default:
		return 0, fmt.Errorf("unexpected console input")
	}
	return len(p), nil
}
func TestConsoleLoginHandlesPasswordAfterReboot(t *testing.T) {
	for _, password := range []bool{false, true} {
		t.Run(fmt.Sprint(password), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			log := &consoleLog{}
			_, _ = log.Write([]byte(consoleLoginPrompt))
			h := &openWRTHarness{console: log, consoleStdin: consoleLoginWriter{log: log, password: password}}
			if err := h.ensureConsoleRoot(ctx, 0); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConsoleCommandWaitsForCompleteShellPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	log := &consoleLog{}
	_, _ = log.Write([]byte("\r\n__ROUTEFLUX_DONE_1__:0\r\nroot@"))
	cancel()
	if err := log.waitForCommand(ctx, 0, "__ROUTEFLUX_DONE_1__"); !errors.Is(err, context.Canceled) {
		t.Fatalf("command completed before the shell was ready for more input: %v", err)
	}
}
