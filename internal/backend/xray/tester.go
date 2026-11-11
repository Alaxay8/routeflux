package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

const defaultXrayBinaryPath = "/usr/bin/xray"

// ConfigTester validates rendered Xray configs before they are applied.
type ConfigTester interface {
	Test(ctx context.Context, configPath string) error
}

// CommandTester validates configs by shelling out to `xray -test`.
type CommandTester struct {
	BinaryPath string
}

// NewCommandTester returns a config tester that uses the configured Xray binary.
func NewCommandTester() CommandTester {
	return CommandTester{BinaryPath: xrayBinaryPath()}
}

// BinaryPath returns the configured Xray binary path.
func BinaryPath() string {
	return xrayBinaryPath()
}

// Test validates the provided config path with `xray -test -config`.
func (t CommandTester) Test(ctx context.Context, configPath string) error {
	if strings.TrimSpace(configPath) == "" {
		return fmt.Errorf("xray test config path is required")
	}

	binaryPath := strings.TrimSpace(t.BinaryPath)
	if binaryPath == "" {
		binaryPath = defaultXrayBinaryPath
	}

	validationContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(validationContext, binaryPath, "-test", "-config", configPath)
	cmd.WaitDelay = time.Second
	output := &configTestOutput{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Run(); err != nil {
		rawOutput := output.buffer.String()
		if output.truncated {
			rawOutput = "Xray validation diagnostics exceeded the capture limit; output withheld"
		}
		detail, specialized := safeConfigTestOutput(configPath, rawOutput)
		if validationContext.Err() != nil {
			err = errors.Join(err, validationContext.Err())
		}
		var exitError *exec.ExitError
		if specialized && validationContext.Err() == nil && errors.As(err, &exitError) {
			detail = "installed Xray rejected the VLESS Encryption/XHTTP configuration; check runtime version support and configuration parameters: " + detail
		}
		return fmt.Errorf("run %s -test -config %s: %w: %s", binaryPath, configPath, err, detail)
	}

	return nil
}

func xrayBinaryPath() string {
	if path := os.Getenv("ROUTEFLUX_XRAY_BINARY"); path != "" {
		return path
	}
	return defaultXrayBinaryPath
}

// Xray may include credentials in validation errors. Sanitize before returning
// diagnostics to callers, which may persist them in logs and health records.
func safeConfigTestOutput(path, output string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "Xray rejected the configuration (diagnostic output withheld)", false
	}
	var config any
	if err := json.Unmarshal(data, &config); err != nil {
		return "Xray rejected malformed JSON (diagnostic output withheld)", false
	}
	var secrets []string
	specialized := false
	var visit func(any, bool)
	visit = func(value any, sensitive bool) {
		switch v := value.(type) {
		case map[string]any:
			for key, item := range v {
				normalized := strings.ToLower(strings.TrimSpace(key))
				hide := sensitive
				switch normalized {
				case "id", "uuid", "password", "encryption", "decryption", "publickey", "privatekey", "shortid", "short_id", "auth", "authorization", "token", "secret", "presharedkey", "cookie", "headers":
					hide = true
				}
				if text, ok := item.(string); ok {
					if (normalized == "encryption" || normalized == "decryption") && strings.HasPrefix(text, "mlkem768x25519plus.") {
						for _, part := range strings.Split(text, ".") {
							if len(part) >= 32 {
								secrets = append(secrets, part)
							}
						}
					}
					if normalized == "network" && text == "xhttp" || normalized == "encryption" && text != "" && text != "none" {
						specialized = true
					}
				}
				visit(item, hide)
			}
		case []any:
			for _, item := range v {
				visit(item, sensitive)
			}
		case string:
			if sensitive && v != "" && v != "none" {
				secrets = append(secrets, v)
			}
		}
	}
	visit(config, false)
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		output = strings.ReplaceAll(output, secret, "[redacted]")
		encoded, _ := json.Marshal(secret)
		if len(encoded) > 2 {
			output = strings.ReplaceAll(output, string(encoded[1:len(encoded)-1]), "[redacted]")
		}
	}
	output = strings.TrimSpace(output)
	// Validation output can contain arbitrarily long rejected provider parameters.
	// Do not persist those verbatim into node health and inflate status RPCs again.
	const diagnosticLimit = 4096
	if len(output) > diagnosticLimit {
		output = strings.ToValidUTF8(output[:diagnosticLimit], "") + "\n[diagnostic truncated]"
	}
	return output, specialized
}

// The comparable writer pointer is shared by Stdout and Stderr. os/exec
// serializes writes to a shared writer, so no separate synchronization is needed.
type configTestOutput struct {
	buffer    bytes.Buffer
	truncated bool
}

func (o *configTestOutput) Write(p []byte) (int, error) {
	const captureLimit = 64 * 1024
	remaining := captureLimit - o.buffer.Len()
	if len(p) > remaining {
		o.truncated = true
	}
	if remaining > 0 {
		_, _ = o.buffer.Write(p[:min(remaining, len(p))])
	}
	// Drain excess output without keeping it in router memory or blocking Xray.
	return len(p), nil
}
