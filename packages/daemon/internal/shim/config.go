package shim

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream/transport"
)

func ParseAddress(value string) (network, address string, err error) {
	malformed := func() error {
		return fmt.Errorf("--connect must be unix:///<path>, tcp://<host>:<port> or wss://<host>:<port>%s, got %q", transport.Path, value)
	}
	if path, ok := strings.CutPrefix(value, "unix://"); ok {
		if !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") {
			return "", "", malformed()
		}
		return "unix", path, nil
	}
	if strings.HasPrefix(value, "wss://") {
		if err := transport.ValidateAddress(value); err != nil {
			return "", "", fmt.Errorf("--connect %q: %w", value, err)
		}
		return "wss", value, nil
	}
	u, err := url.Parse(value)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", malformed()
	}
	switch {
	case u.Scheme == "tcp" && strings.HasPrefix(value, "tcp://"):
		host, port := u.Hostname(), u.Port()
		n, err := strconv.Atoi(port)
		if host == "" || err != nil || n < 1 || n > 65535 || (u.Path != "" && u.Path != "/") {
			return "", "", malformed()
		}
		return "tcp", net.JoinHostPort(host, port), nil
	default:
		return "", "", malformed()
	}
}

func ReadBootToken(path string) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("--boot-token-file %s is unreadable: %w", path, err)
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", fmt.Errorf("--boot-token-file %s is blank", path)
	}
	return token, nil
}

func ReadProviderEnv(dir string, lookup func(string) (string, bool)) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("--provider-env-dir %s is unreadable: %w", dir, err)
	}
	var env []string
	brokerValue, _ := lookup(shimwire.DispatchTokenBrokerVariable)
	broker := brokerValue == "1"
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("--provider-env-dir entry %s is unreadable: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if broker && (name == "DISPATCH_TOKEN" || name == "DISPATCH_TOKEN_FILE") {
			return nil, fmt.Errorf("--provider-env-dir key %s (%s) is a Dispatch credential, and this shim's environment holds %s=1: "+
				"the role trades its pod's identity for its own Dispatch token, so the providers Secret may hold no shared one — remove the key", name, path, shimwire.DispatchTokenBrokerVariable)
		}
		if _, ok := lookup(name + "_FILE"); ok {
			continue
		}
		if _, ok := lookup(name); ok {
			return nil, fmt.Errorf("--provider-env-dir key %s (%s) is already a variable of this shim's environment; "+
				"exporting it would silently override that value — rename or remove the providers-Secret key", name, path)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("--provider-env-dir key %s (%s) is unreadable: %w", name, path, err)
		}
		env = append(env, name+"="+strings.TrimSpace(string(body)))
	}
	return env, nil
}

func ReadAgentSecretsFlags(set map[string]bool, keyDir, tokenFile, binary string) (*AgentSecrets, error) {
	given := 0
	for _, name := range []string{"agent-secrets-key-dir", "pod-token-file", shimwire.AgentSecretsBinFlag} {
		if set[name] {
			given++
		}
	}
	switch given {
	case 0:
		return nil, nil
	case 3:
	default:
		return nil, errors.New("--agent-secrets-key-dir, --pod-token-file and --agent-secrets-bin are given together or not at all")
	}
	info, err := os.Stat(keyDir)
	if err != nil {
		return nil, fmt.Errorf("--agent-secrets-key-dir %s: %w", keyDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("--agent-secrets-key-dir %s is not a directory (mode %s)", keyDir, info.Mode())
	}
	if _, err := os.Stat(tokenFile); err != nil {
		return nil, fmt.Errorf("--pod-token-file %s is unreadable: %w", tokenFile, err)
	}
	if info, err := os.Stat(binary); err != nil {
		return nil, fmt.Errorf("--agent-secrets-bin %s: %w", binary, err)
	} else if info.IsDir() {
		return nil, fmt.Errorf("--agent-secrets-bin %s is a directory, not an executable file", binary)
	} else if info.Mode().Perm()&0o111 == 0 {
		return nil, fmt.Errorf("--agent-secrets-bin %s is not executable (mode %s)", binary, info.Mode())
	}
	return &AgentSecrets{KeyDir: keyDir, TokenFile: tokenFile, Binary: binary}, nil
}
