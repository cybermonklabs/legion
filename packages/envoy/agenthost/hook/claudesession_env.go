package hook

import (
	"context"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const jjConfigExport = "export JJ_CONFIG="

func exportClaudeEnv(ctx context.Context, run *Run, input openAsksInput, chosen dispatchsettings.ConfigFile) error {
	envFile := run.Env("CLAUDE_ENV_FILE")
	if envFile == "" {
		return nil
	}
	if err := appendOnce(envFile, "export DISPATCH_HOST=claude"); err != nil {
		return err
	}
	if chosen.Path != "" {
		if err := appendOnce(envFile, "export ENVOY_CONFIG_FILE="+singleQuoted(chosen.Path)); err != nil {
			return err
		}
	}
	stateDir := run.Env("LEGION_STATE_DIR")
	if stateDir == "" {
		return nil
	}
	chain, ok := exportJjSessionAttribution(ctx, run, input.SessionID, stateDir)
	if !ok {
		return nil
	}
	if err := replaceOnce(envFile, jjConfigExport, jjConfigExport+singleQuoted(chain)); err != nil {
		run.Warnf("could not export the jj attribution — %s", hookkit.MessageFor(err))
	}
	return nil
}

func singleQuoted(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func envFileText(envFile string) (string, error) {
	raw, err := readFileNode(envFile)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return "", nil
		}
		return "", err
	}
	return hookkit.DecodeUTF8(raw), nil
}

func appendLine(envFile, written, line string) error {
	separator := ""
	if written != "" && !strings.HasSuffix(written, "\n") {
		separator = "\n"
	}
	file, err := os.OpenFile(envFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
	if err != nil {
		return hookkit.NodeError(err, "open", envFile, "")
	}
	if _, err := file.WriteString(separator + line + "\n"); err != nil {
		_ = file.Close()
		return hookkit.NodeError(err, "write", "", "")
	}
	if err := file.Close(); err != nil {
		return hookkit.NodeError(err, "close", "", "")
	}
	return nil
}

func appendOnce(envFile, line string) error {
	written, err := envFileText(envFile)
	if err != nil {
		return err
	}
	for _, existing := range strings.Split(written, "\n") {
		if existing == line {
			return nil
		}
	}
	return appendLine(envFile, written, line)
}

func replaceOnce(envFile, prefix, line string) error {
	written, err := envFileText(envFile)
	if err != nil {
		return err
	}
	lines := strings.Split(written, "\n")
	at := -1
	for i, existing := range lines {
		if strings.HasPrefix(existing, prefix) {
			at = i
			break
		}
	}
	if at == -1 {
		return appendLine(envFile, written, line)
	}
	if lines[at] == line {
		return nil
	}
	lines[at] = line
	return writeAtomically(envFile, []byte(strings.Join(lines, "\n")))
}

func writeAtomically(path string, contents []byte) error {
	temporary := path + "." + strconv.Itoa(os.Getpid()) + "." + hookkit.RandomUUID() + ".tmp"
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return hookkit.NodeError(err, "open", temporary, "")
	}
	_, writeErr := file.Write(contents)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(temporary)
		if writeErr != nil {
			return hookkit.NodeError(writeErr, "write", "", "")
		}
		return hookkit.NodeError(closeErr, "close", "", "")
	}
	if err := syscall.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return hookkit.NodeError(err, "rename", temporary, path)
	}
	return nil
}
