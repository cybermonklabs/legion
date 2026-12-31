package writerhold

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// makeAfterStep1 makes bucket's stream on hold set's own second connection, its first one under the
// held grant, so step 1 reads it absent and the hub lists it once the row is held.
func (h *heldStack) makeAfterStep1(bucket string) {
	connect, calls := h.op.Connect, 0
	h.op.Connect = func(ctx context.Context) (*nats.Conn, error) {
		nc, err := connect(ctx)
		if calls++; err != nil || calls != 2 {
			return nc, err
		}
		js, err := jetstream.New(nc)
		if err != nil {
			return nc, err
		}
		_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: kvStreamPrefix + bucket, Subjects: []string{"$KV." + bucket + ".>"}, Replicas: 3})
		return nc, err
	}
}

// Step 1 of `hold set` reads the selection bucket's stream as `stream not found`, and the hub lists
// that stream once the row is held: the set ends UNKNOWN before it evicts a server, and the row
// stays held. The stream is made between the two readings, on the set's own connection under the
// held grant, so both answers are the hub's.
func TestHoldSetEndsBeforeTheFirstRestartWhenTheHubListsAStreamStep1ReadAbsent(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	selection := kvStreamPrefix + bus.SessionConsumersBucket
	h.awaitStreamLeaders()
	setup := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, setup)
	admin, err := h.s.ConnectOperator(t.Context())
	require.NoError(t, err)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	require.NoError(t, js.DeleteStream(t.Context(), selection), "setup: delete %s", selection)
	admin.Close()
	h.s.Release(t, setup)

	id := h.prepared(holdrecord.WorkflowCutover)
	h.makeAfterStep1(bus.SessionConsumersBucket)
	evicted := len(h.s.Kube.Evicted())

	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "the hub lists what step 1 read absent")
	require.Equal(t, 2, code, "hold set: %s", stderr)
	require.Contains(t, stderr, selection)
	require.Contains(t, stderr, "run the command again")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	require.Equal(t, []string{"hold set intent", "hold set stop"}, h.journalCommands(id))
	require.Len(t, h.s.Kube.Evicted(), evicted, "a server was evicted")
}

// A held command does not run over a target that step 1 read as `stream not found` and that the hub
// lists. The control is the same hold and the same answer for a stream that the hub does not list.
func TestHoldAHeldCommandDoesNotRunOverAListedStreamReadAbsent(t *testing.T) {
	h := newHeldStack(t)
	id := h.prepared(holdrecord.WorkflowBucketsRestore)
	h.heldWithoutTheSteps(id)
	target := kvStreamPrefix + bus.RoleClaimBucket
	_, url := testnats.StartConfig(t, "", nil, true)
	newInfoResponder(t, url).answer(target, streamNotFound)
	lists := newListResponder(t, url)
	h.op.Connect = func(context.Context) (*nats.Conn, error) {
		return testnats.ConnectSeed(t, url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	}
	ran := errors.New("the command ran")
	run := func() error {
		_, err := RunHeld(t.Context(), h.s.Records, h.op, HeldCommand{
			Workflow: holdrecord.WorkflowBucketsRestore, Command: "buckets restore", HoldID: id,
			Reason: "a target read absent", Absent: []string{target},
			Change: func(context.Context, *nats.Conn, string) (map[string]Change, map[string]string, error) {
				return nil, nil, ran
			},
		}, io.Discard)
		return err
	}
	list := func(streams ...jetstream.StreamInfo) {
		lists.mu.Lock()
		defer lists.mu.Unlock()
		lists.streams = streams
	}

	list(jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: target}})
	err := run()
	requireUnknown(t, err, StepPreflight, target, "run the command again")
	require.NotErrorIs(t, err, ran)

	list()
	require.ErrorIs(t, run(), ran, "control: the hub does not list the target")
}
