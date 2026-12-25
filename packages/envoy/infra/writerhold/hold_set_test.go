package writerhold

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

// seedProtectedStreams makes every protected stream the preflight reads by name, as the hub holds
// them (holdtest's SeedProtectedStreams), and checks that they are what the preflight protects.
func (h *heldStack) seedProtectedStreams() {
	h.t.Helper()
	h.s.SeedProtectedStreams(h.t)
	want := streamset.HoldStreams()
	var seeded []string
	for _, bucket := range holdtest.ProtectedBuckets() {
		seeded = append(seeded, kvStreamPrefix+bucket)
	}
	require.ElementsMatch(h.t, want, append([]string{bus.Stream}, seeded...), "holdtest seeds other streams than the preflight protects")
}

// awaitStreamLeaders waits until every member sees a leader for every stream seedProtectedStreams
// makes (holdtest's AwaitStreamLeaders): the preflight reads some of them by name, and the hub's
// list of its streams leaves out one with no leader, which the census answers UNKNOWN.
func (h *heldStack) awaitStreamLeaders() {
	h.t.Helper()
	names := streamset.HoldStreams()
	for _, stream := range streamset.Declared(streamset.Settings{Replicas: 3}) {
		if stream.Protected && !stream.Transient && !slices.Contains(names, stream.Name) {
			names = append(names, stream.Name)
		}
	}
	h.s.AwaitStreamLeaders(h.t, names)
}

// listener connects a listener entry of machine, reconnecting as a listener does, and returns it
// with a channel that is closed once its connection has been refused at a reconnect.
func (h *heldStack) listener(machine string) (*nats.Conn, <-chan struct{}) {
	h.t.Helper()
	refused := make(chan struct{})
	var once sync.Once
	nc, err := nats.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(machine), nats.Name("envoy-listener "+machine),
		nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond), nats.Timeout(10*time.Second),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrAuthorization) {
				once.Do(func() { close(refused) })
			}
		}))
	require.NoError(h.t, err, "the listener %s was refused before the hold", machine)
	h.t.Cleanup(nc.Close)
	return nc, refused
}

// During the hold no other writer can do anything at the hub: a listener connected before the hold
// is disconnected by its server's restart and refused at its reconnect, and a listener that
// connects after the report, whatever binary or image it runs, is refused at its connect, so none
// can create a consumer (a fixed name F included) or write a bucket until the release. The control
// is the same listener before the hold, which writes a bucket and is admitted; and after the
// release a listener is admitted again. It fails when the auth service admits a writer during the
// hold, or when hold set's restart leaves a writer connected.
func TestHoldRefusesEveryOtherWriter(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()

	before, refused := h.listener(holdtest.ListenerMachines[0])
	js, err := jetstream.New(before)
	require.NoError(t, err)
	kv, err := js.KeyValue(ctx, bus.SessionBucket)
	require.NoError(t, err, "the control: the listener opens its bucket before the hold")
	_, err = kv.Put(ctx, "before-the-hold", []byte("written"))
	require.NoError(t, err, "the control: the listener writes its bucket before the hold")

	code, stdout, _ := h.run(actionSet, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "the row's hold")
	require.Zero(t, code, "hold set")
	require.Contains(t, stdout, "only the operator")
	select {
	case <-refused:
	case <-time.After(30 * time.Second):
		t.Fatal("the listener connected before the hold was not refused at a reconnect during it")
	}

	for _, machine := range holdtest.ListenerMachines {
		nc, err := nats.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(machine), nats.NoReconnect(), nats.Timeout(10*time.Second))
		if err == nil {
			nc.Close()
			t.Fatalf("listener %s was admitted during the hold", machine)
		}
		require.ErrorIs(t, err, nats.ErrAuthorization, "listener %s", machine)
	}
	_, err = kv.Put(ctx, "during-the-hold", []byte("written"))
	require.Error(t, err, "the listener connected before the hold wrote its bucket during it")
	_, err = js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "s-fixed-name", FilterSubject: "notifications.x"})
	require.Error(t, err, "the listener connected before the hold made a consumer during it")

	row := h.row()
	require.Equal(t, natsgrant.OperatorPhaseHeld, row.Phase)
	d, _, err := h.s.Records.Journal(ctx, row.HoldID)
	require.NoError(t, err)
	require.Equal(t, "done", latestState(d, holdrecord.CommandSet), "hold set's done entry")

	code, _, _ = h.run(actionRelease, "--hold", row.HoldID, "--reason", "nothing changed")
	require.Zero(t, code)
	require.True(t, h.listenerAdmitted(), "a listener was refused after the release")
}
