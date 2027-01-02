package tmuxpane

import (
	"context"
	"io"
	"os/exec"
	"time"
)

const displayTimeout = time.Second

// DisplayMessage reads one format from the named tmux pane without waiting on a busy tmux server.
func DisplayMessage(ctx context.Context, socket, pane, format string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, displayTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, "tmux", "-u", "-S", socket, "display-message", "-p", "-t", pane, format)
	command.Dir = "/"
	stdout, err := command.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := command.Start(); err != nil {
		return "", err
	}
	stop := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stop()
	output, readErr := io.ReadAll(stdout)
	waitErr := command.Wait()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if readErr != nil {
		return "", readErr
	}
	if waitErr != nil {
		return "", waitErr
	}
	return string(output), nil
}
