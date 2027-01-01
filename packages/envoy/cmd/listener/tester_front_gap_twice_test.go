//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const frontGapTwiceSession = "ses_front_gap_twice"

// frontGapRegistration marks the context of the returning registration's request, so that the
// known-session store's leader reads tell the registration's reads from the relay's.
type frontGapRegistration struct{}

// frontGapTwiceRig is G3 of TestEachGapNoticeIsCountedFromTheEvidenceTheListenerHasForDeletesPastTheFloor
// on a listener in the test's process, whose known-session store reads its leader through reads.
type frontGapTwiceRig struct {
	*expiryRig
	reads        *knownLeaderReads
	clock        *stateClock
	met          *metrics.Registry
	standIn      *sessionStandIn
	setup, wrote uint64
}

type frontGapReturn struct {
	answer expiryAnswer
	frame  relayedFrame
	kept   uint64
	gaps   float64
}

func newFrontGapTwiceRig(t *testing.T) *frontGapTwiceRig {
	t.Helper()
	url := expiryURL(t)
	clock := &stateClock{}
	relay := newRelayRigUnownedOnAs(t, relayRigClient(t, url, bus.WithKeepInterval(backgroundReadsHeld)), url, relayPauseFirst, relayPauseMax, nil,
		session.WithSessionTTL(2*session.GoneHorizon), session.WithSessionClock(clock.Now))
	met := countOutcomes(relay)
	reads := &knownLeaderReads{}
	t.Cleanup(reads.disarm)
	// The package's other users of knownLeaderReads open the wrapped store first, which ensures the
	// known-session bucket, and only then the leader handle the wrapped reads go through. The rig's
	// first stream pass reads that leader, so it runs last: expiryRigOn's order, split around the open.
	rig := unwalkedExpiryRigOn(t, relay, session.WithKnownSessionBucketWrap(reads.wrap))
	if _, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("UNKNOWN: the known-session store opened, and its bucket %s is not found for the leader handle the test reads through: %v", bus.KnownSessionBucket, err)
	}
	reads.open(t, url)
	rig.pass(t, 0)
	return &frontGapTwiceRig{expiryRig: rig, reads: reads, clock: clock, met: met}
}

// away is G3's setup and gapAway: the session completes gapCompleted messages, then its entry
// lapses as its heartbeats stop, its relay ends and its consumer stays. Its known-session record
// stays too: that store keeps a record for KnownSessionRetention.
func (r *frontGapTwiceRig) away(t *testing.T) {
	t.Helper()
	r.join(t, frontGapTwiceSession)
	r.standIn = r.attach(t, answerDone)
	for range gapCompleted {
		seq := r.store(t, r.inbox())
		if r.setup == 0 {
			r.setup = seq
		}
		r.wrote = seq
		if frame := frontGapReceive(t, fmt.Sprintf("the frame of the completed message at %d", seq), r.standIn.frames); frame.seq != seq {
			t.Fatalf("UNKNOWN: %s was sent the message at %d, want the one at %d", r.sessionID, frame.seq, seq)
		}
	}
	frontGapStep(t, fmt.Sprintf("%s's consumer to acknowledge everything through %d", r.sessionID, r.wrote), func() (string, bool) {
		info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("floor %d, %d pending ack", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= r.wrote && info.NumAckPending == 0
	})
	r.clock.advance(3 * session.GoneHorizon)
	r.harness.sessions.PruneLapsed()
	frontGapStep(t, r.sessionID+"'s relay to end as its entry lapses", func() (string, bool) {
		r.relays.framesMu.Lock()
		defer r.relays.framesMu.Unlock()
		for record := range r.relays.records {
			if record.sessionID == r.sessionID && !record.ending && !record.ended {
				return "relay " + record.id + " runs", false
			}
		}
		return "", true
	})
	// The registry's clock goes back as TestANewRelayCountsAnEarlierRelaysReceiptApart's does. Left
	// ahead, it would judge the session's next entry lapsed as soon as the registry's watch read it
	// back, by the time the server stored it, and the session's relay would end at once again.
	r.clock.advance(-3 * session.GoneHorizon)
	if _, err := r.consumers.Info(testwait.Context(t), r.sessionID); err != nil {
		t.Fatalf("UNKNOWN: the consumer of %s after its entry lapsed: %v, want it standing", r.sessionID, err)
	}
	if _, state := r.harness.sessions.Lookup(r.sessionID); state == session.Live {
		t.Fatalf("UNKNOWN: %s's entry is live after it lapsed, so its registration could take the unchanged path", r.sessionID)
	}
}

// deletePastTheFloor stores G3's layout: a message owed to the session and a bystander's message,
// which the deletes remove, then a bystander's message that stays. It deletes every sequence from
// the stream's first through the removed bystander's message, the completed messages among them,
// fewer than 50 beyond the consumer's floor, which leaves the floor below the stream's first
// sequence less 1. It returns the removed message owed to the session.
func (r *frontGapTwiceRig) deletePastTheFloor(t *testing.T) uint64 {
	t.Helper()
	removed := r.store(t, r.inbox())
	deleteThrough := r.storeBeside(t)
	r.storeBeside(t)
	from := streamFirstSeq(t, r.harness.client)
	floor := sessionConsumerInfo(t, r.harness.client, r.sessionID).AckFloor.Stream
	if from > r.setup || floor < r.wrote || deleteThrough-floor >= 50 {
		t.Fatalf("UNKNOWN: the deletes from %d through %d must take %s's completed messages from %d and stay fewer than 50 beyond its floor %d", from, deleteThrough, r.sessionID, r.setup, floor)
	}
	for seq := from; seq <= deleteThrough; seq++ {
		if err := r.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("delete the message at %d: %v", seq, err)
		}
	}
	if first := streamFirstSeq(t, r.harness.client); floor+1 >= first {
		t.Fatalf("UNKNOWN: after the deletes %s's consumer reports its floor at %d, not below the stream's first sequence %d less 1", r.sessionID, floor, first)
	}
	return removed
}

// registersAgain registers the session again as G3 does, with no resume point, and stores the message
// owed to it that the relay's first frame carries.
//
// late: the reply of the registration's post-row admission read (leaderHoldsAdmissionWithinBound)
// is held until the relay that registration started has recorded its front-gap report in the
// session's known-session record and sent its first frame; the relay's record reads after that
// frame are held until the registration has answered.
//
// Otherwise the relay's record reads are held until the registration has answered, so the
// registration's record lands before the relay's report, the order G3 sees.
func (r *frontGapTwiceRig) registersAgain(t *testing.T, late bool, removed uint64) frontGapReturn {
	t.Helper()
	front := session.FrontKeyStream(r.streamID(t))
	releaseAdmission, releaseRelay := make(chan struct{}), make(chan struct{})
	answerAdmission, relayReads := sync.OnceFunc(func() { close(releaseAdmission) }), sync.OnceFunc(func() { close(releaseRelay) })
	t.Cleanup(answerAdmission)
	t.Cleanup(relayReads)
	var unlocked, holdRelay, admissionAfterRow atomic.Bool
	var admissionRead atomic.Int64
	admissionHeld, relayHeld := make(chan struct{}, 1), make(chan struct{}, 1)
	r.reads.arm(r.sessionID, func(ctx context.Context, n int) error {
		if ctx.Value(frontGapRegistration{}) != nil {
			if unlocked.Load() && admissionRead.CompareAndSwap(0, int64(n)) {
				admissionAfterRow.Store(readBy("leaderHoldsAdmissionWithinBound"))
			}
			return nil
		}
		if !holdRelay.Load() {
			return nil
		}
		select {
		case relayHeld <- struct{}{}:
		default:
		}
		select {
		case <-releaseRelay:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, func(n int, _ error) {
		if int64(n) != admissionRead.Load() {
			return
		}
		admissionHeld <- struct{}{}
		<-releaseAdmission
	})
	if late {
		r.deps.afterRegistrationUnlock = func(sessionID string) {
			if sessionID == r.sessionID {
				unlocked.Store(true)
			}
		}
	} else {
		holdRelay.Store(true)
	}
	back := frontGapReturn{}
	if _, err := r.consumers.Info(testwait.Context(t), r.sessionID); err != nil {
		t.Fatalf("UNKNOWN: the consumer of %s before it registers again: %v, want it standing", r.sessionID, err)
	}
	gaps := seriesValue(t, r.met, outcomeSeries(outcomeGap))
	sent := seriesValue(t, r.met, outcomeSeries(outcomeSent))
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(r.registration(t, expiryReturn{})))
	request = request.WithContext(context.WithValue(request.Context(), frontGapRegistration{}, true))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		r.mux.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	if late {
		frontGapReceive(t, "the reply of the registration's post-row admission read to be held", admissionHeld)
		if !admissionAfterRow.Load() {
			t.Fatal("UNKNOWN: the registration's leader read held after its unlock is not its post-row admission read (leaderHoldsAdmissionWithinBound)")
		}
		frontGapStep(t, "the relay's front-gap report to land in the record while the admission read's reply is held", func() (string, bool) {
			record, found, err := r.deps.known.Read(testwait.Context(t), r.sessionID)
			if err != nil || !found || record.Expiry == nil {
				return fmt.Sprintf("found %t: %v", found, err), false
			}
			return fmt.Sprintf("%+v", record.Expiry.Reports), slices.ContainsFunc(record.Expiry.Reports, func(report session.ExpiryReport) bool {
				return report.Key.StreamID == front
			})
		})
		holdRelay.Store(true)
		back.kept = r.store(t, r.inbox())
		back.frame = frontGapReceive(t, "the relay's first frame while the admission read's reply is held", r.standIn.frames)
		frontGapReceive(t, "the relay's record read after its first frame to be held", relayHeld)
		select {
		case recorder := <-answered:
			t.Fatalf("UNKNOWN: the registration answered while its admission read's reply was held: %d %s", recorder.Code, recorder.Body)
		default:
		}
		answerAdmission()
		back.answer = expiryAnswerOf(t, frontGapReceive(t, "the registration to answer once its admission read's reply is let through", answered))
		relayReads()
		r.deps.afterRegistrationUnlock = nil
	} else {
		back.answer = expiryAnswerOf(t, frontGapReceive(t, "the registration to answer while the relay's record reads are held", answered))
		holdRelay.Store(false)
		relayReads()
		back.kept = r.store(t, r.inbox())
		back.frame = frontGapReceive(t, "the relay's first frame after the registration answered", r.standIn.frames)
	}
	if back.frame.seq != back.kept {
		t.Errorf("the first frame %s's relay sent after the registration carries the message at %d, want the one at %d (the deletes removed the one at %d)",
			r.sessionID, back.frame.seq, back.kept, removed)
	}
	frontGapStep(t, "the frame's send to be counted", func() (float64, bool) {
		counted := seriesValue(t, r.met, outcomeSeries(outcomeSent)) - sent
		return counted, counted >= 1
	})
	back.gaps = seriesValue(t, r.met, outcomeSeries(outcomeGap)) - gaps
	return back
}

// frontGapStepWait bounds each wait of these tests. A step that has not come by then is UNKNOWN:
// the schedule was not reached, and the run ends well inside its own timeout.
const frontGapStepWait = time.Minute

// frontGapStep waits until ready holds, within frontGapStepWait, and returns what it read.
func frontGapStep[T any](t *testing.T, step string, ready func() (T, bool)) T {
	t.Helper()
	end := time.NewTimer(frontGapStepWait)
	defer end.Stop()
	pace := time.NewTicker(10 * time.Millisecond)
	defer pace.Stop()
	for {
		value, done := ready()
		if done {
			return value
		}
		select {
		case <-end.C:
			t.Fatalf("UNKNOWN: %s did not happen within %s; last read: %+v", step, frontGapStepWait, value)
			return value
		case <-pace.C:
		}
	}
}

// frontGapReceive receives from ch within frontGapStepWait.
func frontGapReceive[T any](t *testing.T, step string, ch <-chan T) T {
	t.Helper()
	end := time.NewTimer(frontGapStepWait)
	defer end.Stop()
	select {
	case value := <-ch:
		return value
	case <-end.C:
		t.Fatalf("UNKNOWN: %s did not happen within %s", step, frontGapStepWait)
	}
	var zero T
	return zero
}

// readBy reports whether the caller runs inside the listener function named.
func readBy(function string) bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, "."+function) {
			return true
		}
		if !more {
			return false
		}
	}
}

// requireFrontGapToldOnce is G3's counting rule: a registration with no resume point is told the
// front gap by its relay's first frame alone, and the two count one gap.
func requireFrontGapToldOnce(t *testing.T, sessionID string, back frontGapReturn) {
	t.Helper()
	framed := back.frame.msg.Header.Get(bus.RelayHeaderGap) == "true"
	if back.answer.gap {
		t.Errorf("the answer to %s's registration carries delivery.gap true, want false: %s", sessionID, back.answer.raw)
	}
	if !framed {
		t.Errorf("the first frame %s's relay sent after the registration carries Envoy-Gap %q, want a gap", sessionID, back.frame.msg.Header.Get(bus.RelayHeaderGap))
	}
	told := 0
	for _, tells := range []bool{back.answer.gap, framed} {
		if tells {
			told++
		}
	}
	if told != 1 {
		t.Errorf("%s was told the relay's front gap %d times, by its registration's answer (delivery.gap %t) and its relay's first frame (Envoy-Gap %t), want once",
			sessionID, told, back.answer.gap, framed)
	}
	if back.gaps != 1 {
		t.Errorf("%s's registration and its first frame counted %g gaps, want 1", sessionID, back.gaps)
	}
}

// TestTesterAReturningSessionIsToldItsRelaysFrontGapOnceWhenItsAdmissionReadAnswersLate is G3 with
// the reply of the registration's post-row admission read held. The relay the registration started
// records its front-gap report in the session's known-session record and sends its first frame
// with the gap, while the registration waits for that reply. The registration's record write then
// writes over that expiry-only write and keeps its report, so expiryOwed, which reads the record's
// cached copy, finds the report owed, and the answer tells the gap the first frame told.
func TestTesterAReturningSessionIsToldItsRelaysFrontGapOnceWhenItsAdmissionReadAnswersLate(t *testing.T) {
	t.Parallel()
	rig := newFrontGapTwiceRig(t)
	rig.away(t)
	removed := rig.deletePastTheFloor(t)
	requireFrontGapToldOnce(t, rig.sessionID, rig.registersAgain(t, true, removed))
}

// TestTesterAReturningSessionIsToldItsRelaysFrontGapOnceWhenItsRecordLandsFirst is the control: the
// same rig, with the admission read answered at once and the relay's record reads held until the
// registration has answered, so the registration's record lands before the relay's report.
func TestTesterAReturningSessionIsToldItsRelaysFrontGapOnceWhenItsRecordLandsFirst(t *testing.T) {
	t.Parallel()
	rig := newFrontGapTwiceRig(t)
	rig.away(t)
	removed := rig.deletePastTheFloor(t)
	requireFrontGapToldOnce(t, rig.sessionID, rig.registersAgain(t, false, removed))
}
