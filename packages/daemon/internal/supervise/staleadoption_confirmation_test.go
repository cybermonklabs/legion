package supervise

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A turn that starts while the adoption of a task's send runs confirms the task and tells the
// claim's untold records by the task's id (confirmCarrying). When that adoption brings a stale
// working copy up to date and leftEdits rotates the task to a new id, what it does with that
// confirmation splits on !m.awaitsResult() && m.confirmationInDoubt():
//
//   - With no earlier prompt outstanding and the confirmation still in doubt, the turn began
//     before this send called Prompt and belongs to another input: leftEdits takes back the
//     task's and handshake's confirmations (takeBackConfirmation) and untells the records
//     (moveTelling to ""). Subtest 1 verifies that the prompt under the new id carries both
//     sentences and the real turn later confirms and tells both records (negative control:
//     leftEdits without the take-back branch, always calling moveTelling(was, id)). Subtest 2
//     verifies that a restart after leftEdits' write and before Prompt does not retire the
//     unserved task and resends it with both sentences (negative control: leftEdits untelling
//     alone without takeBackConfirmation). Subtest 4 verifies that an owed write failure in
//     leftEdits carries the take-back so a later claim-only write cannot move the stored claim
//     beside the old confirmed delivery, and the unserved task stays pending and is sent with
//     both sentences once writes recover (negative control: leftEdits without carryTakeBack).
//   - With an earlier prompt of the task still outstanding, the turn may be that prompt's, which
//     never carried the new LeftEdits: leftEdits keeps the confirmation and moves ToldBy to the
//     new id (moveTelling). Subtest 3 verifies that the earlier prompt's clean result leaves
//     LeftEdits untold for the next task (negative control: leftEdits dropping !m.awaitsResult()
//     from the take-back guard).
//   - With a clean result of an earlier prompt already in hand while the later send's adoption
//     runs, confirmationInDoubt is false: leftEdits keeps the confirmation and moves both ToldBy
//     and ranTask to the new id. Subtest 5 verifies that the served task retires at the turn's end
//     without being sent again, that the next task names only the stale commit, and that a false
//     death before the turn's end still reads the earlier launch's end as told by the prompt that
//     ran (negative controls: leftEdits dropping && m.confirmationInDoubt() from the take-back
//     guard, and leftEdits without moving ranTask from the old id to the new id).
//   - With an earlier stale adoption's commit still untold, a foreign turn that starts during a
//     second stale adoption confirms the task and marks that earlier LeftEdits told under the
//     pending id. Because leftEdits runs its take-back and untelling before LeftEdits.with joins
//     the new commit, both commits stay untold and are named in the prompt under the new id.
//     Subtest 6 verifies that memory, store, and the prompt under the new id name both commits
//     (negative control: leftEdits calling LeftEdits.with before taking back the confirmation and
//     untelling).
//   - With an earlier prompt of the task still outstanding and unconfirmed when a later send's
//     stale adoption records LeftEdits, each prompt keeps the sentences it carried (sending and
//     awaitedPrompt): neither the earlier prompt's turn starting (beginTurn) nor its clean result
//     arriving with no matched turn start (promptResulted) marks LeftEdits told, and the next task
//     carries the stale-edits sentence. Subtests 7 and 8 verify both paths (negative control:
//     process-wide carried sentences OR'd at compose, including when leftEdits composes the later
//     send's prompt).
func TestAStaleAdoptionUnderATurnThatConfirmedTheTaskStillTellsWhyTheProcessEnded(t *testing.T) {
	const task, nextTask = "implement the plan", "the next task"
	setup := func(t *testing.T) (*harness, *gatedAdoption, string) {
		t.Helper()
		c := queuedClaim()
		c.Generation = 1
		c.Handshake = EntryHandshake{Entry: 2, Generation: 5}
		c.EndedWork = EndedWork{At: epoch, Cause: endDisplaced, Generation: 1, Turn: true,
			Background: true, Kinds: []string{"subagent"}, Reported: true}
		h := newBareHarness(t)
		h.token = c.Token
		h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
		}
		gated := &gatedAdoption{Runtime: h.rt, entered: make(chan string, 1), release: make(chan struct{}, 1)}
		h.deps.Runtime = gated
		if err := h.store.PutClaim(h.ctx, c); err != nil {
			t.Fatal(err)
		}
		h.start(c)
		h.reach(StateRegistered)
		h.must(RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Entry: 2, Generation: 5})
		return h, gated, relaunchSentence(c.EndedWork, true) + "\n\n" + task + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
	}
	passLaterAdoptions := func(h *harness, gated *gatedAdoption) {
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		go func() {
			for {
				select {
				case <-h.ctx.Done():
					return
				case <-gated.entered:
					gated.release <- struct{}{}
				}
			}
		}()
	}
	finishAdoption := func(h *harness, gated *gatedAdoption) {
		gated.release <- struct{}{}
		h.m.Wait()
		passLaterAdoptions(h, gated)
	}
	confirmDuringAdoption := func(t *testing.T, h *harness, gated *gatedAdoption) string {
		t.Helper()
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		if err := h.m.Handle(h.ctx, RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the adoption of the ready's send", gated.entered)
		before := h.pending().ID
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		h.wantEndedTold(true, before, "once the turn that began during the adoption confirmed the task")
		if h.claim().Handshake.ConfirmedAt.IsZero() {
			t.Fatal("the handshake was not confirmed by the turn during the adoption")
		}
		return before
	}
	// startSecondAdoptionUnderOutstandingPrompt sends and acknowledges prompt 1, lets its turn
	// wait expire so noTurn rotates the task while prompt 1 stays outstanding, starts the sweep's
	// second send whose adoption names staleEditsCommit, and confirms the rotated id with prompt
	// 1's turn while that adoption is paused.
	startSecondAdoptionUnderOutstandingPrompt := func(t *testing.T) (*harness, *gatedAdoption, string, string) {
		t.Helper()
		h, gated, _ := setup(t)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		if err := h.m.Handle(h.ctx, RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the first send's adoption", gated.entered)
		gated.release <- struct{}{}
		h.m.Wait()
		first := h.wantPrompts(1)[0]
		// Prompt 1's turn wait runs out: noTurn rotates the id while prompt 1 stays outstanding.
		h.advance(testRPC)
		secondID := h.pending().ID
		if secondID == first.DeliveryID {
			t.Fatalf("noTurn did not rotate %s", first.DeliveryID)
		}
		// The sweep starts a second send whose adoption names a stale commit; prompt 1's turn
		// starts while that adoption is out and confirms secondID.
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the second send's adoption", gated.entered)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		h.wantEndedTold(true, secondID, "once the outstanding prompt's turn confirmed the task")
		return h, gated, first.DeliveryID, secondID
	}

	t.Run("no earlier prompt is outstanding; the real turn tells both records", func(t *testing.T) {
		h, gated, want := setup(t)
		before := confirmDuringAdoption(t, h, gated)
		finishAdoption(h, gated)

		p := h.pending()
		stored, ok := h.store.delivery(testToken)
		if p.ID == before || !p.ConfirmedAt.IsZero() || !ok || !stored.ConfirmedAt.IsZero() || !h.claim().Handshake.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits: pending=%+v stored=%+v (%v) handshake=%+v; want a new id with confirmation and handshake cleared",
				p, stored, ok, h.claim().Handshake)
		}
		prompts := h.conn.Prompts()
		if len(prompts) != 1 || prompts[0].DeliveryID != p.ID || prompts[0].Message != want {
			t.Fatalf("the agent was sent %+v, want one prompt under %s:\n%q", prompts, p.ID, want)
		}
		h.wantEndedTold(false, "", "after leftEdits took the unproven confirmation back")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits")

		// Busy answer on the foreign turn, then the foreign turn ends and the real prompt runs.
		h.must(StreamLateRefusal{Claim: testToken, DeliveryID: p.ID, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		prompts = h.conn.Prompts()
		if len(prompts) != 2 || prompts[1].Message != want {
			t.Fatalf("after the busy answer the agent was sent %+v, want the task sent again as\n%q", prompts, want)
		}
		realID := prompts[1].DeliveryID
		h.must(StreamTurnStart{Claim: testToken})
		h.wantEndedTold(true, realID, "once the real turn confirmed the task")
		h.wantLeftEdits([]string{staleEditsCommit}, realID, "once the real turn confirmed the task")
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: realID, AgentInvoked: true})
		h.must(StreamTurnEnd{Claim: testToken})
		if h.claim().Pending != nil {
			t.Fatalf("the served task was not retired: %+v", h.claim().Pending)
		}
		h.wantEndedTold(true, realID, "after the served task retired")
		h.wantLeftEdits([]string{staleEditsCommit}, realID, "after the served task retired")

		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		if next := h.wantPrompts(3)[2]; next.Message != nextTask {
			t.Fatalf("the next task was sent as %q, want bare %q", next.Message, nextTask)
		}
	})

	t.Run("a restart after leftEdits' write and before Prompt does not retire the unserved task", func(t *testing.T) {
		h, gated, want := setup(t)
		conn := newGatedConn()
		h.conns.Register(testToken, conn)
		before := confirmDuringAdoption(t, h, gated)
		gated.release <- struct{}{}
		sentID := waitFor(t, "Prompt after leftEdits", conn.entered)
		if sentID == before {
			t.Fatalf("Prompt carried old id %s, want a rotated id", sentID)
		}
		// Snapshot the store row as leftEdits left it, before draining the old machine whose
		// refused() write would clear ConfirmedAt on its own.
		snap := h.store.load(testToken)
		if snap.Pending == nil || !snap.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("stored delivery before restart = %+v, want ConfirmedAt zero", snap.Pending)
		}
		conn.FailPrompt(errBoom)
		conn.release <- struct{}{}
		h.m.Wait()
		passLaterAdoptions(h, gated)
		h.conns.Register(testToken, h.conn)
		if err := h.store.PutClaimAndDelivery(h.ctx, snap, *snap.Pending); err != nil {
			t.Fatal(err)
		}

		h.restart()
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		h.observe(runtime.Alive) // the sweep's re-send
		if p := h.claim().Pending; p == nil || p.Task != task {
			t.Fatalf("after restart and the foreign turn's end, pending = %+v, want the unserved task kept", p)
		}
		if got := h.wantPrompts(1)[0]; got.Message != want {
			t.Fatalf("after restart the agent was sent %q, want\n%q", got.Message, want)
		}
	})

	t.Run("an earlier prompt of the task is still outstanding", func(t *testing.T) {
		h, gated, firstID, secondID := startSecondAdoptionUnderOutstandingPrompt(t)
		finishAdoption(h, gated)

		p := h.pending()
		stored, ok := h.store.delivery(testToken)
		if p.ID == secondID || p.ConfirmedAt.IsZero() || !ok || stored.ConfirmedAt.IsZero() || h.claim().Handshake.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits with an outstanding prompt: pending=%+v stored=%+v (%v) handshake=%+v; want confirmation kept under a new id",
				p, stored, ok, h.claim().Handshake)
		}
		h.wantEndedTold(true, p.ID, "after leftEdits moved ToldBy to the new id")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits: the earlier prompt never carried it")

		// Prompt 1 finishes cleanly: LeftEdits must stay untold for the next task.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: firstID, AgentInvoked: true})
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the earlier prompt's turn ended")
		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		wantNext := nextTask + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h.wantPrompts(3)[2]; got.Message != wantNext {
			t.Fatalf("the next task was sent as %q, want %q", got.Message, wantNext)
		}
	})

	t.Run("an owed write failure in leftEdits carries the take-back", func(t *testing.T) {
		h, gated, want := setup(t)
		confirmDuringAdoption(t, h, gated)
		storedBefore := h.store.load(testToken)
		// Fail only PutDelivery so leftEdits' PutClaimAndDelivery fails owed while a plain
		// PutClaim would succeed if the take-back were not carried.
		h.store.fail("PutDelivery", errBoom)
		finishAdoption(h, gated)

		if lines := h.records.of(leftEditsOwedLine); len(lines) != 1 || lines[0].level != slog.LevelWarn {
			t.Fatalf("%q was written %v, want once, at Warn", leftEditsOwedLine, lines)
		}
		// Keep the turn's end from starting a new send while PutDelivery still fails.
		h.conns.Remove(testToken)
		if err := h.handleQuiet(StreamTurnEnd{Claim: testToken}); err != nil && !errors.Is(err, errBoom) {
			t.Fatalf("turn end returned %v, want nil or %v", err, errBoom)
		}
		preRepair := h.store.load(testToken)
		if !reflect.DeepEqual(preRepair, storedBefore) {
			t.Errorf("claim-alone write while PutDelivery failed: stored state %s and delivery %+v, want unchanged %s and %+v",
				preRepair.State, preRepair.Pending, storedBefore.State, storedBefore.Pending)
		}

		// Once PutDelivery recovers, the carried write lands and a restart resends the unserved
		// task with both sentences.
		h.store.fail("PutDelivery", nil)
		h.observe(runtime.Uncertain)
		h.conns.Register(testToken, h.conn)
		sent := len(h.conn.Prompts())
		h.restart()
		h.observe(runtime.Alive)
		if p := h.claim().Pending; p == nil || p.Task != task {
			t.Fatalf("after recovery, restart, and Alive: pending = %+v, want %q kept", p, task)
		}
		if got := h.wantPrompts(sent + 1)[sent]; got.Message != want {
			t.Fatalf("after recovery and restart the agent was sent %q, want\n%q", got.Message, want)
		}
		wantNoTakeBackRetirement(h)

		// A crash before recovery (restoring the pre-repair store row) also retires nothing on
		// Uncertain because the claim never moved idle beside the old confirmed delivery.
		if preRepair.Pending == nil {
			t.Fatalf("pre-repair store row holds no pending delivery: %+v", preRepair)
		}
		if err := h.store.PutClaimAndDelivery(h.ctx, preRepair, *preRepair.Pending); err != nil {
			t.Fatal(err)
		}
		h.restart()
		h.observe(runtime.Uncertain)
		if p := h.claim().Pending; p == nil || p.Task != task {
			t.Errorf("lost task %q after crash-before-repair and Uncertain: pending = %+v, delivery log = %v",
				task, p, h.store.deliveryLog())
		}
		wantNoTakeBackRetirement(h)
	})

	t.Run("a clean result of an earlier prompt already proved the confirmation", func(t *testing.T) {
		reachAfterLeftEdits := func(t *testing.T) (*harness, string) {
			t.Helper()
			h, gated, firstID, secondID := startSecondAdoptionUnderOutstandingPrompt(t)
			// Prompt 1's clean result lands while the second send's adoption is still running and
			// before StreamTurnEnd: it clears the outstanding prompt and records ranTask under
			// secondID, ending confirmationInDoubt.
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: firstID, AgentInvoked: true}); err != nil {
				t.Fatal(err)
			}
			finishAdoption(h, gated)

			p := h.pending()
			stored, ok := h.store.delivery(testToken)
			if p.ID == secondID || p.ConfirmedAt.IsZero() || !ok || stored.ID != p.ID || stored.ConfirmedAt.IsZero() || h.claim().Handshake.ConfirmedAt.IsZero() {
				t.Fatalf("after leftEdits with a proved confirmation: pending=%+v stored=%+v (%v) handshake=%+v; want confirmation kept under a new id",
					p, stored, ok, h.claim().Handshake)
			}
			h.wantEndedTold(true, p.ID, "after leftEdits moved ToldBy to the new id")
			h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits: the earlier prompt never carried it")
			return h, p.ID
		}

		// When the turn ends normally, the served task retires without being sent again, and the
		// next task carries only the stale commit sentence.
		h, thirdID := reachAfterLeftEdits(t)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the proved turn ended, pending = %+v, want the served task retired", p)
		}
		if stored, ok := h.store.delivery(testToken); ok {
			t.Fatalf("after the proved turn ended, store still holds delivery %+v, want none", stored)
		}
		h.wantPrompts(2) // prompt 1 and the in-flight send whose adoption ran; nothing sent again at turn end
		h.wantEndedTold(true, thirdID, "after the served task retired")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the served task retired")

		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		wantNext := nextTask + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h.wantPrompts(3)[2]; got.Message != wantNext {
			t.Fatalf("the next task was sent as %q, want\n%q", got.Message, wantNext)
		}

		// When a false death lands before the turn ends, moving ranTask to thirdID keeps the
		// earlier launch's end told after the running read restores it, so the task sent again
		// carries sentAgainTask and the stale commit without repeating the earlier relaunch
		// sentence.
		h2, thirdID2 := reachAfterLeftEdits(t)
		landsAFalseDeath(t, h2, thirdID2)
		h2.wantEndedTold(true, thirdID2, "after the false death's running read restored the earlier end")
		h2.mustQuiet(StreamTurnEnd{Claim: testToken})
		wantResend := sentAgainTask + task + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h2.wantPrompts(3)[2]; got.Message != wantResend {
			t.Fatalf("after the false death and running read the task was sent as %q, want\n%q", got.Message, wantResend)
		}
	})

	t.Run("an earlier untold stale commit joins a second stale adoption under a foreign turn", func(t *testing.T) {
		h, gated, _ := setup(t)
		// First stale adoption records staleEditsCommit, then its prompt fails to reach the agent
		// so LeftEdits stays untold holding [staleEditsCommit].
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		h.conn.FailPrompt(errBoom)
		if err := h.m.Handle(h.ctx, RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the first stale adoption", gated.entered)
		gated.release <- struct{}{}
		h.m.Wait()
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the first stale adoption's prompt was lost")
		h.wantEndedTold(false, "", "after the first stale adoption's prompt was lost")

		// Second send's adoption names laterEditsCommit. While it runs, a foreign turn starts,
		// confirms the task, and marks the earlier LeftEdits told by the pending id.
		h.conn.FailPrompt(nil)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{laterEditsCommit}})
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the second stale adoption", gated.entered)
		before := h.pending().ID
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, before, "once the foreign turn during the second adoption confirmed the task")
		h.wantEndedTold(true, before, "once the foreign turn during the second adoption confirmed the task")

		finishAdoption(h, gated)

		p := h.pending()
		if p.ID == before || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits: pending=%+v, want a rotated unconfirmed id", p)
		}
		wantCommits := []string{staleEditsCommit, laterEditsCommit}
		h.wantLeftEdits(wantCommits, "", "after leftEdits untells before joining the second commit")
		h.wantEndedTold(false, "", "after leftEdits took the unproven confirmation back")
		wantBoth := relaunchSentence(h.claim().EndedWork, true) + "\n\n" + task + "\n\n" + staleEditsSentence(wantCommits)
		prompts := h.wantPrompts(2)
		if prompts[1].DeliveryID != p.ID || prompts[1].Message != wantBoth {
			t.Fatalf("the prompt under %s was sent as %+v, want delivery %s:\n%q", p.ID, prompts[1], p.ID, wantBoth)
		}
	})

	// startSecondAdoptionWithUnconfirmedOutstanding sends and acknowledges prompt 1 (which carries
	// EndedWork and no LeftEdits), lets its turn wait expire so noTurn rotates the task while
	// prompt 1 stays outstanding and unconfirmed, and runs a second send's stale adoption that
	// records staleEditsCommit without any turn starting during that adoption.
	startSecondAdoptionWithUnconfirmedOutstanding := func(t *testing.T) (*harness, string, string) {
		t.Helper()
		h, gated, _ := setup(t)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		if err := h.m.Handle(h.ctx, RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the first send's adoption", gated.entered)
		gated.release <- struct{}{}
		h.m.Wait()
		first := h.wantPrompts(1)[0]
		// Prompt 1's turn wait runs out: noTurn rotates the id while prompt 1 stays outstanding
		// and unconfirmed.
		h.advance(testRPC)
		secondID := h.pending().ID
		if secondID == first.DeliveryID {
			t.Fatalf("noTurn did not rotate %s", first.DeliveryID)
		}
		// Second send's adoption names staleEditsCommit; no turn starts while it runs.
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the second send's adoption", gated.entered)
		finishAdoption(h, gated)
		p := h.pending()
		if p.ID == secondID || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits with no turn started: pending=%+v, want a rotated unconfirmed id", p)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits with an unconfirmed earlier prompt")
		return h, first.DeliveryID, p.ID
	}

	t.Run("an earlier unconfirmed prompt's turn starting after leftEdits does not mark LeftEdits told", func(t *testing.T) {
		h, firstID, thirdID := startSecondAdoptionWithUnconfirmedOutstanding(t)

		// Prompt 1's turn now starts: it carried EndedWork, never LeftEdits.
		h.must(StreamTurnStart{Claim: testToken})
		h.wantEndedTold(true, thirdID, "once the earlier prompt's turn confirmed the task")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the earlier prompt's turn confirmed the task: it never carried LeftEdits")

		// Prompt 1 finishes cleanly and its turn ends; LeftEdits stays untold and the next task
		// carries the stale-edits sentence.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: firstID, AgentInvoked: true})
		h.must(StreamTurnEnd{Claim: testToken})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the earlier prompt's turn ended, pending = %+v, want retired", p)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the earlier prompt's turn ended")

		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		wantNext := nextTask + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h.wantPrompts(3)[2]; got.Message != wantNext {
			t.Fatalf("the next task was sent as %q, want\n%q", got.Message, wantNext)
		}
	})

	t.Run("an earlier unconfirmed prompt's clean result with no matched turn start does not mark LeftEdits told", func(t *testing.T) {
		h, firstID, thirdID := startSecondAdoptionWithUnconfirmedOutstanding(t)

		// Prompt 1 finishes cleanly with no matched StreamTurnStart: promptResulted confirms the
		// task from prompt 1's own carried sentences (EndedWork only, never LeftEdits), and settles
		// the idle claim.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: firstID, AgentInvoked: true})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the earlier prompt's clean result settled the task, pending = %+v, want retired", p)
		}
		h.wantEndedTold(true, thirdID, "once promptResulted confirmed the task from prompt 1")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once promptResulted confirmed the task from prompt 1: it never carried LeftEdits")

		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		wantNext := nextTask + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h.wantPrompts(3)[2]; got.Message != wantNext {
			t.Fatalf("the next task was sent as %q, want\n%q", got.Message, wantNext)
		}
	})
}
