package runtime

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

type SecretFile struct {
	Variable, Path, Value string
}

func WriteSecretFiles(stateDir string, files []SecretFile, modes paneuser.Modes) error {
	if err := modes.MakeDir(SecretsDir(stateDir), modes.Dir()); err != nil {
		return err
	}
	for _, file := range files {
		if err := modes.WriteFile(file.Path, modes.File(), file.Value); err != nil {
			return fmt.Errorf("write the %s file: %w", file.Variable, err)
		}
	}
	return nil
}

// its path, never the value, and returns that path: the Dispatch bearer a pane that trades no
// Dispatch session of its own reads through its `_FILE` pointer, `legion controller start`'s
// controller secret, and a claim's system prompt (WriteSystemPrompt). variable names the file in a
// failed write's error, and modes is what the deployment's pane user, where it names one, gives
// the file (WriteSecretFiles).
func WriteSecretFile(stateDir, name, variable, value string, modes paneuser.Modes) (string, error) {
	path := SecretFilePath(stateDir, name)
	if err := WriteSecretFiles(stateDir, []SecretFile{{Variable: variable, Path: path, Value: value}}, modes); err != nil {
		return "", err
	}
	return path, nil
}

// DispatchTokenFileName is the daemon-held Dispatch bearer a pane reads through
// DISPATCH_TOKEN_FILE, as the shipped daemon names it under `<state_dir>/secrets`: every pane's
// without dispatch_token_broker, and each Claude Code pane's under it, where each Oh My Pi pane
// trades a session of its own.
const DispatchTokenFileName = "dispatch-token"

// a pane that presents it receives as DISPATCH_TOKEN_FILE. The value never enters tmux's argv or
// a pane's environment.
func WriteDispatchTokenFile(stateDir, token string, modes paneuser.Modes) (string, error) {
	return WriteSecretFile(stateDir, DispatchTokenFileName, "DISPATCH_TOKEN", token, modes)
}
