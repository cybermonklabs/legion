package writerhold

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	retirementStream  = kvStreamPrefix + topology.RetirementsBucket
	retirementSubject = "$KV." + topology.RetirementsBucket + "." + topology.RetirementKey
)

// writeWindow writes the retirement window from the gen expected to state through the broker's own
// route, signed as the retirement step signs it, and answers the window's gen after it.
func writeWindow(t *testing.T, s *testStack, expected uint64, state string) uint64 {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	status, code := holdRoute(t, s.Broker.URL, holdrecordtest.OperatorToken, http.MethodPut, "/v1/nats-hold/retirement-window", map[string]any{
		"expected_gen": expected, "state": state, "signed_at": at.Format(time.RFC3339Nano),
		"sig": holdSign(t, s.Broker.SigningKey, signedrecord.RetirementWindow(expected+1, state, at)),
	})
	require.Equal(t, http.StatusOK, status, "the window's write to %s at gen %d: %s", state, expected, code)
	return expected + 1
}

// passWindowTime lets d of the database's time pass for the window. That clock cannot be moved, so
// the window's times move back.
func passWindowTime(t *testing.T, s *testStack, d time.Duration) {
	t.Helper()
	_, err := s.Broker.Pool.Exec(context.Background(), `update nats_retirement_window set opened_at = opened_at - $1::interval,
		lapses_at = lapses_at - $1::interval, closed_at = closed_at - $1::interval`, d)
	require.NoError(t, err)
}

// makeRetirements makes the retirement bucket from its row, as the held operator does, in a hold of
// its own.
func makeRetirements(t *testing.T, s *testStack) {
	t.Helper()
	id := s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	s.HoldWithoutTheSteps(t, id)
	nc, err := s.ConnectOperator(t.Context())
	require.NoError(t, err)
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(20 * time.Second))
	require.NoError(t, err)
	for _, row := range topology.Declared() {
		if row.Name() == retirementStream {
			config := row.Config()
			_, err := js.AddStream(&config)
			require.NoError(t, err, "the held operator makes %s", retirementStream)
		}
	}
	s.Release(t, id)
}

// The broker's own routes, the auth service and the operator's hub connections agree on who writes
// the retirement key, on each of two auth replicas whose clocks are 3 minutes behind the database's
// and 3 minutes ahead of it: nobody before an open; in the open window the one connection that
// names its generation, until the lapse by the database's clock; and nobody after a close, or while
// a hold is prepared or held. The controls are the writes refused beside the one that is granted.
func TestRetirementWindowOpensRow(t *testing.T) {
	s := holdStack(t)
	setup := s.StartReplica(t, holdtest.ReplicaConfig{})
	makeRetirements(t, s)
	setup.Close()
	writes := func(name string) bool {
		t.Helper()
		c, err := connectOperator(s, nats.Name(name))
		require.NoError(t, err)
		defer c.Close()
		return grantedOn(t, c, retirementSubject)
	}

	gen := uint64(0)
	for name, skew := range map[string]time.Duration{"3 minutes behind": -3 * time.Minute, "3 minutes ahead": 3 * time.Minute} {
		r := s.StartReplica(t, holdtest.ReplicaConfig{Now: func() time.Time { return time.Now().Add(skew) }})
		require.False(t, writes(natscred.RetirementWriterName(gen+1)), "%s: the operator writes the key with no window open", name)
		gen = writeWindow(t, s, gen, "open")
		writer := natscred.RetirementWriterName(gen)
		passWindowTime(t, s, 100*time.Second)
		require.False(t, writes("envoy-infra hold"), "%s: another operator connection writes the key in the open window", name)
		require.False(t, writes(natscred.RetirementWriterName(gen-1)), "%s: a connection of another generation writes the key", name)
		require.True(t, writes(writer), "%s: the open window's writer is refused the key 20 s before the lapse", name)
		passWindowTime(t, s, 20*time.Second)
		require.False(t, writes(writer), "%s: the window's writer writes the key at the lapse", name)

		passWindowTime(t, s, 11*time.Minute)
		id := s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
		require.False(t, writes(writer), "%s: the prepared operator writes the key", name)
		s.HoldWithoutTheSteps(t, id)
		require.False(t, writes(writer), "%s: the held operator writes the key", name)
		s.Release(t, id)

		gen = writeWindow(t, s, gen, "open")
		require.True(t, writes(natscred.RetirementWriterName(gen)), "%s: the second window's writer is refused the key", name)
		gen = writeWindow(t, s, gen, "disconnected")
		require.False(t, writes(natscred.RetirementWriterName(gen-1)), "%s: a reconnect after the close writes the key", name)
		s.Release(t, heldWithoutSteps(t, s))
		r.Close()
	}
}

func heldWithoutSteps(t *testing.T, s *testStack) string {
	t.Helper()
	id := s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	s.HoldWithoutTheSteps(t, id)
	return id
}

// `hold prepare` in an open retirement window asks for the row's move again once a minute, on
// whichever broker replica answers, for as long as the broker names the window: it moves the row
// 11 minutes after a lapse, or at its next ask after a close that says the writer disconnected, and
// gives up after 30 minutes with the window named and the row released. The waits are recorded and
// pass on the database's clock alone, so no case sleeps.
func TestHoldAStartWaitsForTheRetirementWindow(t *testing.T) {
	h := newHeldStack(t)
	gen := uint64(0)
	var waits []time.Duration
	prepareWaiting := func(onWait func(n int, d time.Duration)) (int, string) {
		t.Helper()
		waits = nil
		h.op.Wait = func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			h.s.Broker.UseReplica(len(waits)%2 == 1)
			onWait(len(waits), d)
			return nil
		}
		code, _, stderr := h.run(actionPrepare, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "a hold past the window")
		h.s.Broker.UseReplica(false)
		return code, stderr
	}
	everyMinute := func(n int) []time.Duration {
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = time.Minute
		}
		return out
	}
	abort := func() {
		t.Helper()
		code, _, stderr := h.run(actionAbort, "--hold", h.row().HoldID, "--reason", "the row's end")
		require.Zero(t, code, "%s", stderr)
	}

	gen = writeWindow(t, h.s, gen, "open")
	code, stderr := prepareWaiting(func(_ int, d time.Duration) { passWindowTime(t, h.s, d) })
	require.Zero(t, code, "a prepare past a window that lapses: %s", stderr)
	require.Equal(t, everyMinute(13), waits, "the 2 minutes to the lapse and the 11 after it")
	require.Contains(t, stderr, "at gen 1 it is open")
	require.Contains(t, stderr, "at gen 1 it lapsed")
	require.Equal(t, natsgrant.OperatorPhasePrepare, h.row().Phase)
	abort()

	gen = writeWindow(t, h.s, gen, "open")
	code, stderr = prepareWaiting(func(n int, _ time.Duration) {
		if n == 2 {
			gen = writeWindow(t, h.s, gen, "disconnected")
		}
	})
	require.Zero(t, code, "a prepare past a window that closes: %s", stderr)
	require.Equal(t, everyMinute(2), waits, "the asks until the one after the close")
	require.Equal(t, natsgrant.OperatorPhasePrepare, h.row().Phase)
	abort()

	before := h.row()
	writeWindow(t, h.s, gen, "open")
	code, stderr = prepareWaiting(func(int, time.Duration) {})
	require.Equal(t, 1, code, "a prepare past a window that never frees it: %s", stderr)
	require.Equal(t, everyMinute(30), waits)
	last := stderr[strings.LastIndex(strings.TrimSpace(stderr), "\n")+1:]
	require.Contains(t, last, "retirement window")
	require.Contains(t, last, "after 30m0s")
	require.Equal(t, before, h.row(), "the refused prepare moved the row")
}

// In each of two holds in a row the held operator reads the retirement key and the bucket's info,
// which no other phase grants it, and may put no barrier in the bucket, which holds the key alone.
// The second hold restarts the servers, as `hold set` does, so its census of the hub's connections
// can run: it finds the operator's and the auth service's. The control is the released operator,
// refused both reads.
func TestHeldOperatorReadBack(t *testing.T) {
	h := newHeldStack(t)
	makeRetirements(t, h.s)
	ctx := t.Context()

	gen := writeWindow(t, h.s, 0, "open")
	writer, err := connectOperator(h.s, nats.Name(natscred.RetirementWriterName(gen)))
	require.NoError(t, err)
	js, err := jetstream.New(writer.Conn)
	require.NoError(t, err)
	_, err = js.Publish(ctx, retirementSubject, []byte("retired"))
	require.NoError(t, err, "the window's writer writes the key")
	writer.Close()
	writeWindow(t, h.s, gen, "disconnected")

	readBack := []string{"$JS.API.DIRECT.GET." + retirementStream + "." + retirementSubject, "$JS.API.STREAM.INFO." + retirementStream}
	declared, err := Discover(ctx, h.op.Hub)
	require.NoError(t, err)
	render, err := Precondition(ctx, h.op.Hub.Host)
	require.NoError(t, err)
	for _, hold := range []string{"the first hold", "the second hold"} {
		released, err := connectOperator(h.s)
		require.NoError(t, err)
		for _, read := range readBack {
			require.False(t, grantedOn(t, released, read), "before %s: the released operator holds %s", hold, read)
		}
		released.Close()

		id := heldWithoutSteps(t, h.s)
		restarted := hold == "the second hold"
		if restarted {
			for i := range h.s.Cluster.Servers {
				h.s.Cluster.Servers[i].Stop(t)
				h.s.Cluster.Servers[i].Start(t)
			}
			h.s.Cluster.AwaitReady(t)
		}
		held, err := connectOperator(h.s)
		require.NoError(t, err)
		record, err := held.Request(readBack[0], nil, 20*time.Second)
		require.NoError(t, err, "%s: the held direct get", hold)
		require.Equal(t, "retired", string(record.Data), "%s: %v", hold, record.Header)
		heldJS, err := held.JetStream(nats.MaxWait(20 * time.Second))
		require.NoError(t, err)
		info, err := heldJS.StreamInfo(retirementStream, &nats.StreamInfoRequest{SubjectsFilter: ">"})
		require.NoError(t, err, "%s: the held stream info", hold)
		require.Equal(t, map[string]uint64{retirementSubject: 1}, info.State.Subjects, "%s: what the bucket holds", hold)
		require.False(t, grantedOn(t, held, "$KV."+topology.RetirementsBucket+".hold.barrier"), "%s: the held operator may put a barrier in the bucket", hold)

		if restarted {
			_, err = Report{Hub: h.op.Hub, Declared: declared, AuthUser: render.AuthUser}.Run(ctx, held.Conn)
			require.NoError(t, err, "%s: the census of the hub's connections", hold)
		}
		held.Close()
		h.s.Release(t, id)
	}
}
