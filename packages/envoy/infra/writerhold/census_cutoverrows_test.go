package writerhold

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// The command's census over the broker's cutover rows:
//   - beside the rows of the retired families, dispatch and daemon/<project key>, it waits for the
//     session row, and once that is done it prints each of them LEFT and is done, so `hold release`
//     ends the hold; and dispatch is no --family that it takes;
//   - over a row of a family that this build does not know it is UNKNOWN. With no --hold it sets no
//     hold. In a hold that stands it writes its stop, without which neither `hold release` nor
//     `hold abort` could end that hold.
func TestHoldTheCensusReadsTheCutoverRows(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }

	id := h.s.Prepare(t, holdrecord.WorkflowStreamsCensus)
	h.s.HoldWithoutTheSteps(t, id)
	for _, family := range []string{"dispatch", "daemon/P"} {
		h.s.Broker.StoreCutover(t, family, id)
	}
	code, _, stderr := h.streamsRun(stub, "census", "--hold", id)
	require.Equal(t, 1, code, "the census before the session row")
	require.Contains(t, stderr, "session (no row)")
	_, err := h.s.Records.PutCutover(ctx, "session", "done", id)
	require.NoError(t, err)

	before := h.journalCommands(id)
	code, _, stderr = h.streamsRun(stub, "census", "--hold", id, "--family", "dispatch")
	require.Equal(t, 2, code, "a --family of a retired family")
	require.Contains(t, stderr, "dispatch is a --family")
	require.Equal(t, before, h.journalCommands(id), "the refused census wrote to the journal")

	code, stdout, stderr := h.streamsRun(stub, "census", "--hold", id, "--family", "session")
	require.Zero(t, code, "the census beside the retired families' rows: %s%s", stdout, stderr)
	require.Contains(t, stdout, "LEFT cutover row daemon/P: ")
	require.Contains(t, stdout, "LEFT cutover row dispatch: ")
	h.s.Broker.StoreCutover(t, "later/P", id)
	code, _, stderr = h.run(actionRelease, "--hold", id, "--reason", "the census is done")
	require.Zero(t, code, "release after the census: %s", stderr)

	released := h.row()
	code, _, stderr = h.streamsRun(stub, "census")
	require.Equal(t, 2, code, "a census with no --hold over an unknown family")
	require.Contains(t, stderr, `cutover row "later/P"`)
	require.Equal(t, released, h.row(), "the census over an unknown family moved the hold row")

	id = h.s.Prepare(t, holdrecord.WorkflowStreamsCensus)
	h.s.HoldWithoutTheSteps(t, id)
	code, stdout, stderr = h.streamsRun(stub, "census", "--hold", id)
	require.Equal(t, 2, code, "a census in a hold over an unknown family: %s%s", stdout, stderr)
	require.Contains(t, stdout, `UNKNOWN cutover row "later/P"`)
	last := h.lastEntry(id)
	require.Equal(t, CommandStreamsCensus+" "+holdrecord.StateStop, last.Command+" "+last.State)
	code, _, stderr = h.run(actionAbort, "--hold", id, "--reason", "the way out")
	require.Zero(t, code, "abort over the census's stop: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
}
