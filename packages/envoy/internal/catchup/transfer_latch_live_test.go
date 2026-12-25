//go:build natslive

package catchup_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A transfer key whose transition stands at another place than the session's newest move in the
// chain activates nothing and writes no latch back (R2): under an open key naming the move's
// transfer whose transition is at place 8, while the chain holds the move at place 7, the
// registration is refused transfer_pending with its retry, writes nothing, counts
// envoy_catchup_transfer_key_missing_total once and logs an error naming the session; an activated
// key at that other place, under a slot record with no latch, is refused the same way. The latch is
// compared with the chain's place, and the key's place matters only where the latch does not hold
// that place: under an activated key at place 6 or at place 8, beside a latch the transfer's
// activation left at the chain's place 7, the registration is ordinary, counts neither a missing
// key nor a write-back, logs no error and leaves the latch as it was.
func TestATransferKeyAtAnotherPlaceThanTheChainsActivatesNothing(t *testing.T) {
	for _, state := range []native.TransferState{native.TransferOpen, native.TransferActivated} {
		t.Run(string(state), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a, histories, logs := startGate(r)
			g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: state}
			transferID := id.New()
			histories.Set(rigSession, moved(t, transferID))
			key := g.key(state, transferID, "")
			key.Commit.Transition.Place = 8
			g.put(key)
			before := counter(t, a.service, "envoy_catchup_transfer_key_missing_total")
			c, answer := g.register(0, nil)
			g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
			if n := counter(t, a.service, "envoy_catchup_transfer_key_missing_total") - before; n != 1 {
				t.Errorf("the registration under a key at place 8 counted %d missing keys, want one", n)
			}
			if n := logs.errorsNaming(rigSession); n != 1 {
				t.Errorf("the replica logged %d errors naming the session, want one\n%s", n, logs)
			}
			latchIs(t, r, "the registration under a key at another place", rigSession, nil)
		})
	}
	for _, place := range []uint64{6, 8} {
		t.Run(fmt.Sprintf("activated key at place %d under the latch at place 7", place), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a, histories, logs := startGate(r)
			g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
			transferID := id.New()
			histories.Set(rigSession, moved(t, transferID))
			open := g.put(g.key(native.TransferOpen, transferID, ""))
			activated, answer := g.register(0, nil)
			g.activation(activated, answer, open)
			latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: 7}
			latchIs(t, r, "the activation", rigSession, latch)
			g.keyState = native.TransferActivated
			key := g.key(native.TransferActivated, transferID, "")
			key.Commit.Transition.Place = place
			g.put(key)
			missing := counter(t, a.service, "envoy_catchup_transfer_key_missing_total")
			c, answer := g.register(1, nil)
			g.ordinary(c, answer)
			if n := counter(t, a.service, "envoy_catchup_transfer_key_missing_total") - missing; n != 0 {
				t.Errorf("the registration under an activated key at place %d beside the latch at 7 counted %d missing keys, want none", place, n)
			}
			if n := counter(t, a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
				t.Errorf("the registration under an activated key beside a latch at the chain's place counted %d write-backs, want none", n)
			}
			if n := logs.errorsNaming(rigSession); n != 0 {
				t.Errorf("the replica logged %d errors naming the session, want none\n%s", n, logs)
			}
			latchIs(t, r, "the registration under an activated key at another place", rigSession, latch)
		})
	}
}

type droppedLatch struct {
	r            *rig
	a            *replica
	g            *gate
	logs         *logLines
	hostA, hostB *contextClient
	transferID   string
	latch        *listenerwire.CatchupSlotLatch
}

func dropActivationLatch(t *testing.T) droppedLatch {
	t.Helper()
	r := newRig(t, rigConfig{})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	transferID := id.New()
	history := moved(t, transferID)
	histories.Set(rigSession, history)
	d := droppedLatch{r: r, a: a, g: g, logs: logs, hostA: r.contextOf(1, rigSession, 0), hostB: r.contextOf(1, rigSession, 1), transferID: transferID,
		latch: &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: history.NewestMove.Place}}
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	activation, _ := d.hostA.admit(d.hostA.registerRequest(betaTopic))
	g.activation(d.hostA, activation, open)
	latchIs(t, r, "the activation's slot batch", rigSession, d.latch)
	g.keyState = native.TransferActivated
	g.put(g.key(native.TransferActivated, transferID, ""))
	ordinary, _ := d.hostB.admit(d.hostB.registerRequest(betaTopic))
	admitted(t, "host B's registration beside the standing latch", ordinary)
	if n := counter(t, a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
		t.Fatalf("host B's registration beside the standing latch counted %d write-backs, want none", n)
	}
	slots, revision := slotRecord(t, r, rigSession)
	slots.Latch = nil
	body, err := listenerwire.EncodeCatchup(slots)
	if err != nil {
		t.Fatal(err)
	}
	slotKey, err := native.ContextSlotKey(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.WriteKey(slotKey, body, revision)
	h := r.writer.Head(d.hostA.sid, d.hostA.ctx)
	lost := *h.Value
	lost.Lost = listenerwire.CatchupLostKept
	r.writer.Landed(d.hostA.sid, d.hostA.ctx, r.writer.WriteHead(d.hostA.sid, d.hostA.ctx, lost, h.Revision))
	latchIs(t, r, "the restore", rigSession, nil)
	return d
}

// The R2 schedule with V2c's repair: host A's context activates the moved session's transfer T1,
// the transfer key turns activated and host B's context registers ordinary beside it. A restore
// then drops the session's activation latch from its slot record and marks A's context lost. A's
// next registration commits, and its batch writes the latch back from the activated key, T1 at the
// move's place, counted once in envoy_catchup_transfer_latch_written_back_total and logged as an
// error naming the session and T1; B's flagged tail check then names T1 in session_transfer. B's
// own registration, which found the latch standing, wrote nothing back.
func TestARegistrationAfterARestoreWritesBackTheActivationLatch(t *testing.T) {
	d := dropActivationLatch(t)
	again, _ := d.hostA.admit(d.hostA.registerRequest(betaTopic))
	admitted(t, "host A's registration after the restore", again)
	latchIs(t, d.r, "host A's registration after the restore", rigSession, d.latch)
	if n := counter(t, d.a.service, catchup.TransferLatchWrittenBackSeries); n != 1 {
		t.Errorf("host A's registration after the restore counted %d write-backs, want one", n)
	}
	if n := d.logs.errorsNaming(rigSession); n != 1 {
		t.Errorf("the replica logged %d errors naming the session, want the write-back's one\n%s", n, d.logs)
	}
	tail := registeredTail(t, "host B's flagged tail check after the write-back", requestTail(t, d.hostB, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
	if tail.Registration.SessionTransfer != d.transferID {
		t.Errorf("host B's flagged tail check after the write-back answered session_transfer %q, want %s", tail.Registration.SessionTransfer, d.transferID)
	}
}

// A write-back whose commit's answer is lost on a live connection is counted too: in the R2
// schedule, host A's registration after the restore, following the topics its activation stored,
// so its batch is the first write after the challenge it acknowledges, has the acknowledgement of
// that batch, which writes the latch back, withheld on A's pinned connection past the attempt's
// wait, while the connection stays up, so the batch answers bus.ErrUnacknowledged. The
// registration's next attempt finds its commit registered and sends no batch, and the registration
// is admitted: the pinned client is the one before, the slot record holds T1's latch, the counter
// reads 1 and one error names the session.
func TestALatchWriteBackWhoseCommitAnswerIsLostIsCounted(t *testing.T) {
	d := dropActivationLatch(t)
	request := d.hostA.registerRequest(transferFollowed...)
	first := d.hostA.registerWith(request)
	if first.Challenge == nil {
		raw, _ := json.Marshal(first)
		t.Fatalf("host A's first registration after the restore was answered %s, want the lost head's challenge", raw)
	}
	request = acknowledging(request, first.Challenge.Challenge)
	commit := d.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 2
	pinned := catchup.PinnedClientForTest(d.a.service)
	dropped := d.a.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, commit)
	t.Cleanup(dropped.Release)
	admitted(t, "host A's registration whose commit answer was dropped", d.hostA.registerWith(request))
	if now := catchup.PinnedClientForTest(d.a.service); now != pinned || !now.Connected() {
		t.Fatal("the replica's pinned connection ended while the commit's answer was withheld, so the answer was not lost on a live connection")
	}
	select {
	case <-dropped.Held():
	default:
		t.Fatalf("the acknowledgement of the batch whose head is at %d was not held back, so nothing was dropped", commit)
	}
	latchIs(t, d.r, "host A's registration whose commit answer was dropped", rigSession, d.latch)
	if n := counter(t, d.a.service, catchup.TransferLatchWrittenBackSeries); n != 1 {
		t.Errorf("the write-back whose commit answer was dropped counted %d write-backs, want one", n)
	}
	if n := d.logs.errorsNaming(rigSession); n != 1 {
		t.Errorf("the replica logged %d errors naming the session, want the write-back's one\n%s", n, d.logs)
	}
}

// The latch write-back's second run (spec v50 draft): after the R2 restore, which dropped the latch
// and marked host A's context lost, the test writes T1's key activated with its transition at place
// 8, while the chain holds T1's move at 7. Host A's registration of its context, with no
// acknowledges, answers transfer_pending, since the transfer gate refuses it before classifying. A's
// flagged tail check of the context, which reads no chain, answers its challenge. A's registration
// that acknowledges that challenge answers transfer_pending too. Neither writes a latch; the
// missing-key counter rises by two, each with its error log, and no write-back is counted.
func TestLatchWriteBackSecondRunAKeyAtAnotherPlaceRefusesTheRestoredContextsRegistrations(t *testing.T) {
	d := dropActivationLatch(t)
	key := d.g.key(native.TransferActivated, d.transferID, "")
	key.Commit.Transition.Place = 8
	d.g.put(key)
	missing := counter(t, d.a.service, "envoy_catchup_transfer_key_missing_total")
	request := d.hostA.registerRequest(betaTopic)
	refused := d.hostA.registerWith(request)
	if refused.Refusal == nil || refused.Refusal.Refused != string(listenerwire.CatchupRefusalTransferPending) {
		raw, _ := json.Marshal(refused)
		t.Fatalf("host A's registration with no acknowledges under a key at place 8 was answered %s, want transfer_pending", raw)
	}
	tail := requestTail(t, d.hostA, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})
	if tail.Challenge == nil {
		raw, _ := json.Marshal(tail)
		t.Fatalf("host A's flagged tail check of its restored context was answered %s, want its challenge", raw)
	}
	acknowledged := d.hostA.registerWith(acknowledging(request, tail.Challenge.Challenge))
	if acknowledged.Refusal == nil || acknowledged.Refusal.Refused != string(listenerwire.CatchupRefusalTransferPending) {
		raw, _ := json.Marshal(acknowledged)
		t.Errorf("host A's registration acknowledging the challenge under a key at place 8 was answered %s, want transfer_pending", raw)
	}
	latchIs(t, d.r, "the registrations under a key at another place after the restore", rigSession, nil)
	if n := counter(t, d.a.service, "envoy_catchup_transfer_key_missing_total") - missing; n != 2 {
		t.Errorf("the two registrations under a key at place 8 counted %d missing keys, want two", n)
	}
	if n := counter(t, d.a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
		t.Errorf("the registrations under a key at another place counted %d write-backs, want none", n)
	}
	if n := d.logs.errorsNaming(rigSession); n != 2 {
		t.Errorf("the replica logged %d errors naming the session, want the two refusals'\n%s", n, d.logs)
	}
}

// The latch write-back's fourth run (spec v50 draft), with no restore: the session's latch names T1
// at T1's place, 7, and host A's context is registered under it. The test writes T1's key activated
// with its transition at place 6. Host A's registration of its context is ordinary: the latch holds
// the chain's place, so the registration writes nothing back and checks no place, counts no missing
// key and no write-back, logs no error, and the latch stays at T1's place.
func TestLatchWriteBackFourthRunARegisteredContextBesideTheLatchIsOrdinaryUnderAKeyAtAnotherPlace(t *testing.T) {
	r := newRig(t, rigConfig{})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(rigSession, moved(t, transferID))
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	c, answer := g.register(0, nil)
	g.activation(c, answer, open)
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: 7}
	latchIs(t, r, "the activation", rigSession, latch)
	g.keyState = native.TransferActivated
	key := g.key(native.TransferActivated, transferID, "")
	key.Commit.Transition.Place = 6
	g.put(key)
	missing := counter(t, a.service, "envoy_catchup_transfer_key_missing_total")
	again, answer := g.register(0, nil)
	g.ordinary(again, answer)
	if n := counter(t, a.service, "envoy_catchup_transfer_key_missing_total") - missing; n != 0 {
		t.Errorf("host A's registration under an activated key at place 6 beside the latch at 7 counted %d missing keys, want none", n)
	}
	if n := counter(t, a.service, catchup.TransferLatchWrittenBackSeries); n != 0 {
		t.Errorf("host A's registration beside a latch that holds counted %d write-backs, want none", n)
	}
	if n := logs.errorsNaming(rigSession); n != 0 {
		t.Errorf("the replica logged %d errors naming the session, want none\n%s", n, logs)
	}
	latchIs(t, r, "host A's registration under a key at another place", rigSession, latch)
}

// The second restore the write-back repairs: envoy_transfers restored to before the transfer key's
// end after the collector deleted the slot record. A context of the moved session activates T1 and
// retires, the collector's deletes of its head and of the session's slot record are written as
// delete markers, and T1's key ends; envoy_transfers is then restored to a point before that end, so
// the key reads activated again at the chain's place while no slot record holds the latch. The next
// context's registration is ordinary, its batch writes the latch back at the chain's place, the
// write-back is counted once and logged as an error naming the session, and no missing key is
// counted.
func TestALatchWriteBackAfterEnvoyTransfersRestoredPastTheCollectedSlotRecordIsCounted(t *testing.T) {
	r := newRig(t, rigConfig{})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	transferID := id.New()
	history := moved(t, transferID)
	histories.Set(rigSession, history)
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	activated, answer := g.register(0, nil)
	g.activation(activated, answer, open)
	activated.retired()
	head, err := native.ContextHeadKey(activated.sid, activated.ctx)
	if err != nil {
		t.Fatal(err)
	}
	slotKey, err := native.ContextSlotKey(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	markKey(t, r, head)
	markKey(t, r, slotKey)
	transfers, err := r.js.KeyValue(testnats.Context(t), native.TransfersBucket)
	if err != nil {
		t.Fatal(err)
	}
	transferKey, err := native.TransferKey(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := transfers.Delete(testnats.Context(t), transferKey); err != nil {
		t.Fatalf("end the transfer key: %v", err)
	}
	g.keyState = native.TransferActivated
	g.put(g.key(native.TransferActivated, transferID, ""))
	missing := counter(t, a.service, "envoy_catchup_transfer_key_missing_total")
	next, answer := g.register(1, nil)
	g.ordinary(next, answer)
	latchIs(t, r, "the registration after envoy_transfers was restored", rigSession, &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: history.NewestMove.Place})
	if n := counter(t, a.service, catchup.TransferLatchWrittenBackSeries); n != 1 {
		t.Errorf("the registration after envoy_transfers was restored counted %d write-backs, want one", n)
	}
	if n := counter(t, a.service, "envoy_catchup_transfer_key_missing_total") - missing; n != 0 {
		t.Errorf("the registration after envoy_transfers was restored counted %d missing keys, want none", n)
	}
	if n := logs.errorsNaming(rigSession); n != 1 {
		t.Errorf("the replica logged %d errors naming the session, want the write-back's one\n%s", n, logs)
	}
}
