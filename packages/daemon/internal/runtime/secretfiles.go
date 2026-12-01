package runtime

import (
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// SecretFile is one secret a process reads through a `<Variable>_FILE` pointer: the variable the
// pointer is named after, the file's path, and the value.
type SecretFile struct {
	Variable, Path, Value string
}

// WriteSecretFiles writes each secret to its 0600 file in the 0700 SecretsDir under stateDir,
// re-applying the directory's mode on every write — a directory's mkdir mode is masked and ignored
// when it exists (secrets.ts:83-98). Each file is replaced whole (ReplaceFile), so a live process
// reading it while it is rewritten reads the old value or the new, never an empty or partial one. A
// failed write names the file's variable. The caller owns the files' lifetimes.
//
// Under a pane user the directory and each file are then given that user's group and the modes
// of the table of decision D14 — 02750 and 0640 — so a pane reads what its launch wrote for it;
// modes is the zero Modes for a deployment that names no pane user, and the directory and the
// files are then exactly the 0700 and 0600 above (paneuser.Modes.Apply).
func WriteSecretFiles(stateDir string, files []SecretFile, modes paneuser.Modes) error {
	dir := SecretsDir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if err := modes.Apply(dir, modes.Dir()); err != nil {
		return err
	}
	for _, file := range files {
		if err := ReplaceFile(file.Path, file.Value, modes); err != nil {
			return fmt.Errorf("write the %s file: %w", file.Variable, err)
		}
	}
	return nil
}

// ReplaceFile writes value as the file at path: a 0600 temporary file in path's directory
// renamed over path, which swaps the whole file in one step, so there is no moment where path is
// truncated and not yet written (paneuser.Modes.ReplaceFile). It is also what the tmux runtime
// writes a pane's own files with, in a directory the pane can write (the Claude Code MCP
// configuration): the rename replaces a file, a fifo or a link at path without opening it,
// following it or waiting on it, and a directory at path, which no rename of a file replaces, is
// answered as the rename's error. The temporary file is removed when any step fails.
//
// Under a pane user the temporary file takes the mode and the group a pane reads it by before
// the rename, through the open file rather than its path, so that no reader ever opens the file
// at 0600 and no user that can write the directory can put its own file where the change lands;
// and the write follows no symlink at any step of path, so a pane user that put one where the
// daemon writes has the write refused, naming that element, rather than made wherever the link
// leads.
func ReplaceFile(path, value string, modes paneuser.Modes) error {
	return modes.ReplaceFile(path, func(tmp *os.File) error {
		if _, err := tmp.WriteString(value); err != nil {
			return err
		}
		if err := tmp.Chmod(0o600); err != nil {
			return err
		}
		return modes.ApplyTo(tmp, modes.File())
	})
}

// WriteSecretFile writes value as SecretFilePath(stateDir, name), a file a process is handed by
// its path, never the value, and returns that path: the Dispatch bearer every pane reads through
// its `_FILE` pointer, `legion controller start`'s controller secret, and a claim's system prompt
// (WriteSystemPrompt). variable names the file in a failed write's error, and modes is what the
// deployment's pane user, where it names one, gives the file (WriteSecretFiles).
func WriteSecretFile(stateDir, name, variable, value string, modes paneuser.Modes) (string, error) {
	path := SecretFilePath(stateDir, name)
	if err := WriteSecretFiles(stateDir, []SecretFile{{Variable: variable, Path: path, Value: value}}, modes); err != nil {
		return "", err
	}
	return path, nil
}

// DispatchTokenFileName is the daemon-held Dispatch bearer every pane reads through
// DISPATCH_TOKEN_FILE, as the shipped daemon names it under `<state_dir>/secrets`.
const DispatchTokenFileName = "dispatch-token"

// WriteDispatchTokenFile writes the Dispatch bearer as DispatchTokenFileName, returning the path
// every pane receives as DISPATCH_TOKEN_FILE. The value never enters tmux's argv or a pane's
// environment.
func WriteDispatchTokenFile(stateDir, token string, modes paneuser.Modes) (string, error) {
	return WriteSecretFile(stateDir, DispatchTokenFileName, "DISPATCH_TOKEN", token, modes)
}
