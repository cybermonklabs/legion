//go:build natslive

package gcp_test

import (
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// row167Stop is rows-md 167's forcing of the idle route: server B alone stands still for 4 s, so A's
// pings go unanswered while A's timers run.
func row167Stop(t *testing.T, servers ...*hubServer) {
	t.Helper()
	for _, signal := range []syscall.Signal{syscall.SIGSTOP, syscall.SIGCONT} {
		for _, server := range servers {
			require.NoError(t, server.proc.Cmd.Process.Signal(signal))
		}
		if signal == syscall.SIGSTOP {
			time.Sleep(4 * time.Second)
		}
	}
	t.Log("ROW167 FORCING: server B alone stood still for 4 s on the idle route")
}
