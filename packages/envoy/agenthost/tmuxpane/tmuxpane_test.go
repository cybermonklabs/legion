package tmuxpane

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDisplayMessage(t *testing.T) {
	dir := t.TempDir()
	mock := `#!/bin/sh
case "$8" in
  stalled) /bin/sleep 4; exit 0 ;;
  refusal) exit 17 ;;
esac
pwd
printf '%s\n' "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(mock), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	const format = "#{session_name}\t#{window_name}"
	const socket = "/private directory/tmux.sock"
	got, err := DisplayMessage(t.Context(), socket, "%7", format)
	want := "/\n-u\n-S\n" + socket + "\ndisplay-message\n-p\n-t\n%7\n" + format + "\n"
	if err != nil || got != want {
		t.Fatalf("display-message arguments and cwd = %q, %v; want %q", got, err, want)
	}

	if got, err := DisplayMessage(t.Context(), socket, "%7", "refusal"); err == nil || got != "" {
		t.Fatalf("refused pane lookup = %q, %v", got, err)
	} else if exit := new(exec.ExitError); !errors.As(err, &exit) || exit.ExitCode() != 17 {
		t.Fatalf("refused pane lookup = %v, want tmux exit 17", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	started := time.Now()
	got, err = DisplayMessage(ctx, socket, "%7", "stalled")
	if elapsed := time.Since(started); got != "" || !errors.Is(err, context.DeadlineExceeded) || elapsed > 3*time.Second {
		t.Fatalf("stalled pane lookup = %q, %v after %s; want the one-second display deadline", got, err, elapsed)
	}
}
