package supervise

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A turn that starts while the adoption of a task's send runs confirms the task and tells the
// claim's untold records by the task's id (confirmCarrying). When that adoption brings a stale
// working copy up to date (leftEdits), the task keeps its one id, and what becomes of that
// confirmation splits on !m.awaitsResult() && m.confirmationInDoubt():
//
//   - With no earlier prompt outstanding and the confirmation still in doubt, the turn began
//     before this send called Prompt and belongs to another input: leftEdits takes back the
//     task's and handshake's confirmations (takeBackConfirmation) and untells the records
//     (untellBy). Subtest 1 verifies that the prompt composed again carries both sentences and
//     the real turn later confirms and tells both records. Subtest 2 verifies that a restart after
//     leftEdits' write and before Prompt does not retire the unserved task and sends it again with
//     both sentences. Subtest 4 verifies that an owed write failure in leftEdits carries the
//     take-back so a later claim-only write cannot move the stored claim beside the old confirmed
//     delivery, and the unserved task stays pending and is sent with both sentences once writes
//     recover.
//   - With an earlier prompt of the task still outstanding, the turn may be that prompt's, which
//     never carried the new LeftEdits: leftEdits keeps the confirmation and its telling. Subtest 3
//     verifies that the earlier prompt's clean result leaves LeftEdits untold for the next task.
//   - With a clean result of an earlier prompt already in hand while the later send's adoption
//     runs, confirmationInDoubt is false, since ranTask names the task's one id: leftEdits keeps
//     the confirmation and its telling. The result answered the later send as well
//     (sending.resulted), so that send writes no prompt (answeredBeforePrompt). Subtest 5 verifies
//     that the served task retires at the turn's end without being sent again, that the next task
//     names only the stale commit, and that a false death before the turn's end still reads the
//     earlier launch's end as told by the prompt that ran.
//   - With an earlier stale adoption's commit still untold, a foreign turn that starts during a
//     second stale adoption confirms the task and marks that earlier LeftEdits told under the
//     pending id. Because leftEdits runs its take-back and untelling before LeftEdits.with joins
//     the new commit, both commits stay untold and are named in the prompt composed again.
//     Subtest 6 verifies that memory, store, and that prompt name both commits.
//   - With an earlier prompt of the task still outstanding and unconfirmed when a later send's
//     stale adoption records LeftEdits, a turn tells only what every prompt of the task's id
//     written to the process carried (creditSentences): neither the earlier prompt's turn starting
//     (beginTurn) nor its clean result arriving with no matched turn start (promptResulted) marks
//     LeftEdits told, and the next task carries the stale-edits sentence. Subtests 7 and 8 verify
//     both paths.
//   - The join keeps one rule whether the send is still the pending task's or not: it never drops
//     commits whose telling a confirmation in doubt holds. A record told by the pending task's id
//     while that confirmation is in doubt goes back to untold before the join, and the carry holds
//     the whole joined record across a refused write (leftEdits). The two retirements of a task a
//     turn has taken, by a newer task (queue) and by the workflow's stop (RetireStoppedTask), keep
//     the same rule for the task they retire (untellInFlight). Subtest 9 holds a row for each
//     reachable cell of the state table below, or one row for a group of cells whose outcome an
//     axis does not change, each named by its cell, and rows for those retirements, of a task
//     whose confirmation is in doubt and of one whose confirmation stands, and reads the record and
//     the let-go's telling after the join, the stored confirmation, and the commits the next
//     prompt that runs names. That prompt's turn tells them where every prompt of its id written
//     to the process named them; where an earlier prompt of the id named other commits, or none,
//     the turn tells nothing, and the task after it names them and its turn tells them: told
//     twice, never not at all.
//
// The state table of the join. Its axes: (a) the send is still the pending task's and goes on
// with its prompt composed again (moves) or not (stays: an older send's adoption answering after
// the task moved on); (b) a prompt of the task awaits its result (awaitsResult); (c) the pending
// task's confirmation is in doubt (confirmationInDoubt), stands (a clean result set ranTask, or the
// machine knows of no send whose answer is still to come and of no prompt that awaits its result,
// though a rebuild after a refused write forgets a send still out (5)), or there is none, (3) for a
// moving send; (d) the record is untold, told by the pending id or told by another id; (e) the
// claim write lands, fails for a cause the rule owes, or is refused (5). Kept is the record keeping
// its commits, untold, with the adoption's after them; replaced is the adoption's commits in their
// place. All is a row for each write; any is one row for every write.
//
//	cell, as its rows are named              a      b    c       d           e    outcome
//	moves, turn during the adoption          moves  no   doubt   pending id  all  kept (the take-back)
//	moves, earlier prompt's turn             moves  yes  doubt   pending id  all  kept (the rule)
//	moves, clean result                      moves  no   stands  pending id  any  replaced
//	stays, in doubt                          stays  any  doubt   pending id  all  kept (the rule)
//	stays, clean result                      stays  no   stands  pending id  any  replaced
//	moves, untold; stays, untold             any    any  any     untold      any  kept (4)
//	moves, past task; stays, past task       any    any  any     another id  any  replaced (4)
//	moves, earlier prompt's turn, past task  moves  yes  doubt   another id  any  replaced (4)
//	no row (1)                               any    any  none    pending id  any  replaced
//	unreachable (2)                          any    yes  stands  any         -    -
//
// The numbers in the table name these reasons:
//
//  1. Every take-back of a confirmation in doubt untells what it told (refused, takeBackPending,
//     leftEdits, letGo and interrupted through untellInFlight). The one take-back that leaves a
//     record told by the pending id with no confirmation standing is interrupted's of a
//     confirmation that stands: its turn read the record, so the join replaces the commits, as
//     for a record told by another id. No row reaches it here.
//  2. A clean result (promptResulted) forgets every prompt outstanding as it sets ranTask, and
//     after it only an outcome of a send could add one: its acknowledgement, or a held send's
//     wait running out (keepHeldPrompt). While the send moves, that outcome is its own, still to
//     come. Where the send stays, fenceOutcome drops the outcome of any send in flight at the
//     result, which the result marked answered (sending.resulted), and sendPending sends no
//     confirmed task, so no later send has one. A clean result and a prompt that awaits its result
//     do not meet, whether the send moves or stays.
//  3. While the send moves, its answer is still to come but for one that came while the adoption
//     ran: a result that ran a turn, which sets ranTask to the pending id, or a no-turn answer,
//     which takes the confirmation back or leaves a prompt awaiting, and marks the send answered,
//     so it writes no prompt. So doubt, for a moving send, is a confirmation set and ranTask not
//     the pending id, and (b) picks the branch.
//  4. Untold, the record keeps its commits in every cell, since the join keeps an untold record
//     and tells nothing. Told by another id, the commits are replaced in every cell, since a turn
//     read them: a let-go that takes a confirmed task back untells first what its doubt holds
//     (interrupted), a task retires as served only once no result of it is pending (settle), and
//     the retirements of a task a turn has taken, by a newer task (queue) and by the workflow's
//     stop (RetireStoppedTask), untell first what the task's doubt holds (untellInFlight). A row of
//     each branch stands for each group, and told by another id the moving branch has three.
//     Untold, each branch has one more, which reaches the cell through one of those two
//     retirements of a task whose confirmation told the record in doubt: "stays, untold by a newer
//     task's retirement", where a foreign turn confirmed the task during the adoption of its send,
//     which then stays, and "moves, untold by the workflow's stop", where a turn confirmed it while
//     its acknowledged prompt awaited its result, and the next task's send moves. "moves, past
//     task retired by a newer task after its clean result" reaches the told-by-another-id cell
//     through the newer task's retirement of a task whose confirmation stands: the clean result of
//     its prompt came while its turn still ran, so the retirement leaves the telling alone (the
//     rule's guard on the doubt), and the join replaces the commits that turn read. "moves, earlier
//     prompt's turn, past task" stands for the cell where an earlier prompt waits on its result and
//     the confirmation is in doubt: there only the rule's guard that the record is told by the
//     pending id (l.ToldBy == told) keeps the past task's telling. "moves, past task" stands for
//     the cells where none waits: there the take-back clears the confirmation before the rule reads
//     it, so that guard changes nothing. For a send that stays, (b) matters only through (c).
//  5. Owed, memory holds what a landed write leaves and the next decision makes the write
//     (repair, with the take-back carried: carryTakeBack), so owed rows are made only where the
//     untelling decides. Refused, memory is built again over the row, which still reads the
//     record told by the pending id, and reread joins the carry, the whole joined record, back
//     untold; where the record is kept untold or replaced, the row and the carry give the same
//     record back. After a refused write the rebuilt machine knows of no send or prompt
//     outstanding and holds the stored confirmation in doubt, and where that confirmation is the
//     one that stood when leftEdits' write was refused, the turn's end takes it back and sends the
//     task again (TestARefusedLeftEditsRewriteTakesBackOnlyTheConfirmationItInvalidated): in the
//     take-back cell it is the foreign turn's, and that task never reached the agent. That is the
//     refusal's, not the join's, so the refused rows assert only the commits the next prompt
//     names, the task's sent again or the next task's. A read of the row owed (rereadWait) is no
//     cell: that decision touches neither memory nor the store. Nor is a refusal of another
//     decision's claim write while a send adopts. The rebuild forgets that send and the prompts
//     outstanding (giveBackHeld, build), so at the send's join confirmationInDoubt reads false and
//     a record told by the pending id is replaced, though that send's own outcome can still pass
//     fenceOutcome and a busy refusal then takes the confirmation back. That is doubt that lives
//     only in memory, lost at the rebuild after a refused write, and it is not covered here.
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
	// wait expire, so noTurn charges it while it stays outstanding under the task's one id, starts
	// the sweep's second send of that id, whose adoption names staleEditsCommit, and confirms the
	// task with prompt 1's turn while that adoption is paused. It returns the task's id.
	startSecondAdoptionUnderOutstandingPrompt := func(t *testing.T) (*harness, *gatedAdoption, string) {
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
		// Prompt 1's turn wait runs out: noTurn keeps the id, and prompt 1 stays outstanding.
		h.advance(testRPC)
		if id, outstanding := h.pending().ID, h.outstanding(); id != first.DeliveryID || !slices.Equal(outstanding, []string{id}) {
			t.Fatalf("after the turn wait ran out the task is %s with %v outstanding, want its one id %s still outstanding", id, outstanding, first.DeliveryID)
		}
		// The sweep starts a second send whose adoption names a stale commit; prompt 1's turn
		// starts while that adoption is out and confirms the task.
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the second send's adoption", gated.entered)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		h.wantEndedTold(true, first.DeliveryID, "once the outstanding prompt's turn confirmed the task")
		return h, gated, first.DeliveryID
	}

	t.Run("no earlier prompt is outstanding; the real turn tells both records", func(t *testing.T) {
		h, gated, want := setup(t)
		before := confirmDuringAdoption(t, h, gated)
		finishAdoption(h, gated)

		p := h.pending()
		stored, ok := h.store.delivery(testToken)
		if p.ID != before || !p.ConfirmedAt.IsZero() || !ok || !stored.ConfirmedAt.IsZero() || !h.claim().Handshake.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits: pending=%+v stored=%+v (%v) handshake=%+v; want the task's one id %s with confirmation and handshake cleared",
				p, stored, ok, h.claim().Handshake, before)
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
		if realID != before {
			t.Fatalf("the task was sent again under %s, want its one id %s", realID, before)
		}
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
		if sentID != before {
			t.Fatalf("Prompt carried id %s, want the task's one id %s", sentID, before)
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
		h, gated, id := startSecondAdoptionUnderOutstandingPrompt(t)
		finishAdoption(h, gated)

		p := h.pending()
		stored, ok := h.store.delivery(testToken)
		if p.ID != id || p.ConfirmedAt.IsZero() || !ok || stored.ConfirmedAt.IsZero() || h.claim().Handshake.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits with an outstanding prompt: pending=%+v stored=%+v (%v) handshake=%+v; want confirmation kept under the task's one id %s",
				p, stored, ok, h.claim().Handshake, id)
		}
		h.wantEndedTold(true, id, "after leftEdits kept the confirmation and its telling")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits: the earlier prompt never carried it")

		// Prompt 1 finishes cleanly: LeftEdits must stay untold for the next task.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true})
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
			h, gated, id := startSecondAdoptionUnderOutstandingPrompt(t)
			// Prompt 1's clean result lands while the second send's adoption is still running and
			// before StreamTurnEnd: it clears the outstanding prompt and records ranTask under
			// the task's id, ending confirmationInDoubt.
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true}); err != nil {
				t.Fatal(err)
			}
			finishAdoption(h, gated)

			p := h.pending()
			stored, ok := h.store.delivery(testToken)
			if p.ID != id || p.ConfirmedAt.IsZero() || !ok || stored.ID != p.ID || stored.ConfirmedAt.IsZero() || h.claim().Handshake.ConfirmedAt.IsZero() {
				t.Fatalf("after leftEdits with a proved confirmation: pending=%+v stored=%+v (%v) handshake=%+v; want confirmation kept under the task's one id %s",
					p, stored, ok, h.claim().Handshake, id)
			}
			h.wantEndedTold(true, id, "after leftEdits kept the confirmation and its telling")
			h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits: the earlier prompt never carried it")
			return h, id
		}

		// When the turn ends normally, the served task retires without being sent again, and the
		// next task carries only the stale commit sentence.
		h, id := reachAfterLeftEdits(t)
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the proved turn ended, pending = %+v, want the served task retired", p)
		}
		if stored, ok := h.store.delivery(testToken); ok {
			t.Fatalf("after the proved turn ended, store still holds delivery %+v, want none", stored)
		}
		// Prompt 1 alone: its clean result answered the in-flight send, which writes no prompt
		// (answeredBeforePrompt), and nothing is sent again at turn end.
		h.wantPrompts(1)
		h.wantEndedTold(true, id, "after the served task retired")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the served task retired")

		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		wantNext := nextTask + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h.wantPrompts(2)[1]; got.Message != wantNext {
			t.Fatalf("the next task was sent as %q, want\n%q", got.Message, wantNext)
		}

		// When a false death lands before the turn ends, ranTask, which names the task's one id,
		// keeps the earlier launch's end told after the running read restores it, so the task
		// sent again carries sentAgainTask and the stale commit without repeating the earlier
		// relaunch sentence.
		h2, id2 := reachAfterLeftEdits(t)
		landsAFalseDeath(t, h2, id2)
		h2.wantEndedTold(true, id2, "after the false death's running read restored the earlier end")
		h2.mustQuiet(StreamTurnEnd{Claim: testToken})
		wantResend := sentAgainTask + task + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h2.wantPrompts(2)[1]; got.Message != wantResend {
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
		if p.ID != before || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits: pending=%+v, want the task's one id %s unconfirmed", p, before)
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
	// EndedWork and no LeftEdits), lets its turn wait expire, so noTurn charges it while it stays
	// outstanding and unconfirmed under the task's one id, and runs a second send's stale adoption
	// that records staleEditsCommit without any turn starting during that adoption. It returns the
	// task's id.
	startSecondAdoptionWithUnconfirmedOutstanding := func(t *testing.T) (*harness, string) {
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
		// Prompt 1's turn wait runs out: noTurn keeps the id, and prompt 1 stays outstanding and
		// unconfirmed.
		h.advance(testRPC)
		if id, outstanding := h.pending().ID, h.outstanding(); id != first.DeliveryID || !slices.Equal(outstanding, []string{id}) {
			t.Fatalf("after the turn wait ran out the task is %s with %v outstanding, want its one id %s still outstanding", id, outstanding, first.DeliveryID)
		}
		// Second send's adoption names staleEditsCommit; no turn starts while it runs.
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the second send's adoption", gated.entered)
		finishAdoption(h, gated)
		p := h.pending()
		if p.ID != first.DeliveryID || !p.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits with no turn started: pending=%+v, want the task's one id %s unconfirmed", p, first.DeliveryID)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits with an unconfirmed earlier prompt")
		return h, p.ID
	}

	t.Run("an earlier unconfirmed prompt's turn starting after leftEdits does not mark LeftEdits told", func(t *testing.T) {
		h, id := startSecondAdoptionWithUnconfirmedOutstanding(t)

		// Prompt 1's turn now starts: it carried EndedWork, never LeftEdits.
		h.must(StreamTurnStart{Claim: testToken})
		h.wantEndedTold(true, id, "once the earlier prompt's turn confirmed the task")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the earlier prompt's turn confirmed the task: it never carried LeftEdits")

		// Prompt 1 finishes cleanly and its turn ends; LeftEdits stays untold and the next task
		// carries the stale-edits sentence.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true})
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
		h, id := startSecondAdoptionWithUnconfirmedOutstanding(t)

		// Prompt 1 finishes cleanly with no matched StreamTurnStart: promptResulted confirms the
		// task with the sentences every prompt of its id carried (EndedWork only, since prompt 1
		// never carried LeftEdits), and settles the idle claim.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: id, AgentInvoked: true})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("after the earlier prompt's clean result settled the task, pending = %+v, want retired", p)
		}
		h.wantEndedTold(true, id, "once promptResulted confirmed the task from prompt 1")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once promptResulted confirmed the task from prompt 1: it never carried LeftEdits")

		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		wantNext := nextTask + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h.wantPrompts(3)[2]; got.Message != wantNext {
			t.Fatalf("the next task was sent as %q, want\n%q", got.Message, wantNext)
		}
	})

	// The join's state table, a row per reachable cell or group of cells (the doc comment above
	// says which and why). Each row reaches its cell, makes the join with the claim write
	// landing, failing for a cause the rule owes or refused by the rule, and reads what told
	// twice, never not at all asks of it: the record the join leaves and the telling of the
	// let-go's record, in memory and in the store, the pending task's stored confirmation, and
	// the commits the next prompt that runs names, which that prompt's turn then tells.
	t.Run("the join never drops commits whose telling a confirmation in doubt holds", func(t *testing.T) {
		type write int
		const (
			lands write = iota
			owed
			refused
		)
		// endedBy is the confirmation that tells the let-go's record after the join: none, the
		// pending task's under the id it holds then, or the past task's (cell.past).
		type endedBy int
		const (
			endedUntold endedBy = iota
			endedByPending
			endedByPast
		)
		// cell is a cell of the table reached: join makes the join, letting a paused adoption
		// through or answering an older send's adoption; first is the task's id where an earlier
		// prompt of it is still outstanding and past the prompt of a past task whose turn told the
		// record, "" for none; goesOn is whether the send whose adoption the join lets through is
		// the past task's, retired while it adopted, and goes on to prompt the text it was composed
		// with.
		type cell struct {
			join        func(t *testing.T, w write)
			first, past string
			goesOn      bool
		}
		handle := func(t *testing.T, h *harness, ev Event) {
			t.Helper()
			if err := h.m.Handle(h.ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		adopts := func(h *harness, commits ...string) {
			h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: commits})
		}
		ready := func(t *testing.T, h *harness) {
			t.Helper()
			handle(t, h, RequestReady{Claim: testToken, Generation: h.generation(), Session: session})
		}
		sweep := func(t *testing.T, h *harness) {
			t.Helper()
			handle(t, h, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})
		}
		letThrough := func(t *testing.T, h *harness, gated *gatedAdoption, what string) {
			t.Helper()
			waitFor(t, what, gated.entered)
			gated.release <- struct{}{}
			h.m.Wait()
		}
		paused := func(h *harness, gated *gatedAdoption) func(*testing.T, write) {
			return func(*testing.T, write) { finishAdoption(h, gated) }
		}
		// older is the adoption of an older send answering commit after the task moved on, as the
		// older-send rows of TestAStaleAdoptionsCommitIsNamedInTheTaskItsRoleGets make it.
		older := func(h *harness, commit string) func(*testing.T, write) {
			return func(t *testing.T, w write) {
				t.Helper()
				h.m.mu.Lock()
				send := &sending{id: "outbox:40", generation: h.m.claim.Generation}
				h.m.mu.Unlock()
				want := leftEditsUnchanged
				if w == refused {
					want = leftEditsEnded
				}
				if _, _, outcome := h.m.leftEdits(h.ctx, send, []string{commit}, nil); outcome != want {
					t.Fatalf("the older send's leftEdits answered outcome %d, want %d", outcome, want)
				}
			}
		}
		// lostFirstPrompt: the first send's adoption records staleEditsCommit and its prompt is
		// lost on the way, so the record stays untold and no prompt of the task is outstanding;
		// the sweep's send then adopts, held by the gate, and its adoption names laterEditsCommit.
		lostFirstPrompt := func(t *testing.T, h *harness, gated *gatedAdoption) {
			t.Helper()
			adopts(h, staleEditsCommit)
			h.conn.FailPrompt(errBoom)
			ready(t, h)
			letThrough(t, h, gated, "the first send's adoption")
			h.conn.FailPrompt(nil)
			h.wantLeftEdits([]string{staleEditsCommit}, "", "once the first send's prompt was lost")
			adopts(h, laterEditsCommit)
			sweep(t, h)
			waitFor(t, "the second send's adoption", gated.entered)
		}
		// earlierPromptOutstanding: the first send's prompt, naming staleEditsCommit, is
		// acknowledged and its wait for a turn runs out (noTurn), so it stays outstanding under
		// the task's one id; the sweep's send of that id adopts, held by the gate, and a turn
		// starts, taken for the earlier prompt's, which tells the record by the task's id.
		earlierPromptOutstanding := func(t *testing.T, h *harness, gated *gatedAdoption) string {
			t.Helper()
			adopts(h, staleEditsCommit)
			ready(t, h)
			letThrough(t, h, gated, "the first send's adoption")
			first := h.wantPrompts(1)[0].DeliveryID
			h.advance(testRPC)
			if id, outstanding := h.pending().ID, h.outstanding(); id != first || !slices.Equal(outstanding, []string{first}) {
				t.Fatalf("after the turn wait ran out the task is %s with %v outstanding, want its one id %s still outstanding", id, outstanding, first)
			}
			adopts(h, laterEditsCommit)
			sweep(t, h)
			waitFor(t, "the second send's adoption", gated.entered)
			handle(t, h, StreamTurnStart{Claim: testToken})
			h.wantLeftEdits([]string{staleEditsCommit}, first, "once the earlier prompt's turn confirmed the task")
			return first
		}
		// promptConfirmed: the first send's adoption names commits, its prompt is acknowledged,
		// and a turn starts for it; later adoptions are let through.
		promptConfirmed := func(t *testing.T, h *harness, gated *gatedAdoption, commits ...string) string {
			t.Helper()
			adopts(h, commits...)
			ready(t, h)
			waitFor(t, "the first send's adoption", gated.entered)
			finishAdoption(h, gated)
			first := h.wantPrompts(1)[0].DeliveryID
			h.must(StreamTurnStart{Claim: testToken})
			return first
		}
		// pastTask: a task whose prompt named staleEditsCommit ran a turn that told the record,
		// and retired once that turn ended; later adoptions are still held by the gate.
		pastTask := func(t *testing.T, h *harness, gated *gatedAdoption) string {
			t.Helper()
			adopts(h, staleEditsCommit)
			ready(t, h)
			letThrough(t, h, gated, "the past task's adoption")
			past := h.wantPrompts(1)[0].DeliveryID
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			if p := h.claim().Pending; p != nil {
				t.Fatalf("once the past task's turn ended, pending = %+v, want it retired", p)
			}
			h.wantLeftEdits([]string{staleEditsCommit}, past, "once the past task retired")
			return past
		}
		deliverNext := RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6}
		deliverAfter := RequestDeliver{Claim: testToken, Task: "the task after", Phase: phase.Implementing, Generation: 7}
		// sentByTheJoin is the prompt the join composed again under the task's id.
		sentByTheJoin := func(t *testing.T, h *harness, _ cell) fake.Prompt {
			prompts := h.prompts()
			return prompts[len(prompts)-1]
		}
		// busyThenSentAgain: the agent answers the pending prompt busy, which answers the earlier
		// prompt still outstanding where there is one, since both carry the task's one id; the
		// turn the agent is in ends; the task is sent again.
		busyThenSentAgain := func(t *testing.T, h *harness, _ cell) fake.Prompt {
			t.Helper()
			sent := len(h.prompts())
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: h.pending().ID, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			return h.wantPrompts(sent + 1)[sent]
		}
		// turnEndsThenNextTask: the turn ends, the task a clean result proved retires, and the
		// next task is sent.
		turnEndsThenNextTask := func(t *testing.T, h *harness, _ cell) fake.Prompt {
			t.Helper()
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			if p := h.claim().Pending; p != nil {
				t.Fatalf("once the turn ended, pending = %+v, want the task the clean result proved retired", p)
			}
			sent := len(h.prompts())
			h.must(deliverNext)
			return h.wantPrompts(sent + 1)[sent]
		}
		// refusedTurnEnds: the turn ends over the machine built again after a refused write.
		// Whether it still holds the task then is the refusal's, not the join's (5), so this takes
		// the next prompt either way: the task's sent again where the claim still holds it, the
		// next task's where it is gone.
		refusedTurnEnds := func(t *testing.T, h *harness, _ cell) fake.Prompt {
			t.Helper()
			sent := len(h.prompts())
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			switch {
			case h.claim().Pending == nil:
				h.must(deliverNext)
			case len(h.prompts()) == sent:
				h.observe(runtime.Alive) // the sweep's send
			}
			return h.wantPrompts(sent + 1)[sent]
		}
		// pastBusyThenTurnEnds: the agent answers busy the prompt the past task's send went on to
		// make, the turn the agent is in ends, and the task the claim holds is sent.
		pastBusyThenTurnEnds := func(t *testing.T, h *harness, c cell) fake.Prompt {
			t.Helper()
			h.must(StreamLateRefusal{Claim: testToken, DeliveryID: c.past, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
			sent := len(h.prompts())
			h.mustQuiet(StreamTurnEnd{Claim: testToken})
			return h.wantPrompts(sent + 1)[sent]
		}

		movesInDoubtToldByPending := func(t *testing.T, h *harness, gated *gatedAdoption) cell {
			t.Helper()
			lostFirstPrompt(t, h, gated)
			handle(t, h, StreamTurnStart{Claim: testToken})
			h.wantLeftEdits([]string{staleEditsCommit}, h.pending().ID, "once the foreign turn confirmed the task")
			return cell{join: paused(h, gated)}
		}
		movesOutstandingToldByPending := func(t *testing.T, h *harness, gated *gatedAdoption) cell {
			t.Helper()
			return cell{join: paused(h, gated), first: earlierPromptOutstanding(t, h, gated)}
		}
		staysInDoubtToldByPending := func(t *testing.T, h *harness, gated *gatedAdoption) cell {
			t.Helper()
			first := promptConfirmed(t, h, gated, staleEditsCommit)
			h.wantLeftEdits([]string{staleEditsCommit}, first, "once the prompt's turn confirmed the task")
			return cell{join: older(h, laterEditsCommit), first: first}
		}
		rows := []struct {
			name  string
			moves bool
			write write
			reach func(t *testing.T, h *harness, gated *gatedAdoption) cell
			// joined is the record after the join, untold; ended is who tells the let-go's
			// record then; confirmed is whether the store holds the pending task confirmed.
			joined    []string
			ended     endedBy
			confirmed bool
			// next reaches the next prompt that runs, which names the commits named.
			next  func(t *testing.T, h *harness, c cell) fake.Prompt
			named []string
			// answered is whether an answer of the task reached the moving send before its prompt
			// was written, so that send writes none (answeredBeforePrompt).
			answered bool
		}{
			{
				name: "moves, turn during the adoption; the write lands", moves: true, write: lands,
				reach:  movesInDoubtToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedUntold, confirmed: false,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, turn during the adoption; the write is owed", moves: true, write: owed,
				reach:  movesInDoubtToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedUntold, confirmed: false,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, turn during the adoption; the write is refused", moves: true, write: refused,
				reach:  movesInDoubtToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: refusedTurnEnds, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, earlier prompt's turn; the write lands", moves: true, write: lands,
				reach:  movesOutstandingToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, earlier prompt's turn; the write is owed", moves: true, write: owed,
				reach:  movesOutstandingToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, earlier prompt's turn; the write is refused", moves: true, write: refused,
				reach:  movesOutstandingToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: refusedTurnEnds, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, clean result", moves: true, write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					c := movesOutstandingToldByPending(t, h, gated)
					handle(t, h, StreamPromptResult{Claim: testToken, DeliveryID: c.first, AgentInvoked: true})
					return c
				},
				joined: []string{laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: turnEndsThenNextTask, named: []string{laterEditsCommit}, answered: true,
			},
			{
				name: "moves, untold", moves: true, write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					lostFirstPrompt(t, h, gated)
					return cell{join: paused(h, gated)}
				},
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedUntold, confirmed: false,
				next: sentByTheJoin, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, untold by the workflow's stop", moves: true, write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					adopts(h, staleEditsCommit)
					ready(t, h)
					letThrough(t, h, gated, "the stopped task's adoption")
					stopped := h.wantPrompts(1)[0].DeliveryID
					h.must(StreamTurnStart{Claim: testToken})
					h.wantLeftEdits([]string{staleEditsCommit}, stopped, "once a turn confirmed the task while its prompt awaited its result")
					h.m.mu.Lock()
					sending := h.m.send != nil
					h.m.mu.Unlock()
					if outstanding := h.outstanding(); sending || !slices.Equal(outstanding, []string{stopped}) {
						t.Fatalf("before the stop, a send in flight %v and prompts outstanding %v; want none in flight and %s outstanding", sending, outstanding, stopped)
					}
					if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, h.pending().Generation, 0); err != nil || !retired {
						t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
					}
					h.must(deliverNext)
					adopts(h, laterEditsCommit)
					handle(t, h, StreamTurnEnd{Claim: testToken})
					waitFor(t, "the next task's adoption", gated.entered)
					return cell{join: paused(h, gated), past: stopped}
				},
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedUntold, confirmed: false,
				next: sentByTheJoin, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "moves, past task", moves: true, write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					past := pastTask(t, h, gated)
					adopts(h, laterEditsCommit)
					handle(t, h, deliverNext)
					waitFor(t, "the next task's adoption", gated.entered)
					handle(t, h, StreamTurnStart{Claim: testToken})
					h.wantLeftEdits([]string{staleEditsCommit}, past, "once a turn confirmed the next task")
					return cell{join: paused(h, gated), past: past}
				},
				joined: []string{laterEditsCommit}, ended: endedByPast, confirmed: false,
				next: busyThenSentAgain, named: []string{laterEditsCommit},
			},
			{
				name: "moves, earlier prompt's turn, past task", moves: true, write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					past := pastTask(t, h, gated)
					adopts(h)
					handle(t, h, deliverNext)
					letThrough(t, h, gated, "the next task's first adoption")
					first := h.wantPrompts(2)[1].DeliveryID
					h.advance(testRPC)
					if id, outstanding := h.pending().ID, h.outstanding(); id != first || !slices.Equal(outstanding, []string{first}) {
						t.Fatalf("after the turn wait ran out the next task is %s with %v outstanding, want its one id %s still outstanding", id, outstanding, first)
					}
					adopts(h, laterEditsCommit)
					sweep(t, h)
					waitFor(t, "the next task's second adoption", gated.entered)
					handle(t, h, StreamTurnStart{Claim: testToken})
					if h.pending().ConfirmedAt.IsZero() {
						t.Fatal("the turn did not confirm the next task")
					}
					h.wantLeftEdits([]string{staleEditsCommit}, past, "once the earlier prompt's turn confirmed the next task")
					return cell{join: paused(h, gated), first: first, past: past}
				},
				joined: []string{laterEditsCommit}, ended: endedByPast, confirmed: true,
				next: busyThenSentAgain, named: []string{laterEditsCommit},
			},
			{
				name: "moves, past task retired by a newer task after its clean result", moves: true, write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					adopts(h, staleEditsCommit)
					ready(t, h)
					letThrough(t, h, gated, "the past task's adoption")
					past := h.wantPrompts(1)[0].DeliveryID
					h.must(StreamTurnStart{Claim: testToken})
					h.wantLeftEdits([]string{staleEditsCommit}, past, "once the past task's turn confirmed it")
					h.must(StreamPromptResult{Claim: testToken, DeliveryID: past, AgentInvoked: true})
					if p := h.pending(); p.ID != past {
						t.Fatalf("once the clean result came while its turn ran, pending = %+v, want %s still pending", p, past)
					}
					h.must(deliverNext)
					if p := h.pending(); p.Task != nextTask {
						t.Fatalf("once the next task was delivered, pending = %+v, want it in the place of %s", p, past)
					}
					adopts(h, laterEditsCommit)
					handle(t, h, StreamTurnEnd{Claim: testToken})
					waitFor(t, "the next task's adoption", gated.entered)
					return cell{join: paused(h, gated), past: past}
				},
				joined: []string{laterEditsCommit}, ended: endedByPast, confirmed: false,
				next: sentByTheJoin, named: []string{laterEditsCommit},
			},
			{
				name: "stays, in doubt; the write lands", write: lands,
				reach:  staysInDoubtToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "stays, in doubt; the write is owed", write: owed,
				reach:  staysInDoubtToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "stays, in doubt; the write is refused", write: refused,
				reach:  staysInDoubtToldByPending,
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "stays, clean result", write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					c := staysInDoubtToldByPending(t, h, gated)
					h.must(StreamPromptResult{Claim: testToken, DeliveryID: c.first, AgentInvoked: true})
					return c
				},
				joined: []string{laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: turnEndsThenNextTask, named: []string{laterEditsCommit},
			},
			{
				name: "stays, untold", write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					first := promptConfirmed(t, h, gated)
					older(h, staleEditsCommit)(t, lands)
					h.wantLeftEdits([]string{staleEditsCommit}, "", "once an older send's adoption named the first commit")
					return cell{join: older(h, laterEditsCommit), first: first}
				},
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedByPending, confirmed: true,
				next: busyThenSentAgain, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "stays, untold by a newer task's retirement", write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					lostFirstPrompt(t, h, gated)
					taken := h.pending().ID
					handle(t, h, StreamTurnStart{Claim: testToken})
					h.wantLeftEdits([]string{staleEditsCommit}, taken, "once the foreign turn confirmed the task")
					handle(t, h, deliverNext)
					if p := h.pending(); p.Task != nextTask {
						t.Fatalf("once the next task was delivered, pending = %+v, want it in the place of %s", p, taken)
					}
					return cell{join: paused(h, gated), past: taken, goesOn: true}
				},
				joined: []string{staleEditsCommit, laterEditsCommit}, ended: endedUntold, confirmed: false,
				next: pastBusyThenTurnEnds, named: []string{staleEditsCommit, laterEditsCommit},
			},
			{
				name: "stays, past task", write: lands,
				reach: func(t *testing.T, h *harness, gated *gatedAdoption) cell {
					t.Helper()
					past := pastTask(t, h, gated)
					adopts(h)
					handle(t, h, deliverNext)
					waitFor(t, "the next task's adoption", gated.entered)
					finishAdoption(h, gated)
					h.must(StreamTurnStart{Claim: testToken})
					h.wantLeftEdits([]string{staleEditsCommit}, past, "once a turn confirmed the next task")
					return cell{join: older(h, laterEditsCommit), first: h.pending().ID, past: past}
				},
				joined: []string{laterEditsCommit}, ended: endedByPast, confirmed: true,
				next: busyThenSentAgain, named: []string{laterEditsCommit},
			},
		}
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				h, gated, _ := setup(t)
				c := row.reach(t, h, gated)
				s := &refusingStore{memStore: h.store, now: h.clock.Now}
				switch row.write {
				case owed:
					s.err = brokenConnection()
					failed := false
					s.refuseWhere(func(_ string, cl Claim) bool {
						if failed || !slices.Contains(cl.LeftEdits.Commits, laterEditsCommit) {
							return false
						}
						failed = true
						return true
					})
				case refused:
					s.err = checkRefusal()
					s.refuseWhere(func(_ string, cl Claim) bool { return slices.Contains(cl.LeftEdits.Commits, laterEditsCommit) })
				}
				h.m.mu.Lock()
				h.m.deps.Store = s
				h.m.mu.Unlock()
				sent, mark := len(h.prompts()), s.mark()
				c.join(t, row.write)
				if row.write != lands {
					if asked := s.since(mark); !slices.ContainsFunc(asked, func(call string) bool { return strings.HasSuffix(call, refusedCall) }) {
						t.Fatalf("control: the join asked for %v, no write of it failed, or this row proves nothing", asked)
					}
				}
				switch row.write {
				case owed:
					// Any decision makes the owed write first (repair).
					h.must(StreamToolStep{Claim: testToken, Tool: "read"})
				case refused:
					s.refuseWhere(nil)
					h.advance(testProbe) // the window after the refusal ends, and the carried write lands
				}

				mem := h.claim()
				if mem.Pending == nil {
					t.Fatal("after the join the claim holds no pending task")
				}
				h.wantLeftEdits(row.joined, "", "after the join")
				by := map[endedBy]string{endedUntold: "", endedByPending: mem.Pending.ID, endedByPast: c.past}[row.ended]
				h.wantEndedTold(by != "", by, "after the join")
				if stored, ok := h.store.delivery(testToken); !ok || stored.ID != mem.Pending.ID || stored.ConfirmedAt.IsZero() == row.confirmed {
					t.Fatalf("after the join the store holds %+v (%v), want %s confirmed=%v", stored, ok, mem.Pending.ID, row.confirmed)
				}
				prompts := h.prompts()
				switch {
				case row.moves && row.write != refused && !row.answered:
					if len(prompts) != sent+1 || prompts[sent].DeliveryID != mem.Pending.ID || !strings.HasSuffix(prompts[sent].Message, staleEditsSentence(row.joined)) {
						t.Fatalf("after the join the agent was sent %+v, want one more prompt under %s naming %v", prompts[sent:], mem.Pending.ID, row.joined)
					}
				case c.goesOn:
					if len(prompts) != sent+1 || prompts[sent].DeliveryID != c.past {
						t.Fatalf("after the join the agent was sent %+v, want one more prompt, the past task's send going on under %s", prompts[sent:], c.past)
					}
				case len(prompts) != sent:
					t.Fatalf("after the join the agent was sent %+v, want no prompt", prompts[sent:])
				}

				got := row.next(t, h, c)
				if !strings.HasSuffix(got.Message, staleEditsSentence(row.named)) || strings.Count(got.Message, "the working copy was stale") != 1 {
					t.Fatalf("the next prompt that runs was sent as %q, want it naming %v", got.Message, row.named)
				}
				// The shim answers a later prompt of an id it holds from the record an earlier one
				// started, so the turn tells the record only where every prompt of got's id sent to
				// the process named these commits (creditSentences). Where an earlier one named
				// other commits, or none, the turn tells nothing, and the task after it names them
				// again and its turn tells them: told twice, never not at all.
				prompts = h.prompts()
				retold := slices.ContainsFunc(prompts[:len(prompts)-1], func(p fake.Prompt) bool {
					return p.DeliveryID == got.DeliveryID && !strings.HasSuffix(p.Message, staleEditsSentence(row.named))
				})
				h.must(StreamTurnStart{Claim: testToken})
				if !retold {
					h.wantLeftEdits(row.named, got.DeliveryID, "once the turn of the next prompt that runs confirmed it")
					return
				}
				h.wantLeftEdits(row.named, "", "once the turn of a prompt whose id went earlier with other words confirmed it")
				h.must(StreamTurnEnd{Claim: testToken})
				if p := h.claim().Pending; p != nil {
					t.Fatalf("once the turn of the prompt that ran ended, pending = %+v, want it retired", p)
				}
				sent = len(h.prompts())
				h.must(deliverAfter)
				after := h.wantPrompts(sent + 1)[sent]
				if !strings.HasSuffix(after.Message, staleEditsSentence(row.named)) || strings.Count(after.Message, "the working copy was stale") != 1 {
					t.Fatalf("the task after was sent as %q, want it naming %v again", after.Message, row.named)
				}
				h.must(StreamTurnStart{Claim: testToken})
				h.wantLeftEdits(row.named, after.DeliveryID, "once the turn of the task after confirmed it")
			})
		}
	})
}

// microsecondConfirmationStore reads the task's and handshake's confirmations at PostgreSQL's
// timestamptz precision, rather than the nanoseconds memory held before the refused write.
type microsecondConfirmationStore struct{ *refusingStore }

func (s microsecondConfirmationStore) ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error) {
	c, found, err := s.refusingStore.ReadClaim(ctx, token)
	c.Handshake.ConfirmedAt = c.Handshake.ConfirmedAt.Truncate(time.Microsecond)
	if c.Pending != nil {
		c.Pending.ConfirmedAt = c.Pending.ConfirmedAt.Truncate(time.Microsecond)
	}
	return c, found, err
}

// refuseAnotherReady is refuseAReady after an earlier refused write's read: the store refuses the
// claim write of the agent's repeated ready in its turn, and the read after that refusal lands
// once more.
func refuseAnotherReady(h *harness, s *refusingStore) {
	h.t.Helper()
	reads := len(h.records.of(RereadLine))
	s.refuseCalls("PutClaim")
	err := h.m.Handle(h.ctx, RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
	s.refuseWhere(nil)
	if !errors.Is(err, s.err) {
		h.t.Fatalf("fixture: the repeated ready answered %v, want the store's refusal of its claim write", err)
	}
	if got := len(h.records.of(RereadLine)); got != reads+1 {
		h.t.Fatalf("fixture: the read after the repeated ready's refusal was logged %d times in all, want %d", got, reads+1)
	}
}

// A leftEdits rewrite whose combined write of the claim and the task the store refuses leaves the
// task under its one id beside the commits it still owes. Only the confirmation that stood when
// that rewrite ran is taken back, since no prompt that confirmed it carried the sentence the
// rewrite added. A confirmation made later under the same id waits for its own prompt's result:
//
//   - a later send's turn across a restart: the next send of the task carries the stale-edits
//     sentence and is acknowledged; the daemon restarts before the turn's confirmation is
//     written, the restart question confirms the task, and its turn's result settles it.
//   - a refused repeated-ready write in that turn: the same, with a refused claim write of the
//     agent's repeated ready during the turn, whose read builds the doubt again.
//   - the confirmation the refused rewrite invalidated: a foreign turn confirms the task while the
//     adoption is held, with no earlier prompt outstanding, and the rewrite's write is refused;
//     the read gives that confirmation at microsecond precision. At the foreign turn's end the
//     same task goes out again under its id, carrying both sentences.
func TestARefusedLeftEditsRewriteTakesBackOnlyTheConfirmationItInvalidated(t *testing.T) {
	const task = "implement the plan"
	identity := func(h *harness) {
		h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
		}
	}
	// acknowledgedAcrossARestart refuses the rewrite of the first send, lets the read's window
	// end, sends the task again under its id, and restarts the daemon after that prompt's
	// acknowledgement and before any confirmation; the restart question finds the agent
	// streaming. It answers the task's id.
	acknowledgedAcrossARestart := func(t *testing.T, h *harness, s *refusingStore) string {
		t.Helper()
		h.reach(StateReady)
		s.refuseWhere(func(method string, c Claim) bool {
			return method == "PutClaimAndDelivery" && c.LeftEdits.Tells()
		})
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		mark := s.mark()
		h.must(RequestDeliver{Claim: h.token, Task: task, Phase: phase.Implementing})
		s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
		s.refuseWhere(nil)
		h.wantPrompts(0)
		id := h.pending().ID
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.advance(testProbe)
		if row := h.store.load(h.token); row.Pending == nil || row.Pending.ID != id || !row.LeftEdits.Tells() || row.LeftEdits.Delivery != id {
			t.Fatalf("fixture: the recovery stored the task %+v and the edits %+v, want the untold commit beside %s", row.Pending, row.LeftEdits, id)
		}
		h.observe(runtime.Alive)
		want := task + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if sent := h.wantPrompts(1)[0]; sent.DeliveryID != id || sent.Message != want {
			t.Fatalf("fixture: the next send is %+v, want %s carrying %q", sent, id, want)
		}
		if stored, ok := h.store.delivery(h.token); !ok || stored.ID != id || stored.DeliveredAt.IsZero() || !stored.ConfirmedAt.IsZero() {
			t.Fatalf("fixture: before the restart the store holds %+v (held %t), want %s acknowledged and unconfirmed", stored, ok, id)
		}
		restartWithNoShim(h)
		theAgentsWord(h, id)
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the restart question, which carried no sentence")
		return id
	}
	// servedByItsOwnResult ends the turn with no result and holds the task, in memory and in the
	// store, unretired with no prompt sent; then the prompt's own result retires it once.
	servedByItsOwnResult := func(t *testing.T, h *harness, id string) {
		t.Helper()
		if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
			t.Fatalf("agent_end: %v", err)
		}
		wantStillInDoubt(h, id, "agent_end")
		h.wantPrompts(1)
		if err := h.handleQuiet(StreamPromptResult{Claim: h.token, DeliveryID: id, AgentInvoked: true}); err != nil {
			t.Fatalf("the prompt's result: %v", err)
		}
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the result naming %s left the claim holding %+v, want the task retired", id, p)
		}
		h.advance(pastARestartsBound)
		wantRetiredOnce(h, id, 1)
		if retired := strings.Count(strings.Join(h.store.deliveryLog(), "\n"), "retire "+id); retired != 1 {
			t.Fatalf("the store retired %s %d times, want once", id, retired)
		}
	}

	t.Run("a later send's turn across a restart is served by its own result", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim(), identity)
		id := acknowledgedAcrossARestart(t, h, s)
		servedByItsOwnResult(t, h, id)
	})

	t.Run("a refused repeated-ready write in that turn takes nothing back", func(t *testing.T) {
		h, s := refusingHarness(t, queuedClaim(), identity)
		id := acknowledgedAcrossARestart(t, h, s)
		refuseAnotherReady(h, s)
		if stored := wantStoredConfirmed(h, id); stored.Ran {
			t.Fatalf("the rebuilt task %+v records a result, want none", stored)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the refused repeated ready")
		h.advance(testProbe)
		servedByItsOwnResult(t, h, id)
	})

	t.Run("the confirmation the refused rewrite invalidated is taken back", func(t *testing.T) {
		c := queuedClaim()
		c.Generation = 1
		c.Handshake = EntryHandshake{Entry: 2, Generation: 5}
		c.EndedWork = EndedWork{At: epoch, Cause: endDisplaced, Generation: 1, Turn: true,
			Background: true, Kinds: []string{"subagent"}, Reported: true}
		var gated *gatedAdoption
		h, s := refusingHarness(t, c, identity, func(h *harness) {
			gated = &gatedAdoption{Runtime: h.rt, entered: make(chan string, 1), release: make(chan struct{}, 1)}
			h.deps.Runtime = gated
			h.deps.Store = microsecondConfirmationStore{h.deps.Store.(*refusingStore)}
		})
		h.reach(StateRegistered)
		h.must(RequestDeliver{Claim: testToken, Task: task, Phase: phase.Implementing, Entry: 2, Generation: 5})
		// The first send's adoption records staleEditsCommit and its prompt is lost, so the record
		// stays untold and no prompt of the task is outstanding.
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		h.conn.FailPrompt(errBoom)
		if err := h.m.Handle(h.ctx, RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the first send's adoption", gated.entered)
		gated.release <- struct{}{}
		h.m.Wait()
		h.conn.FailPrompt(nil)
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the first send's prompt was lost")
		// The sweep's send adopts, held by the gate, and its adoption names laterEditsCommit; a
		// foreign turn starts and confirms the task, telling both records by the task's id.
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{laterEditsCommit}})
		if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the second send's adoption", gated.entered)
		source := h.pending().ID
		h.clock.Advance(123 * time.Nanosecond)
		if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
			t.Fatal(err)
		}
		confirmed := wantStoredConfirmed(h, source).ConfirmedAt
		h.wantLeftEdits([]string{staleEditsCommit}, source, "once the foreign turn confirmed the task")
		h.wantEndedTold(true, source, "once the foreign turn confirmed the task")
		if h.claim().Handshake.ConfirmedAt.IsZero() {
			t.Fatal("fixture: the foreign turn did not confirm the handshake")
		}

		sent, mark := len(h.prompts()), s.mark()
		s.refuseWhere(func(_ string, cl Claim) bool { return slices.Contains(cl.LeftEdits.Commits, laterEditsCommit) })
		gated.release <- struct{}{}
		h.m.Wait()
		s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
		s.refuseWhere(nil)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		if got := h.pending().ConfirmedAt; got.Equal(confirmed) || !got.Equal(confirmed.Truncate(time.Microsecond)) {
			t.Fatalf("fixture: the read gave the confirmation %s of %s, want its fractional microseconds removed", got, confirmed)
		}
		h.advance(testProbe) // the window after the refusal ends, and the carried write lands
		both := []string{staleEditsCommit, laterEditsCommit}
		h.wantLeftEdits(both, "", "after the recovery")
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

		if err := h.handleQuiet(StreamTurnEnd{Claim: testToken}); err != nil {
			t.Fatalf("the foreign turn's end: %v", err)
		}
		p := h.pending()
		stored, ok := h.store.delivery(testToken)
		if p.ID != source || !ok || stored.ID != p.ID {
			t.Fatalf("after the foreign turn's end the claim holds %s and the store %+v (held %t), want both on the task's one id %s", p.ID, stored, ok, source)
		}
		if !p.ConfirmedAt.IsZero() || !stored.ConfirmedAt.IsZero() || !h.claim().Handshake.ConfirmedAt.IsZero() || !h.store.load(testToken).Handshake.ConfirmedAt.IsZero() {
			t.Fatalf("after the take-back the task is confirmed at %s (stored %s) and the handshake at %s, want both cleared",
				p.ConfirmedAt, stored.ConfirmedAt, h.claim().Handshake.ConfirmedAt)
		}
		h.wantLeftEdits(both, "", "after the take-back")
		h.wantEndedTold(false, "", "after the take-back")
		if deliveryRetired(h, source) {
			t.Fatalf("the store retired %s as served (delivery writes %v), want it taken back", source, h.store.deliveryLog())
		}
		want := relaunchSentence(h.claim().EndedWork, true) + "\n\n" + task + "\n\n" + staleEditsSentence(both)
		if prompts := h.prompts()[sent:]; len(prompts) != 1 || prompts[0].DeliveryID != p.ID || prompts[0].Message != want || p.Task != task {
			t.Fatalf("after the foreign turn's end the agent was sent %+v for the task %q, want one prompt of %q under %s:\n%q", prompts, p.Task, task, p.ID, want)
		}
	})
}
