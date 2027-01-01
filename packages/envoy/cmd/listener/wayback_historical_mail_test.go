//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const waybackSession = "ses_wayback_mailbox"

type waybackFloor struct {
	Name      string
	Created   time.Time
	AckFloor  jetstream.SequenceInfo
	Delivered jetstream.SequenceInfo
}

type waybackRig struct {
	server    *testnats.Granted
	seed      string
	js        jetstream.JetStream
	publisher *bus.Client
	dispatch  *bus.Client
	db        *dispatchstore.Store
	gate      *dispatchstore.ControllerDeliveryGate
	plain     string
	relayed   *waybackRelays
	losing    atomic.Bool
}

type waybackRelays struct {
	mu   sync.Mutex
	seqs []uint64
}

func (r *waybackRelays) since(n int) []uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seqs[min(n, len(r.seqs)):])
}

func (r *waybackRelays) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.seqs)
}

// On the way back from this build to a released listener (ENVOY_LISTENER_OLD_BINARY, built from
// legion-envoy-v70.0.0 or legion-envoy-v82.0.0), the runbook stops this build's listeners, starts
// the floor-only process and waits for its ready line, and then starts the released listener. The
// floor-only process answers the floor from the snapshot it took at its start, so a copy that a
// listener of this build held in custody, whose original it acknowledged, is delivered beside the
// released listener, earliest first and before the first copy's expiry, and the released listener
// relays each replacement once and no original. An inventory-only copy whose original is still
// pending is not delivered on the floor-only process's answer: the delivery is UNKNOWN, publishes
// nothing and binds no permit, the inventory leaves the copy inventory-only, and the released
// listener relays the original exactly once.
// ENVOY_LISTENER_OLD_CLEARS_ATOMIC says whether the released listener's start clears allow_atomic on
// the stream that this build's listener made: true for v82, which rewrites that stream, false for
// v70, which leaves a stream of a newer generation alone. Where it clears it, Dispatch's delivery is
// refused until the runbook step reads the stream's configuration under Dispatch's grant and
// writes it back with allow_atomic set, and then the delivery goes through.
// The rows are the first window, where no listener of this build ever served and an earlier start
// of the released listener made the stream, and the way back after a listener of this build served
// the mailbox; only the second holds copies in custody. With ENVOY_LISTENER_OLD_OPERATOR_MADE set
// true, the topology Job's table is applied first and each released listener that serves starts
// with ENVOY_STREAMS_OPERATOR_MADE=1. Without ENVOY_LISTENER_OLD_BINARY the test skips.
func TestTheWayBackLeavesInventoryOnlyMailToTheReleasedListenerAndDeliversHeldMailOnce(t *testing.T) {
	old := os.Getenv("ENVOY_LISTENER_OLD_BINARY")
	if old == "" {
		t.Skip("ENVOY_LISTENER_OLD_BINARY names no released listener to go back to")
	}
	clearsAtomic, err := strconv.ParseBool(os.Getenv("ENVOY_LISTENER_OLD_CLEARS_ATOMIC"))
	require.NoError(t, err, "ENVOY_LISTENER_OLD_CLEARS_ATOMIC must say whether %s clears allow_atomic", old)
	released := waybackReleasedEnv(t)
	for _, row := range []struct {
		name    string
		tServed bool
	}{
		{name: "first window with no listener of this build", tServed: false},
		{name: "after a listener of this build served the mailbox", tServed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := startWaybackRig(t)
			if len(released) > 0 {
				rig.applyTopology(t)
			}
			var held []uint64
			if row.tServed {
				current := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build")
				mpWaitActive(t, current, 30*time.Second)
				rig.enableAtomicPublish(t)
				current.registerNATS(t, nil, waybackSession)
				rig.requireTaken(t, rig.publishPlain(t, "this-build"))
				held = []uint64{rig.plantAside(t, "ACME-74"), rig.plantAside(t, "ACME-75")}
				for _, seq := range held {
					rig.requireHeld(t, seq)
				}
				rig.requireTaken(t, held[len(held)-1])
				current.Terminate(t)
				current.WaitExit(t, "SIGTERM")
			} else {
				history := mpStartPod(t, old, rig.server.AdminURL, "pod-released-history")
				mpWaitActive(t, history, 30*time.Second)
				rig.enableAtomicPublish(t)
				history.Terminate(t)
				history.WaitExit(t, "SIGTERM")
			}
			stopped := time.Now()
			rig.startFloorOnly(t)
			snapshotted := time.Since(stopped)

			seen := rig.relayed.count()
			copySeq := rig.plantAside(t, "ACME-71")
			report := rig.inventory(t)
			rig.requireCustodyRow(t, report.StreamID, copySeq)
			last := rig.lastSeq(t)
			var copyReplacement uint64
			result, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(report.StreamID, copySeq))
			t.Logf("WAYBACK-GUARD the delivery of the inventory-only copy %d beside the floor-only process gave %+v, %v", copySeq, result, err)
			if err == nil {
				copyReplacement = result.Sequence
			}
			assert.ErrorIs(t, err, dispatchstore.ErrHistoricalDispatchMailUnknown, "the floor-only process's answer must leave an inventory-only delivery UNKNOWN")
			assert.Equal(t, last, rig.lastSeq(t), "an UNKNOWN delivery must publish nothing")
			assert.False(t, rig.bound(t, report.StreamID, copySeq), "an UNKNOWN delivery must bind no permit")

			started := time.Now()
			previous := mpStartPod(t, old, rig.server.AdminURL, "pod-released", released...)
			mpWaitActive(t, previous, 30*time.Second)
			ready := time.Since(started)
			t.Logf("WAYBACK-GAP %d held copies: the floor-only process was ready %s after the last listener of this build stopped, the released listener %s after its start; the mailbox went %s without a listener",
				len(held), snapshotted, ready, snapshotted+ready)
			var replacements []uint64
			if row.tServed {
				rig.requireAtomicAfterReleasedStart(t, clearsAtomic, held[0])
				replacements = rig.deliverHeld(t, held)
			} else if clearsAtomic {
				rig.setAtomicAgain(t)
			}
			previous.registerNATS(t, nil, waybackSession)
			plain := rig.publishPlain(t, "released")
			rig.requireTaken(t, plain)
			relayedByPrevious := rig.relayed.since(seen)
			t.Logf("WAYBACK-HELD the released listener relayed %v for the inventory-only copy %d, the held copies %v and the message %d", relayedByPrevious, copySeq, held, plain)
			if copyReplacement != 0 && slices.Contains(relayedByPrevious, copySeq) && slices.Contains(relayedByPrevious, copyReplacement) {
				t.Errorf("the released listener relayed the inventory-only copy %d and its replacement %d: the session got the message twice", copySeq, copyReplacement)
			}
			require.Equal(t, append(append([]uint64{copySeq}, replacements...), plain), relayedByPrevious,
				"the released listener must relay the inventory-only original once, each replacement of a held copy once and no original, then the later message")
			previous.Terminate(t)
			previous.WaitExit(t, "SIGTERM")
		})
	}
}

// A copy that this build's listener held in custody reaches the session once on the way back to a
// released listener, through its replacement or through its original and never both, also when the
// listener never acknowledged the original: Dispatch committed the hold, the answer was lost, and the
// listener stopped before a retry. Dispatch delivers a held copy only while the mailbox floor shows
// the original settled, so the delivery at the forward step, while this build's listener still
// serves the mailbox, or at the way back, beside the released listener, is UNKNOWN. The floor-only
// process answers from the snapshot it took before the released listener started, so the delivery
// stays UNKNOWN after the released listener relayed the original and acknowledged it.
// ENVOY_LISTENER_OLD_BINARY and ENVOY_LISTENER_OLD_CLEARS_ATOMIC are read as
// TestTheWayBackLeavesInventoryOnlyMailToTheReleasedListenerAndDeliversHeldMailOnce reads them.
func TestAHeldCopyWhoseOriginalIsStillPendingReachesTheSessionOnceOnTheWayBack(t *testing.T) {
	old := os.Getenv("ENVOY_LISTENER_OLD_BINARY")
	if old == "" {
		t.Skip("ENVOY_LISTENER_OLD_BINARY names no released listener to go back to")
	}
	clearsAtomic, err := strconv.ParseBool(os.Getenv("ENVOY_LISTENER_OLD_CLEARS_ATOMIC"))
	require.NoError(t, err, "ENVOY_LISTENER_OLD_CLEARS_ATOMIC must say whether %s clears allow_atomic", old)
	released := waybackReleasedEnv(t)
	for _, row := range []struct {
		name    string
		forward bool
	}{
		{name: "replacement at the way back", forward: false},
		{name: "replacement at the forward step", forward: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := startWaybackRig(t)
			if len(released) > 0 {
				rig.applyTopology(t)
			}
			current := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build")
			mpWaitActive(t, current, 30*time.Second)
			rig.enableAtomicPublish(t)
			current.registerNATS(t, nil, waybackSession)
			rig.requireTaken(t, rig.publishPlain(t, "this-build"))
			seen := rig.relayed.count()
			rig.losing.Store(true)
			held := rig.plantAside(t, "ACME-76")
			rig.requireHeld(t, held)
			require.Less(t, rig.floor(t).AckFloor.Stream, held, "the original must still be pending after the lost custody answer")
			streamID := rig.custodyStream(t, held)
			var replacement []uint64
			deliver := func() {
				result, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(streamID, held))
				t.Logf("WAYBACK-PENDING the delivery of the held copy %d, whose original is pending, gave %+v, %v", held, result, err)
				if err == nil {
					replacement = append(replacement, result.Sequence)
				}
			}
			if row.forward {
				deliver()
			}
			current.Terminate(t)
			current.WaitExit(t, "SIGTERM")
			rig.startFloorOnly(t)
			previous := mpStartPod(t, old, rig.server.AdminURL, "pod-released", released...)
			mpWaitActive(t, previous, 30*time.Second)
			if clearsAtomic {
				rig.setAtomicAgain(t)
			}
			require.True(t, rig.atomicFlag(t), "%s must hold allow_atomic before the way back delivers", bus.Stream)
			if !row.forward {
				deliver()
			}
			previous.registerNATS(t, nil, waybackSession)
			rig.requireTaken(t, rig.lastSessionSeq(t))
			deliver()
			rig.requireTaken(t, rig.lastSessionSeq(t))
			var reached []uint64
			for _, seq := range rig.relayed.since(seen) {
				if (seq == held || slices.Contains(replacement, seq)) && !slices.Contains(reached, seq) {
					reached = append(reached, seq)
				}
			}
			t.Logf("WAYBACK-PENDING the session got %v for the held copy %d and its replacement %v", reached, held, replacement)
			switch {
			case len(reached) > 1:
				t.Errorf("the session got the held copy %d and its replacement %v: the session got the message twice", held, replacement)
			case len(reached) == 0:
				t.Errorf("the session got neither the held copy %d nor a replacement: the message was lost", held)
			}
			previous.Terminate(t)
			previous.WaitExit(t, "SIGTERM")
		})
	}
}

// An inventory-only copy that Dispatch replaced at the forward step, while this build's listener
// showed its original pending for an offline session, reaches the session once on the way back:
// this build's listener stopped before the session came back, so it never dropped the original,
// and the released listener must not relay both the original and the replacement.
// ENVOY_LISTENER_OLD_BINARY and ENVOY_LISTENER_OLD_CLEARS_ATOMIC are read as
// TestTheWayBackLeavesInventoryOnlyMailToTheReleasedListenerAndDeliversHeldMailOnce reads them.
func TestAnInventoryOnlyCopyReplacedAtTheForwardStepReachesTheSessionOnceOnTheWayBack(t *testing.T) {
	old := os.Getenv("ENVOY_LISTENER_OLD_BINARY")
	if old == "" {
		t.Skip("ENVOY_LISTENER_OLD_BINARY names no released listener to go back to")
	}
	clearsAtomic, err := strconv.ParseBool(os.Getenv("ENVOY_LISTENER_OLD_CLEARS_ATOMIC"))
	require.NoError(t, err, "ENVOY_LISTENER_OLD_CLEARS_ATOMIC must say whether %s clears allow_atomic", old)
	released := waybackReleasedEnv(t)
	rig := startWaybackRig(t)
	if len(released) > 0 {
		rig.applyTopology(t)
	}
	first := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build")
	mpWaitActive(t, first, 30*time.Second)
	rig.enableAtomicPublish(t)
	first.registerNATS(t, nil, waybackSession)
	rig.requireTaken(t, rig.publishPlain(t, "this-build"))
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	seen := rig.relayed.count()
	original := rig.plantAside(t, "ACME-77")
	report := rig.inventory(t)
	rig.requireCustodyRow(t, report.StreamID, original)
	forward := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build-forward")
	mpWaitActive(t, forward, 30*time.Second)
	rig.requireCustodyRow(t, report.StreamID, original)
	require.Less(t, rig.floor(t).AckFloor.Stream, original, "the original must be pending while the session is offline")
	result, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(report.StreamID, original))
	t.Logf("WAYBACK-STEP7 the forward delivery of the inventory-only copy %d, whose original is pending, gave %+v, %v", original, result, err)
	var replacement uint64
	if err == nil {
		replacement = result.Sequence
	}
	forward.Terminate(t)
	forward.WaitExit(t, "SIGTERM")
	rig.startFloorOnly(t)
	previous := mpStartPod(t, old, rig.server.AdminURL, "pod-released", released...)
	mpWaitActive(t, previous, 30*time.Second)
	if clearsAtomic {
		rig.setAtomicAgain(t)
	}
	previous.registerNATS(t, nil, waybackSession)
	plain := rig.publishPlain(t, "released")
	rig.requireTaken(t, plain)
	var reached []uint64
	for _, seq := range rig.relayed.since(seen) {
		if (seq == original || seq == replacement) && !slices.Contains(reached, seq) {
			reached = append(reached, seq)
		}
	}
	t.Logf("WAYBACK-STEP7 the session got %v for the inventory-only copy %d and its replacement %d", reached, original, replacement)
	switch {
	case len(reached) > 1:
		t.Errorf("the released listener relayed the inventory-only copy %d and its replacement %d: the session got the message twice", original, replacement)
	case len(reached) == 0:
		t.Errorf("the session got neither the inventory-only copy %d nor a replacement: the message was lost", original)
	}
	previous.Terminate(t)
	previous.WaitExit(t, "SIGTERM")
}

func waybackReleasedEnv(t *testing.T) []string {
	t.Helper()
	value := os.Getenv("ENVOY_LISTENER_OLD_OPERATOR_MADE")
	if value == "" {
		return nil
	}
	operatorMade, err := strconv.ParseBool(value)
	require.NoError(t, err, "ENVOY_LISTENER_OLD_OPERATOR_MADE must be a boolean")
	if !operatorMade {
		return nil
	}
	return []string{bus.StreamsOperatorMadeEnvVar + "=1"}
}

func (rig *waybackRig) applyTopology(t *testing.T) {
	t.Helper()
	declared := topology.Declared()
	for i := range declared {
		if declared[i].Stream != nil {
			stream := *declared[i].Stream
			stream.Replicas = 1
			declared[i].Stream = &stream
		}
		if declared[i].Bucket != nil {
			bucket := *declared[i].Bucket
			bucket.Replicas = 1
			declared[i].Bucket = &bucket
		}
		if declared[i].Object != nil {
			object := *declared[i].Object
			object.Replicas = 1
			declared[i].Object = &object
		}
	}
	conn := testnats.Connect(t, rig.server.AdminURL)
	t.Cleanup(conn.Close)
	changes, err := reconcile.Apply(testwait.Context(t), conn, declared)
	require.NoError(t, err, "apply the topology Job's table")
	t.Logf("WAYBACK-TOPOLOGY the topology Job's table made %d changes", len(changes))
}

func (rig *waybackRig) startFloorOnly(t *testing.T) {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), rig.plain, historicalMailFloorCommand)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"NATS_URLS=" + rig.server.URL(), "NATS_NKEY_SEED=" + rig.seed, "ENVOY_MACHINE_ID=" + mpMachine}
	process := cmdtest.Start(t, "the floor-only process", cmd)
	output := testwait.Until(t, "the floor-only process's ready line", func() (string, bool) {
		select {
		case <-process.Exited:
			return process.Output.String(), true
		default:
		}
		return process.Output.String(), strings.Contains(process.Output.String(), historicalMailFloorReady)
	})
	require.Contains(t, output, historicalMailFloorReady, "the floor-only process exited before its ready line")
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, "historical mailbox floor snapshot") {
			t.Logf("WAYBACK-SNAPSHOT %s", line)
		}
	}
}

func startWaybackRig(t *testing.T) *waybackRig {
	t.Helper()
	listenerSeed, listenerPublic := testnats.User(t)
	dispatchSeed, dispatchPublic := testnats.User(t)
	asUser := func(key string, grant natsgrant.Permissions) testnats.GrantedUser {
		return testnats.GrantedUser{Public: key, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	server := testnats.StartGranted(t,
		asUser(listenerPublic, natsgrant.Listener(mpMachine, storeWords)),
		asUser(dispatchPublic, natsgrant.Dispatch(mpMachine, storeWords)),
	)
	bustest.ProvisionURL(t, server.AdminURL, 1)
	mpSeeds.Store(server.AdminURL, listenerSeed)
	t.Cleanup(func() { mpSeeds.Delete(server.AdminURL) })
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	relayed := &waybackRelays{}
	_, err = admin.Subscribe(bus.DeliverSubject(waybackSession), func(msg *nats.Msg) {
		if seq, err := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64); err == nil {
			relayed.mu.Lock()
			relayed.seqs = append(relayed.seqs, seq)
			relayed.mu.Unlock()
		}
		for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
			_ = admin.Publish(msg.Reply, []byte(word))
		}
		_ = admin.Flush()
	})
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	db := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(db.Pool)
	dispatch := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))...)
	rig := &waybackRig{
		server: server, seed: listenerSeed, js: js,
		publisher: bustest.Client(t, server.AdminURL, answeredClient(t, bus.WithEnvironment(testnats.SeedOnly("")))...),
		dispatch:  dispatch, db: db, gate: gate, plain: cmdtest.Build(t, "envoy-listener"), relayed: relayed,
	}
	authority := controllerDeliveryAuthority(dispatch, gate)
	serveControllerDeliveryAnswers(t, dispatch, func(ctx context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		answer := authority(ctx, operation, data)
		if operation == bus.ControllerHistoricalMailOperation && rig.losing.Load() {
			return bus.ControllerDeliveryAnswer{Error: "the fixture lost Dispatch's custody answer"}
		}
		return answer
	})
	return rig
}

func (rig *waybackRig) enableAtomicPublish(t *testing.T) {
	t.Helper()
	stream, err := rig.js.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, info.Config.Metadata[bus.StreamIDMetadataKey], "the listener made %s with no stream identity", bus.Stream)
	info.Config.AllowAtomicPublish = true
	_, err = rig.js.UpdateStream(t.Context(), info.Config)
	require.NoError(t, err)
}

func (rig *waybackRig) requireAtomicAfterReleasedStart(t *testing.T, clears bool, held uint64) {
	t.Helper()
	if !clears {
		require.True(t, rig.atomicFlag(t), "%s lost allow_atomic after the released listener started on the stream this build's listener served", bus.Stream)
		return
	}
	require.False(t, rig.atomicFlag(t), "the released listener's start left allow_atomic on %s, so this row does not show the case it names", bus.Stream)
	newest := rig.lastSessionSeq(t)
	_, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(rig.custodyStream(t, held), held))
	require.Error(t, err, "a delivery must be refused while %s has no allow_atomic", bus.Stream)
	t.Logf("WAYBACK-ATOMIC the delivery of %d without allow_atomic was refused: %v", held, err)
	require.Equal(t, newest, rig.lastSessionSeq(t), "a refused delivery must put nothing in the mailbox")
	rig.setAtomicAgain(t)
	require.True(t, rig.atomicFlag(t), "the runbook step must set allow_atomic on %s again", bus.Stream)
}

func (rig *waybackRig) streamConfig(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	reply, err := rig.dispatch.Connection().RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+bus.Stream, nil)
	require.NoError(t, err)
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
		Error  *nats.APIError             `json:"error"`
	}
	require.NoError(t, json.Unmarshal(reply.Data, &info), "%s", reply.Data)
	require.Nil(t, info.Error, "read %s under Dispatch's grant", bus.Stream)
	require.NotEmpty(t, info.Config, "%s", reply.Data)
	return info.Config
}

func (rig *waybackRig) atomicFlag(t *testing.T) bool {
	t.Helper()
	return string(rig.streamConfig(t)["allow_atomic"]) == "true"
}

func (rig *waybackRig) setAtomicAgain(t *testing.T) {
	t.Helper()
	config := rig.streamConfig(t)
	config["allow_atomic"] = json.RawMessage("true")
	body, err := json.Marshal(config)
	require.NoError(t, err)
	reply, err := rig.dispatch.Connection().RequestWithContext(testwait.Context(t), "$JS.API.STREAM.UPDATE."+bus.Stream, body)
	require.NoError(t, err)
	var answer struct {
		Error *nats.APIError `json:"error"`
	}
	require.NoError(t, json.Unmarshal(reply.Data, &answer), "%s", reply.Data)
	require.Nil(t, answer.Error, "set allow_atomic on %s again under Dispatch's grant", bus.Stream)
}

func (rig *waybackRig) deliverHeld(t *testing.T, held []uint64) []uint64 {
	t.Helper()
	const keep = 2 * time.Minute
	var stored time.Time
	require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
		select stored_at from historical_dispatch_mail where stream_sequence = $1`, held[0]).Scan(&stored))
	rig.expireAfter(t, keep)
	deadline := stored.Add(keep)
	var replacements []uint64
	for _, seq := range held {
		replacements = append(replacements, rig.requireDelivered(t, rig.custodyStream(t, seq), seq))
		require.True(t, time.Now().Before(deadline), "the held copy %d was delivered after the first copy's expiry at %s", seq, deadline)
	}
	return replacements
}

func (rig *waybackRig) expireAfter(t *testing.T, keep time.Duration) {
	t.Helper()
	stream, err := rig.js.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	info.Config.MaxAge = keep
	info.Config.Duplicates = min(info.Config.Duplicates, keep)
	_, err = rig.js.UpdateStream(t.Context(), info.Config)
	require.NoError(t, err)
}

func (rig *waybackRig) publishPlain(t *testing.T, event string) uint64 {
	t.Helper()
	before := rig.lastSeq(t)
	require.NoError(t, rig.publisher.Publish(contracts.Envelope{
		EventID: "wayback-" + event, Source: "agent", SourceEventID: "wayback-" + event,
		Topic: contracts.LegacyAgentSubject(waybackSession), DedupeKey: "wayback." + event, IssuedAt: contracts.NowMillis(),
		PayloadSummary: "way back message " + event, TraceID: "trace-wayback-" + event,
	}))
	newest := rig.lastSessionSeq(t)
	require.Greater(t, newest, before)
	return newest
}

func (rig *waybackRig) requireTaken(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, "the mailbox's consumer to acknowledge the message the listener relayed", func() (uint64, bool) {
		floor, ok := rig.floorIf(t)
		return floor.AckFloor.Stream, ok && floor.AckFloor.Stream >= seq
	})
}

func (rig *waybackRig) plantAside(t *testing.T, issue string) uint64 {
	t.Helper()
	payload, key := servingDispatchAside(t, waybackSession, issue)
	ack, err := storeServingDispatchSend(t, rig.publisher, contracts.AgentSendEnvelope(waybackSession, key, contracts.Message{
		Source: "dispatch", Text: "Please take this manuscript.", Payload: payload,
	}))
	require.NoError(t, err)
	require.False(t, ack.Duplicate)
	return ack.Sequence
}

func (rig *waybackRig) requireHeld(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("this build's listener to hold the Dispatch copy %d in custody", seq), func() (bool, bool) {
		var held bool
		err := rig.db.Pool.QueryRow(t.Context(), `
			select quarantined_at is not null from historical_dispatch_mail where stream_sequence = $1`, seq).Scan(&held)
		return held, err == nil && held
	})
}

func (rig *waybackRig) custodyStream(t *testing.T, seq uint64) string {
	t.Helper()
	var streamID string
	require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
		select stream_id from historical_dispatch_mail where stream_sequence = $1`, seq).Scan(&streamID))
	return streamID
}

func (rig *waybackRig) inventory(t *testing.T) inventoryFixtureReport {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), rig.plain, "inventory-historical-controller-mail")
	cmd.Env = []string{"NATS_URLS=" + rig.server.URL(), "NATS_NKEY_SEED=" + rig.seed, "ENVOY_MACHINE_ID=" + mpMachine}
	output, err := cmd.Output()
	var stderr []byte
	if exited, ok := err.(*exec.ExitError); ok {
		stderr = exited.Stderr
	}
	require.NoError(t, err, "%s\n%s", output, stderr)
	var report inventoryFixtureReport
	require.NoError(t, json.Unmarshal(output, &report), "%s", output)
	require.Equal(t, "complete", report.Status, "%s", output)
	return report
}

func (rig *waybackRig) requireCustodyRow(t *testing.T, streamID string, seq uint64) {
	t.Helper()
	var pending bool
	require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
		select delivered_sequence is null and quarantined_at is null from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		streamID, seq).Scan(&pending), "the inventory recorded no custody row for sequence %d", seq)
	require.True(t, pending, "the custody row for sequence %d must be inventory-only", seq)
}

func (rig *waybackRig) bound(t *testing.T, streamID string, seq uint64) bool {
	t.Helper()
	var bound bool
	require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
		select permit_id is not null or operator_quarantined_at is not null from historical_dispatch_mail
		where stream_id = $1 and stream_sequence = $2`, streamID, seq).Scan(&bound))
	return bound
}

func (rig *waybackRig) requireDelivered(t *testing.T, streamID string, seq uint64) uint64 {
	t.Helper()
	result, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(streamID, seq))
	require.NoError(t, err)
	require.False(t, result.AlreadyDelivered)
	require.Greater(t, result.Sequence, seq)
	stored, err := rig.publisher.StoredCopyAt(t.Context(), result.Sequence)
	require.NoError(t, err)
	require.Equal(t, contracts.LegacyAgentSubject(waybackSession), stored.Subject)
	var delivered uint64
	require.NoError(t, rig.db.Pool.QueryRow(t.Context(), `
		select delivered_sequence from historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
		streamID, seq).Scan(&delivered))
	require.Equal(t, result.Sequence, delivered)
	last := rig.lastSeq(t)
	again, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(streamID, seq))
	require.NoError(t, err)
	require.True(t, again.AlreadyDelivered)
	require.Equal(t, result.Sequence, again.Sequence)
	require.Equal(t, last, rig.lastSeq(t), "the repeated delivery must publish nothing")
	return result.Sequence
}

func waybackDelivery(streamID string, seq uint64) dispatchstore.HistoricalDispatchMailDelivery {
	return dispatchstore.HistoricalDispatchMailDelivery{
		StreamID: streamID, Sequence: seq, Operator: "wayback-fixture-operator",
		AuthorizationKind: "owner-disposition", AuthorizationRef: "dispatch://ACME-71/comment/5b0f7f0e-52d9-4a55-9d5e-1f0a0c3c6e21",
	}
}

func (rig *waybackRig) lastSeq(t *testing.T) uint64 {
	t.Helper()
	stream, err := rig.js.Stream(t.Context(), bus.Stream)
	require.NoError(t, err)
	info, err := stream.Info(t.Context())
	require.NoError(t, err)
	return info.State.LastSeq
}

func (rig *waybackRig) lastSessionSeq(t *testing.T) uint64 {
	t.Helper()
	stored, err := rig.publisher.LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(waybackSession))
	require.NoError(t, err)
	return stored.Sequence
}

func (rig *waybackRig) floorIf(t *testing.T) (waybackFloor, bool) {
	t.Helper()
	name, ok := bus.SessionConsumerName(waybackSession)
	require.True(t, ok)
	consumer, err := rig.js.Consumer(t.Context(), bus.Stream, name)
	if err != nil {
		return waybackFloor{}, false
	}
	info, err := consumer.Info(t.Context())
	if err != nil {
		return waybackFloor{}, false
	}
	return waybackFloor{Name: info.Name, Created: info.Created, AckFloor: info.AckFloor, Delivered: info.Delivered}, true
}

func (rig *waybackRig) floor(t *testing.T) waybackFloor {
	t.Helper()
	floor, ok := rig.floorIf(t)
	require.True(t, ok, "the mailbox has no consumer named %s", waybackSession)
	return floor
}
