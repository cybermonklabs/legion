package supervise

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// staleEditsCommit is a commit the shim names when bringing a stale working copy up to date left
// the edits that no jj command had recorded in it, and laterEditsCommit one a later adoption names.
const (
	staleEditsCommit = "c45ff7e33d4899a2b99db849241fe128115021b0"
	laterEditsCommit = "9b1e0d6f2a7c4e3b8d5f1a0c6e2b7d4f9a3c8e1b"
)

// staleAdoptionLine is the line the machine writes when it records such a commit and sends the
// task naming it, as an operator reads it.
const staleAdoptionLine = "supervise: the adoption brought a stale working copy up to date and left the edits no jj command had recorded in a commit; the task names it"

// Two of leftEdits' Warn lines, whole, as an operator reads them: leftEditsMovedOnLine where the
// send that named the commit is no longer the pending task's (leftEditsUnchanged), and
// leftEditsOwedLine where the write of the commit and the task's new id failed for a cause the rule
// owes.
const (
	leftEditsMovedOnLine = "supervise: the adoption left the edits no jj command had recorded in a commit, and the task it was made for is no longer this send's; the claim's next prompt names the commit"
	leftEditsOwedLine    = "supervise: the claim that records the commits the adoption left the edits in, and its task under a new id, were not written; they are written again at the next decision"
)

// namesTheEdits is whether a prompt names the commit that holds the edits a stale working copy's
// update left and says they are there and no longer on disk, as the role reads it.
func namesTheEdits(message string) bool {
	return strings.Contains(message, "Before this task, the working copy was stale.") &&
		strings.Contains(message, "left the edits that no jj command had recorded in commit "+staleEditsCommit) &&
		strings.Contains(message, "they are no longer on disk") &&
		strings.Contains(message, "jj show "+staleEditsCommit)
}

// wantLeftEdits fails unless the claim records commits as the commits a stale working copy's
// update left the edits in, told by the confirmation of delivery by, or untold where by is "", as
// the machine holds it and as the store holds it. No commits is a claim that records none.
func (h *harness) wantLeftEdits(commits []string, by, when string) {
	h.t.Helper()
	for where, got := range map[string]LeftEdits{"the machine": h.claim().LeftEdits, "the store": h.store.load(h.token).LeftEdits} {
		if !slices.Equal(got.Commits, commits) || got.Told != (by != "") || got.ToldBy != by {
			h.t.Fatalf("%s: %s records %+v, want the commits %v told=%v by %q", when, where, got, commits, by != "", by)
		}
	}
}

// phaseOwnerOf is an adopting harness whose issue holds every phase task of run and of any later
// run (Deps.PhaseHolds), so a test that raises run has the next send drop a task of an earlier one.
func phaseOwnerOf(t *testing.T, run *uint64) *harness {
	t.Helper()
	h := newHarness(t)
	h.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
	}
	h.deps.PhaseHolds = func(_ context.Context, _ Claim, d Delivery) (bool, error) {
		return d.Generation >= *run, nil
	}
	h.restart()
	h.reach(StateReady)
	return h
}

// The prompt of a phase task is fixed before its adoption runs, and an adoption that brought a
// stale working copy up to date names the commit in which the update left the edits that no jj
// command had recorded (runtime.Adoption). The send then prompts with no text it fixed before: the
// machine records the commit on the claim (LeftEdits), moves the pending task to a new id so the
// shim's dedupe by id forwards the new text, persists both, logs it, and sends the task at once
// with the sentence that names the commit after its text. The sentence is composed from the
// claim's record at every send until a turn takes a prompt that carried it, so every later send
// carries it — after a refused prompt, after a daemon restart — though each later adoption, of a
// working copy up to date by then, names no commit. A refusal that names a commit is recorded on
// the claim the same way. An adoption that names none leaves the claim, the task and its id as
// they were. A write of the commit and the new id that the store refuses ends the send
// (leftEdits): the agent is prompted nothing, no outcome is recorded, one Error line names the
// commit, and the machine carries the commit across the rebuild, writes it once the window ends,
// and names it in the next prompt — even if that carried write is refused once more. An adoption
// that answers while a read of the claim's row is owed, after a refused claim write whose read
// failed, touches neither the claim nor the store (rereadWait): it ends the send, one Error line
// names the commit, and the machine carries the commit until the read lands, writes it once the
// window after that read ends, and names it in the next prompt. A refused write of the commit for
// a send that is no longer the pending task's, the adoption of an older send answering after the
// task moved on, ends that send too (leftEdits): one Error line names the commit, and the machine
// carries the commit across the rebuild, writes it once the window ends, and names it in the next
// prompt, which sends the task under its own id. Where the store takes that write
// (leftEditsUnchanged), the send goes on as it was, one Warn line (leftEditsMovedOnLine) says the
// claim's next prompt names the commit, and the turn of a prompt composed before the commit was
// recorded tells no record that holds it, so the next prompt names it. The machine carries the
// commit from the moment memory takes it, before any write (Machine.carriedEdits): a write of it
// that lands at once leaves nothing carried, and where that write fails for a cause the rule owes,
// which one Warn line says (leftEditsOwedLine), and a later write is refused, the commit is still
// written once the windows end and named in the next prompt, and one Error line names it at the
// refusal. Where the adoption itself failed after naming the commit and the refused write ends the
// send, that one Error line carries the adoption's error, which no outcome counts on the task.
func TestAStaleAdoptionsCommitIsNamedInTheTaskItsRoleGets(t *testing.T) {
	task := RequestDeliver{Claim: testToken, ID: "outbox:41", Task: "implement the plan", Phase: phase.Implementing, Generation: 1}
	names := runtime.Adoption{EditsCommits: []string{staleEditsCommit}}
	named := task.Task + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
	// wantNamed fails unless the pending task is the task as it was queued, under a new id, as the
	// store holds it, and the claim records the commit untold, and answers the task.
	wantNamed := func(t *testing.T, h *harness) Delivery {
		t.Helper()
		p := h.pending()
		stored, ok := h.store.delivery(testToken)
		if p.ID == task.ID || p.Task != task.Task || !ok || stored.ID != p.ID || stored.Task != p.Task {
			t.Fatalf("the pending task is %+v, stored %+v (%v); want the task as it was queued, persisted under a new id", p, stored, ok)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the adoption that named it")
		if lines := h.records.of(staleAdoptionLine); len(lines) != 1 {
			t.Fatalf("%q was written %d times, want once", staleAdoptionLine, len(lines))
		}
		return p
	}

	t.Run("an adoption that names a commit sends the task naming it, under a new id", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(names)
		h.must(task)
		sent := h.wantPrompts(1)[0]
		p := wantNamed(t, h)
		if sent.DeliveryID != p.ID || sent.Message != named {
			t.Fatalf("the agent was sent %+v, want %q under the task's new id %s", sent, named, p.ID)
		}
		h.wantBudgets(Budgets{})
	})

	t.Run("an adoption whose write of the commit lands leaves nothing carried", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(names)
		h.must(task)
		if sent := h.wantPrompts(1)[0]; !namesTheEdits(sent.Message) {
			t.Fatalf("the agent was sent %q, want the task naming %s", sent.Message, staleEditsCommit)
		}
		wantNamed(t, h)
		h.m.mu.Lock()
		carried := slices.Clone(h.m.carriedEdits.commits)
		h.m.mu.Unlock()
		if len(carried) != 0 {
			t.Fatalf("the machine carries %v once the write holding it landed in the decision that took it, want none", carried)
		}
		if lines := h.logs.lines("level=ERROR", staleEditsCommit); len(lines) != 0 {
			t.Fatalf("Error lines naming %s = %v, want none", staleEditsCommit, lines)
		}
	})

	t.Run("an adoption that names none sends the task as it was queued", func(t *testing.T) {
		h := adoptingHarness(t)
		h.must(task)
		sent := h.wantPrompts(1)[0]
		if sent.DeliveryID != task.ID || sent.Message != task.Task || namesTheEdits(sent.Message) {
			t.Fatalf("the agent was sent %+v, want the task %q as it was queued, under its id %s", sent, task.Task, task.ID)
		}
		if p := h.pending(); p.ID != task.ID || p.Task != task.Task {
			t.Fatalf("the pending task is %+v, want it as it was queued", p)
		}
		h.wantLeftEdits(nil, "", "after an adoption that named no commit")
		if lines := h.records.of(staleAdoptionLine); len(lines) != 0 {
			t.Fatalf("%q was written %d times, want never", staleAdoptionLine, len(lines))
		}
	})

	t.Run("a refused prompt's task is sent again naming the commit, whose next adoption names none", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(names)
		h.conn.RefusePrompt("the model provider refused the request")
		h.must(task)
		if refused := h.wantPrompts(1)[0]; !namesTheEdits(refused.Message) {
			t.Fatalf("the refused prompt was %q, want the task naming %s", refused.Message, staleEditsCommit)
		}
		wantNamed(t, h)

		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive) // the sweep's re-send
		if again := h.wantPrompts(2)[1]; !namesTheEdits(again.Message) {
			t.Fatalf("the re-send was %q, want the task still naming %s", again.Message, staleEditsCommit)
		}
	})

	t.Run("after a daemon restart the task is sent naming the commit", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(names)
		h.conn.FailPrompt(errBoom) // the prompt is lost on the way, so the task waits unsent
		h.must(task)
		wantNamed(t, h)

		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.conn.FailPrompt(nil)
		h.restart()
		h.observe(runtime.Alive)
		prompts := h.prompts()
		if len(prompts) != 2 || !namesTheEdits(prompts[1].Message) {
			t.Fatalf("the prompts after the restart are %+v, want the task sent again naming %s", prompts, staleEditsCommit)
		}
	})

	t.Run("a refused adoption that names a commit is recorded on the claim, and the next prompt carries it", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(names)
		h.rt.FailAdoptWorkingCopy(adoptRefusal("Command failed (exit 1): jj metaedit"))
		h.must(task)
		h.wantPrompts(0)
		if p := wantNamed(t, h); p.SendFailures != 1 {
			t.Fatalf("the pending task is %+v, want the refused adoption counted on it", p)
		}
		if lines := h.records.of(adoptRefusedLine); len(lines) != 1 {
			t.Fatalf("%q was written %d times, want once", adoptRefusedLine, len(lines))
		}

		h.rt.FailAdoptWorkingCopy(nil)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.observe(runtime.Alive) // the sweep's re-send
		if sent := h.wantPrompts(1)[0]; !namesTheEdits(sent.Message) || sent.DeliveryID != h.pending().ID {
			t.Fatalf("the agent was sent %+v, want the task naming %s", sent, staleEditsCommit)
		}
	})

	t.Run("a refused write of the commit and the new id carries the commit across the rebuild and names it in the next prompt", func(t *testing.T) {
		h := adoptingHarness(t)
		s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
		h.m.deps.Store = s
		s.refuseWhere(func(method string, c Claim) bool {
			return method == "PutClaimAndDelivery" && len(c.LeftEdits.Commits) > 0
		})
		h.rt.AnswerAdoptWorkingCopy(names)
		mark := s.mark()
		h.must(task)
		s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
		s.refuseWhere(nil)

		h.wantPrompts(0)
		p := h.pending()
		if p.ID != task.ID || p.SendFailures != 0 || p.LastSendError != "" {
			t.Fatalf("the pending task is %+v, want %s with no send failure or error recorded", p, task.ID)
		}
		h.wantBudgets(Budgets{})
		if lines := h.logs.lines("level=ERROR", staleEditsCommit); len(lines) != 1 {
			t.Fatalf("Error lines naming %s = %d (%v), want one", staleEditsCommit, len(lines), lines)
		}
		if lines := h.records.of(leftEditsOwedLine); len(lines) != 0 {
			t.Fatalf("%q was written %d times after a refusal, want never", leftEditsOwedLine, len(lines))
		}

		h.advance(testProbe)
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the window after the refusal ends")
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.observe(runtime.Alive) // the sweep's re-send
		if sent := h.wantPrompts(1)[0]; !namesTheEdits(sent.Message) {
			t.Fatalf("the next prompt was %q, want it naming %s", sent.Message, staleEditsCommit)
		}
	})

	t.Run("a second refusal of the carried write still carries the commit across the next rebuild and names it in the next prompt", func(t *testing.T) {
		h := adoptingHarness(t)
		s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
		h.m.deps.Store = s
		s.refuseWhere(func(method string, c Claim) bool {
			return method == "PutClaimAndDelivery" && len(c.LeftEdits.Commits) > 0
		})
		h.rt.AnswerAdoptWorkingCopy(names)
		mark := s.mark()
		h.must(task)
		s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
		h.wantPrompts(0)

		// Refuse the carry's own repair write once more, at the end of the first window.
		refusals := 0
		s.refuseWhere(func(_ string, c Claim) bool {
			if len(c.LeftEdits.Commits) > 0 && refusals == 0 {
				refusals++
				return true
			}
			return false
		})
		mark = s.mark()
		h.advance(testProbe)
		s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
		if got := h.store.load(h.token).LeftEdits.Commits; len(got) != 0 {
			t.Fatalf("the store holds %v after the second refusal, want none yet", got)
		}

		// Once the second window ends, the carry's write lands and the next prompt names it.
		h.advance(testProbe)
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the second window ends")
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.observe(runtime.Alive)
		if sent := h.wantPrompts(1)[0]; !namesTheEdits(sent.Message) {
			t.Fatalf("the next prompt was %q, want it naming %s", sent.Message, staleEditsCommit)
		}
	})

	t.Run("an adoption that answers while a read of the row is owed carries the commit until the read lands, and the next prompt names it", func(t *testing.T) {
		h := adoptingHarness(t)
		s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
		h.m.deps.Store = s
		// The task's prompt is lost on the way, so the task waits unsent and its send's goroutine
		// has ended (h.must waits for it): no send of the harness races the direct call below.
		h.conn.FailPrompt(errBoom)
		h.must(task)
		h.wantPrompts(1)

		// A claim write the store refuses, whose read of the row then fails: the read is owed.
		h.store.fail("ReadClaim", brokenConnection())
		s.refuseWhere(func(string, Claim) bool { return true })
		mark := s.mark()
		if err := h.handle(StreamTurnStart{Claim: h.token}); !errors.Is(err, s.err) {
			t.Fatalf("the turn start returned %v, want the store's refusal", err)
		}
		s.wantOneRefusalLast(t, mark, "")
		s.refuseWhere(nil)
		h.m.mu.Lock()
		owed := h.m.rereadOwed
		send := &sending{id: pendingID(h.m.claim.Pending), generation: h.m.claim.Generation}
		h.m.mu.Unlock()
		if owed == "" || send.id == "" {
			t.Fatalf("control: the read owed is %q and the pending task %q; want a read owed over the queued task, or this row proves nothing", owed, send.id)
		}

		// The adoption of a send of the pending task answers the commit while the read is owed.
		mark = s.mark()
		next, prompt, outcome := h.m.leftEdits(h.ctx, send, []string{staleEditsCommit}, nil)
		if outcome != leftEditsEnded || prompt != "" || !reflect.DeepEqual(next, Delivery{}) {
			t.Fatalf("leftEdits answered %+v, %q, outcome %d; want an empty delivery and prompt, and the send ended (%d)", next, prompt, outcome, leftEditsEnded)
		}
		h.m.mu.Lock()
		recorded, carried := slices.Clone(h.m.claim.LeftEdits.Commits), slices.Clone(h.m.carriedEdits.commits)
		h.m.mu.Unlock()
		if len(recorded) != 0 {
			t.Fatalf("memory's claim records %v while the read is owed, want no commit", recorded)
		}
		if stored := h.store.load(h.token).LeftEdits.Commits; len(stored) != 0 {
			t.Fatalf("the store's row records %v while the read is owed, want no commit", stored)
		}
		if asked := s.since(mark); len(asked) != 0 {
			t.Fatalf("leftEdits asked for the claim writes %v while the read is owed, want none", asked)
		}
		if !slices.Equal(carried, []string{staleEditsCommit}) {
			t.Fatalf("the machine carries %v, want %s", carried, staleEditsCommit)
		}
		if lines := h.logs.lines("level=ERROR", staleEditsCommit); len(lines) != 1 {
			t.Fatalf("Error lines naming %s = %d (%v), want one", staleEditsCommit, len(lines), lines)
		}

		h.store.fail("ReadClaim", nil)
		h.advance(testProbe) // the read's retry lands, and its window holds the carried write
		h.advance(testProbe) // the window ends, and the carried write lands
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the window after the read ends")
		h.m.mu.Lock()
		carried = slices.Clone(h.m.carriedEdits.commits)
		h.m.mu.Unlock()
		if len(carried) != 0 {
			t.Fatalf("the machine still carries %v once the write holding it landed, want none", carried)
		}
		h.conn.FailPrompt(nil)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.observe(runtime.Alive) // the sweep's send
		if sent := h.wantPrompts(2)[1]; !namesTheEdits(sent.Message) {
			t.Fatalf("the next prompt was %q, want it naming %s", sent.Message, staleEditsCommit)
		}
	})

	t.Run("a refused write of the commit for a send that is no longer the task's carries the commit across the rebuild, and the next prompt names it", func(t *testing.T) {
		h := adoptingHarness(t)
		s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
		h.m.deps.Store = s
		// The task's prompt is lost on the way, so the task waits unsent and its send's goroutine
		// has ended (h.must waits for it): no send of the harness races the direct call below.
		h.conn.FailPrompt(errBoom)
		h.must(task)
		h.wantPrompts(1)

		// The store refuses the claim write that records the commit, of a send that is neither the
		// machine's nor of the pending task: the adoption of an older send answering after the task
		// moved on.
		s.refuseWhere(func(_ string, c Claim) bool { return len(c.LeftEdits.Commits) > 0 })
		mark := s.mark()
		h.m.mu.Lock()
		send := &sending{id: "outbox:40", generation: h.m.claim.Generation}
		h.m.mu.Unlock()
		next, prompt, outcome := h.m.leftEdits(h.ctx, send, []string{staleEditsCommit}, nil)
		if outcome != leftEditsEnded || prompt != "" || !reflect.DeepEqual(next, Delivery{}) {
			t.Fatalf("leftEdits answered %+v, %q, outcome %d; want an empty delivery and prompt, and the send ended (%d)", next, prompt, outcome, leftEditsEnded)
		}
		s.wantOneRefusalLast(t, mark, "")
		s.refuseWhere(nil)
		if lines := h.logs.lines("level=ERROR", staleEditsCommit); len(lines) != 1 {
			t.Fatalf("Error lines naming %s = %d (%v), want one", staleEditsCommit, len(lines), lines)
		}
		if lines := h.records.of(leftEditsMovedOnLine); len(lines) != 0 {
			t.Fatalf("%q was written %d times after a refusal, want never", leftEditsMovedOnLine, len(lines))
		}

		h.advance(testProbe)
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the window after the refusal ends")
		h.conn.FailPrompt(nil)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.observe(runtime.Alive) // the sweep's send
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != task.ID || !namesTheEdits(sent.Message) {
			t.Fatalf("the next prompt was %+v, want the task %s naming %s", sent, task.ID, staleEditsCommit)
		}
	})

	t.Run("an adoption whose commit lands for a send that is no longer the task's leaves the claim untold by the turn of a prompt that named less", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(names)
		h.must(task)
		first := h.wantPrompts(1)[0]
		if !namesTheEdits(first.Message) || strings.Contains(first.Message, laterEditsCommit) {
			t.Fatalf("control: the agent was sent %q, want the task naming %s alone, or this row proves nothing", first.Message, staleEditsCommit)
		}

		// Before the turn of that prompt starts, the adoption of an older send answers a second
		// commit, and the store takes the claim's write of it.
		h.m.mu.Lock()
		send := &sending{id: "outbox:40", generation: h.m.claim.Generation}
		h.m.mu.Unlock()
		next, prompt, outcome := h.m.leftEdits(h.ctx, send, []string{laterEditsCommit}, nil)
		if outcome != leftEditsUnchanged || prompt != "" || !reflect.DeepEqual(next, Delivery{}) {
			t.Fatalf("leftEdits answered %+v, %q, outcome %d; want an empty delivery and prompt, and the send unchanged (%d)", next, prompt, outcome, leftEditsUnchanged)
		}
		both := []string{staleEditsCommit, laterEditsCommit}
		h.wantLeftEdits(both, "", "once the older send's adoption named the second commit")
		if lines := h.records.of(leftEditsMovedOnLine); len(lines) != 1 || lines[0].level != slog.LevelWarn {
			t.Fatalf("%q was written %v, want once, at Warn", leftEditsMovedOnLine, lines)
		}

		// The turn of the prompt that named the first commit alone tells no record that holds the
		// second.
		h.must(StreamTurnStart{Claim: testToken})
		h.wantLeftEdits(both, "", "once the turn of the prompt that named only the first commit began")
		h.must(StreamTurnEnd{Claim: testToken})
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		after := RequestDeliver{Claim: testToken, ID: "outbox:42", Task: "address the review", Phase: phase.Implementing, Generation: 1}
		h.must(after)
		want := after.Task + "\n\n" + staleEditsSentence(both)
		if sent := h.wantPrompts(2)[1]; sent.DeliveryID != after.ID || sent.Message != want {
			t.Fatalf("the next task was sent as %+v, want %q under %s", sent, want, after.ID)
		}
	})

	t.Run("a write of the commit owed and then refused leaves the commit carried, written once the windows end and named in the next prompt", func(t *testing.T) {
		h := adoptingHarness(t)
		// Every write that holds the commit fails for a cause the rule owes: the connection is lost.
		s := &refusingStore{memStore: h.store, err: brokenConnection(), now: h.clock.Now}
		h.m.deps.Store = s
		s.refuseWhere(func(_ string, c Claim) bool { return len(c.LeftEdits.Commits) > 0 })
		h.rt.AnswerAdoptWorkingCopy(names)
		// The task's prompt is lost on the way, so the task waits unsent.
		h.conn.FailPrompt(errBoom)
		h.must(task)
		h.wantPrompts(1)
		if recorded := h.claim().LeftEdits.Commits; !slices.Equal(recorded, []string{staleEditsCommit}) {
			t.Fatalf("control: memory's claim records %v after the owed write, want %s, or this row proves nothing", recorded, staleEditsCommit)
		}
		if stored := h.store.load(h.token).LeftEdits.Commits; len(stored) != 0 {
			t.Fatalf("control: the store's row records %v after the owed write, want none, or this row proves nothing", stored)
		}
		if lines := h.records.of(leftEditsOwedLine); len(lines) != 1 || lines[0].level != slog.LevelWarn {
			t.Fatalf("%q was written %v, want once, at Warn", leftEditsOwedLine, lines)
		}

		// The store now refuses the same write: the sweep's repair of the owed write is refused.
		s.failWith(checkRefusal())
		mark := s.mark()
		if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}}); !errors.Is(err, s.err) {
			t.Fatalf("the sweep returned %v, want the store's refusal", err)
		}
		s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
		s.refuseWhere(nil)
		if lines := h.logs.lines("level=ERROR", staleEditsCommit); len(lines) != 1 {
			t.Errorf("Error lines naming %s = %d (%v), want one", staleEditsCommit, len(lines), lines)
		}

		h.advance(testProbe) // the window after the refusal's read ends, and the carried write lands
		h.advance(testProbe)
		if stored := h.store.load(h.token).LeftEdits.Commits; !slices.Equal(stored, []string{staleEditsCommit}) {
			t.Errorf("the store's row records %v once the windows end, want %s", stored, staleEditsCommit)
		}
		h.conn.FailPrompt(nil)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.observe(runtime.Alive) // the sweep's send
		if sent := h.wantPrompts(2)[1]; !namesTheEdits(sent.Message) {
			t.Fatalf("the next prompt was %q, want it naming %s", sent.Message, staleEditsCommit)
		}
	})

	t.Run("a refused write of the commit named by an adoption that failed ends the send, and the one Error line carries the adoption's error", func(t *testing.T) {
		h := adoptingHarness(t)
		s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
		h.m.deps.Store = s
		s.refuseWhere(func(method string, c Claim) bool {
			return method == "PutClaimAndDelivery" && len(c.LeftEdits.Commits) > 0
		})
		h.rt.AnswerAdoptWorkingCopy(names)
		h.rt.FailAdoptWorkingCopy(adoptRefusal("Command failed (exit 1): jj metaedit"))
		mark := s.mark()
		h.must(task)
		s.wantOneRefusalLast(t, mark, "PutClaimAndDelivery")
		s.refuseWhere(nil)

		h.wantPrompts(0)
		if p := h.pending(); p.ID != task.ID || p.SendFailures != 0 || p.LastSendError != "" {
			t.Fatalf("the pending task is %+v, want %s with no send failure or error recorded: the send ended", p, task.ID)
		}
		if lines := h.records.of(adoptRefusedLine); len(lines) != 0 {
			t.Fatalf("%q was written %d times, want never: the ended send posted no outcome", adoptRefusedLine, len(lines))
		}
		lines := h.logs.lines("level=ERROR", staleEditsCommit)
		if len(lines) != 1 {
			t.Fatalf("Error lines naming %s = %d (%v), want one", staleEditsCommit, len(lines), lines)
		}
		if !strings.Contains(lines[0], "adoptionError=") || !strings.Contains(lines[0], "Command failed (exit 1): jj metaedit") {
			t.Fatalf("the Error line naming %s is %q, want it carrying the adoption's error", staleEditsCommit, lines[0])
		}

		h.advance(testProbe)
		h.wantLeftEdits([]string{staleEditsCommit}, "", "once the window after the refusal ends")
		h.rt.FailAdoptWorkingCopy(nil)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.observe(runtime.Alive) // the sweep's re-send
		if sent := h.wantPrompts(1)[0]; !namesTheEdits(sent.Message) {
			t.Fatalf("the next prompt was %q, want it naming %s", sent.Message, staleEditsCommit)
		}
	})
}

// A task sent again to a process a read found running (EndedWork.SentAgain) keeps that mark when
// the adoption of that send brings a stale working copy up to date: leftEdits gives the task a
// new id, and the mark moves to that id with it, in memory and in the store, so the prompt says
// both that the task is sent again and where the edits went. The send follows a death judged of
// the process whose take-back landed and whose relaunch was refused, as in
// TestARunningReadTellsNothingOfTheDeathItEnded, over a task of a phase, which adopts.
//
// The negative control is leftEdits rotating the task's id without moving the mark: the prompt
// then goes without the sentence of a task sent again, and the mark names an id no task holds.
func TestATaskSentAgainKeepsItsMarkWhenItsAdoptionNamesAStaleCommit(t *testing.T) {
	const task = "implement the plan"
	h := pacedHarness(t, wakeRate, func(d *Deps) {
		d.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
		}
	})
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: task, Phase: phase.Implementing})
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	refusedRelaunchKeepsTheProcess(t, h)
	readRunning(t, h)
	before := h.pending().ID
	if e := h.store.load(h.token).EndedWork; e.SentAgain != before {
		t.Fatalf("the read left the stored record %+v, want it naming the task %s sent again", e, before)
	}

	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
	sent := len(h.prompts())
	h.must(StreamTurnEnd{Claim: h.token})
	got, p := h.wantPrompts(sent + 1)[sent], h.pending()
	want := sentAgainTask + task + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
	if p.ID == before || got.DeliveryID != p.ID || got.Message != want {
		t.Fatalf("the running process was sent %q under %s, the task pending under %s (was %s); want\n%q\nunder the task's new id",
			got.Message, got.DeliveryID, p.ID, before, want)
	}
	for whose, c := range map[string]Claim{"the claim": h.claim(), "the store": h.store.load(h.token)} {
		if c.EndedWork.SentAgain != p.ID {
			t.Fatalf("%s marks %q sent again, want the task's new id %s", whose, c.EndedWork.SentAgain, p.ID)
		}
	}
}

// A turn that starts while the adoption of a task's send runs confirms the task and tells the
// claim's untold records by the task's id (confirmCarrying). When that adoption brings a stale
// working copy up to date and leftEdits gives the task a new id, what it does with that
// confirmation follows m.awaitsResult:
//
//   - With no earlier prompt of the task outstanding, the turn began before this send called
//     Prompt and is another input's: leftEdits takes back the confirmation and the handshake's
//     (takeBackConfirmation) and untells the records (moveTelling to ""), so the prompt under the
//     new id carries both sentences, a real turn later confirms and tells both records, a restart
//     before Prompt does not retire the task unserved, and an owed write failure carries the
//     take-back (carryTakeBack).
//   - With an earlier prompt of the task still outstanding, the turn may be that prompt's, which
//     never carried the new LeftEdits: leftEdits keeps the confirmation and moves ToldBy to the
//     new id (moveTelling), so a clean result of that prompt leaves LeftEdits untold for the next
//     task, and a later take-back still finds ToldBy under the new id.
//
// Negative controls: leftEdits with untellInFlight alone fails all four subtests; leftEdits
// taking back the confirmation when awaitsResult is true fails the third; and leftEdits without
// carryTakeBack fails the fourth.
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
	passAdoptions := func(ctx context.Context, gated *gatedAdoption) {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-gated.entered:
					gated.release <- struct{}{}
				}
			}
		}()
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

	t.Run("no earlier prompt is outstanding; the real turn tells both records", func(t *testing.T) {
		h, gated, want := setup(t)
		before := confirmDuringAdoption(t, h, gated)
		gated.release <- struct{}{}
		h.m.Wait()
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		passAdoptions(h.ctx, gated)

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
		if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
			t.Fatalf("stored delivery before restart = %+v (%v), want ConfirmedAt zero", stored, ok)
		}
		conn.FailPrompt(errBoom)
		conn.release <- struct{}{}
		h.m.Wait()
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		passAdoptions(h.ctx, gated)
		h.conns.Register(testToken, h.conn)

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
		h, gated, _ := setup(t)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		// Let the first adoption through so prompt 1 is sent and acknowledged.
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
		gated.release <- struct{}{}
		h.m.Wait()
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		passAdoptions(h.ctx, gated)

		p := h.pending()
		stored, ok := h.store.delivery(testToken)
		if p.ID == secondID || p.ConfirmedAt.IsZero() || !ok || stored.ConfirmedAt.IsZero() || h.claim().Handshake.ConfirmedAt.IsZero() {
			t.Fatalf("after leftEdits with an outstanding prompt: pending=%+v stored=%+v (%v) handshake=%+v; want confirmation kept under a new id",
				p, stored, ok, h.claim().Handshake)
		}
		h.wantEndedTold(true, p.ID, "after leftEdits moved ToldBy to the new id")
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after leftEdits: the earlier prompt never carried it")

		// Prompt 1 finishes cleanly: LeftEdits must stay untold for the next task.
		h.must(StreamPromptResult{Claim: testToken, DeliveryID: first.DeliveryID, AgentInvoked: true})
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the earlier prompt's turn ended")
		h.must(RequestDeliver{Claim: testToken, Task: nextTask, Phase: phase.Implementing, Generation: 6})
		wantNext := nextTask + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
		if got := h.wantPrompts(3)[2]; got.Message != wantNext {
			t.Fatalf("the next task was sent as %q, want %q", got.Message, wantNext)
		}
	})

	t.Run("an owed write failure in leftEdits carries the take-back", func(t *testing.T) {
		h, gated, _ := setup(t)
		before := confirmDuringAdoption(t, h, gated)
		// memStore's PutClaimAndDelivery fails on either of its halves' failures; failing both
		// keeps the acknowledgement's own PutDelivery from landing the row in the meantime.
		h.store.fail("PutClaim", brokenConnection())
		h.store.fail("PutDelivery", brokenConnection())
		gated.release <- struct{}{}
		h.m.Wait()
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		passAdoptions(h.ctx, gated)

		h.m.mu.Lock()
		carried := h.m.carryPending
		h.m.mu.Unlock()
		if lines := h.logs.lines("were not written; they are written again at the next decision"); !carried || len(lines) != 1 {
			t.Fatalf("after an owed failure of leftEdits' write carryPending=%v and the log holds %v, want true and one line", carried, lines)
		}
		if stored, ok := h.store.delivery(testToken); !ok || stored.ID != before || stored.ConfirmedAt.IsZero() {
			t.Fatalf("stored delivery after failed write = %+v (%v), want the old confirmed row %s", stored, ok, before)
		}
		h.store.fail("PutClaim", nil)
		h.store.fail("PutDelivery", nil)
		// The next claim write carries the unconfirmed delivery with it.
		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
			t.Fatalf("stored delivery after repair = %+v (%v), want ConfirmedAt cleared", stored, ok)
		}
		h.m.mu.Lock()
		carried = h.m.carryPending
		h.m.mu.Unlock()
		if carried {
			t.Fatal("carryPending stayed true after the carried write landed, want false")
		}
	})
}

// The role is told where a stale adoption left its edits in the next task it takes, whatever
// became of the task whose adoption left them. That task's adoption names the commit, and no
// prompt of it reaches the agent — the prompt is lost on the way — before the task is gone: the
// run moves on and the sweep's send drops it (sendPending), the workflow stops its phase
// (RetireStoppedTask), or the run moves on across a daemon restart, whose machine is built anew
// from the store. The claim is given the task of the next run, whose own adoption names no
// commit, and the prompt the agent gets names the commit and says the edits are there. Once a
// turn takes that prompt, the task after it names nothing. With the sentence held on the task
// alone, it went with the task, and the next task named no commit.
func TestAStaleAdoptionsCommitIsNamedInTheNextTaskWhenItsOwnNeverReachesTheAgent(t *testing.T) {
	for _, tc := range []struct {
		name string
		// drop takes the task of run 1 from the claim, unsent: it may raise the run the issue is
		// in.
		drop func(h *harness, run *uint64)
	}{
		{name: "the run moves on, and the sweep's send drops the task", drop: func(h *harness, run *uint64) {
			*run = 2
			h.observe(runtime.Alive)
		}},
		{name: "the workflow stops the task's phase", drop: func(h *harness, _ *uint64) {
			if retired, err := h.m.RetireStoppedTask(h.ctx, phase.Implementing, 1, 0); err != nil || !retired {
				h.t.Fatalf("the retirement of the stopped phase's task = %t, %v; want it retired", retired, err)
			}
		}},
		{name: "the run moves on across a daemon restart, and the sweep's send drops the task", drop: func(h *harness, run *uint64) {
			*run = 2
			h.restart()
			h.observe(runtime.Alive)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := uint64(1)
			h := phaseOwnerOf(t, &run)
			h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
			h.conn.FailPrompt(errBoom) // the prompt is lost on the way: none of the task reaches the agent
			h.must(RequestDeliver{Claim: testToken, ID: "outbox:41", Task: "implement the plan", Phase: phase.Implementing, Generation: 1})
			h.wantPrompts(1)
			tc.drop(h, &run)
			if p := h.claim().Pending; p != nil {
				t.Fatalf("the claim holds %+v, want the task of run 1 gone, unsent", p)
			}

			h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
			h.conn.FailPrompt(nil)
			next := RequestDeliver{Claim: testToken, ID: "outbox:42", Task: "implement the plan of run 2", Phase: phase.Implementing, Generation: 2}
			h.must(next)
			sent := h.wantPrompts(2)[1]
			if sent.DeliveryID != next.ID || !strings.HasPrefix(sent.Message, next.Task) || !namesTheEdits(sent.Message) {
				t.Fatalf("the agent was sent %+v, want the task of run 2 under its id %s, naming %s", sent, next.ID, staleEditsCommit)
			}
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})

			after := RequestDeliver{Claim: testToken, ID: "outbox:43", Task: "address the review", Phase: phase.Implementing, Generation: 2}
			h.must(after)
			if last := h.wantPrompts(3)[2]; last.DeliveryID != after.ID || last.Message != after.Task {
				t.Fatalf("the task after the turn that took the commit's prompt was sent as %+v, want %q alone under %s", last, after.Task, after.ID)
			}
		})
	}
}

// The commits a stale working copy's update left the edits in are the claim's record
// (Claim.LeftEdits), told at the confirmation of a prompt that carried their sentence and by
// nothing else (confirmCarrying). The record outlives the task whose adoption left them across a
// daemon restart, whose machine reads it back from the store, and the turn of the next task tells
// it. A later adoption that leaves more before it is told adds its commit after the first, and
// the next prompt names both. A confirmation taken back takes the telling back with it
// (moveTelling), so the next prompt names the commit again, and the turn that takes that prompt
// tells it.
func TestAStaleAdoptionsCommitsAreTheClaimsUntilATurnTakesAPromptThatNamesThem(t *testing.T) {
	task := RequestDeliver{Claim: testToken, ID: "outbox:41", Task: "implement the plan", Phase: phase.Implementing, Generation: 1}

	t.Run("the record survives a daemon restart after its task is dropped, and the next task's turn tells it", func(t *testing.T) {
		run := uint64(1)
		h := phaseOwnerOf(t, &run)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		h.conn.FailPrompt(errBoom)
		h.must(task)
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the adoption that named it")

		run = 2
		h.restart()
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the restart")
		h.observe(runtime.Alive) // the sweep, whose send drops the task of the run the issue left
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the claim holds %+v, want the task of run 1 dropped", p)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the drop")

		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.conn.FailPrompt(nil)
		h.must(RequestDeliver{Claim: testToken, ID: "outbox:42", Task: "implement the plan of run 2", Phase: phase.Implementing, Generation: 2})
		sent := h.wantPrompts(2)[1]
		if !namesTheEdits(sent.Message) {
			t.Fatalf("the task of run 2 was sent as %q, want it naming %s", sent.Message, staleEditsCommit)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "at the acknowledgement")
		h.must(StreamTurnStart{Claim: testToken})
		h.wantLeftEdits([]string{staleEditsCommit}, sent.DeliveryID, "once the task's turn began")
	})

	t.Run("a later adoption before the record is told adds its commit after the first", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		h.conn.RefusePrompt("the model provider refused the request")
		h.must(task)

		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{laterEditsCommit}})
		h.conn.FailPrompt(nil)
		h.observe(runtime.Alive) // the sweep's re-send, whose adoption finds the working copy stale again
		both := []string{staleEditsCommit, laterEditsCommit}
		again := h.wantPrompts(2)[1]
		if want := task.Task + "\n\n" + staleEditsSentence(both); again.Message != want || again.DeliveryID != h.pending().ID {
			t.Fatalf("the re-send was %+v, want %q under the task's id", again, want)
		}
		h.wantLeftEdits(both, "", "after the second adoption")
		h.must(StreamTurnStart{Claim: testToken})
		h.wantLeftEdits(both, again.DeliveryID, "once the task's turn began")
	})

	t.Run("a confirmation taken back tells the record again", func(t *testing.T) {
		h := adoptingHarness(t)
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
		h.must(task)
		first := h.wantPrompts(1)[0]
		h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
		h.must(StreamTurnStart{Claim: testToken})
		h.wantLeftEdits([]string{staleEditsCommit}, first.DeliveryID, "once the task's turn began")

		// Oh My Pi answers that prompt busy after all: the turn that confirmed it was another input's.
		h.must(StreamLateRefusal{Claim: testToken, DeliveryID: first.DeliveryID, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
		if p := h.pending(); !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after the late busy answer = %+v, want the confirmation taken back", p)
		}
		h.wantLeftEdits([]string{staleEditsCommit}, "", "after the confirmation that told it was taken back")

		h.mustQuiet(StreamTurnEnd{Claim: testToken})
		second := h.wantPrompts(2)[1]
		if !namesTheEdits(second.Message) {
			t.Fatalf("the task after the busy answer was sent as %q, want it naming %s again", second.Message, staleEditsCommit)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantLeftEdits([]string{staleEditsCommit}, second.DeliveryID, "once the task's own turn began")
	})
}

// The sentence that names the commits is composed into each prompt from the claim's record
// (Delivery.message), after the text of whatever the claim is sent while the record tells, and it
// marks the prompt as carrying it (sentences.leftEdits): a reviewer's task keeps the two sentences
// of its review round last, whether it names its round or is given them, and the daemon's own
// delivery of a relaunch's record carries it after the record's sentence, so no prompt that a
// turn can confirm leaves it out. A record a turn has told adds nothing.
func TestTheSentenceOfAStaleAdoptionsCommitsFollowsEachPromptWhileItTells(t *testing.T) {
	const task = "Continue. Phase: reviewing. Reason: as requested."
	round := reviewround.Sentences("5ab0c1d2e3f405162738495a6b7c8d9e0f1a2b3c", 2)
	sentence := staleEditsSentence([]string{staleEditsCommit})
	left := LeftEdits{Commits: []string{staleEditsCommit}, Delivery: "outbox:41"}
	told := left
	told.Told, told.ToldBy = true, "outbox:41~2"
	ended := EndedWork{At: epoch, Cause: endStopped, Generation: 1, Reported: true}
	for _, tc := range []struct {
		name     string
		role     claim.Role
		left     LeftEdits
		ended    EndedWork
		delivery Delivery
		want     string
		carried  bool
	}{
		{name: "an implementer's task", role: claim.RoleImplementer, left: left,
			delivery: Delivery{ID: "outbox:1", Task: task}, want: task + "\n\n" + sentence, carried: true},
		{name: "a reviewer's task that names its round", role: claim.RoleReviewer, left: left,
			delivery: Delivery{ID: "outbox:2", Task: task + round, RoundNamed: true}, want: task + "\n\n" + sentence + round, carried: true},
		{name: "a reviewer's task the daemon gives its round", role: claim.RoleReviewer, left: left,
			delivery: Delivery{ID: "OPERATORID", Task: task}, want: task + "\n\n" + sentence + reviewround.Sentences("", 0), carried: true},
		{name: "the relaunch's record", role: claim.RoleReviewer, left: left, ended: ended,
			delivery: Delivery{ID: relaunchTaskID(), Task: "the record"}, want: RelaunchSentence(ended) + "\n\n" + sentence, carried: true},
		{name: "a task after the record was told", role: claim.RoleImplementer, left: told,
			delivery: Delivery{ID: "outbox:3", Task: task}, want: task},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, carried := tc.delivery.message(Claim{Role: tc.role, LeftEdits: tc.left, EndedWork: tc.ended})
			if got != tc.want || carried.leftEdits != tc.carried {
				t.Fatalf("the %s is sent %q carrying the record = %v, want %q carrying it = %v", tc.role, got, carried.leftEdits, tc.want, tc.carried)
			}
		})
	}
}
