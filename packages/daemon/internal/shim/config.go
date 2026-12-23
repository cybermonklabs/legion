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

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

// The readers below are the command's refusals, each one naming the flag and the path or value at
// fault, and each run before the shim dials or spawns anything (worker-shim.ts:630-676). A pane
// has nothing to show but that one line.

// ParseAddress reads --connect. WSS keeps its full URL; Unix and TCP use a network and address
// for net.Dial. A unix address is read as the listener reads it (stream's parseAddr),
// except that it also refuses a path that ends in `/`. It is read as the daemon writes it
// (`unix://` and the state directory's socket path): everything after
// `unix://` is the path as written, so a path holding a '?', '#' or '%', which a URL would read as
// a query, a fragment or an escape, names the socket the listener bound. The TCP rules are the
// shipped ones (worker-shim.ts:544-576): a host, a port in 1..65535, and nothing else — no path
// beyond "/", no query, fragment, or user.
func ParseAddress(value string) (network, address string, err error) {
	if strings.HasPrefix(value, "wss://") {
		if err := transport.ValidateAddress(value); err != nil {
			return "", "", fmt.Errorf("--connect: %w", err)
		}
		return "wss", value, nil
	}
	malformed := func() error {
		return fmt.Errorf("--connect must be unix:///<path>, tcp://<host>:<port> or wss://<host>:<port>"+transport.Path+", got %q", value)
	}
	if path, ok := strings.CutPrefix(value, "unix://"); ok {
		if !strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") {
			return "", "", malformed()
		}
		return "unix", path, nil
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

// ReadBootToken reads --boot-token-file: the 0600 file the runtime wrote the pane's boot token
// to. The token is the file's trimmed contents, and a file with none is refused.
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

// ReadProviderEnv reads --provider-env-dir: NAME=trimmed contents for every regular file in dir,
// for the wrapped process's environment only (worker-shim.ts:578-620). Symlinks are followed —
// a Kubernetes Secret mount is KEY -> ..data/KEY beside directories, which are skipped.
//
// Two names are not exported. A NAME whose NAME_FILE pointer the shim's own environment carries
// is read from that file by its consumer, and must not also sit in the environment every tool
// the agent runs inherits. A NAME that is already a variable of the shim's environment — an empty
// value included — is refused: the export would land over it with nothing saying so.
//
// Under DISPATCH_TOKEN_BROKER=1 in the shim's environment, the role's Dispatch credential is a
// token its client trades its pod's identity for, and no launch carries a Dispatch token, so no
// DISPATCH_TOKEN_FILE pointer stops a providers-Secret key DISPATCH_TOKEN from landing in the
// agent's environment as the shared bearer the setting exists to take away. That key and
// DISPATCH_TOKEN_FILE are refused there, naming the key and its file, before Oh My Pi starts.
// lookup is the shim's environment.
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

// ReadAgentSecretsFlags reads --agent-secrets-key-dir, --pod-token-file and --agent-secrets-bin,
// the Sandbox runtime's three flags for a pod the daemon enrolls with the secrets broker: the
// tmpfs directory the key is generated in and the enrollment id is written to, the projected
// service-account token the hello carries, and the `agent-secrets` binary that generates the
// key and renews the lease. All three or none; each path is checked before anything is dialled,
// naming its flag. set is which flags were given.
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
