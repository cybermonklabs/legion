package writerhold

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// hub-restore's abort after a done prove, admitted on its own earlier stop, checks the disks and
// releases, whatever cutover rows the broker holds: those of the retired families, dispatch and
// daemon/<project key>, and one of a family that this build does not know, over which a census is
// UNKNOWN.
func TestHoldAbortReleasesOverEveryCutoverRow(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	id := h.hubRestoreHold()
	h.disks.Remake(0)
	code, _, _ := h.run(actionAbort, "--hold", id, "--reason", "abort over a restore")
	require.Equal(t, 1, code, "the abort over a restored disk that no prove names")
	code, _, _ = h.run(actionProve, "--hold", id, "--restored", holdtest.Claim(0)+"="+holdtest.Name(0))
	require.Zero(t, code, "the prove of the restored claim")
	for _, family := range []string{"dispatch", "daemon/PUB", "later/PUB"} {
		h.s.Broker.StoreCutover(t, family, id)
	}

	code, _, stderr := h.run(actionAbort, "--hold", id, "--reason", "abort over the cutover rows")
	require.Zero(t, code, "the abort over the cutover rows: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	require.Equal(t, holdrecord.StateDone, latestState(h.journal(id), holdrecord.CommandAbort))
}
