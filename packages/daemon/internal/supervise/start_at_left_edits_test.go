package supervise

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The cases of this file hold the start of the working copy at the issue's branch together with
// the rest of a send that starts it: the commits a stale working copy's update left the edits in
// (leftEdits), the hold of the task behind another claim of its issue (sendPending,
// heldBehindIssue), and what a send that fails before its prompt charges and counts (refused).

// startedTask is a task of a next change, under the id id, whose send starts the working copy at
// the branch (nextChangeTask).
func startedTask(id string) RequestDeliver {
	task := nextChangeTask()
	task.ID = id
	return task
}

// startedPrompt is the prompt of task once its start moved the working copy (movedTo): what the
// start moved first, then the task.
func startedPrompt(task string) string {
	return startedNote(nextChangeAt, movedTo) + task
}

// startedAndNamed is the prompt of startedTask once its start moved the working copy (movedTo) and
// a stale working copy's update left the edits in staleEditsCommit: what the start moved first,
// then the task, then the sentence that names the commit.
func startedAndNamed() string {
	return startedPrompt(nextChangeTask().Task) + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
}

// branchMark is the issue's mark of its generation's start at the branch as the daemon keeps it
// (Deps.BranchStarted, Deps.MarkBranchStarted): read before a start, raised after one. owe, where
// set, runs on the send's goroutine at the first write of the mark, before the adoption.
// oweAtRead runs once at the first read, before the start, and is cleared before it runs.
type branchMark struct {
	mu        sync.Mutex
	marked    bool
	writes    int
	owe       func()
	oweAtRead func()
}

func (b *branchMark) wire(d *Deps) {
	d.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) {
		b.mu.Lock()
		marked, owe := b.marked, b.oweAtRead
		b.oweAtRead = nil
		b.mu.Unlock()
		if owe != nil {
			owe()
		}
		return marked, nil
	}
	d.MarkBranchStarted = func(context.Context, Claim, Delivery) error {
		b.mu.Lock()
		b.marked = true
		b.writes++
		first, owe := b.writes == 1, b.owe
		b.mu.Unlock()
		if first && owe != nil {
			owe()
		}
		return nil
	}
}

// wantStartKept fails unless the pending task is the one queued under id and keeps the start's
// answer (movedTo), in the machine and in the store, under the id the claim holds it by.
func (h *harness) wantStartKept(id, when string) {
	h.t.Helper()
	p := h.pending()
	if p.ID != id || p.StartAt.Started == nil || *p.StartAt.Started != movedTo {
		h.t.Fatalf("%s: the pending task is %s keeping the start as %+v, want %s keeping %+v", when, p.ID, p.StartAt.Started, id, movedTo)
	}
	stored := h.store.load(h.token).Pending
	if stored == nil || stored.ID != id || stored.StartAt.Started == nil || *stored.StartAt.Started != movedTo {
		h.t.Fatalf("%s: the store holds the task as %+v, want %s keeping the start's answer %+v", when, stored, id, movedTo)
	}
}

// A send whose adoption names the commits a stale working copy's update left the edits in moves
// its task to a new id (leftEdits) after the start at the branch ran. The start's answer goes with
// the task to that id: the prompt composed again under it still begins with what the start moved
// and then names the commit, and the task keeps the answer under the new id, in memory and in the
// store. So the next send of the task, after a refused prompt, starts nothing again and still says
// what moved.
func TestAStartGoesWithItsTaskToTheIDTheAdoptionGivesIt(t *testing.T) {
	h := identityHarness(t, nil)
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
	h.conn.RefusePrompt("the model provider refused the request")

	h.must(startedTask("outbox:61"))

	h.wantCalls("StartAtBranch", 1)
	p := h.pending()
	if p.ID == "outbox:61" {
		t.Fatalf("control: the pending task kept its id %s, want the adoption's new one, or this row proves nothing", p.ID)
	}
	first := h.wantPrompts(1)[0]
	if first.DeliveryID != p.ID || first.Message != startedAndNamed() {
		t.Fatalf("the send went as %s with %q, want %s with what the start moved, the task and the commit:\n%q", first.DeliveryID, first.Message, p.ID, startedAndNamed())
	}
	h.wantStartKept(p.ID, "after the send that moved the task")

	h.conn.FailPrompt(nil)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if again := h.wantPrompts(2)[1]; again.Message != startedAndNamed() {
		t.Fatalf("the next send went with %q, want what the one start moved, the task and the commit", again.Message)
	}
}

// The stream can decide a prompt's no-turn result before the send's goroutine posts its
// acknowledgement. That result rotates the same task, keeping the answer that startRan kept
// when the start ran. The late acknowledgement adds no outstanding prompt for the answered id.
func TestAStartSurvivesANoTurnResultBeforeItsAcknowledgement(t *testing.T) {
	for _, edits := range []bool{false, true} {
		name := "without left edits"
		if edits {
			name = "with left edits"
		}
		t.Run(name, func(t *testing.T) {
			mark := &branchMark{}
			h := identityHarness(t, mark.wire)
			h.rt.ScriptStartAtBranch(movedTo)
			want := startedPrompt(nextChangeTask().Task)
			if edits {
				h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
				want = startedAndNamed()
			}
			gated := newGatedConn()
			h.conns.Register(h.token, gated)
			if err := h.m.Handle(h.ctx, startedTask("outbox:66")); err != nil {
				t.Fatal(err)
			}
			sent := waitFor(t, "the prompt whose acknowledgement is held", gated.entered)
			before := h.pending()
			if sent != before.ID || edits && sent == "outbox:66" {
				t.Fatalf("the send is %s and pending task %+v, want the adoption's pending id", sent, before)
			}
			h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent,
				Outcome: runtime.OutcomeNoTurnRun, Error: "the command ran locally"}); err != nil {
				t.Fatal(err)
			}
			next := h.pending()
			if next.ID == sent || next.Task != before.Task || next.Generation != before.Generation ||
				next.Phase != before.Phase || !next.QueuedAt.Equal(before.QueuedAt) || !next.ConfirmedAt.IsZero() {
				t.Fatalf("the early no-turn result left %+v, want the same unconfirmed task under a new id", next)
			}

			h.conns.Register(h.token, h.conn)
			gated.release <- struct{}{}
			h.m.Wait()
			h.wantCalls("StartAtBranch", 1)
			if first := gated.Prompts(); len(first) != 1 || first[0].Message != want {
				t.Errorf("the first prompt was %+v, want the task behind the start's sentence %q", first, want)
			}
			if retry := h.wantPrompts(1)[0]; retry.DeliveryID != next.ID || retry.Message != want {
				t.Errorf("the retry was %+v, want id %s with the start's sentence %q", retry, next.ID, want)
			}
			h.wantStartKept(next.ID, "after the acknowledgement that followed its no-turn result")
			if outstanding := h.outstanding(); len(outstanding) != 1 || outstanding[0] != next.ID {
				t.Fatalf("outstanding prompts are %v, want only the retry %s, not its answered predecessor %s", outstanding, next.ID, sent)
			}
		})
	}
}

// A claim write refused during a send forgets the send and rebuilds the pending task from its
// row. A no-turn result then rotates that task before the acknowledgement arrives. The start's
// answer stays on its task even though neither late outcome can keep it: startRan keeps it when
// the start runs and carries it across the rebuild. A refusal before the start answers also
// replaces the pending task's pointer, so startRan must match the rebuilt task by its id and start.
func TestAStartIsKeptWhereARefusedClaimWriteRebuildsTheClaimDuringTheSend(t *testing.T) {
	for _, at := range []string{"mark write", "mark read"} {
		t.Run(at, func(t *testing.T) {
			mark := &branchMark{}
			h := identityHarness(t, mark.wire)
			s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
			h.m.deps.Store = s
			var refused error
			refuse := func() {
				s.refuseWhere(func(string, Claim) bool { return true })
				refused = h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
				s.refuseWhere(nil)
			}
			if at == "mark read" {
				mark.oweAtRead = refuse
			} else {
				mark.owe = refuse
			}
			h.rt.ScriptStartAtBranch(movedTo)
			gated := newGatedConn()
			h.conns.Register(h.token, gated)
			if err := h.m.Handle(h.ctx, startedTask("outbox:88")); err != nil {
				t.Fatal(err)
			}
			sent := waitFor(t, "the prompt following the successful reread", gated.entered)
			if refused == nil {
				t.Fatal("control: the turn's write was not refused")
			}
			// The reread already landed. Its probe-length window withholds every claim write,
			// including the take-back below, so it must end for the no-turn result to rotate
			// the task's id before the acknowledgement. advance would wait for the gated send.
			h.clock.Advance(testProbe)
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent,
				Outcome: runtime.OutcomeNoTurnRun, Error: "the command ran locally"}); err != nil {
				t.Fatal(err)
			}
			next := h.pending()
			if next.ID == sent {
				t.Fatalf("control: the no-turn result kept task id %s, want a new id before the acknowledgement", sent)
			}
			h.conns.Register(h.token, h.conn)
			gated.release <- struct{}{}
			h.m.Wait()
			h.observe(runtime.Alive)
			h.wantCalls("StartAtBranch", 1)
			h.wantStartKept(next.ID, "after successful reread and early result")
			if retry := h.wantPrompts(1)[0]; retry.DeliveryID != next.ID || retry.Message != startedPrompt(nextChangeTask().Task) {
				t.Fatalf("the next prompt was %+v, want id %s with the one start's moved sentence", retry, next.ID)
			}
		})
	}
}

// A stale generation cannot keep a start's answer, and a late outcome cannot put that answer on
// a replacement or resurrect a retired task. A replacement deliberately has the same queue time
// and StartAt, so neither is sufficient evidence that it is the send's task.
func TestAStartAnswerStaysFencedFromOtherGenerationsAndTasks(t *testing.T) {
	for _, boundary := range []string{"stale generation", "replaced task", "retired task"} {
		t.Run(boundary, func(t *testing.T) {
			mark := &branchMark{}
			h := identityHarness(t, mark.wire)
			h.rt.ScriptStartAtBranch(movedTo)
			gated := newGatedConn()
			h.conns.Register(h.token, gated)
			handle := func(ev Event) {
				t.Helper()
				if err := h.m.Handle(h.ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			if boundary == "stale generation" {
				// The task must still owe its start when the stale outcome arrives: once the
				// start answers, startRan keeps its own answer before the prompt reaches the gate.
				mark.oweAtRead = func() {
					if err := h.m.Handle(h.ctx, PromptAcked{Claim: h.token, Generation: h.generation() - 1,
						DeliveryID: "outbox:67", Started: &movedTo}); err != nil {
						t.Error(err)
					}
					if p := h.pending(); p.StartAt.Started != nil || len(h.outstanding()) != 0 {
						t.Errorf("the stale generation changed the pending task %+v or its outstanding prompts %v", p, h.outstanding())
					}
				}
			}
			handle(startedTask("outbox:67"))
			sent := waitFor(t, "the old task's send", gated.entered)
			original := h.pending()
			if boundary == "stale generation" {
				gated.release <- struct{}{}
				h.m.Wait()
				h.wantStartKept(sent, "after the current generation's own acknowledgement")
				return
			}

			handle(StreamTurnStart{Claim: h.token})
			replacement := startedTask("outbox:68")
			replacement.Task = "implement the replacement task"
			if boundary == "replaced task" {
				handle(replacement)
				if p := h.pending(); p.ID != replacement.ID || !p.QueuedAt.Equal(original.QueuedAt) {
					t.Fatalf("the replacement is %+v, want a new task queued at the old task's exact time %s", p, original.QueuedAt)
				}
			} else {
				handle(StreamTurnEnd{Claim: h.token})
				handle(StreamPromptResult{Claim: h.token, DeliveryID: sent, AgentInvoked: true})
				if p := h.claim().Pending; p != nil {
					t.Fatalf("the completed task is still pending as %+v", p)
				}
			}
			h.conns.Register(h.token, h.conn)
			gated.release <- struct{}{}
			h.m.Wait()
			if boundary == "retired task" {
				if p := h.claim().Pending; p != nil {
					t.Fatalf("the late acknowledgement resurrected %+v", p)
				}
				h.must(replacement)
			} else {
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
			}
			h.wantCalls("StartAtBranch", 1)
			p, stored := h.pending(), h.store.load(h.token).Pending
			if p.ID != replacement.ID || p.StartAt.Started != nil || stored == nil || stored.StartAt.Started != nil {
				t.Fatalf("the later task is %+v in memory and %+v in the store, want no answer of the old task's start", p, stored)
			}
			if next := h.wantPrompts(1)[0]; next.Message != replacement.Task {
				t.Fatalf("the later task was sent %q, want %q without the old task's moved sentence", next.Message, replacement.Task)
			}
		})
	}
}

// microsecondStartStore gives a refused write's reread the precision of PostgreSQL's
// timestamptz, without changing the nanosecond queue time held by the send before that read.
type microsecondStartStore struct{ *refusingStore }

func (s microsecondStartStore) ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error) {
	c, found, err := s.refusingStore.ReadClaim(ctx, token)
	if c.Pending != nil {
		c.Pending.QueuedAt = c.Pending.QueuedAt.Truncate(time.Microsecond)
	}
	return c, found, err
}

// A send whose adoption names commits ends where the store refuses the write of the claim with the
// commits (leftEdits), and the read of the claim's row that follows gives the task's queue time at
// the microseconds PostgreSQL keeps, not the nanoseconds the send was made with. The carry of the
// start's answer names the task by its id and its start, not by its queue time (carriedStart.of),
// so once the window after the read ends, the task the row holds keeps the answer in memory and in
// the store, and its next send starts nothing again and its prompt still says what moved.
func TestAStartSurvivesARereadThatTruncatesItsQueueTimeToMicroseconds(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	h.clock.Advance(time.Microsecond - time.Duration(h.clock.Now().Nanosecond()%1000) + 123*time.Nanosecond)
	queued := h.clock.Now()
	s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
	h.m.deps.Store = microsecondStartStore{s}
	s.refuseWhere(func(method string, c Claim) bool {
		return method == "PutClaimAndDelivery" && len(c.LeftEdits.Commits) > 0
	})
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
	asked := s.mark()
	h.must(startedTask("outbox:69"))
	s.wantOneRefusalLast(t, asked, "PutClaimAndDelivery")
	s.refuseWhere(nil)
	if p := h.pending(); queued.Equal(p.QueuedAt) || !p.QueuedAt.Equal(queued.Truncate(time.Microsecond)) {
		t.Fatalf("the reread left queue time %s from %s, want fractional microseconds removed, or this row proves nothing", p.QueuedAt, queued)
	}
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(0)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	h.advance(testProbe)
	h.wantStartKept("outbox:69", "after the microsecond-precision row was read and its window ended")
	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if next := h.wantPrompts(1)[0]; next.Message != startedAndNamed() {
		t.Fatalf("the recovered prompt is %q, want the one start's moved sentence and the adoption's commit", next.Message)
	}
}

// An owed delivery write can leave an earlier send's start answered only in memory. That answer
// must survive a later adoption's refused write too, even when the adoption failed after naming
// the commits: that send posts no outcome that could keep the answer, and the earlier send's carry
// (startRan) lasts until a write holding the answer lands.
func TestAnEarlierSendsUnwrittenStartSurvivesARefusedAdoptionWrite(t *testing.T) {
	for _, adoptionFails := range []bool{false, true} {
		name := "adoption succeeds"
		if adoptionFails {
			name = "adoption refuses after naming commits"
		}
		t.Run(name, func(t *testing.T) {
			mark := &branchMark{}
			h := identityHarness(t, mark.wire)
			s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
			h.m.deps.Store = s
			mark.owe = func() { h.store.fail("PutDelivery", brokenConnection()) }
			h.rt.ScriptStartAtBranch(movedTo)
			h.conn.FailPrompt(errBoom)
			h.must(startedTask("outbox:70"))
			h.wantCalls("StartAtBranch", 1)
			if p, stored := h.pending(), h.store.load(h.token).Pending; p.StartAt.Started == nil ||
				stored == nil || stored.StartAt.Started != nil {
				t.Fatalf("the first send left %+v in memory and %+v in the store, want its start answered only in memory", p, stored)
			}
			if lines := h.logs.lines("the pending delivery is still not written"); len(lines) == 0 {
				t.Fatal("the delivery's write was not owed, or this row proves nothing")
			}
			s.refuseWhere(func(method string, c Claim) bool {
				return method == "PutClaimAndDelivery" && len(c.LeftEdits.Commits) > 0
			})
			h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
			if adoptionFails {
				h.rt.FailAdoptWorkingCopy(adoptRefusal("the adoption failed after updating the stale working copy"))
			}
			asked := s.mark()
			h.observe(runtime.Alive)
			s.wantOneRefusalLast(t, asked, "PutClaimAndDelivery")
			s.refuseWhere(nil)
			h.wantPrompts(1)
			if adoptionFails {
				if lines := h.logs.lines("level=ERROR", "adoptionError="); len(lines) != 1 {
					t.Fatalf("the ended send logged %v, want the adoption's failure beside the refused write", lines)
				}
			}

			h.store.fail("PutDelivery", nil)
			h.rt.FailAdoptWorkingCopy(nil)
			h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
			h.conn.FailPrompt(nil)
			h.advance(testProbe)
			h.wantStartKept("outbox:70", "after the later adoption's refused write was recovered")
			h.observe(runtime.Alive)
			h.wantCalls("StartAtBranch", 1)
			if next := h.wantPrompts(2)[1]; next.Message != startedAndNamed() {
				t.Fatalf("the recovered prompt is %q, want the earlier send's moved sentence and the adoption's commit", next.Message)
			}
		})
	}
}

// A send whose adoption names commits while a read of the claim's row is owed, after a claim write
// the store refused and whose read failed, ends (leftEdits, rereadWait): it prompts nothing and
// posts no outcome, so no fence keeps the start that send ran. The machine carries the start's
// answer as it carries the commits, and once the read lands and the window after it ends, the
// task the row holds, under the id it was queued with, keeps the answer in memory and in the
// store. Its next send starts nothing again and its prompt begins with what the one start moved.
func TestAStartIsKeptWhereAReadOfTheRowOwedEndsTheSend(t *testing.T) {
	var h *harness
	var s *refusingStore
	mark := &branchMark{}
	h = identityHarness(t, mark.wire)
	s = &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
	h.m.deps.Store = s
	var refusal error
	// While the send is out, after its start and before its adoption, a turn's start is written
	// and the store refuses the write, and the read of the row after it fails: the read is owed
	// when the adoption answers.
	mark.owe = func() {
		h.store.fail("ReadClaim", brokenConnection())
		s.refuseWhere(func(string, Claim) bool { return true })
		refusal = h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
		s.refuseWhere(nil)
	}
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})

	h.must(startedTask("outbox:62"))

	if refusal == nil {
		t.Fatal("control: the turn's start during the send was written, want it refused, or this row proves nothing")
	}
	if lines := h.logs.lines("level=ERROR", "a read of the claim's row is owed", staleEditsCommit); len(lines) != 1 {
		t.Fatalf("control: the adoption's commits were logged as %v, want one Error line of a read owed, or this row proves nothing", lines)
	}
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(0)

	h.store.fail("ReadClaim", nil)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	h.advance(testProbe) // the read lands, and its window holds the carried write
	h.advance(testProbe) // the window ends, and the carried write lands
	h.wantStartKept("outbox:62", "once the window after the read ends")

	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedAndNamed() {
		t.Fatalf("the next send went with %q, want what the one start moved, the task and the commit", sent.Message)
	}
}

// A send whose adoption names commits ends where the store refuses the write of the claim with the
// commits and the task under its new id (leftEdits): the machine is built again over the claim's
// row, which holds neither, and no outcome is posted. The machine carries the start's answer as it
// carries the commits, and once the window after the read ends, the task the row holds, under the
// id it was queued with, keeps the answer in memory and in the store. Its next send starts nothing
// again and its prompt begins with what the one start moved.
func TestAStartIsKeptWhereTheStoreRefusesTheWriteOfTheAdoptionsCommits(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
	h.m.deps.Store = s
	s.refuseWhere(func(method string, c Claim) bool {
		return method == "PutClaimAndDelivery" && len(c.LeftEdits.Commits) > 0
	})
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})

	asked := s.mark()
	h.must(startedTask("outbox:63"))
	s.wantOneRefusalLast(t, asked, "PutClaimAndDelivery")
	s.refuseWhere(nil)
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(0)

	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	h.advance(testProbe) // the window after the refusal ends, and the carried write lands
	h.wantStartKept("outbox:63", "once the window after the refusal ends")

	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedAndNamed() {
		t.Fatalf("the next send went with %q, want what the one start moved, the task and the commit", sent.Message)
	}
}

// A task that still owes its start at the branch is held behind another claim of its issue in a
// turn even where it adopts nothing (its daemon mints no App identity, so adopts is false), since
// the start moves the one working copy the roles share. Its hold is timed and told as an
// adoption's is: past issueHoldTold, one Warn line and one call of Deps.IssueHoldReached naming
// the held claim, its task, the claim in the turn and what holds it, and nothing more however long
// the hold lasts. The turn's end lets the start and the task go.
func TestATaskThatOwesItsStartAndAdoptsNothingIsHeldAndItsLongHoldIsToldOnce(t *testing.T) {
	r := newHoldRig(t, func(d *Deps) { d.Identity = nil })
	h := r.harness
	h.rt.ScriptStartAtBranch(movedTo)

	before := h.holdLines()
	h.must(RequestDeliver{Claim: testerToken, Task: heldTesterTask, Phase: phase.Testing, Generation: 5, StartAt: nextChangeAt})
	h.m.mu.Lock()
	adopts := h.m.adopts(*h.m.claim.Pending)
	h.m.mu.Unlock()
	if adopts {
		t.Fatal("control: the tester's task adopts the working copy, want one that only owes its start, or this row proves nothing")
	}
	h.wantHeld("while the implementer's turn runs", before)
	h.wantCalls("StartAtBranch", 0)

	r.waitAndSweep(issueHoldTold)
	r.wantTold(0, "at 10 minutes")
	r.waitAndSweep(time.Second)
	r.wantTold(1, "past 10 minutes")
	r.waitAndSweep(time.Hour)
	r.wantTold(1, "an hour later")
	h.wantCalls("StartAtBranch", 0)
	h.wantPrompts(0)

	r.implementing = false
	h.must(IssueTurnEnded{Claim: testerToken})
	h.wantCalls("StartAtBranch", 1)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedPrompt(heldTesterTask) {
		t.Fatalf("the tester was sent %q, want the task behind what the start moved", sent.Message)
	}
	r.wantTold(1, "once the task was sent")
}

// answersTold records the calls of Deps.PromptAnswersReached, which the machine makes inside its
// decision.
type answersTold struct {
	mu      sync.Mutex
	reasons []string
}

func (a *answersTold) wire(d *Deps) {
	d.PromptAnswersReached = func(_ Claim, reason string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.reasons = append(a.reasons, reason)
	}
}

func (a *answersTold) told() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.reasons...)
}

// silentCharge gives the claim one prompt failure its agent answered nothing to, the run of silent
// charges an answer ends (answeredLive) and a failure that is no answer leaves.
func (h *harness) silentCharge() {
	h.t.Helper()
	h.m.mu.Lock()
	h.m.claim.Budgets.PromptFailures = 1
	h.m.mu.Unlock()
}

// A start the shim refuses is the shim's answer about the workspace, as a refused adoption is, and
// no failure at the send's site charges anything: it charges nothing and ends the claim's run of
// silent charges. It is counted on the pending task as an answered failure, so its third refusal
// tells the issue's architect once that the task keeps failing, and the owning architect is told
// of the refusal itself once, with the shim's words, at the first.
func TestARefusedStartChargesNothingIsToldOnceAndCountsAsAnAnsweredFailure(t *testing.T) {
	var mu sync.Mutex
	var tellings []string
	answers := &answersTold{}
	h := identityHarness(t, func(d *Deps) {
		answers.wire(d)
		d.StartAtRefused = func(_ context.Context, _ Claim, _ Delivery, reason string) error {
			mu.Lock()
			defer mu.Unlock()
			tellings = append(tellings, reason)
			return nil
		}
	})
	const conflict = "Bookmark legion/LEGION-209 is conflicted. The working copy did not move."
	h.rt.FailStartAtBranch(startRefusal(conflict))
	h.silentCharge()

	h.must(startedTask("outbox:64"))
	h.wantBudgets(Budgets{})
	if got := answers.told(); len(got) != 0 {
		t.Fatalf("told %q after one refused start, want nothing yet", got)
	}

	h.observe(runtime.Alive)
	h.observe(runtime.Alive) // the third refusal: the prompt-failure limit
	h.wantCalls("StartAtBranch", 3)
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	h.wantBudgets(Budgets{})
	h.wantCalls("Suspend", 0)
	got := answers.told()
	if len(got) != 1 {
		t.Fatalf("told %d times after three refused starts, want once that the task keeps failing: %q", len(got), got)
	}
	for _, want := range []string{"outbox:64", conflict, "3 sends of this task have failed"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the notice's reason %q does not name %q", got[0], want)
		}
	}
	mu.Lock()
	told := append([]string(nil), tellings...)
	mu.Unlock()
	if len(told) != 1 || !strings.Contains(told[0], conflict) {
		t.Fatalf("the owning architect was told %q, want one telling of the refusal with the shim's words", told)
	}
}

// A mark of the start at the branch that the daemon's store could not read or write is no answer
// of the far side: it charges nothing, leaves the claim's run of silent charges as it was, counts
// no answered failure, so three of them tell the architect nothing, and a send it failed goes again
// at once on a hello that came while that send was out. Once the mark is written, the task goes
// behind what the one start moved.
func TestAMarkThatCouldNotBeWrittenCountsNoAnswerAndGoesAgainOnAHelloDuringTheSend(t *testing.T) {
	var h *harness
	var mu sync.Mutex
	writes := 0
	answers := &answersTold{}
	h = identityHarness(t, func(d *Deps) {
		answers.wire(d)
		d.BranchStarted = func(context.Context, Claim, Delivery) (bool, error) { return false, nil }
		d.MarkBranchStarted = func(_ context.Context, c Claim, _ Delivery) error {
			mu.Lock()
			writes++
			n := writes
			mu.Unlock()
			if n == 1 {
				// The shim reconnects while the first send is out.
				_ = h.m.Handle(h.ctx, StreamHello{Claim: c.Token, Generation: c.Generation})
			}
			if n <= 3 {
				return errBoom
			}
			return nil
		}
	})
	written := func() int {
		mu.Lock()
		defer mu.Unlock()
		return writes
	}
	h.rt.ScriptStartAtBranch(movedTo)
	h.silentCharge()

	h.must(startedTask("outbox:65"))
	if n := written(); n != 2 {
		t.Fatalf("the mark was written %d times, want twice: the send, and the send again on the hello that came while it was out", n)
	}
	h.wantCalls("StartAtBranch", 1)
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	h.wantBudgets(Budgets{PromptFailures: 1})

	h.observe(runtime.Alive) // the third failed send: an answered failure would reach the limit
	if n := written(); n != 3 {
		t.Fatalf("the mark was written %d times, want three", n)
	}
	if got := answers.told(); len(got) != 0 {
		t.Fatalf("told %q after three sends the mark failed, want nothing: no failure of the mark is an answer", got)
	}
	h.wantBudgets(Budgets{PromptFailures: 1})
	h.wantCalls("Suspend", 0)

	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedPrompt(nextChangeTask().Task) {
		t.Fatalf("sent %q, want the task behind what the one start moved", sent.Message)
	}
}
