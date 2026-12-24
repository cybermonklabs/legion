package leakguard

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func keptGuard(t *testing.T, script string) (*Guard, string) {
	t.Helper()
	base := t.TempDir()
	return New(Options{
		Check:           leakguardtest.Write(t, t.TempDir(), script),
		Visibility:      answers(Public, nil),
		RoleState:       t.TempDir(),
		Env:             withRules(t, fixtureenv.Isolated(t.TempDir())),
		PrivateCopyBase: base,
	}), base
}

func keptDirs(t *testing.T, base string) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(base, "gh-files-*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

func TestAGhCallRefusesAFileNoRegularFileWithoutWaitingOnIt(t *testing.T) {
	t.Parallel()
	fifo := filepath.Join(t.TempDir(), "body.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	guard, base := keptGuard(t, passes)
	args := []string{"pr", "comment", "1", "--body-file", fifo}
	ctx := bound(t)
	done := make(chan error, 1)
	go func() {
		_, err := guard.GhCall(ctx, GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: fifo}}, Repo: "invented-org/invented-repo"})
		done <- err
	}()
	select {
	case err := <-done:
		failed := setupFailure(t, err)
		if said := failed.Error(); !strings.Contains(said, fifo) || !strings.Contains(said, "no regular file") {
			t.Errorf("the refusal reads %q, want it to name %s as no regular file", said, fifo)
		}
	case <-time.After(20 * time.Second):
		// A writer's open lets the open that waits for one return, so the call can end.
		if writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			writer.Close()
		}
		t.Fatalf("GhCall(%q) did not return in 20 s: it waited for a writer to the FIFO, which no guard deadline bounds", args)
	}
	if dirs := keptDirs(t, base); len(dirs) != 0 {
		t.Errorf("the refused call left %q", dirs)
	}
}

func TestASharedRefusalOfAKeptFileNamesTheCallersFile(t *testing.T) {
	t.Parallel()
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("a body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard, base := keptGuard(t, "for a; do\n  case $a in */gh-files-*) echo \"refusing argument 5 file $a\" ;; esac\ndone\nexit 3\n")
	args := []string{"pr", "comment", "1", "--body-file", body}
	_, err := guard.GhCall(bound(t), GhRequest{Args: args, FileArguments: []GhFileArgument{{Index: 4, Path: body}}, Repo: "invented-org/invented-repo"})
	refused := refusal(t, err)
	if len(refused.Lines) != 1 || refused.Lines[0] != "refusing argument 5 file "+body {
		t.Errorf("the refusal reads %q, want the check's one line with the caller's path %s in place of the kept copy's", refused.Lines, body)
	}
	if dirs := keptDirs(t, base); len(dirs) != 0 {
		t.Errorf("the refused call left %q", dirs)
	}
}
