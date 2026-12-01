package writerhold

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The report's reading counts only while the caller's own connection is the one it read before:
// a caller that moved is UNKNOWN naming both of its places, and a caller that cannot be read after
// the reading, its connection closed, is UNKNOWN naming that error alone, never a move to server ""
// cid 0. The control is the check as it stood, which read both as a move, "… to server  cid 0".
func TestHoldReportACallerItCannotReadAfterTheReadingClaimsNoMove(t *testing.T) {
	_, url := testnats.StartConfig(t, "", nil, true)
	nc, err := testnats.ConnectSeed(t, url, "")
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	caller, err := callerOf(nc)
	require.NoError(t, err)
	require.NoError(t, callerUnmoved(nc, caller), "the caller as it was")

	before := caller
	before.CID++
	requireUnknown(t, callerUnmoved(nc, before), StepReport, "moved during the reading", caller.ServerID)

	nc.Close()
	err = callerUnmoved(nc, caller)
	requireUnknown(t, err, StepReport, "the caller's own connection")
	require.NotContains(t, err.Error(), "moved", "a caller it could not read was called moved")
	require.NotContains(t, err.Error(), "cid 0")
}
