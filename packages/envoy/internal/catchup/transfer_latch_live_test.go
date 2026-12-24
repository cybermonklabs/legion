//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The R2 schedule with V2c's repair: host A's context activates the moved session's transfer T1,
// the transfer key turns activated and host B's context registers ordinary beside it. A restore of
// envoy_context_records then drops the session's activation latch from its slot record and marks A's
// context lost. A's next registration commits, and its batch writes the latch back from the
// activated key, T1 at the move's place, counted once in envoy_catchup_transfer_latch_written_back_total
// and logged as an error naming the session and T1; B's flagged tail check then names T1 in
// session_transfer. B's own registration, which found the latch standing, wrote nothing back.
func TestARegistrationAfterARestoreWritesBackTheActivationLatch(t *testing.T) {
	r := newRig(t, rigConfig{})
	a, histories, logs := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession, keyState: native.TransferOpen}
	transferID := id.New()
	history := moved(t, transferID)
	histories.Set(rigSession, history)
	latch := &listenerwire.CatchupSlotLatch{Transfer: transferID, Place: history.NewestMove.Place}
	hostA, hostB := r.contextOf(1, rigSession, 0), r.contextOf(1, rigSession, 1)
	open := g.put(g.key(native.TransferOpen, transferID, ""))
	activation, _ := hostA.admit(hostA.registerRequest(betaTopic))
	g.activation(hostA, activation, open)
	latchIs(t, r, "the activation's slot batch", rigSession, latch)
	g.keyState = native.TransferActivated
	g.put(g.key(native.TransferActivated, transferID, ""))
	ordinary, _ := hostB.admit(hostB.registerRequest(betaTopic))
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
	h := r.writer.Head(hostA.sid, hostA.ctx)
	lost := *h.Value
	lost.Lost = listenerwire.CatchupLostKept
	r.writer.Landed(hostA.sid, hostA.ctx, r.writer.WriteHead(hostA.sid, hostA.ctx, lost, h.Revision))
	latchIs(t, r, "the restore", rigSession, nil)

	again, _ := hostA.admit(hostA.registerRequest(betaTopic))
	admitted(t, "host A's registration after the restore", again)
	latchIs(t, r, "host A's registration after the restore", rigSession, latch)
	if n := counter(t, a.service, catchup.TransferLatchWrittenBackSeries); n != 1 {
		t.Errorf("host A's registration after the restore counted %d write-backs, want one", n)
	}
	if n := logs.errorsNaming(rigSession); n != 1 {
		t.Errorf("the replica logged %d errors naming the session, want the write-back's one\n%s", n, logs)
	}
	tail := registeredTail(t, "host B's flagged tail check after the write-back", requestTail(t, hostB, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)}))
	if tail.Registration.SessionTransfer != transferID {
		t.Errorf("host B's flagged tail check after the write-back answered session_transfer %q, want %s", tail.Registration.SessionTransfer, transferID)
	}
}
