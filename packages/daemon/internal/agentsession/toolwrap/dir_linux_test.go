package toolwrap

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestForkDirectoryCannotBeRedirectedAfterResolution(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	moved := filepath.Join(root, "moved")
	other := filepath.Join(root, "other")
	for dir, marker := range map[string]string{workspace: "original", other: "wrong"} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "marker"), []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := openToolDirectory(workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := os.Rename(workspace, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, workspace); err != nil {
		t.Fatal(err)
	}
	path := forkDirectory(fd)
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `test ! "$1" -ef . && cat marker`, "sh", path)
	cmd.Dir = path
	if out, err := cmd.Output(); err != nil || string(out) != "original" {
		t.Fatalf("forked child read %q, %v; want the pinned workspace without the descriptor", out, err)
	}
	// The next call must read the recorded name again and refuse the replacement.
	if next, err := openToolDirectory(workspace); err == nil {
		if next >= 0 {
			_ = syscall.Close(next)
		}
		t.Fatal("open followed the replacement symlink")
	}
}

func TestForkDirectoryAppliesTheToolUsersAccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the fork optimization is for non-root tool users")
	}
	root := t.TempDir()
	workspace := filepath.Join(root, "work")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	var status bytes.Buffer
	fork := func(cwd string) (*exec.Cmd, error) {
		cmd := exec.CommandContext(t.Context(), "/bin/cat", "/proc/self/status")
		cmd.Dir, cmd.Stdout = cwd, &status
		return cmd, startDroppingAmbient(cmd)
	}
	cmd, fallback, err := startInToolDirectory(workspace, fork)
	if err != nil || cmd == nil || fallback {
		t.Fatalf("accessible workspace: cmd=%v, fallback=%t, error=%v; want a fork using the pinned directory", cmd, fallback, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"\nCapEff:\t0000000000000000\n", "\nCapPrm:\t0000000000000000\n"} {
		if !bytes.Contains(status.Bytes(), []byte(line)) {
			t.Errorf("child status has no %q", line)
		}
	}
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(root, 0o700); err != nil {
			t.Error(err)
		}
	})
	cmd, fallback, err = startInToolDirectory(workspace, fork)
	if cmd != nil {
		_ = cmd.Wait()
	}
	if !errors.Is(err, syscall.EACCES) || cmd != nil || fallback {
		t.Fatalf("unsearchable ancestor: cmd=%v, fallback=%t, error=%v; want refusal before the fork", cmd, fallback, err)
	}
}

func TestForkErrorFallsBackWithoutBlamingTheDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the fork optimization is for non-root tool users")
	}
	workspace := t.TempDir()
	for _, tc := range []struct {
		errno    syscall.Errno
		fallback bool
	}{
		{syscall.ELOOP, false},
		{syscall.EAGAIN, false},
		{syscall.ENOENT, true},
		{syscall.EACCES, true},
	} {
		forked := false
		fork := func(string) (*exec.Cmd, error) {
			forked = true
			return nil, &os.PathError{Op: "fork/exec", Path: "/proc/self/exe", Err: tc.errno}
		}
		cmd, fallback, err := startInToolDirectory(workspace, fork)
		if !forked || cmd != nil || fallback != tc.fallback || err != nil {
			t.Errorf("fork failing with %v: forked=%t cmd=%v fallback=%t error=%v; want a retry through the handshake (nil error), reported as a fallback only for a procfs errno (%t)",
				tc.errno, forked, cmd, fallback, err, tc.fallback)
		}
	}
}
