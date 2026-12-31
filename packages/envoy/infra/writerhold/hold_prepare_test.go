package writerhold

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/holdrecord"
)

// `hold prepare` prints the hold id alone on stdout, so a runbook's `id=$(envoy-infra hold prepare
// …)` takes the id. The id is the hold the row holds prepared. The control is a prepare that prints
// its id with a label, as `hold set --workflow` prints the hold it prepares ("prepared hold <id>
// (<workflow>)"), which the comparison refuses.
func TestHoldPreparePrintsTheHoldIdAloneOnStdout(t *testing.T) {
	h := newHeldStack(t)
	code, stdout, stderr := h.run(actionPrepare, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "a runbook's prepare")
	require.Zero(t, code, "hold prepare: %s", stderr)
	row := h.row()
	require.NotEmpty(t, row.HoldID)
	require.Equal(t, row.HoldID+"\n", stdout, "hold prepare's stdout is not the hold id alone")
}

// A held command given --hold of a hold `hold prepare` made sets that hold itself (RunHeld) before
// it runs, so its set writes the done entry `hold set` writes: every way a hold is set ends in that
// entry. The control is a RunHeld that runs no set for a prepared hold, and so writes no done entry
// of hold set.
func TestHoldAHeldCommandSettingAPreparedHoldWritesTheSetsDoneEntry(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	code, _, stderr := h.run(actionPrepare, "--workflow", string(holdrecord.WorkflowStreamsUpdate), "--reason", "prepared for streams update")
	require.Zero(t, code, "hold prepare: %s", stderr)
	id := h.row().HoldID
	h.awaitStreamLeaders()

	code, _, stderr = h.streamsRun(nil, "update", "--hold", id, "--reason", "set by the held command")
	require.Zero(t, code, "streams update --hold of the prepared hold: %s", stderr)
	_, ok := h.journal(id).Latest(holdrecord.CommandSet, holdrecord.StateDone)
	require.True(t, ok, "the held command's set wrote no done entry")
}

// A held command given --hold of a prepared hold that would refuse it once set leaves that hold as
// it was, its row prepared and its journal empty: `streams census` in a hold whose workflow does not
// have it (streams-update), and in one where the command it needs first is not done (convert in
// cutover). The session row is done, so no census is refused for it. The control for each is a RunHeld
// that sets the hold and leaves the refusal to the command's admission, which moves the row to held;
// the control for both is TestHoldAHeldCommandSettingAPreparedHoldWritesTheSetsDoneEntry, in which the
// command that the hold admits sets it.
func TestHoldAHeldCommandThatItsPreparedHoldWouldRefuseSetsNoHold(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }
	converted := h.s.Prepare(t, holdrecord.WorkflowCutover)
	h.s.HoldWithoutTheSteps(t, converted)
	_, err := h.s.Records.PutCutover(context.Background(), "session", "done", converted)
	require.NoError(t, err)
	h.s.Release(t, converted)
	h.awaitStreamLeaders()

	for _, c := range []struct {
		workflow holdrecord.Workflow
		says     string
	}{
		{holdrecord.WorkflowStreamsUpdate, holdrecord.ErrNotAdmitted.Error()},
		{holdrecord.WorkflowCutover, holdrecord.ErrOutOfOrder.Error() + ": convert"},
	} {
		id := h.prepared(c.workflow)
		row, journal := h.row(), h.journalCommands(id)
		code, _, stderr := h.streamsRun(stub, "census", "--hold", id)
		require.Equal(t, 1, code, "%s: the census in a prepared hold that would refuse it: %s", c.workflow, stderr)
		require.Contains(t, stderr, c.says, "%s: the census's refusal", c.workflow)
		require.Equal(t, row, h.row(), "%s: the refused census set the prepared hold", c.workflow)
		require.Equal(t, journal, h.journalCommands(id), "%s: the refused census wrote to the prepared hold's journal", c.workflow)
		code, _, stderr = h.run(actionAbort, "--hold", id, "--reason", "the census cannot run in it")
		require.Zero(t, code, "%s: abort of the hold left prepared: %s", c.workflow, stderr)
	}
}

// A prepare or set that the reads of the broker's routes refuse anyway is refused before it
// reaches the hub: prepare, and set with --workflow, read the row first and refuse one that is not
// released (startHold's check); set with --hold reads the row and the hold's journal first and
// refuses a row that is not prepare or held under that hold (Set's check), or a hold whose set is
// done (settable). Each refusal exits 1, naming why, makes no operator connect and no probe dial,
// and leaves the row and the hold's journal as they were. The control is a set --hold of a done
// set that skips settable: Set's own probe check of the held row then ends it UNKNOWN (exit 2),
// never refused naming the done set.
func TestHoldARefusedPrepareOrSetReachesNoHub(t *testing.T) {
	h := newHeldStack(t)
	id := h.prepared(holdrecord.WorkflowBucketsRestore)
	// reached counts the calls of a run on the hub: the operator's connects and the probe's dials.
	reached := 0
	connect := h.op.Connect
	h.op.Connect = func(ctx context.Context) (*nats.Conn, error) {
		reached++
		return connect(ctx)
	}
	h.op.probeDial = func(context.Context, string, string) error {
		reached++
		return errors.New("a refused run dialed the probe")
	}
	refused := func(name string, args []string, says string) {
		t.Helper()
		gen, journal := h.row().Gen, h.journalCommands(id)
		code, _, stderr := h.run(args...)
		require.Equal(t, 1, code, "%s: %s", name, stderr)
		require.Contains(t, stderr, says, name)
		require.Zero(t, reached, "%s: the refused run reached the hub", name)
		require.Equal(t, gen, h.row().Gen, "%s: the refused run moved the row", name)
		require.Equal(t, journal, h.journalCommands(id), "%s: the refused run wrote to the journal", name)
	}
	refused("prepare over a prepared row", []string{actionPrepare, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "a second hold"},
		"a second hold is refused")
	refused("set --workflow over a prepared row", []string{actionSet, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "a second hold"},
		"a second hold is refused")
	refused("set --hold of another hold", []string{actionSet, "--hold", "another-hold", "--reason", "another hold"},
		"not prepared or held under another-hold")

	h.heldWithoutTheSteps(id)
	refused("set --hold of a hold whose set is done", []string{actionSet, "--hold", id, "--reason", "set again"},
		holdrecord.CommandSet+" is done")
}
