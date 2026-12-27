//go:build natslive

package gcp_test

import (
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// row167Stop is rows-md 167's forcing: once A has the whole burst, both servers stand still for 20 s,
// as on a machine that does not run them, and then go on.
func row167Stop(t *testing.T, servers ...*hubServer) {
	t.Helper()
	for _, signal := range []syscall.Signal{syscall.SIGSTOP, syscall.SIGCONT} {
		for _, server := range servers {
			require.NoError(t, server.proc.Cmd.Process.Signal(signal))
		}
		if signal == syscall.SIGSTOP {
			time.Sleep(20 * time.Second)
		}
	}
	t.Log("ROW167 FORCING: both servers stood still for 20 s after the burst was queued")
}
