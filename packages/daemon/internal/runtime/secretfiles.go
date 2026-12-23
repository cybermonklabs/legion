package runtime

import (
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// SecretFile is one secret a process reads through a `<Variable>_FILE` pointer: the variable the
// pointer is named after, the file's path, and the value.
type SecretFile struct {
	Variable, Path, Value string
}

// WriteSecretFiles writes each secret to its own file in SecretsDir under stateDir, bringing the
// directory to the mode and group a pane reads it by at every write — a directory's mkdir mode
// is masked and ignored when it exists (secrets.ts:83-98). Each file is replaced whole, so a
// live process reading it while it is rewritten reads the old value or the new, never an empty
// or partial one. A failed write names the file's variable. The caller owns the files'
// lifetimes.
//
// Under a pane user the directory and each file take that user's group and the modes a pane
// reads by (paneuser.Modes) — 02750 and 0640 — so a pane reads what its launch wrote for it, and
// neither passes through a mode that shuts the group out while the write runs; modes is the zero
// Modes for a deployment that names no pane user, and the directory and the files are then the
// 0700 and 0600 Legion has always written (paneuser.Modes.MakeDir, paneuser.Modes.WriteFile).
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

// WriteSecretFile writes value as SecretFilePath(stateDir, name), a file a process is handed by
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

// WriteDispatchTokenFile writes the Dispatch bearer as DispatchTokenFileName, returning the path
// a pane that presents it receives as DISPATCH_TOKEN_FILE. The value never enters tmux's argv or
// a pane's environment.
func WriteDispatchTokenFile(stateDir, token string, modes paneuser.Modes) (string, error) {
	return WriteSecretFile(stateDir, DispatchTokenFileName, "DISPATCH_TOKEN", token, modes)
}
