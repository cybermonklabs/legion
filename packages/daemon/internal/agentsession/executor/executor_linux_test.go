package executor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A run of this test binary with LEGION_TEST_NONDUMPABLE_READY set is runhook_test.go's
// nondumpable process: it makes itself not dumpable, creates the file the variable names, and
// exits once its standard input closes. It runs before TestMain resolves the toolwrap binary.
func init() {
	ready := os.Getenv("LEGION_TEST_NONDUMPABLE_READY")
	if ready == "" {
		return
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(ready, nil, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestTheToolRunsOnlyAfterTheGoLine(t *testing.T) {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct {
		name string
		argv []string
		file string
		args string
	}{
		{name: "bash", argv: []string{"bash", "-c", "touch ran"}},
		{name: "write", file: "write", args: `{"path":"ran","content":"x"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			_, rec := r.held(tc.name, tc.argv, tc.file, []byte(tc.args))
			if err := syscall.Kill(rec.Supervisor, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the tool's group to go", func() bool {
				_, err := syscall.Wait4(rec.PID, nil, syscall.WNOHANG, nil)
				if err != nil && !errors.Is(err, syscall.ECHILD) {
					t.Fatal(err)
				}
				return toolwrap.GroupGone(rec.PGID)
			})
			if _, err := os.Stat(r.file("ran")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the tool left ran without a go line: stat: %v", err)
			}
		})
	}
}
