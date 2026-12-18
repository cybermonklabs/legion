package supervise

import (
	"slices"
	"testing"
	"time"
)

// wantNoTentativeProof fails unless the claim the machine holds has the task id pending and
// unconfirmed, the handshake want, and its record of the last let-go untold: a confirmation that
// rested on held prompts alone went with the prompts it rested on, as the end of such a prompt
// takes it back (takeBackUnproven), the handshake's and what it told with it.
func (h *harness) wantNoTentativeProof(when, id string, handshake EntryHandshake) {
	h.t.Helper()
	c := h.claim()
	if c.Pending == nil || c.Pending.ID != id || !c.Pending.ConfirmedAt.IsZero() {
		h.t.Fatalf("%s the claim holds %+v, want %s pending and unconfirmed: a confirmation that rested on a prompt or a send the daemon no longer holds is no proof the task ran",
			when, c.Pending, id)
	}
	if !sameHandshake(c.Handshake, handshake) {
		h.t.Fatalf("%s the claim's handshake is %+v, want %+v: its confirmation taken back with the task's", when, c.Handshake, handshake)
	}
	if e := c.EndedWork; e.Cause == "" || e.Told || e.ToldBy != "" {
		h.t.Fatalf("%s the claim's record of its last let-go is %+v, want it untold: what the confirmation told taken back with it", when, e)
	}
}

// A confirmation that rests on held prompts alone is no proof that the task ran once the daemon
// no longer holds those prompts: after the claim's rebuild over its stored row, which a claim
// write the store refuses makes (settleRefusal), and after a daemon restart, which builds a new
// machine from the store's row, the task is pending and unconfirmed, and the handshake's
// confirmation and what it told are taken back as the end of such a prompt takes them back
// (takeBackUnproven), or were never stored. So the end of the agent's own turn retires nothing as
// served, and the task goes again under its delivery id, charged nothing, once nothing holds it.
// That holds of a prompt held outside a compaction and of a send a compaction held, which keeps
// such a confirmation until then. A confirmation that rests on a send with no answer is in doubt
// after the restore, as a build from the store finds any confirmation with no result recorded
// (Machine.restoredDoubt): the end of the agent's own turn retires nothing, and the task goes out
// again under its delivery id when no result of it comes within the bound. The rows
// read the claim the machine holds and the rows the store holds, never how the store marks such a
// confirmation.
func TestATentativeConfirmationIsNoProofAfterARebuildOrARestart(t *testing.T) {
	// tentative holds the task's prompt in the agent's own run, which ends, and starts a second
	// turn of the agent's own, which confirms the task tentatively (sendUnproven): its
	// confirmation credits the held prompt's news, moves the handshake's and tells the claim's
	// record. It answers the handshake the claim held before that confirmation.
	tentative := func(t *testing.T) (*heldRig, EntryHandshake) {
		t.Helper()
		r := heldInOwnRun(t, tellingClaim(queuedClaim()), withNews(heldTask()))
		h := r.h
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		handshake := h.claim().Handshake
		h.must(StreamTurnStart{Claim: h.token})
		h.wantTentative(r.sent, handshake)
		return r, handshake
	}
	// goesAgain opens conn's gate, has end end the agent's own turn, and fails unless that end
	// retired nothing and the task went again under id through conn, acknowledged, with no
	// charge, the claim's writes holding the handshake and the let-go's record as want and untold.
	goesAgain := func(t *testing.T, h *harness, conn *standIn, id string, handshake EntryHandshake, end func()) {
		t.Helper()
		sent := len(conn.prompted())
		conn.open()

		end()

		if p := h.claim().Pending; p == nil || p.ID != id {
			t.Fatalf("after the end of the agent's own turn the claim holds %+v, want %s pending still: a tentative confirmation is no proof the task ran", p, id)
		}
		if log := h.store.deliveryLog(); slices.Contains(log, "retire "+id) {
			t.Fatalf("the delivery writes are %v, want %s never retired", log, id)
		}
		if got := conn.prompted()[sent:]; !slices.Equal(got, []string{id}) {
			t.Fatalf("after the end of the agent's own turn the connection was sent %v, want the task again under %s", got, id)
		}
		if got := h.ackedEntries(); !slices.Equal(got, []string{id}) {
			t.Fatalf("after the send again the acknowledged prompts are %v, want %s", got, id)
		}
		h.wantBudgets(Budgets{})
		h.wantEndedTold(false, "", "after the task went again")
		h.wantHandshakeOf("after the task went again,", handshake)
	}

	t.Run("rebuild", func(t *testing.T) {
		r, handshake := tentative(t)
		h := r.h
		// The end of the second turn writes the claim idle, and the store refuses that write for
		// good, so the claim is rebuilt over its stored row: working, in that turn.
		h.store.fail("PutClaim", checkRefusal())
		if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err == nil {
			t.Fatal("the turn's end wrote the claim idle, want the store's refusal of that write: this test proves nothing")
		}
		h.store.fail("PutClaim", nil)
		if lines := h.records.of(RereadLine); len(lines) != 1 {
			t.Fatalf("the log holds %d lines %q, want one: this test proves nothing", len(lines), RereadLine)
		}
		h.wantHoldEnds("at the rebuild,", r.sent, holdEndRebuild)
		h.wantState(StateWorking)

		h.wantNoTentativeProof("after the rebuild,", r.sent, handshake)

		// The window in which no write of the rebuilt claim reaches the store ends, and the
		// sweep's question to the agent the rebuild left in its turn (askFirst) ends that turn:
		// the agent is in no prompt.
		h.advance(testProbe + time.Second)
		goesAgain(t, h, r.conn, r.sent, handshake, func() { h.must(h.sweep()) })
	})

	t.Run("restart", func(t *testing.T) {
		r, handshake := tentative(t)
		h := r.h

		h.restart()

		h.wantState(StateWorking)
		h.wantNoTentativeProof("after the restart,", r.sent, handshake)
		goesAgain(t, h, r.conn, r.sent, handshake, func() { h.mustQuiet(StreamTurnEnd{Claim: h.token}) })
	})

	// The prompt's clean result is written alone (markDeliveryRan), so a row can record it beside
	// the mark until the delivery's next whole write. That result proves the task ran: a restart
	// over such a row keeps the confirmation and takes nothing back.
	t.Run("a restart over a recorded clean result", func(t *testing.T) {
		r, _ := tentative(t)
		h := r.h
		if err := h.store.MarkDeliveryRan(h.ctx, h.token, r.sent); err != nil {
			t.Fatal(err)
		}
		if stored := h.store.load(h.token).Pending; stored == nil || !stored.Ran || !stored.ConfirmedTentatively {
			t.Fatalf("the stored delivery is %+v, want it marked tentative beside its recorded clean result: this test proves nothing", stored)
		}

		h.restart()

		if p := h.claim().Pending; p == nil || p.ID != r.sent || p.ConfirmedAt.IsZero() {
			t.Fatalf("after the restart the claim holds %+v, want %s confirmed still: its row records the prompt's clean result", p, r.sent)
		}
		if lines := h.records.of("supervise: the task's stored confirmation rested on no prompt the daemon still holds; it is taken back"); len(lines) != 0 {
			t.Fatalf("the restart took the confirmation back (%+v), want it kept", lines)
		}
	})

	t.Run("a send in flight", func(t *testing.T) {
		r := sendOut(t, tellingClaim(queuedClaim()), withNews(heldTask()))
		h := r.h
		handshake := h.claim().Handshake
		r.ownTurnDuringSend() // confirms the task while its send has no answer (turnAnswers)
		h.wantTentative(r.sent, handshake)

		// The daemon restarts with the send still at the gate: the machine goes with its send,
		// whose end reaches no machine of the new daemon, and a new one is built from the store's
		// row. The shim's next connection is the new daemon's.
		h.clock.dropAll()
		h.start(h.store.load(h.token))
		next := newStandIn()
		h.conns.Register(h.token, next)
		next.open()

		h.wantState(StateWorking)
		wantStillInDoubt(h, r.sent, "the restore")
		sent := len(next.prompted())

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, r.sent, "the end of the agent's own turn")
		if got := next.prompted()[sent:]; len(got) != 0 {
			t.Fatalf("at the end of the agent's own turn the connection was sent %v, want nothing: the task waits for its own result", got)
		}

		h.advance(pastARestartsBound)

		if deliveryRetired(h, r.sent) {
			t.Fatalf("the delivery writes are %v, want %s never retired", h.store.deliveryLog(), r.sent)
		}
		stored, ok := h.store.delivery(h.token)
		if !ok || stored.ID != r.sent {
			t.Fatalf("past the bound the store holds the delivery %+v (held %t), want the task taken back under its one id %s", stored, ok, r.sent)
		}
		if got := next.prompted()[sent:]; !slices.Equal(got, []string{r.sent}) {
			t.Fatalf("past the bound the connection was sent %v, want the task again under its id %s", got, r.sent)
		}
		wantDoubtLines(h, ResentInDoubtLine, r.sent, doubtByRestart)
		wantDoubtLines(h, AwaitsResultLine, r.sent, doubtByRestart)
	})

	t.Run("a compaction's hold", func(t *testing.T) {
		r := sendOut(t, tellingClaim(queuedClaim()), withNews(heldTask()))
		h := r.h
		handshake := h.claim().Handshake
		release, compacted := r.compact(t)
		r.handle(StreamTurnStart{Claim: h.token}) // taken for the task's, its send in flight
		r.endCompaction(t, release, compacted)
		r.runsOut()
		if got := h.heldEntries(); !slices.Equal(got, []string{r.sent}) {
			t.Fatalf("after the compaction's held send ran out the held prompts are %v, want %s: this test proves nothing", got, r.sent)
		}
		h.wantTentative(r.sent, handshake) // the compaction's hold keeps it

		h.restart()

		h.wantState(StateWorking)
		h.wantNoTentativeProof("after the restart,", r.sent, handshake)
		goesAgain(t, h, r.conn, r.sent, handshake, func() { h.mustQuiet(StreamTurnEnd{Claim: h.token}) })
	})
}

// wantTentative fails, as a row that proves nothing, unless the machine holds the task id
// confirmed, its handshake moved from before and its let-go's record told by id: the confirmation
// whose proof the row reads after a rebuild or a restart.
func (h *harness) wantTentative(id string, before EntryHandshake) {
	h.t.Helper()
	c := h.claim()
	if c.Pending == nil || c.Pending.ID != id || c.Pending.ConfirmedAt.IsZero() {
		h.t.Fatalf("the claim holds %+v, want %s confirmed tentatively: this test proves nothing", c.Pending, id)
	}
	if sameHandshake(c.Handshake, before) {
		h.t.Fatalf("the claim's handshake is %+v, as it was before the confirmation: this test proves nothing", c.Handshake)
	}
	if e := c.EndedWork; !e.Told || e.ToldBy != id {
		h.t.Fatalf("the claim's record of its last let-go is %+v, want it told by %s: this test proves nothing", e, id)
	}
}
