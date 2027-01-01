//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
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

const waybackSettle = 30 * time.Second

const waybackAway = "box-b"

type waybackFloor struct {
	Name       string
	Created    time.Time
	Start      uint64
	AckFloor   jetstream.SequenceInfo
	Delivered  jetstream.SequenceInfo
	AckPending int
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
	mu       sync.Mutex
	seqs     []uint64
	refusing atomic.Bool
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
// legion-envoy-v70.0.0 or legion-envoy-v82.0.0), nothing deletes an original and no floor-only
// process runs. The held copies drain while a listener of this build serves: it relays each
// replacement once and no held original, and the released listener relays neither. A held copy
// whose original this build's listener acknowledged, left with no delivery at the stop, is the
// gate's one held_open row. Each new delivery first asks the listeners' floor queue whether a
// listener of this build serves, and no released listener answers that queue. So beside the released
// listener, the delivery of that held copy and the delivery of an inventory-only copy are UNKNOWN:
// each names the unanswered probe, publishes nothing and binds no permit. The released listener
// relays the inventory-only original exactly once and never the acknowledged held original, and when
// a listener of this build serves again, the held copy is delivered and reaches the session exactly
// once. From the last stop until the inventory-only copy is recorded and its delivery is UNKNOWN,
// the session is registered on another machine, so no listener here relays its mail; then it comes
// back to this machine.
// ENVOY_LISTENER_OLD_CLEARS_ATOMIC says whether the released listener's start clears allow_atomic on
// the stream that this build's listener made: true for v82, which rewrites that stream, false for
// v70, which leaves a stream of a newer generation alone. Where it clears it, the runbook step reads
// the stream's configuration under Dispatch's grant and writes it back with allow_atomic set.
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
			var held, replacements []uint64
			var left uint64
			var leftStream string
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
				drained := rig.relayed.count()
				replacements = rig.deliverHeld(t, held)
				rig.requireTaken(t, replacements[len(replacements)-1])
				relayedByThisBuild := rig.relayed.since(drained)
				t.Logf("WAYBACK-DRAIN this build's listener relayed %v for the held copies %v, replaced by %v", relayedByThisBuild, held, replacements)
				require.Equal(t, replacements, relayedByThisBuild, "the drain must reach the session with each held copy's replacement once and no held original, before the way back")
				left = rig.plantAside(t, "ACME-78")
				rig.requireHeld(t, left)
				rig.requireTaken(t, left)
				leftStream = rig.custodyStream(t, left)
				gate := rig.mailGate(t, time.Time{})
				assert.Equal(t, []uint64{left}, gateSequences(gate.HeldOpen), "the gate must list the held copy that no delivery replaced, and only it, as held_open")
				assert.Empty(t, gate.BoundPresent, "no delivery is bound and open at the stop")
				assert.Empty(t, gate.BoundGone, "no delivery is bound and open at the stop")
				assert.Empty(t, gate.Pending, "this build's listener acknowledged every held original, so the pending read must list none")
				assert.Empty(t, gate.KeptPending, "the mailbox holds no kept mail")
				rig.setSessionMachine(t, waybackAway)
				waybackStop(t, current)
			} else {
				history := mpStartPod(t, old, rig.server.AdminURL, "pod-released-history")
				mpWaitActive(t, history, 30*time.Second)
				rig.enableAtomicPublish(t)
				history.registerNATS(t, nil, waybackSession)
				rig.requireTaken(t, rig.publishPlain(t, "released-history"))
				rig.setSessionMachine(t, waybackAway)
				waybackStop(t, history)
			}
			stopped := time.Now()
			previous := mpStartPod(t, old, rig.server.AdminURL, "pod-released", released...)
			mpWaitActive(t, previous, 30*time.Second)
			t.Logf("WAYBACK-GAP %d held copies drained before the stop: the released listener was ready %s after the last listener of this build stopped", len(held), time.Since(stopped))
			if row.tServed {
				rig.requireAtomicAfterReleasedStart(t, clearsAtomic)
			} else if clearsAtomic {
				rig.setAtomicAgain(t)
			}

			seen := rig.relayed.count()
			if row.tServed {
				rig.deliverWithNoListener(t, leftStream, left)
			}
			copySeq := rig.plantAside(t, "ACME-71")
			report := rig.inventory(t)
			rig.requireCustodyRow(t, report.StreamID, copySeq)
			copyReplacement := rig.deliverWithNoListener(t, report.StreamID, copySeq)
			rig.setSessionMachine(t, mpMachine)
			rig.requireTaken(t, copySeq)

			previous.registerNATS(t, nil, waybackSession)
			plain := rig.publishPlain(t, "released")
			rig.requireTaken(t, plain)
			relayedByPrevious := rig.relayed.since(seen)
			t.Logf("WAYBACK-HELD the released listener relayed %v for the inventory-only copy %d and the message %d", relayedByPrevious, copySeq, plain)
			if copyReplacement != 0 && slices.Contains(relayedByPrevious, copySeq) && slices.Contains(relayedByPrevious, copyReplacement) {
				t.Errorf("the released listener relayed the inventory-only copy %d and its replacement %d: the session got the message twice", copySeq, copyReplacement)
			}
			for _, seq := range append(slices.Clone(held), replacements...) {
				if slices.Contains(relayedByPrevious, seq) {
					t.Errorf("the released listener relayed %d, a held copy or its replacement that the drain already delivered: the session got the message twice", seq)
				}
			}
			require.Equal(t, []uint64{copySeq, plain}, relayedByPrevious,
				"the released listener must relay the inventory-only original once, no held original and no replacement, then the later message")
			waybackStop(t, previous)
			if !row.tServed {
				return
			}

			later := rig.forwardAgain(t, "pod-this-build-later")
			later.registerNATS(t, nil, waybackSession)
			replacement := rig.requireDelivered(t, leftStream, left)
			rig.requireTaken(t, replacement)
			copies := rig.copiesSince(0, left, replacement)
			t.Logf("WAYBACK-LATER a listener of this build serves again: the held copy %d that no delivery replaced was delivered as %d, and the session got %d copies of it", left, replacement, copies)
			assert.Equal(t, 1, copies, "the held copy left at the stop must reach the session exactly once, when a listener of this build serves again")
			waybackStop(t, later)
		})
	}
}

// A held copy whose custody answer this build's listener lost (Dispatch committed the hold, the
// answer was lost, and the original stayed pending) reaches the session as often as the gate
// counts, the residual that R4 accepts. At the forward step, while this build's listener serves, its
// delivery goes through and the listener relays the replacement. When the loss ends before the stop,
// the listener's next delivery of the original reads quarantined_at and drops it: the session gets
// the replacement alone, and the gate's pending read lists nothing. When the loss lasts past the
// stop, the pending read lists the original, and the released listener relays it beside the
// replacement: 2 copies, 1 plus the count. With no delivery at the stop, the gate lists the copy as
// held_open, the delivery beside the released listener is UNKNOWN, and the released listener relays
// the original exactly once; when a listener of this build serves again, the delivery is not
// refused and the session gets the replacement as well, 2 copies.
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
		name     string
		forward  bool
		lossEnds bool
	}{
		{name: "forward step, the loss ends before the stop", forward: true, lossEnds: true},
		{name: "forward step, the loss lasts past the stop", forward: true, lossEnds: false},
		{name: "way back, then a listener of this build serves again", forward: false},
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
			var replacement uint64
			var counted int
			if row.forward {
				replacement = rig.requireDelivered(t, streamID, held)
				rig.requireRelayed(t, replacement)
				if row.lossEnds {
					rig.losing.Store(false)
					rig.requireTaken(t, replacement)
				}
				gate := rig.mailGate(t, time.Time{})
				counted = len(gate.Pending)
				if row.lossEnds {
					assert.Empty(t, gate.Pending, "this build's listener dropped the original by its quarantined_at, so the pending read must list none")
				} else {
					assert.Equal(t, []uint64{held}, gateSequences(gate.Pending), "the original is still pending after the delivery, so the pending read must list it")
				}
				t.Logf("WAYBACK-PENDING at the forward step the delivery of the held copy %d published %d; the session got %v; the gate counts %d", held, replacement, rig.relayed.since(seen), counted)
			} else {
				gate := rig.mailGate(t, time.Time{})
				assert.Equal(t, []uint64{held}, gateSequences(gate.HeldOpen), "the held copy that no delivery replaced must be held_open at the gate")
			}
			waybackStop(t, current)
			previous := rig.goBack(t, old, "pod-released", clearsAtomic, released)
			if !row.forward {
				rig.deliverWithNoListener(t, streamID, held)
			}
			previous.registerNATS(t, nil, waybackSession)
			plain := rig.publishPlain(t, "released")
			rig.requireTaken(t, plain)
			copies := rig.copiesSince(seen, held, replacement)
			t.Logf("WAYBACK-PENDING after the way back the session got %v for the held copy %d and its replacement %d", rig.relayed.since(seen), held, replacement)
			switch {
			case !row.forward:
				assert.Equal(t, 1, copies, "with no delivery at the stop, the released listener must relay the original exactly once")
			case row.lossEnds:
				assert.Equal(t, 1, copies, "when the loss ends before the stop, the session must get the replacement alone")
			default:
				assert.Equal(t, 2, copies, "when the loss lasts past the stop, the released listener must relay the original beside the replacement")
			}
			if row.forward {
				assert.Equal(t, 1+counted, copies, "the copies that reach the session must be 1 plus the gate's pending count")
			}
			waybackStop(t, previous)
			if row.forward {
				return
			}

			rig.losing.Store(false)
			later := rig.forwardAgain(t, "pod-this-build-later")
			later.registerNATS(t, nil, waybackSession)
			replacement = rig.requireDelivered(t, streamID, held)
			rig.requireTaken(t, replacement)
			copies = rig.copiesSince(seen, held, replacement)
			t.Logf("WAYBACK-LATER a listener of this build serves again: the held copy %d was delivered as %d, and the session got %v", held, replacement, rig.relayed.since(seen))
			assert.Equal(t, 2, copies, "the later forward does not refuse the held copy, so the session must get the original from the released listener and the replacement")
			waybackStop(t, later)
		})
	}
}

// An inventory-only copy that Dispatch replaced at the forward step, while this build's listener
// showed its original pending, reaches the session as often as the gate counts, the residual that
// R4 accepts. When the session stays offline through the stop, the gate's pending read lists the
// original, and the released listener relays the original and the replacement: 2 copies, 1 plus the
// count. When the session registers again before the stop, this build's listener drops the original
// by its delivered_sequence, the pending read lists nothing, and the session gets the replacement
// alone. An offline session is registered on another machine, so no listener here relays its mail
// until it comes back to this machine.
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
	for _, row := range []struct {
		name    string
		returns bool
	}{
		{name: "the session stays offline through the stop", returns: false},
		{name: "the session registers again before the stop", returns: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := startWaybackRig(t)
			if len(released) > 0 {
				rig.applyTopology(t)
			}
			first := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build")
			mpWaitActive(t, first, 30*time.Second)
			rig.enableAtomicPublish(t)
			first.registerNATS(t, nil, waybackSession)
			rig.requireTaken(t, rig.publishPlain(t, "this-build"))
			rig.setSessionMachine(t, waybackAway)
			waybackStop(t, first)

			seen := rig.relayed.count()
			original := rig.plantAside(t, "ACME-77")
			report := rig.inventory(t)
			rig.requireCustodyRow(t, report.StreamID, original)
			forward := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build-forward")
			mpWaitActive(t, forward, 30*time.Second)
			rig.requireCustodyRow(t, report.StreamID, original)
			require.Less(t, rig.floor(t).AckFloor.Stream, original, "the original must be pending while the session is offline")
			replacement := rig.requireDelivered(t, report.StreamID, original)
			t.Logf("WAYBACK-STEP7 the forward delivery of the inventory-only copy %d, whose original is pending, published %d", original, replacement)
			if row.returns {
				rig.setSessionMachine(t, mpMachine)
				rig.requireRelayed(t, replacement)
				assert.True(t, rig.settledWithin(t, replacement),
					"this build's listener must drop the original %d by its delivered_sequence, so the mailbox's ack floor passes the replacement %d within %s", original, replacement, waybackSettle)
				forward.registerNATS(t, nil, waybackSession)
			}
			gate := rig.mailGate(t, time.Time{})
			if row.returns {
				assert.Empty(t, gate.Pending, "this build's listener dropped the original, so the pending read must list none")
			} else {
				assert.Equal(t, []uint64{original}, gateSequences(gate.Pending), "the original stays pending for the offline session, so the pending read must list it")
			}
			waybackStop(t, forward)
			previous := rig.goBack(t, old, "pod-released", clearsAtomic, released)
			if !row.returns {
				rig.setSessionMachine(t, mpMachine)
				rig.requireTaken(t, replacement)
			}
			previous.registerNATS(t, nil, waybackSession)
			plain := rig.publishPlain(t, "released")
			rig.requireTaken(t, plain)
			copies := rig.copiesSince(seen, original, replacement)
			t.Logf("WAYBACK-STEP7 the session got %v for the inventory-only copy %d and its replacement %d; the gate counted %d", rig.relayed.since(seen), original, replacement, len(gate.Pending))
			if row.returns {
				assert.Equal(t, 1, copies, "the session that registered before the stop must get the replacement alone")
			} else {
				assert.Equal(t, 2, copies, "the released listener must relay the original and the replacement to the session that stayed offline")
			}
			assert.Equal(t, 1+len(gate.Pending), copies, "the copies that reach the session must be 1 plus the gate's pending count")
			waybackStop(t, previous)
		})
	}
}

// The gate's count of consumers that a released listener made again below a held original, read
// while a listener of this build serves again, can be more than 0. This build's listener
// acknowledges a held original out of order: the session refuses the message before it, so the
// mailbox's ack floor stays below the original. The session's registration ends, so the listener
// records that floor and deletes the consumer. The session comes back on the released listener,
// which makes the consumer again from the recorded floor and relays the original beside its
// replacement. When a listener of this build serves again, the gate read from the last stop lists
// the held copy once as recreated, so the 2 copies are 1 plus the count, and the read from a time
// after the consumer was made lists nothing.
// ENVOY_LISTENER_OLD_BINARY and ENVOY_LISTENER_OLD_CLEARS_ATOMIC are read as
// TestTheWayBackLeavesInventoryOnlyMailToTheReleasedListenerAndDeliversHeldMailOnce reads them.
func TestAConsumerThatAReleasedListenerMakesAgainBelowAHeldOriginalIsCountedWhenThisBuildServesAgain(t *testing.T) {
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
	current := mpStartPod(t, rig.plain, rig.server.AdminURL, "pod-this-build")
	mpWaitActive(t, current, 30*time.Second)
	rig.enableAtomicPublish(t)
	current.registerNATS(t, nil, waybackSession)
	rig.requireTaken(t, rig.publishPlain(t, "this-build"))
	seen := rig.relayed.count()
	rig.relayed.refusing.Store(true)
	refused := rig.publishPlain(t, "refused")
	held := rig.plantAside(t, "ACME-79")
	rig.requireHeld(t, held)
	outOfOrder := testwait.Until(t, fmt.Sprintf("this build's listener to acknowledge the held original %d while the session refuses %d", held, refused), func() (waybackFloor, bool) {
		floor, ok := rig.floorIf(t)
		return floor, ok && floor.AckPending == 1 && floor.AckFloor.Stream < refused
	})
	t.Logf("WAYBACK-RECREATED this build's listener acknowledged the held original %d while %d stays pending: %+v", held, refused, outOfOrder)
	streamID := rig.custodyStream(t, held)
	replacement := rig.requireDelivered(t, streamID, held)
	if answer := current.call(http.MethodDelete, "/v1/sessions/"+waybackSession, ""); answer.status != http.StatusOK {
		t.Fatalf("end %s's registration through this build's listener: %d %s %v", waybackSession, answer.status, answer.body, answer.err)
	}
	testwait.Until(t, "this build's listener to delete the mailbox's consumer when the registration ends", func() (bool, bool) {
		_, ok := rig.floorIf(t)
		return !ok, !ok
	})
	recorded, err := resumeRecordFloor(rig.publisher, waybackSession)
	require.NoError(t, err, "this build's listener must record the mailbox's floor when it deletes the consumer")
	require.Less(t, recorded, held, "the floor recorded at the end of the registration must be below the held original, or no released listener makes the consumer again below it")
	waybackStop(t, current)
	stopped := time.Now()

	previous := rig.goBack(t, old, "pod-released", clearsAtomic, released)
	rig.relayed.refusing.Store(false)
	previous.registerNATS(t, nil, waybackSession)
	rig.requireTaken(t, replacement)
	madeAgain := rig.floor(t)
	after := time.Now()
	copies := rig.copiesSince(seen, held, replacement)
	t.Logf("WAYBACK-RECREATED the released listener made the consumer again (%+v) and relayed %v: %d copies of the held copy %d and its replacement %d", madeAgain, rig.relayed.since(seen), copies, held, replacement)
	require.True(t, madeAgain.Created.After(stopped), "the released listener must make the mailbox's consumer after the last listener of this build stopped")
	require.LessOrEqual(t, madeAgain.Start, held, "the released listener must make the consumer again at or below the held original")
	waybackStop(t, previous)

	later := rig.forwardAgain(t, "pod-this-build-later")
	counted := rig.mailGate(t, stopped)
	assert.Equal(t, []uint64{held}, gateSequences(counted.Recreated), "the gate read from the last stop must count the consumer that the released listener made again below the held original")
	assert.Equal(t, 1+len(counted.Recreated), copies, "the copies of the held copy must be 1 plus the gate's count of consumers made again below it")
	control := rig.mailGate(t, after)
	assert.Empty(t, control.Recreated, "the gate read from a time after the consumer was made must count nothing")
	waybackStop(t, later)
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
		consumers := make([]topology.Consumer, len(declared[i].Consumers))
		copy(consumers, declared[i].Consumers)
		for j := range consumers {
			if consumers[j].Config.Replicas > 1 {
				consumers[j].Config.Replicas = 1
			}
		}
		declared[i].Consumers = consumers
	}
	conn := testnats.Connect(t, rig.server.AdminURL)
	t.Cleanup(conn.Close)
	changes, err := reconcile.Apply(testwait.Context(t), conn, declared)
	require.NoError(t, err, "apply the topology Job's table")
	t.Logf("WAYBACK-TOPOLOGY the topology Job's table made %d changes", len(changes))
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
		if relayed.refusing.Load() {
			_ = admin.Publish(msg.Reply, []byte(bus.RelayReplyNak))
			_ = admin.Flush()
			return
		}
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

func (rig *waybackRig) requireAtomicAfterReleasedStart(t *testing.T, clears bool) {
	t.Helper()
	if !clears {
		require.True(t, rig.atomicFlag(t), "%s lost allow_atomic after the released listener started", bus.Stream)
		return
	}
	require.False(t, rig.atomicFlag(t), "the released listener's start left allow_atomic on %s, so this row does not show the case it names", bus.Stream)
	rig.setAtomicAgain(t)
	require.True(t, rig.atomicFlag(t), "the runbook step must set allow_atomic on %s again", bus.Stream)
}

func (rig *waybackRig) goBack(t *testing.T, old, instance string, clearsAtomic bool, released []string) *mpPod {
	t.Helper()
	previous := mpStartPod(t, old, rig.server.AdminURL, instance, released...)
	mpWaitActive(t, previous, 30*time.Second)
	if clearsAtomic {
		rig.setAtomicAgain(t)
	}
	require.True(t, rig.atomicFlag(t), "%s must hold allow_atomic after the released listener started", bus.Stream)
	return previous
}

func (rig *waybackRig) forwardAgain(t *testing.T, instance string) *mpPod {
	t.Helper()
	current := mpStartPod(t, rig.plain, rig.server.AdminURL, instance)
	mpWaitActive(t, current, 30*time.Second)
	if !rig.atomicFlag(t) {
		rig.setAtomicAgain(t)
	}
	require.True(t, rig.atomicFlag(t), "%s must hold allow_atomic when a listener of this build serves again", bus.Stream)
	return current
}

func waybackStop(t *testing.T, pod *mpPod) {
	t.Helper()
	pod.Terminate(t)
	pod.WaitExit(t, "SIGTERM")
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
	var replacements []uint64
	for _, seq := range held {
		replacements = append(replacements, rig.requireDelivered(t, rig.custodyStream(t, seq), seq))
	}
	return replacements
}

func (rig *waybackRig) deliverWithNoListener(t *testing.T, streamID string, seq uint64) uint64 {
	t.Helper()
	last := rig.lastSeq(t)
	result, err := rig.gate.DeliverHistoricalDispatchMail(t.Context(), rig.dispatch, waybackDelivery(streamID, seq))
	t.Logf("WAYBACK-UNKNOWN the delivery of %d with no listener of this build gave %+v, %v", seq, result, err)
	assert.ErrorIs(t, err, dispatchstore.ErrHistoricalDispatchMailUnknown, "with no listener of this build, the delivery must be UNKNOWN")
	assert.ErrorIs(t, err, dispatchstore.ErrHistoricalMailNoListener, "the UNKNOWN must say that no listener of this build answered the probe")
	assert.ErrorIs(t, err, bus.ErrHistoricalMailFloorUnanswered, "the UNKNOWN must carry the unanswered floor request")
	assert.Equal(t, last, rig.lastSeq(t), "an UNKNOWN delivery must publish nothing")
	assert.False(t, rig.bound(t, streamID, seq), "an UNKNOWN delivery must bind no permit")
	if err != nil {
		return 0
	}
	return result.Sequence
}

func (rig *waybackRig) mailGate(t *testing.T, recreatedSince time.Time) dispatchstore.HistoricalMailGateReport {
	t.Helper()
	report, err := rig.gate.HistoricalMailGate(t.Context(), rig.dispatch, recreatedSince)
	require.NoError(t, err)
	t.Logf("WAYBACK-GATE recreated since %s: %+v", recreatedSince.Format(time.RFC3339Nano), report)
	require.Empty(t, report.Unknown, "the gate must read every row, and an UNKNOWN row is never counted as 0")
	return report
}

func gateSequences(rows []dispatchstore.HistoricalMailGateRow) []uint64 {
	var seqs []uint64
	for _, row := range rows {
		seqs = append(seqs, row.Sequence)
	}
	return seqs
}

func (rig *waybackRig) copiesSince(from int, seqs ...uint64) int {
	copies := 0
	for _, seq := range rig.relayed.since(from) {
		if slices.Contains(seqs, seq) {
			copies++
		}
	}
	return copies
}

func (rig *waybackRig) requireRelayed(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to relay %d to the session", seq), func() (bool, bool) {
		relayed := slices.Contains(rig.relayed.since(0), seq)
		return relayed, relayed
	})
}

func (rig *waybackRig) settledWithin(t *testing.T, seq uint64) bool {
	t.Helper()
	return testwait.Holds(waybackSettle, mpPoll, func() bool {
		floor, ok := rig.floorIf(t)
		return ok && floor.AckFloor.Stream >= seq
	})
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

func (rig *waybackRig) setSessionMachine(t *testing.T, machine string) {
	t.Helper()
	kv, err := rig.js.KeyValue(t.Context(), bus.SessionBucket)
	require.NoError(t, err)
	entry, err := kv.Get(t.Context(), waybackSession)
	require.NoError(t, err, "read %s's registration", waybackSession)
	var record map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(entry.Value(), &record), "%s", entry.Value())
	record["machine_id"], err = json.Marshal(machine)
	require.NoError(t, err)
	value, err := json.Marshal(record)
	require.NoError(t, err)
	_, err = kv.Update(t.Context(), waybackSession, value, entry.Revision())
	require.NoError(t, err, "register %s on %s", waybackSession, machine)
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
	return waybackFloor{
		Name: info.Name, Created: info.Created, Start: info.Config.OptStartSeq,
		AckFloor: info.AckFloor, Delivered: info.Delivered, AckPending: info.NumAckPending,
	}, true
}

func (rig *waybackRig) floor(t *testing.T) waybackFloor {
	t.Helper()
	floor, ok := rig.floorIf(t)
	require.True(t, ok, "the mailbox has no consumer named %s", waybackSession)
	return floor
}
