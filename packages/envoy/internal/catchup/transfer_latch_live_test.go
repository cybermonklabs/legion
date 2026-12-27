//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A transfer key whose transition stands at another place than the session's newest move in the
// chain activates nothing and writes no latch back (R2): under an open key naming the move's
// transfer whose transition is at place 8, while the chain holds the move at place 7, the
// registration is refused transfer_pending with its retry, writes nothing, and records a sighting
// that moves neither envoy_catchup_transfer_key_missing_total nor its gauge and logs no error; the
// confirming read raises each by one and logs an error naming the session and both places. An
// activated key at that other place, under a slot record with no latch, is refused the same way.
// The latch is compared with the chain's place, and the key's place matters only where the latch
// does not hold that place: under an activated key at place 6 or at place 8, beside a latch the
// transfer's activation left at the chain's place 7, the registration is ordinary, counts no
// write-back, logs no error and leaves the latch as it was, and its sighting, at the confirming read
// and with no further registration, counts the holding-latch case: the missing-key counter and
// envoy_catchup_transfer_key_latch_place_total rise by one with one error naming both places, and
// the gauge stays 0.
func TestATransferKeyAtAnotherPlaceThanTheChainsActivatesNothing(t *testing.T) {
	for _, state := range []native.TransferState{native.TransferOpen, native.TransferActivated} {
		t.Run(string(state), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			g, reads := startSightings(t, r, 0)
			g.keyState = state
			transferID := id.New()
			g.histories.Set(rigSession, moved(t, transferID))
			key := g.key(state, transferID, "")
			key.Commit.Transition.Place = 8
			g.put(key)
			began := time.Now()
			c, answer := g.register(0, nil)
			g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
			g.missingIs("at the registration under a key at place 8", [3]int64{})
			if n := g.logs.errorsNaming(rigSession); n != 0 {
				t.Errorf("the registration logged %d errors naming the session, want none\n%s", n, g.logs)
			}
			g.counted(reads, began, [3]int64{1, 1, 0}, 0)
			latchIs(t, r, "the registration under a key at another place", rigSession, nil)
		})
	}
	for _, place := range []uint64{6, 8} {
		t.Run(fmt.Sprintf("activated key at place %d under the latch at place 7", place), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			g, reads := startSightings(t, r, 0)
			transferID := id.New()
			g.histories.Set(rigSession, moved(t, transferID))
			open := g.put(g.key(native.TransferOpen, transferID, ""))
			activated, answer := g.register(0, nil)
			g.activation(activated, answer, open)
			latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: 7}
			latchIs(t, r, "the activation", rigSession, latch)
			g.keyState = native.TransferActivated
			key := g.key(native.TransferActivated, transferID, "")
			key.Commit.Transition.Place = place
			g.put(key)
			release := g.holdConfirmingReads()
			began := time.Now()
			c, answer := g.register(1, nil)
			g.ordinary(c, answer)
			g.missingIs(fmt.Sprintf("at the registration under an activated key at place %d beside the latch at 7", place), [3]int64{})
			if n := counter(t, g.a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
				t.Errorf("the registration under an activated key beside a latch at the chain's place counted %d write-backs, want none", n)
			}
			if n := g.logs.errorsNaming(rigSession); n != 0 {
				t.Errorf("the registration logged %d errors naming the session, want none\n%s", n, g.logs)
			}
			latchIs(t, r, "the registration under an activated key at another place", rigSession, latch)
			release()
			g.counted(reads, began, [3]int64{1, 0, 1}, 0, catchup.KeySightingReadFailed)
		})
	}
}

type droppedLatch struct {
	r          *rig
	a          *replica
	g          *gate
	reads      *sightingReads
	logs       *logLines
	hostA      *contextClient
	transferID string
	latch      *listenerwire.CatchupSlotLatch
}

func dropActivationLatch(t *testing.T) droppedLatch {
	t.Helper()
	return dropActivationLatchWith(t, catchup.Hooks{})
}

func dropActivationLatchWith(t *testing.T, hooks catchup.Hooks) droppedLatch {
	t.Helper()
	r := newRig(t, rigConfig{})
	g, reads := startSightingsWith(t, r, 0, replicaConfig{hooks: hooks})
	transferID := id.New()
	history := moved(t, transferID)
	g.histories.Set(rigSession, history)
	d := droppedLatch{r: r, a: g.a, g: g, reads: reads, logs: g.logs, hostA: r.contextOf(1, rigSession, 0), transferID: transferID,
		latch: &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: history.NewestMove.Place}}
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	snapshot := snapshotBucket(t, r)
	activation, _ := d.hostA.admit(d.hostA.registerRequest(betaTopic))
	g.activation(d.hostA, activation, open)
	g.keyState = native.TransferActivated
	g.put(g.key(native.TransferActivated, transferID, ""))
	restoreBucketFrom(t, r, d.hostA, snapshot)
	landSync(t, r)
	latchIs(t, r, "the restore", rigSession, nil)
	if h := r.writer.Head(d.hostA.sid, d.hostA.ctx); h.Value == nil || h.Value.Lost != listenerwire.CatchupLostKept {
		t.Fatalf("the restore left host A's head %+v, want the replaced bucket's with lost %s", h, listenerwire.CatchupLostKept)
	}
	return d
}

func dropActivationLatchWithholdingACommit(t *testing.T) (d droppedLatch, withhold func() <-chan *testnats.Withheld) {
	t.Helper()
	var head atomic.Pointer[string]
	withheld := make(chan *testnats.Withheld, 1)
	d = dropActivationLatchWith(t, catchup.Hooks{BucketSending: func(ctx context.Context, subject string, batch bool) error {
		commit := head.Load()
		if !batch || commit == nil || subject != *commit || !head.CompareAndSwap(commit, nil) {
			return nil
		}
		stream, err := d.r.js.Stream(ctx, catchuptest.ContextRecordsStream)
		if err != nil {
			return err
		}
		withheld <- d.a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, stream.CachedInfo().State.LastSeq+2)
		return nil
	}})
	return d, func() <-chan *testnats.Withheld {
		commit := catchuptest.HeadKey(t, d.hostA.sid, d.hostA.ctx)
		head.Store(&commit)
		return withheld
	}
}

func (d droppedLatch) writtenBackOnce(t *testing.T, what string) {
	t.Helper()
	latchIs(t, d.r, what, rigSession, d.latch)
	if n := counter(t, d.a.service, catchup.TransferLatchWrittenBackSeries); n != 1 {
		t.Errorf("%s: the replica counted %d write-backs, want one", what, n)
	}
	lines := d.logs.naming("ERROR", rigSession)
	if len(lines) != 1 || lines[0]["transfer_id"] != d.latch.Transfer || lines[0]["place"] != float64(d.latch.Place) {
		t.Errorf("%s: the replica logged the errors %v naming the session, want the write-back's one, of %+v", what, lines, d.latch)
	}
}

func (d droppedLatch) wroteNoneBack(t *testing.T, what string) {
	t.Helper()
	latchIs(t, d.r, what, rigSession, nil)
	if n := counter(t, d.a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
		t.Errorf("%s: the replica counted %d write-backs, want none", what, n)
	}
	if n := d.logs.errorsNaming(rigSession); n != 0 {
		t.Errorf("%s: the replica logged %d errors naming the session, want none\n%s", what, n, d.logs)
	}
}

func (d droppedLatch) restoredChallenge(t *testing.T, place uint64) listenerwire.CatchupTailChallenge {
	t.Helper()
	got := flaggedChallenge(t, d.hostA, native.ContextChallengeUnknown)
	if got.SessionTransfer != d.transferID || !at(got.SessionPlace, place) || got.Restored == nil || !*got.Restored {
		raw, _ := json.Marshal(got)
		t.Errorf("host A's flagged challenge after the restore is %s, want session_transfer %s at session_place %d and restored", raw, d.transferID, place)
	}
	return got
}

// The latch write-back's first run, on two hosts of a moved session, A and B. A activates the
// session's transfer T1 on context C0 and T1's key turns activated; then envoy_context_records alone
// is restored to before the activation, its pre-restore sync completed, so the slot record holds no
// latch and C0's head is lost. A's registration of C0 with no acknowledges is answered C0's challenge
// and writes nothing but the session's read fence; A's flagged tail check of C0 answers the restored
// challenge, T1 and its place from the key; neither writes a latch back. A's registration that
// acknowledges it commits, and its batch writes the latch back from the key, counted once in
// envoy_catchup_transfer_latch_written_back_total and logged as one error that names the session, T1
// and its place. B's flagged tail check of C0 then names T1 and its place from the latch, and B's
// registration of C1, which finds the latch, commits with no second count and no second error.
func TestARegistrationAfterARestoreWritesBackTheActivationLatch(t *testing.T) {
	d := dropActivationLatch(t)
	request := d.hostA.registerRequest(betaTopic)
	revision, before := headRevision(t, d.r, d.hostA), d.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	challenged(t, "host A's registration of C0 with no acknowledges after the restore", d.hostA.registerWith(request))
	if now := headRevision(t, d.r, d.hostA); now != revision {
		t.Errorf("host A's registration of C0 with no acknowledges moved its head from %d to %d", revision, now)
	}
	onlyLandingSyncs(t, d.r, "host A's registration of C0 with no acknowledges", before, fenceSubject(t, rigSession))
	d.wroteNoneBack(t, "host A's registration of C0 with no acknowledges")
	challenge := d.restoredChallenge(t, d.latch.Place)
	d.wroteNoneBack(t, "host A's restored challenge")
	admitted(t, "host A's registration of C0 after the restore", d.hostA.registerWith(acknowledging(request, challenge.Challenge)))
	d.writtenBackOnce(t, "host A's registration of C0 after the restore")

	hostB := d.r.contextOf(2, rigSession, 0)
	tail := registeredTail(t, "host B's flagged tail check of C0", requestTail(t, hostB, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
	if tail.Registration.SessionTransfer != d.latch.Transfer || !at(tail.Registration.SessionPlace, d.latch.Place) {
		t.Errorf("host B's flagged tail check of C0 answered session_transfer %q at session_place %s, want the latch %+v", tail.Registration.SessionTransfer, jsonText(t, tail.Registration.SessionPlace), d.latch)
	}
	c1 := d.r.contextOf(2, rigSession, 1)
	ordinary, _ := c1.admit(c1.registerRequest(betaTopic))
	ordinaryRegistration(t, d.r, c1, "host B's registration of C1 beside the latch", ordinary)
	d.writtenBackOnce(t, "host B's registration of C1 beside the latch")
}

// The latch write-back's third run: host A's acknowledged registration of its context after the
// restore sends the batch that writes the latch back, the bucket's stream stores it, and A's
// replica's pinned connection ends before the stream's answer reaches it. The registration answers
// unavailable, the slot record holds T1's latch, and the write-back is counted once with one error.
// Once the connection may be dialled again, A's registration sent again finds its change registered
// and the latch written: the slot record keeps its revision, and nothing more is counted or logged.
func TestLatchWriteBackThirdRunAnEndedConnectionCountsOnce(t *testing.T) {
	d, withhold := dropActivationLatchWithholdingACommit(t)
	request := acknowledging(d.hostA.registerRequest(betaTopic), d.restoredChallenge(t, d.latch.Place).Challenge)
	withheld := withhold()
	answers := askContextAsync[listenerwire.CatchupRegisterResult](d.hostA, listenerwire.CatchupVerbRegister, encode(t, request))
	commit := testwait.Receive(t, "host A's registration to send its commit batch", withheld)
	t.Cleanup(commit.Release)
	testwait.Receive(t, "the stream's answer to the commit batch", commit.Held())
	d.a.pinned.Cut()
	ended := testwait.Receive(t, "the answer to host A's registration once its pinned connection ended", answers)
	if ended.err != nil || ended.answer.Refusal == nil || ended.answer.Refusal.Refused != native.ContextRefusalUnavailable {
		raw, _ := json.Marshal(ended.answer)
		t.Fatalf("host A's registration whose pinned connection ended with its commit in flight was answered %s (%v), want unavailable", raw, ended.err)
	}
	d.writtenBackOnce(t, "the commit whose connection ended")
	_, landed := slotRecord(t, d.r, rigSession)
	d.a.pinned.Restore()
	testwait.Until(t, "host A's registration sent again once its pinned connection may be dialled", func() (string, bool) {
		again, _ := d.hostA.admit(retryOf(request))
		raw, _ := json.Marshal(again)
		return string(raw), again.Result != nil
	})
	if _, revision := slotRecord(t, d.r, rigSession); revision != landed {
		t.Errorf("host A's registration sent again wrote the slot record at %d, want it as the commit whose connection ended left it at %d", revision, landed)
	}
	d.writtenBackOnce(t, "host A's registration sent again")
}

// The latch write-back's sixth run: a write-back whose commit's answer is lost on a live connection
// is counted too. Host A's acknowledged registration of its context after the restore has the
// acknowledgement of its commit batch, which writes the latch back, withheld on its replica's pinned
// connection past the attempt's wait, while the connection stays up, so the batch answers
// bus.ErrUnacknowledged. The registration's next attempt finds its change registered and sends no
// batch, and the registration is admitted: the pinned client is the one before, the slot record
// holds T1's latch, the counter reads 1 and one error names the session, T1 and its place.
func TestALatchWriteBackWhoseCommitAnswerIsLostIsCounted(t *testing.T) {
	d, withhold := dropActivationLatchWithholdingACommit(t)
	request := acknowledging(d.hostA.registerRequest(betaTopic), d.restoredChallenge(t, d.latch.Place).Challenge)
	pinned := catchup.PinnedClientForTest(d.a.service)
	withheld := withhold()
	admitted(t, "host A's registration whose commit answer was dropped", d.hostA.registerWith(request))
	if now := catchup.PinnedClientForTest(d.a.service); now != pinned || !now.Connected() {
		t.Fatal("the replica's pinned connection ended while the commit's answer was withheld, so the answer was not lost on a live connection")
	}
	dropped := testwait.Receive(t, "host A's registration to send its commit batch", withheld)
	t.Cleanup(dropped.Release)
	select {
	case <-dropped.Held():
	default:
		t.Fatal("the acknowledgement of the commit batch was not held back, so nothing was dropped")
	}
	d.writtenBackOnce(t, "host A's registration whose commit answer was dropped")
}

// A write-back batch that the server refuses counts no write-back, though the read again after it
// fails (R2: "each write-back batch that catch-up attempts adds one unless an answer of the server
// refuses it"): in the R2 schedule, host A's acknowledged registration after the restore has its
// commit batch, which would write the latch back, refused busy at its send, and its pinned
// connection is cut there, so its read of the head again after the busy wait fails. The
// registration answers unavailable, the counter reads 0, no error names the session and the slot
// record holds no latch. Once the connection may be dialled again, the registration sent again
// writes the latch back, counted once with one error.
func TestALatchWriteBackRefusedBusyIsNotCountedWhenItsReadAgainFails(t *testing.T) {
	var watched atomic.Pointer[string]
	var cut atomic.Pointer[func()]
	var refused atomic.Int64
	d := dropActivationLatchWith(t, catchup.Hooks{BucketSending: func(_ context.Context, subject string, batch bool) error {
		if head := watched.Load(); !batch || head == nil || subject != *head || refused.Add(1) != 1 {
			return nil
		}
		(*cut.Load())()
		return bus.ErrBatchBusy
	}})
	cutPinned := d.a.pinned.Cut
	cut.Store(&cutPinned)
	request := d.hostA.registerRequest(betaTopic)
	first := d.hostA.registerWith(request)
	if first.Challenge == nil {
		raw, _ := json.Marshal(first)
		t.Fatalf("host A's first registration after the restore was answered %s, want the lost head's challenge", raw)
	}
	request = acknowledging(request, first.Challenge.Challenge)
	head := catchuptest.HeadKey(t, d.hostA.sid, d.hostA.ctx)
	watched.Store(&head)
	if answer := d.hostA.registerWith(request); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
		raw, _ := json.Marshal(answer)
		t.Fatalf("host A's registration whose write-back batch was refused busy was answered %s, want unavailable", raw)
	}
	if refused.Load() == 0 {
		t.Fatal("host A's registration sent no commit batch, so none was refused")
	}
	d.wroteNoneBack(t, "host A's registration whose write-back batch was refused busy")
	d.a.pinned.Restore()
	var again registrationReply
	testwait.Until(t, "host A's registration once its pinned connection may be dialled", func() (string, bool) {
		again, _ = d.hostA.admit(retryOf(request))
		raw, _ := json.Marshal(again)
		return string(raw), again.Result != nil
	})
	d.writtenBackOnce(t, "host A's registration sent again")
}

// A write-back batch that no stream answers counts no write-back (R2: "each write-back batch that
// catch-up attempts adds one unless an answer of the server refuses it"), since the server answers
// that no stream captures its subject and nothing was stored: in the R2 schedule, host A's
// acknowledged registration after the restore has its first commit batch, which would write the
// latch back, answered so, and sends it again within the request. The second batch is stored: the
// registration is admitted, and the write-back is counted once with one error.
func TestALatchWriteBackNoStreamAnswersIsNotCounted(t *testing.T) {
	var watched atomic.Pointer[string]
	var sends atomic.Int64
	d := dropActivationLatchWith(t, catchup.Hooks{BucketSending: func(_ context.Context, subject string, batch bool) error {
		if head := watched.Load(); !batch || head == nil || subject != *head || sends.Add(1) != 1 {
			return nil
		}
		return fmt.Errorf("%w: %w", bus.ErrNoStreamResponder, natsgo.ErrNoResponders)
	}})
	request := acknowledging(d.hostA.registerRequest(betaTopic), d.restoredChallenge(t, d.latch.Place).Challenge)
	head := catchuptest.HeadKey(t, d.hostA.sid, d.hostA.ctx)
	watched.Store(&head)
	admitted(t, "host A's registration whose first write-back batch no stream answered", d.hostA.registerWith(request))
	if n := sends.Load(); n != 2 {
		t.Fatalf("host A's registration sent %d commit batches, want the one no stream answered and one stored", n)
	}
	d.writtenBackOnce(t, "host A's registration whose first write-back batch no stream answered")
}

// The latch write-back's second run: after the R2 restore, which dropped the latch and marked host
// A's context lost, the test writes T1's key activated with its transition at place 8, while the
// chain holds T1's move at 7. Host A's registration of its context, with no acknowledges, answers
// transfer_pending, since the transfer gate refuses it before classifying, and records a missing-key
// sighting. A's flagged tail check of the context, which reads no chain, answers its restored
// challenge, T1 at the key's place 8. A's registration that acknowledges that challenge answers
// transfer_pending too, and records nothing, the session's sighting being held. Neither writes a
// latch, neither moves the missing-key counter or its gauge nor logs an error, and no write-back is
// counted; the confirming read raises the counter and the gauge by one, with one error log that
// names both places.
func TestLatchWriteBackSecondRunAKeyAtAnotherPlaceRefusesTheRestoredContextsRegistrations(t *testing.T) {
	d := dropActivationLatch(t)
	key := d.g.key(native.TransferActivated, d.transferID, "")
	key.Commit.Transition.Place = 8
	d.g.put(key)
	began := time.Now()
	request := d.hostA.registerRequest(betaTopic)
	refused := d.hostA.registerWith(request)
	if refused.Refusal == nil || refused.Refusal.Refused != string(listenerwire.CatchupRefusalTransferPending) {
		raw, _ := json.Marshal(refused)
		t.Fatalf("host A's registration with no acknowledges under a key at place 8 was answered %s, want transfer_pending", raw)
	}
	acknowledged := d.hostA.registerWith(acknowledging(request, d.restoredChallenge(t, 8).Challenge))
	if acknowledged.Refusal == nil || acknowledged.Refusal.Refused != string(listenerwire.CatchupRefusalTransferPending) {
		raw, _ := json.Marshal(acknowledged)
		t.Errorf("host A's registration acknowledging the challenge under a key at place 8 was answered %s, want transfer_pending", raw)
	}
	latchIs(t, d.r, "the registrations under a key at another place after the restore", rigSession, nil)
	d.g.missingIs("at the two registrations under a key at place 8", [3]int64{})
	if n := d.logs.errorsNaming(rigSession); n != 0 {
		t.Errorf("the two registrations logged %d errors naming the session, want none\n%s", n, d.logs)
	}
	d.g.counted(d.reads, began, [3]int64{1, 1, 0}, 0)
	if n := counter(t, d.a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
		t.Errorf("the registrations under a key at another place counted %d write-backs, want none", n)
	}
}

// The latch write-back's fourth run, with no restore: the session's latch names T1 at T1's place, 7,
// and host A's context is registered under it. The test writes T1's key activated with its
// transition at place 6. Host A's registration of its context is ordinary: the latch holds the
// chain's place, so the registration writes nothing back, counts no write-back, logs no error, and
// the latch stays at T1's place; its sighting's confirming read counts the holding-latch case, a
// rise of one in the missing-key counter and in envoy_catchup_transfer_key_latch_place_total with
// one error that names both places, and the gauge stays 0.
func TestLatchWriteBackFourthRunARegisteredContextBesideTheLatchIsOrdinaryUnderAKeyAtAnotherPlace(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	transferID := id.New()
	g.histories.Set(rigSession, moved(t, transferID))
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	c, answer := g.register(0, nil)
	g.activation(c, answer, open)
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: 7}
	latchIs(t, r, "the activation", rigSession, latch)
	g.keyState = native.TransferActivated
	key := g.key(native.TransferActivated, transferID, "")
	key.Commit.Transition.Place = 6
	g.put(key)
	release := g.holdConfirmingReads()
	began := time.Now()
	again, answer := g.register(0, nil)
	g.ordinary(again, answer)
	g.missingIs("at host A's registration under an activated key at place 6 beside the latch at 7", [3]int64{})
	if n := counter(t, g.a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
		t.Errorf("host A's registration beside a latch that holds counted %d write-backs, want none", n)
	}
	if n := g.logs.errorsNaming(rigSession); n != 0 {
		t.Errorf("host A's registration logged %d errors naming the session, want none\n%s", n, g.logs)
	}
	latchIs(t, r, "host A's registration under a key at another place", rigSession, latch)
	release()
	g.counted(reads, began, [3]int64{1, 0, 1}, 0, catchup.KeySightingReadFailed)
}

// The latch write-back's fifth run, with no restore: the session's latch names T1 at T1's place in
// the chain, 7, and host A's context C0 is registered under it. The test writes T1's key activated
// with its transition at place 8, above T1's place in the chain. Host A's registration of C0 is
// ordinary, writes no latch, and moves no counter at the registration; with no further
// registration, its sighting's confirming read counts the holding-latch case, a rise of one in the
// missing-key counter and in envoy_catchup_transfer_key_latch_place_total with one error that names
// both places, and the gauge stays 0. A flagged tail check of a context C2 of the session that never
// registered answers a challenge whose session_transfer and session_place name T1 at 7, from the
// latch, with no activating transfer and no restored, and whose transfer_topics are the latched
// key's committed topic digests.
func TestLatchWriteBackFifthRunAKeyAboveTheChainsPlaceCountsAndAnUnregisteredContextsChallengeNamesTheLatch(t *testing.T) {
	r := newRig(t, rigConfig{})
	g, reads := startSightings(t, r, 0)
	transferID := id.New()
	g.histories.Set(rigSession, moved(t, transferID))
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	c, answer := g.register(0, nil)
	g.activation(c, answer, open)
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: 7}
	latchIs(t, r, "the activation", rigSession, latch)
	g.keyState = native.TransferActivated
	key := g.key(native.TransferActivated, transferID, "")
	key.Commit.Transition.Place = 8
	g.put(key)
	release := g.holdConfirmingReads()
	began := time.Now()
	again, answer := g.register(0, nil)
	g.ordinary(again, answer)
	g.missingIs("at host A's registration under an activated key at place 8 beside the latch at 7", [3]int64{})
	if n := g.logs.errorsNaming(rigSession); n != 0 {
		t.Errorf("host A's registration logged %d errors naming the session, want none\n%s", n, g.logs)
	}
	latchIs(t, r, "host A's registration under a key above the chain's place", rigSession, latch)
	release()
	g.counted(reads, began, [3]int64{1, 0, 1}, 0, catchup.KeySightingReadFailed)
	c2 := r.contextOf(1, rigSession, 2)
	tail := requestTail(t, c2, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})
	if tail.Challenge == nil {
		raw, _ := json.Marshal(tail)
		t.Fatalf("the flagged tail check of C2, which never registered, was answered %s, want its challenge", raw)
	}
	topics := slices.Sorted(slices.Values(key.Commit.Topics))
	if tail.Challenge.SessionTransfer != transferID || !at(tail.Challenge.SessionPlace, latch.Place) || tail.Challenge.Restored != nil || tail.Challenge.Transfer != nil || !slices.Equal(tail.Challenge.TransferTopics, topics) {
		raw, _ := json.Marshal(tail.Challenge)
		t.Errorf("C2's flagged challenge is %s, want session_transfer %s at session_place %d from the latch, no restored, no transfer, and the key's topics %v", raw, transferID, latch.Place, topics)
	}
}

func TestARestoredTransferKeepsTheCollectedSessionsLatchAndWritesNothingBack(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	g, _ := startSightingsWith(t, r, 0, replicaConfig{now: clock.now})
	transferID := id.New()
	history := moved(t, transferID)
	g.histories.Set(rigSession, history)
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: history.NewestMove.Place}
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	c0, answer := g.register(0, nil)
	g.activation(c0, answer, open)
	g.keyState = native.TransferActivated
	g.put(g.key(native.TransferActivated, transferID, ""))
	snapshot := snapshotTransfers(t, r)
	c0.retired()
	landedHead(t, r, c0)
	g.deleteKey()
	clock.advance(73 * time.Hour)
	collector := passCollector(g.a)
	collectionPass(t, collector)
	headMarked(t, r, c0.ctx)
	latchIs(t, r, "after collection of the last head", rigSession, latch)
	clock.advance(2 * time.Hour)
	collectionPass(t, collector)
	latchIs(t, r, "after a later pass with the transfer deleted", rigSession, latch)
	_, retained := slotRecord(t, r, rigSession)
	restoreTransfersFrom(t, r, snapshot)
	c2 := r.contextOf(1, rigSession, 2)
	challenge := flaggedChallenge(t, c2, native.ContextChallengeUnknown)
	if challenge.SessionTransfer != transferID || !at(challenge.SessionPlace, latch.Place) || challenge.Restored != nil {
		t.Errorf("the new context's challenge is %s, want retained transfer %s at place %d and no restored flag", jsonText(t, challenge), transferID, latch.Place)
	}
	if _, now := slotRecord(t, r, rigSession); now != retained {
		t.Errorf("the challenge moved the retained slot record from %d to %d", retained, now)
	}
	registered := c2.registerWith(acknowledging(c2.registerRequest(betaTopic), challenge.Challenge))
	ordinaryRegistration(t, r, c2, "the new context's registration after the transfer restore", registered)
	latchIs(t, r, "after the new context registered", rigSession, latch)
	if n := counter(t, g.a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
		t.Errorf("the registration beside the retained latch counted %d write-backs, want none", n)
	}
	if n := g.logs.errorsNaming(rigSession); n != 0 {
		t.Errorf("the registration beside the retained latch logged %d errors naming the session, want none\n%s", n, g.logs)
	}
	g.missingIs("after the new context registered", [3]int64{})
}

func TestLatchWriteBackSeventhRunAContextThatNeverRegisteredWritesTheLatchWithNoSlotRecord(t *testing.T) {
	d := dropActivationLatch(t)
	if _, revision := slotRecord(t, d.r, rigSession); revision != 0 {
		t.Fatalf("the restored bucket holds the session's slot record at %d, want none", revision)
	}
	d.hostA = d.r.contextOf(1, rigSession, 2)
	challenge := d.restoredChallenge(t, d.latch.Place)
	d.wroteNoneBack(t, "the restored challenge of C2, which never registered")
	registered := d.hostA.registerWith(acknowledging(d.hostA.registerRequest(betaTopic), challenge.Challenge))
	ordinaryRegistration(t, d.r, d.hostA, "host A's registration of C2 after the restore", registered)
	d.writtenBackOnce(t, "host A's registration of C2 after the restore")
}
