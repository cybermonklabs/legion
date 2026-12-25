package writerhold

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	loweredBucket = bus.InterestBucket
	loweredStore  = kvStreamPrefix + loweredBucket
)

// lowerStack is a stack whose protected streams are seeded at the table's limits, whose
// KV_envoy_interests holds three entries under twice its row's byte limit, and whose streams words
// apply a copy of the table: each owed max_msg_size at its floor, and what change makes of a row.
func lowerStack(t *testing.T, change func(row *topology.Store)) *heldStack {
	t.Helper()
	h := newHeldStack(t)
	h.d.Table = func(inputs topology.Inputs) []topology.Store {
		table := topology.DeclaredFor(inputs)
		for i := range table {
			row := &table[i]
			if owed := row.MaxMsgSizeOwed; owed != nil {
				stream := *row.Stream
				stream.MaxMsgSize = int32(owed.Floor)
				row.Stream, row.MaxMsgSizeOwed = &stream, nil
			}
			change(row)
		}
		return table
	}
	h.seedProtectedStreams()
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		h.update(ctx, nc, loweredStore, func(config *jetstream.StreamConfig) { config.MaxBytes *= 2 })
	})
	listener, _ := h.listener(holdtest.ListenerMachines[0])
	js, err := jetstream.New(listener)
	require.NoError(t, err)
	kv, err := js.KeyValue(t.Context(), loweredBucket)
	require.NoError(t, err)
	for _, key := range []string{"a", "b", "c"} {
		_, err := kv.Put(t.Context(), key, []byte(strings.Repeat("v", 1<<10)))
		require.NoError(t, err)
	}
	listener.Close()
	return h
}

func (h *heldStack) update(ctx context.Context, nc *nats.Conn, stream string, set func(*jetstream.StreamConfig)) {
	h.t.Helper()
	js, err := jetstream.New(nc)
	require.NoError(h.t, err)
	s, err := js.Stream(ctx, stream)
	require.NoError(h.t, err)
	config := s.CachedInfo().Config
	set(&config)
	_, err = js.UpdateStream(ctx, config)
	require.NoError(h.t, err, "set %s", stream)
}

func (h *heldStack) streamInfo(stream string) *nats.StreamInfo {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(h.t.Context())
	require.NoError(h.t, err)
	defer nc.Close()
	info, found, err := streams.StreamInfo(h.t.Context(), nc, stream)
	require.NoError(h.t, err, "read %s", stream)
	require.True(h.t, found, "%s is absent", stream)
	return &info.StreamInfo
}

func (h *heldStack) lowerReading(id, store string) streams.LowerReading {
	h.t.Helper()
	done, ok := h.journal(id).Latest(CommandStreamsLower, holdrecord.StateDone)
	require.True(h.t, ok, "hold %s holds no done %s", id, CommandStreamsLower)
	var reading streams.LowerReading
	require.NoError(h.t, json.Unmarshal([]byte(done.Outputs[lowerReadingPrefix+store]), &reading), "the reading of %s", store)
	return reading
}

// lowersToRow is the change of lowerStack that leaves the table as it is.
func lowersToRow(*topology.Store) {}

// `streams lower` with no --hold runs the whole route in one streams-update hold and ends it: the
// barrier's capture, the lowering, the final update and hold release, each done in that order. It
// lowers a bucket to its row's byte limit, keeping every record, and ENVOY_NOTIFICATIONS to its
// row's max_msg_size, reads the bucket at or above its own barrier, and leaves the row released, the
// barrier key gone and every store's limits on record, so a later `streams update` alone lowers
// nothing and is done. The copies and the byte limit are the rows', whatever the environment says.
//
// The refusals end the hold too, by abort, with every store as it was: a bucket that holds more than
// its row's limit; a count lowering of ENVOY_INTAKE_DELIVERIES, on which the hold puts no barrier,
// however little it stores; and a lower age. A row whose max_msg_size is owed refuses the run
// before it sets any hold.
//
// Controls: a route that leaves its hold set on a refusal; a lower that reads a store with no
// barrier as it stands; one that reads the environment's copies.
func TestHeldLowerRoute(t *testing.T) {
	t.Run("a lowering that fits", func(t *testing.T) {
		t.Setenv(bus.ReplicasEnvVar, "1")
		t.Setenv(bus.StreamMaxBytesEnvVar, "1024")
		h := lowerStack(t, lowersToRow)
		before := h.streamInfo(loweredStore)
		row := before.Config.MaxBytes / 2

		code, stdout, _ := h.streamsRun(nil, "lower")
		require.Zero(t, code, "streams lower")
		require.Contains(t, stdout, "LOWERED "+loweredStore+": max_bytes")
		held := h.row()
		require.Equal(t, natsgrant.OperatorPhaseReleased, held.Phase, "the route left its hold set")
		require.Equal(t, []string{
			"hold set intent", "hold set done", CommandBarrierCapture + " intent", CommandBarrierCapture + " done",
			CommandStreamsLower + " intent", CommandStreamsLower + " done", CommandStreamsUpdate + " intent", CommandStreamsUpdate + " done",
			"hold release intent", "hold release done",
		}, h.journalCommands(held.HoldID))
		after := h.streamInfo(loweredStore)
		require.Equal(t, row, after.Config.MaxBytes)
		require.Equal(t, 3, after.Config.Replicas)
		require.Equal(t, before.State.Msgs, after.State.Msgs, "the route lost a record, or left the barrier key")
		reading := h.lowerReading(held.HoldID, loweredStore)
		require.GreaterOrEqual(t, reading.LastSeq, reading.Floor)
		require.Equal(t, before.State.Msgs+1, reading.Msgs, "the reading does not hold the hold's own barrier")
		notifications := h.streamInfo(bus.Stream).Config
		require.EqualValues(t, 87_791, notifications.MaxMsgSize)
		require.EqualValues(t, h.d.Table(topology.DefaultInputs())[0].Stream.MaxBytes, notifications.MaxBytes)
		ledger := h.journal(held.HoldID).Limits
		require.Equal(t, streams.LimitsOf(after.Config), ledger[loweredStore].Last())
		require.Equal(t, streams.LimitsOf(notifications), ledger[bus.Stream].Last())

		code, _, _ = h.streamsRun(nil, "update")
		require.Zero(t, code, "a later update alone, whose hold copies the ledger")
	})

	for _, c := range []struct {
		name  string
		row   func(*topology.Store)
		store string
		want  string
	}{
		{"a bucket that holds more", func(row *topology.Store) {
			if row.Name() == loweredStore {
				row.Bucket.MaxBytes = 2 << 10
			}
		}, loweredStore, "max_bytes is"},
		{"a count lowering with no barrier", func(row *topology.Store) {
			if row.Name() == topology.IntakeDeliveriesStream {
				row.Stream.MaxMsgs = 100
			}
		}, topology.IntakeDeliveriesStream, "max_msgs: the hold puts no barrier on it"},
		{"a lower age", func(row *topology.Store) {
			if row.Name() == bus.Stream {
				row.Stream.MaxAge /= 2
			}
		}, bus.Stream, "max_age is"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := lowerStack(t, c.row)
			before := h.streamInfo(loweredStore)
			code, stdout, stderr := h.streamsRun(nil, "lower")
			require.Equal(t, 1, code, "streams lower")
			require.Contains(t, stderr, c.store+": "+c.want)
			require.Contains(t, stdout, "aborted hold ")
			row := h.row()
			require.Equal(t, natsgrant.OperatorPhaseReleased, row.Phase, "the refused route left its hold set")
			commands := h.journalCommands(row.HoldID)
			require.Equal(t, []string{CommandStreamsLower + " stop", "hold abort intent", "hold abort done"}, commands[len(commands)-3:])
			after := h.streamInfo(loweredStore)
			require.Equal(t, before.Config, after.Config, "the refused route changed %s", loweredStore)
			require.Equal(t, before.State.Msgs, after.State.Msgs)
		})
	}

	t.Run("an owed message size", func(t *testing.T) {
		h := newHeldStack(t)
		before := h.row()
		code, _, stderr := h.streamsRun(nil, "lower")
		require.Equal(t, 1, code)
		require.Contains(t, stderr, bus.Stream+": max_msg_size is owed")
		require.Equal(t, before, h.row(), "a route it refuses set a hold")
	})
}

// A person runs the route's commands one at a time in a hold of their own, each with --hold, and
// each leaves the hold set and names the next: the lower is refused before the capture, the capture
// runs again after it is done and changes nothing, the final update is refused under another session
// age than the lower's before it writes any store, and done under the lower's completes the record.
//
// Controls: a capture that ends the workflow; an update that does not compare its topology with the
// lower's.
func TestHoldTheLowerRoutesCommandsRunOneAtATime(t *testing.T) {
	h := lowerStack(t, lowersToRow)
	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id)

	code, _, stderr := h.streamsRun(nil, "lower", "--hold", id)
	require.Equal(t, 1, code, "a lower before the capture")
	require.Contains(t, stderr, CommandBarrierCapture)
	for range 2 {
		code, stdout, _ := h.streamsRun(nil, "update", "--barrier-capture", "--hold", id)
		require.Zero(t, code)
		require.Contains(t, stdout, "run envoy-infra streams lower --hold "+id+" next")
		require.NotContains(t, stdout, "CHANGED")
	}
	code, stdout, _ := h.streamsRun(nil, "lower", "--hold", id)
	require.Zero(t, code)
	require.Contains(t, stdout, "run envoy-infra streams update --hold "+id+" next")
	require.False(t, h.journal(id).Complete)
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "a lower alone")
	require.Equal(t, 1, code, "release after a lower alone")

	before := h.streamInfo(kvStreamPrefix + bus.SessionBucket).Config
	code, _, stderr = h.streamsRun(nil, "update", "--hold", id, "--session-max-age", "3h")
	require.Equal(t, 1, code, "an update of another topology than the lower's")
	require.Contains(t, stderr, topologyInputsKey)
	require.Equal(t, before, h.streamInfo(kvStreamPrefix+bus.SessionBucket).Config)

	code, _, _ = h.streamsRun(nil, "update", "--hold", id)
	require.Zero(t, code)
	require.True(t, h.journal(id).Complete)
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase, "a command run with --hold ended the hold")
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the route is done")
	require.Zero(t, code)
}

// A bucket lowered to a limit that leaves exactly the reserve takes the barriers of the holds after
// it: a later hold's puts on it are each acknowledged, though the bucket has no room but the
// reserve's. A limit one barrier short of the reserve is refused.
//
// Control: a reserve of one barrier, under which the later hold's second put is refused.
func TestHoldTheNextHoldsBarriersFitAJustLoweredBucket(t *testing.T) {
	var limit int64
	h := lowerStack(t, func(row *topology.Store) {
		if row.Name() == loweredStore && limit > 0 {
			row.Bucket.MaxBytes = limit
		}
	})
	reserve, records := streams.BarrierReserve(loweredStore, 3)
	require.EqualValues(t, 3, records)
	record := int64(reserve / records)
	stored := int64(h.streamInfo(loweredStore).State.Bytes)

	limit = stored + record + int64(reserve) - 1
	code, _, stderr := h.streamsRun(nil, "lower")
	require.Equal(t, 1, code, "a limit one byte short of the reserve")
	require.Contains(t, stderr, "exceed it by 1 bytes")

	limit++
	code, _, _ = h.streamsRun(nil, "lower")
	require.Zero(t, code, "a limit that holds what is stored with the reserve")
	require.Equal(t, limit, h.streamInfo(loweredStore).Config.MaxBytes)

	h.awaitStreamLeaders()
	code, _, _ = h.run(actionSet, "--workflow", string(holdrecord.WorkflowStreamsUpdate), "--reason", "the next hold")
	require.Zero(t, code)
	id := h.row().HoldID
	nc := h.heldOperatorConn()
	defer nc.Close()
	for put := range 3 {
		require.NoError(t, ReadBucket(rowContext(t), nc, loweredBucket, id, func(context.Context) error { return nil }), "barrier %d of the next hold", put+1)
	}
}
