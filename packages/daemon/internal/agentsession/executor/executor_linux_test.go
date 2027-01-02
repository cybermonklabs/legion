package executor

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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
