package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// measured is the topology table with each owed max_msg_size at its floor, and what change makes of
// each row.
func measured(change func(row *topology.Store)) func(topology.Inputs) []topology.Store {
	return func(inputs topology.Inputs) []topology.Store {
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
}

// lowerStack is a stack whose protected streams are seeded at the table's limits, whose
// KV_envoy_interests holds three entries under twice its row's byte limit, and whose streams words
// apply the measured table with change.
func lowerStack(t *testing.T, change func(row *topology.Store)) *heldStack {
	t.Helper()
	h := newHeldStack(t)
	h.d.Table = measured(change)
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

// finite is l with 0 for each limit there is none of, which a row can give as 0 and the server
// answers as -1.
func finite(l holdrecord.Limits) holdrecord.Limits {
	l.MaxBytes, l.MaxMsgs, l.MaxMsgsPerSubject = max(l.MaxBytes, 0), max(l.MaxMsgs, 0), max(l.MaxMsgsPerSubject, 0)
	l.MaxAge, l.MaxMsgSize = max(l.MaxAge, 0), max(l.MaxMsgSize, 0)
	return l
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
// nothing and is done. The journal dates that first max_msg_size by the broker's clock, and says that
// the stream had no context source to drain. The copies and the byte limit are the rows', whatever the environment says.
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
		began := time.Now()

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
		require.Equal(t, finite(streams.LimitsOf(after.Config)), finite(ledger[loweredStore].Last()))
		require.Equal(t, finite(streams.LimitsOf(notifications)), finite(ledger[bus.Stream].Last()))
		since := ledger[bus.Stream].MaxMsgSizeSince
		require.NotNil(t, since, "the journal does not date the first max_msg_size of %s", bus.Stream)
		// An HTTP date is to the second.
		require.WithinRange(t, *since, began.Truncate(time.Second), time.Now().Add(time.Second))
		done, _ := h.journal(held.HoldID).Latest(CommandStreamsLower, holdrecord.StateDone)
		require.JSONEq(t, `{"skipped":"ENVOY_NOTIFICATIONS has no context source"}`, done.Outputs[contextDrainKey])
		require.Contains(t, stdout, "NOT DRAINED: "+bus.Stream+" has no context source")

		next := h.prepared(holdrecord.WorkflowStreamsUpdate)
		h.heldWithoutTheSteps(next)
		code, _, _ = h.streamsRun(nil, "update", "--hold", next)
		require.Zero(t, code, "a later update alone, whose hold copies the ledger")
		require.Equal(t, since, h.journal(next).Limits[bus.Stream].MaxMsgSizeSince, "a later hold moved the first lowering's time")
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
			if row.Name() == kvStreamPrefix+bus.WebhookRedeliveryBucket {
				row.Bucket.TTL /= 2
			}
		}, kvStreamPrefix + bus.WebhookRedeliveryBucket, "max_age is"},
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
// Control: no reserve, under which the later hold's second put is refused.
func TestHoldTheNextHoldsBarriersFitAJustLoweredBucket(t *testing.T) {
	var limit int64
	h := lowerStack(t, func(row *topology.Store) {
		if row.Name() == loweredStore && limit > 0 {
			row.Bucket.MaxBytes = limit
		}
	})
	reserve, _ := streams.BarrierReserve(loweredStore, 3)
	// nats-server's record of a message: 22 bytes, its subject, its value (a hold id) and a checksum.
	record := int64(22 + len("$KV."+loweredBucket+".hold.barrier") + 22 + 8)
	stored := int64(h.streamInfo(loweredStore).State.Bytes)

	id := h.prepared(holdrecord.WorkflowStreamsUpdate)
	h.heldWithoutTheSteps(id)
	code, _, _ := h.streamsRun(nil, "update", "--barrier-capture", "--hold", id)
	require.Zero(t, code)
	limit = stored + record + int64(reserve) - 1
	code, _, stderr := h.streamsRun(nil, "lower", "--hold", id)
	require.Equal(t, 1, code, "a limit one byte short of the reserve")
	require.Contains(t, stderr, "exceed it by 1 bytes")

	limit++
	for _, word := range []string{"lower", "update"} {
		code, _, _ = h.streamsRun(nil, word, "--hold", id)
		require.Zero(t, code, "%s to a limit that holds what is stored with the reserve", word)
	}
	require.Equal(t, limit, h.streamInfo(loweredStore).Config.MaxBytes)
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the bucket is lowered")
	require.Zero(t, code)

	id = h.prepared(holdrecord.WorkflowStreamsUpdate)
	h.heldWithoutTheSteps(id)
	nc := h.heldOperatorConn()
	defer nc.Close()
	for put := range 3 {
		require.NoError(t, ReadBucket(rowContext(t), nc, loweredBucket, id, func(context.Context) error { return nil }), "barrier %d of the next hold", put+1)
	}
}

// interruptAfter calls interrupt when the broker has taken the first write that at picks, before it
// answers it, and reports whether one came. at reads the write's path and its body.
func (h *heldStack) interruptAfter(interrupt func(), at func(path string, body []byte) bool) *atomic.Bool {
	h.t.Helper()
	fired := &atomic.Bool{}
	h.s.Broker.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPut || fired.Load() {
			return false
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			panic(err)
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		if !at(req.URL.Path, body) || !fired.CompareAndSwap(false, true) {
			return false
		}
		taken := httptest.NewRecorder()
		h.s.Broker.Routes().ServeHTTP(taken, req.WithContext(context.WithoutCancel(req.Context())))
		interrupt()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(taken.Code)
		_, _ = w.Write(taken.Body.Bytes())
		return true
	})
	h.t.Cleanup(func() { h.s.Broker.Intercept(nil) })
	return fired
}

// lastEntryIs picks the write of a journal whose last entry is command's in state.
func lastEntryIs(command, state string) func(string, []byte) bool {
	return func(path string, body []byte) bool {
		var write struct {
			Kind  string          `json:"kind"`
			Value holdrecord.Done `json:"value"`
		}
		if path != "/v1/nats-hold/records" || json.Unmarshal(body, &write) != nil || write.Kind != holdrecord.JournalKind || len(write.Value.Ops) == 0 {
			return false
		}
		last := write.Value.Ops[len(write.Value.Ops)-1]
		return last.Command == command && last.State == state
	}
}

// An interrupt ends the lower route's hold wherever it lands: the row is released under the hold the
// run prepared, and no store is lowered. The interrupts come as the row moves to prepare and as `hold
// set` begins, where the abort of a prepared hold writes no entry; as the lowering begins; and between
// two commands, where no command has stopped yet and the table admits no abort.
//
// Controls: a route that aborts on the interrupted context; a command that writes its stop on it; a
// route that aborts with no stop on record.
func TestHoldAnInterruptedLowerRouteEndsItsHold(t *testing.T) {
	h := lowerStack(t, lowersToRow)
	before := h.streamInfo(loweredStore).Config
	for _, c := range []struct {
		name string
		at   func(string, []byte) bool
		ends []string
	}{
		{"as the row moves to prepare", func(path string, body []byte) bool {
			var move struct {
				Phase natsgrant.OperatorPhase `json:"phase"`
			}
			return path == "/v1/nats-hold" && json.Unmarshal(body, &move) == nil && move.Phase == natsgrant.OperatorPhasePrepare
		}, nil},
		{"as hold set begins", lastEntryIs(holdrecord.CommandSet, holdrecord.StateIntent), []string{"hold set intent", "hold set stop"}},
		{"as the lowering begins", lastEntryIs(CommandStreamsLower, holdrecord.StateIntent), []string{"streams lower intent", "streams lower stop", "hold abort intent", "hold abort done"}},
		{"between the capture and the lowering", lastEntryIs(CommandBarrierCapture, holdrecord.StateDone), []string{CommandBarrierCapture + " done", "streams lower intent", "streams lower stop", "hold abort intent", "hold abort done"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			last := h.row().HoldID
			ctx, interrupt := context.WithCancel(context.Background())
			defer interrupt()
			fired := h.interruptAfter(interrupt, c.at)
			code, stdout, _ := h.streamsRunUntil(ctx, CensusReaders{}, "lower")
			require.True(t, fired.Load(), "the run was not interrupted")
			require.NotZero(t, code)
			require.Contains(t, stdout, "aborted hold ")
			row := h.row()
			require.NotEqual(t, last, row.HoldID, "the run prepared no hold")
			require.Equal(t, natsgrant.OperatorPhaseReleased, row.Phase, "the interrupted route left its hold set")
			commands := h.journalCommands(row.HoldID)
			require.Equal(t, c.ends, commands[max(0, len(commands)-max(len(c.ends), 1)):], "%v", commands)
			h.awaitStreamLeaders()
			require.Equal(t, before, h.streamInfo(loweredStore).Config)
		})
	}
}

// The first hold of a hub that has its streams, with no limit in any journal and no capture of the
// hold's barrier. While ENVOY_NOTIFICATIONS' max_msg_size is owed, the capture runs, adds the barrier's
// subject alone and leaves every limit as the hub holds it; the lower refuses, naming the owed limit;
// and the final update refuses, naming the limit no journal records. With the measurement in the row
// the three run in order in one hold, which is complete, and the journal holds the stream's limits.
//
// Control: a capture that compares each limit of the row with the journal's.
func TestHoldTheFirstHoldOfAHubWithNoJournaledLimit(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.d.BarrierDeny = func(context.Context, HubFlags, string) error { return nil }
	h.d.AuthBuilds = authAt(floorCommit)
	firstHold := func() (string, nats.StreamConfig) {
		h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
			h.update(ctx, nc, bus.Stream, func(config *jetstream.StreamConfig) {
				config.Subjects = slices.DeleteFunc(slices.Clone(config.Subjects), func(subject string) bool { return subject == topology.NotificationsBarrier })
			})
		})
		// A hold with no journal ends, so the next one finds no limit on record.
		prepared, err := h.s.Records.MoveRow(t.Context(), h.row().Gen, natsgrant.OperatorPhasePrepare, newHoldID(), "no journal")
		require.NoError(t, err)
		_, err = h.s.Records.MoveRow(t.Context(), prepared.Gen, natsgrant.OperatorPhaseReleased, prepared.HoldID, "no journal")
		require.NoError(t, err)
		held := h.streamInfo(bus.Stream).Config
		id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
		h.s.HoldWithoutTheSteps(t, id)
		require.Empty(t, h.journal(id).Limits, "setup: the hold records a limit")
		return id, held
	}
	capture := func(id string, held nats.StreamConfig) {
		code, stdout, _ := h.streamsRun(nil, "update", "--barrier-capture", "--hold", id)
		require.Zero(t, code, "the capture")
		require.Contains(t, stdout, "CHANGED "+bus.Stream+": captures "+topology.NotificationsBarrier)
		held.Subjects = append(slices.Clone(held.Subjects), topology.NotificationsBarrier)
		require.Equal(t, held, h.streamInfo(bus.Stream).Config, "the capture changed more than the barrier's subject")
	}

	id, held := firstHold()
	capture(id, held)
	captured := h.streamInfo(bus.Stream).Config
	code, _, stderr := h.streamsRun(nil, "lower", "--hold", id)
	require.Equal(t, 1, code, "a lower while the measurement is owed")
	require.Contains(t, stderr, bus.Stream+": max_msg_size is owed")
	code, stdout, _ := h.streamsRun(nil, "update", "--hold", id)
	require.Equal(t, 1, code, "an update with no limit on record")
	require.Contains(t, stdout, fmt.Sprintf("FAIL %s: max_bytes: its declaration sets %d, and the hold journals record no applied limit of this store", bus.Stream, captured.MaxBytes))
	require.Equal(t, captured, h.streamInfo(bus.Stream).Config)
	code, _, _ = h.run(actionAbort, "--hold", id, "--reason", "the measurement is owed")
	require.Zero(t, code)

	id, held = firstHold()
	h.d.Table = measured(lowersToRow)
	capture(id, held)
	for _, args := range [][]string{{"lower", "--hold", id}, {"update", "--hold", id}} {
		code, _, _ := h.streamsRun(nil, args...)
		require.Zero(t, code, "streams %s with the measurement in the row", args[0])
	}
	d := h.journal(id)
	require.True(t, d.Complete)
	notifications := h.streamInfo(bus.Stream).Config
	require.EqualValues(t, 87_791, notifications.MaxMsgSize)
	require.Equal(t, finite(streams.LimitsOf(notifications)), finite(d.Limits[bus.Stream].Last()))
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the first hold is done")
	require.Zero(t, code)
}
