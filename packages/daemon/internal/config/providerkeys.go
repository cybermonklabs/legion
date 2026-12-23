package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ProviderEnvDir is the daemon-held directory of provider keys, under the state directory's
// secrets: one file per key, named for the key, 0600 without a pane user or 0640 of the pane
// user's group under one. Every pane's shim is pointed at it (`--provider-env-dir`) and exports
// each file into OMP's environment alone. The secrets broker's airlock proxy of the daemon's own
// environment is written there too (MaterializeProviderKeys).
func ProviderEnvDir(stateDir string) string {
	return filepath.Join(runtime.SecretsDir(stateDir), "provider-env")
}

// MaterializeProviderKeys resolves each provider key and writes its value to a file in
// ProviderEnvDir named for the variable OMP reads, returning that directory — or "" when there are
// none, having removed any a previous boot left. Boot calls it once, before any pane can launch.
// A pane decrypts nothing itself: it would run `secrets` with no terminal and no session token,
// which is what secretsd scopes a request by, so identity reaches panes as daemon-held files and
// a provider key reaches OMP through provider_keys.
//
// Each proxy variable of environ that names the secrets broker's airlock (runtime.AirlockProxy) is
// written there the same way, with no provider key configured too: its URL's password is the
// grant `agent-secrets` opened for the daemon, which no pane variable may carry, since tmux's
// command line shows each to every process of the host, while the pane's git and gh need the
// proxy. A provider key of one of those names is refused, naming the entry.
//
// A key whose source is a file (`file:/abs/path`, ProviderKey.File) is that file's contents,
// trimmed, read as the daemon: a host with no secretsd hands the daemon its keys as files only it
// can read. Each secretsd key is resolved in two steps: `secrets get <KEY> --no-request` first,
// which reports the key's tier without costing a tap, then `secrets get <KEY> --value`. A human-tier
// key is announced before its value is requested, since a YubiKey tap may be needed. The daemon runs
// `secrets` for itself — it is never a pane — under its own environment (environ) less
// SECRETSD_SESSION_TOKEN_FILE, with its own stdin: secretsd scopes a tokenless caller by its
// terminal, so the request is the launcher's and never lands on an agent
// session the daemon was started from. There is no daemon-imposed timeout; secretsd's own approval
// window is the failure.
//
// Every key is resolved before any file is written, so a boot that refuses writes nothing. Each
// file is written atomically (a temporary file renamed into place), the directory is 0700 and
// each file 0600 — under a pane user, 02750 and 0640 of that user's group, which modes carries
// and the zero Modes does not — and a file for a variable no longer configured is removed: the
// directory holds exactly the configured variables and the airlock proxy. Every refusal and log
// line names the entry by its variable, or by its place where the variable holds a token's run
// (providerEntryNamed), and its file for a file: entry, never its secretsd key's name
// (keyNameShown) or its value.
func MaterializeProviderKeys(keys []ProviderKey, stateDir string, environ []string, modes paneuser.Modes, log *slog.Logger) (string, error) {
	dir := ProviderEnvDir(stateDir)
	airlock := runtime.AirlockProxy(environ)
	if len(keys) == 0 && len(airlock) == 0 {
		if err := os.RemoveAll(dir); err != nil {
			return "", fmt.Errorf("provider_keys: remove %s: %w", dir, err)
		}
		return "", nil
	}
	for i, key := range keys {
		if _, taken := airlock[key.Env]; taken {
			return "", fmt.Errorf("%s: the daemon's environment holds the secrets broker's airlock proxy in that variable, which every pane's agent is given: remove the entry",
				providerEntryNamed(key.Env, i+1))
		}
	}
	env := make([]string, 0, len(environ))
	for _, entry := range environ {
		if !strings.HasPrefix(entry, "SECRETSD_SESSION_TOKEN_FILE=") {
			env = append(env, entry)
		}
	}
	values := make(map[string]string, len(keys)+len(airlock))
	for i, key := range keys {
		resolve := resolveProviderKey
		if key.File != "" {
			resolve = readProviderKeyFile
		}
		value, err := resolve(key, providerEntryNamed(key.Env, i+1), env, log)
		if err != nil {
			return "", err
		}
		values[key.Env] = value
	}

	if err := modes.MakeDir(dir, modes.Dir()); err != nil {
		return "", fmt.Errorf("provider_keys: %w", err)
	}
	for i, key := range keys {
		if err := writeAtomically(filepath.Join(dir, key.Env), values[key.Env], modes); err != nil {
			return "", fmt.Errorf("%s: write its file: %w", providerEntryNamed(key.Env, i+1), nameWithheld(err, key.Env))
		}
	}
	for name, value := range airlock {
		if err := writeAtomically(filepath.Join(dir, name), value, modes); err != nil {
			return "", fmt.Errorf("the secrets broker's airlock proxy %s: write its file: %w", name, err)
		}
		values[name] = value
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("provider_keys: list %s: %w", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if _, configured := values[name]; !configured {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				return "", fmt.Errorf("provider_keys: remove %s, which no configured variable names: %w", fileNameShown(name), nameWithheld(err, name))
			}
		}
	}
	return dir, nil
}

type secretsStatus struct {
	Key  string `json:"key"`
	Tier string `json:"tier"`
}

func readProviderKeyFile(key ProviderKey, entry string, _ []string, _ *slog.Logger) (string, error) {
	return ReadPrivateSecretPointer(entry, key.File)
}

func providerEntryNamed(env string, entry int) string {
	if redact.TokenShaped(env) {
		return fmt.Sprintf("provider_keys entry %d", entry)
	}
	return "provider_keys." + env
}

const varNameShown = "[the variable name]"

func fileNameShown(name string) string {
	if redact.TokenShaped(name) {
		return varNameShown
	}
	return name
}

func nameWithheld(err error, name string) error {
	if !redact.TokenShaped(name) {
		return err
	}
	text := err.Error()
	shown, ok := redact.Withheld(text, []redact.Word{{Text: name, Shown: varNameShown}})
	if !ok {
		return fmt.Errorf("its error (%d bytes) holds part of the variable name, so it is not printed", len(text))
	}
	return errors.New(shown)
}

const keyNameShown = "[the key name]"

func shownCommand(flag string) string { return "secrets get " + keyNameShown + " " + flag }

func resolveProviderKey(key ProviderKey, entry string, env []string, log *slog.Logger) (string, error) {
	statusText, err := runSecretsGet(key, "--no-request", env)
	if err != nil {
		return "", fmt.Errorf("%s: %w", entry, err)
	}
	unparsable := fmt.Errorf(`%s: %s printed an unparsable status (expected {"key","tier"})`, entry, shownCommand("--no-request"))
	var status secretsStatus
	if err := json.Unmarshal(bytes.TrimSpace(statusText), &status); err != nil || status.Key == "" || status.Tier == "" {
		return "", unparsable
	}
	if status.Key != key.Secret {
		return "", unparsable
	}
	switch status.Tier {
	case "agent":
	case "human":
		log.Warn(fmt.Sprintf("requesting the secretsd key %s names (human tier; a YubiKey tap may be needed)", entry))
	default:
		return "", fmt.Errorf("%s: %s reported tier %q, which is neither agent nor human", entry, shownCommand("--no-request"), status.Tier)
	}
	value, err := runSecretsGet(key, "--value", env)
	if err != nil {
		return "", fmt.Errorf("%s: %w", entry, err)
	}
	trimmed := strings.TrimSpace(string(value))
	if trimmed == "" {
		return "", fmt.Errorf("%s: %s printed no value", entry, shownCommand("--value"))
	}
	return trimmed, nil
}

func runSecretsGet(key ProviderKey, flag string, env []string) ([]byte, error) {
	args := []string{"get", key.Secret, flag}
	binary, ok := lookpath.On(pathValue(env), "secrets")
	if !ok {
		return nil, errors.New("the secrets command is not on PATH, so the secretsd key it names cannot be read")
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = runtime.WithoutNATSSeeds(env)
	cmd.Stdin = os.Stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		end := procgroup.Ended(err)
		if !end.Ran() {
			return nil, fmt.Errorf("could not run %s: %w", shownCommand(flag), err)
		}
		return nil, fmt.Errorf("%s failed (%s)%s", shownCommand(flag), end, stderrShown(stderr.String(), key.Secret))
	}
	return stdout.Bytes(), nil
}

func stderrShown(stderr, name string) string {
	text := strings.TrimSpace(stderr)
	if text == "" {
		return ""
	}
	shown, ok := redact.Withheld(text, []redact.Word{{Text: name, Shown: keyNameShown}})
	if !ok {
		return fmt.Sprintf(": its stderr (%d bytes) holds part of the key name, so it is not printed", len(text))
	}
	return ": " + shown
}

func pathValue(env []string) string {
	path := ""
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			path = value
		}
	}
	return path
}

func writeAtomically(path, value string, modes paneuser.Modes) error {
	return modes.WriteFile(path, modes.File(), value)
}
