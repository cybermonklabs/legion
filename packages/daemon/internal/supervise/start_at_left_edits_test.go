package supervise

import (
	"context"
	"errors"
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

// A send whose adoption names the commits a stale working copy's update left the edits in composes
// its task's prompt again (leftEdits) after the start at the branch ran, and the task keeps its one
// id. The start's answer stays with the task: the prompt composed again still begins with what the
// start moved and then names the commit, and the task keeps the answer, in memory and in the
// store. So the next send of the task, after a refused prompt, starts nothing again and still says
// what moved.
func TestAStartStaysWithItsTaskWhenItsAdoptionNamesCommits(t *testing.T) {
	h := identityHarness(t, nil)
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})
	h.conn.RefusePrompt("the model provider refused the request")

	h.must(startedTask("outbox:61"))

	h.wantCalls("StartAtBranch", 1)
	p := h.pending()
	if p.ID != "outbox:61" {
		t.Fatalf("the adoption moved the pending task to %s, want its one id outbox:61", p.ID)
	}
	first := h.wantPrompts(1)[0]
	if first.DeliveryID != p.ID || first.Message != startedAndNamed() {
		t.Fatalf("the send went as %s with %q, want %s with what the start moved, the task and the commit:\n%q", first.DeliveryID, first.Message, p.ID, startedAndNamed())
	}
	h.wantStartKept(p.ID, "after the send whose adoption named the commit")

	h.conn.FailPrompt(nil)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if again := h.wantPrompts(2)[1]; again.Message != startedAndNamed() {
		t.Fatalf("the next send went with %q, want what the one start moved, the task and the commit", again.Message)
	}
}

// The stream can decide a prompt's no-turn result before the send's goroutine posts its
// acknowledgement. That result takes the task back under its one id, keeping the answer that
// startRan kept when the start ran. The late acknowledgement adds no outstanding prompt: the
// result answered that send (sending.resulted), so its outcome is fenced off.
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
			if sent != before.ID || sent != "outbox:66" {
				t.Fatalf("the send is %s and pending task %+v, want the task's one id outbox:66", sent, before)
			}
			h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
			if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent,
				Outcome: runtime.OutcomeNoTurnRun, Error: "the command ran locally"}); err != nil {
				t.Fatal(err)
			}
			next := h.pending()
			if next.ID != sent || next.Task != before.Task || next.Generation != before.Generation ||
				next.Phase != before.Phase || !next.QueuedAt.Equal(before.QueuedAt) || !next.ConfirmedAt.IsZero() {
				t.Fatalf("the early no-turn result left %+v, want the same unconfirmed task under its one id %s", next, sent)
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
				t.Fatalf("outstanding prompts are %v, want only the retry's %s", outstanding, next.ID)
			}
		})
	}
}

// A claim write refused during a send forgets the send and rebuilds the pending task from its
// row. A no-turn result, or a late refusal of the prompt, then takes that task back before the
// acknowledgement arrives. Either answer marks the forgotten send answered (sending.resulted), so
// its late acknowledgement leaves no prompt outstanding and arms no turn wait, and the next sweep
// sends the task. The start's answer stays on its task even though neither late outcome can keep
// it: startRan keeps it when the start runs and carries it across the rebuild. A refusal before
// the start answers also replaces the pending task's pointer, so startRan must match the rebuilt
// task by its id and start.
func TestAStartIsKeptWhereARefusedClaimWriteRebuildsTheClaimDuringTheSend(t *testing.T) {
	answers := []struct {
		name   string
		answer func(h *harness, sent string) Event
	}{
		{name: "a no-turn result", answer: func(h *harness, sent string) Event {
			return StreamPromptResult{Claim: h.token, DeliveryID: sent, Outcome: runtime.OutcomeNoTurnRun, Error: "the command ran locally"}
		}},
		{name: "a late refusal", answer: func(h *harness, sent string) Event {
			return StreamLateRefusal{Claim: h.token, DeliveryID: sent, Outcome: runtime.OutcomePromptRefused, Error: "the model provider refused the request"}
		}},
	}
	for _, at := range []string{"mark write", "mark read"} {
		for _, answer := range answers {
			t.Run(at+", "+answer.name, func(t *testing.T) {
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
				// including the take-back below, so it must end for the answer's take-back to land
				// before the acknowledgement. advance would wait for the gated send.
				h.clock.Advance(testProbe)
				if err := h.m.Handle(h.ctx, answer.answer(h, sent)); err != nil {
					t.Fatal(err)
				}
				next := h.pending()
				h.m.mu.Lock()
				unsaved := h.m.unsaved
				h.m.mu.Unlock()
				if next.ID != sent || unsaved {
					t.Fatalf("control: %s left the task at %s with its write unsaved = %t, want its one id %s written back before the acknowledgement", answer.name, next.ID, unsaved, sent)
				}
				h.conns.Register(h.token, h.conn)
				gated.release <- struct{}{}
				h.m.Wait()
				if outstanding := h.outstanding(); len(outstanding) != 0 || h.armed(TimerTurn) {
					t.Fatalf("the answered send's acknowledgement left %v outstanding and its turn wait armed = %t, want neither", outstanding, h.armed(TimerTurn))
				}
				h.observe(runtime.Alive)
				h.wantCalls("StartAtBranch", 1)
				h.wantStartKept(next.ID, "after successful reread and early answer")
				if retry := h.wantPrompts(1)[0]; retry.DeliveryID != next.ID || retry.Message != startedPrompt(nextChangeTask().Task) {
					t.Fatalf("the next prompt was %+v, want id %s with the one start's moved sentence", retry, next.ID)
				}
			})
		}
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
// commits and its task (leftEdits): the machine is built again over the claim's row, which holds
// neither the commits nor the start's answer, and no outcome is posted. The machine carries the
// start's answer as it carries the commits, and once the window after the read ends, the task the
// row holds keeps the answer in memory and in the store. Its next send starts nothing again and
// its prompt begins with what the one start moved.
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
	commits, err := h.m.roleCommits(h.ctx)
	adopts := h.m.adopts(*h.m.claim.Pending, commits)
	h.m.mu.Unlock()
	if err != nil {
		t.Fatalf("whether the tester commits in its phase: %v", err)
	}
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

// heldStartAnswer holds the runtime's successful answer before startRan can keep it. It uses the
// same embedded-runtime pattern as gatedRuntime, but leaves Suspend and the other calls ungated.
type heldStartAnswer struct {
	runtime.Runtime
	entered chan string
	release chan struct{}
}

func holdStartAnswer(h *harness) *heldStartAnswer {
	h.t.Helper()
	g := &heldStartAnswer{Runtime: h.m.deps.Runtime, entered: make(chan string, 1), release: make(chan struct{}, 1)}
	h.m.deps.Runtime = g
	h.t.Cleanup(func() { close(g.release) })
	return g
}

func (g *heldStartAnswer) StartAtBranch(ctx context.Context, loc runtime.Locator, at runtime.StartAt) (runtime.StartedAt, error) {
	started, err := g.Runtime.StartAtBranch(ctx, loc, at)
	if err != nil {
		return started, err
	}
	g.entered <- string(loc.Claim)
	select {
	case <-g.release:
		return started, nil
	case <-ctx.Done():
		return runtime.StartedAt{}, ctx.Err()
	}
}

// A task that replaces the send's own while its start of the working copy is out takes no answer
// of that start: startRan keeps the answer on the task the send was made for alone (sending.task,
// or the task the row holds under that id with that start), and the replacement, queued with the
// same start at the same branch, is another task. The ended send raised the issue's mark, so the
// replacement's own send starts nothing again, and its prompt is its own text alone.
//
// The negative control I4-task-fence removes startRan's task comparison. The replacement then
// holds the answer in memory and in the store, and its prompt opens with the replaced task's
// moved sentence.
func TestAStartAnswerIsNotKeptOnTheTaskThatReplacedTheSendsOwn(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	h.rt.ScriptStartAtBranch(movedTo)
	replacement := startedTask("outbox:101")
	replacement.Task = "implement the replacement task"
	// Confirm the send's task before replacing it. An unconfirmed task refuses a replacement
	// while its send is out, even though no prompt has reached the agent yet.
	start := holdStartAnswer(h)
	if err := h.m.Handle(h.ctx, startedTask("outbox:100")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the start's answer before the task replacement", start.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Handle(h.ctx, replacement); err != nil {
		t.Fatal(err)
	}
	start.release <- struct{}{}
	h.m.Wait()

	if p := h.pending(); p.ID != replacement.ID {
		t.Fatalf("control: the pending task is %+v, want the replacement %s, or this row proves nothing", p, replacement.ID)
	}
	h.wantCalls("StartAtBranch", 1)
	p, stored := h.pending(), h.store.load(h.token).Pending
	if p.StartAt.Started != nil || stored == nil || stored.ID != replacement.ID || stored.StartAt.Started != nil {
		t.Fatalf("the replacement is %+v in memory and %+v in the store, want no answer of the replaced task's start", p, stored)
	}
	if first := h.wantPrompts(1)[0]; first.DeliveryID != "outbox:100" || first.Message != startedPrompt(nextChangeTask().Task) {
		t.Fatalf("the send went with %+v, want outbox:100 behind what its own start moved", first)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantCalls("StartAtBranch", 1)
	if next := h.wantPrompts(2)[1]; next.DeliveryID != replacement.ID || next.Message != replacement.Task {
		t.Fatalf("the replacement was sent %+v, want %q alone", next, replacement.Task)
	}
}

// A start whose answer lands after the process died keeps nothing: startRan acts only in the
// generation its send was made in, and the death's relaunch raised the claim's generation. The
// send that died still raised the issue's mark of its generation's start, which the delivery's
// generation names rather than the claim's, so the task sent to the relaunched process starts
// nothing again and says nothing of what the dead process's start moved.
//
// The negative control I5-generation-fence removes startRan's generation comparison. The task
// then holds the answer in memory and in the store, and the relaunched process gets the moved
// sentence behind the record of the death.
func TestAStartAnswerIsNotKeptWhereTheProcessDiedWhileTheStartWasOut(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	h.rt.ScriptStartAtBranch(movedTo)
	start := holdStartAnswer(h)
	generation := h.generation()

	if err := h.m.Handle(h.ctx, startedTask("outbox:102")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the start's answer before the process ends", start.entered)
	if err := h.m.Handle(h.ctx, RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: "pod ended: \"OOMKilled\""}}); err != nil {
		t.Fatal(err)
	}
	h.wantState(StateLaunching)

	if now := h.generation(); now == generation {
		t.Fatalf("control: the claim is still at generation %d, want the death's relaunch to have raised it", now)
	}
	start.release <- struct{}{}
	h.m.Wait()
	h.wantCalls("StartAtBranch", 1)
	if p, stored := h.pending(), h.store.load(h.token).Pending; p.StartAt.Started != nil ||
		stored == nil || stored.StartAt.Started != nil {
		t.Fatalf("the task is %+v in memory and %+v in the store, want no answer of the dead process's start", p, stored)
	}

	h.relaunched()

	h.wantCalls("StartAtBranch", 1)
	if p, stored := h.pending(), h.store.load(h.token).Pending; p.StartAt.Started != nil ||
		stored == nil || stored.StartAt.Started != nil {
		t.Fatalf("the re-sent task is %+v in memory and %+v in the store, want it still owing its start", p, stored)
	}
	resent := h.wantPrompts(2)[1]
	if !strings.HasSuffix(resent.Message, nextChangeTask().Task) {
		t.Fatalf("the relaunched process was sent %q, want the task last", resent.Message)
	}
	wantSaysNot(t, resent.Message, startedNote(nextChangeAt, movedTo))
}

// A start that answers while a read of the claim's row is owed is carried and not kept: memory
// holds what the refused decision left, so startRan writes nothing on it (rereadWait) and the read
// that lands keeps the answer instead (keepCarriedStart). The send of such a start can end with no
// prompt and no outcome — its adoption names the commits a stale working copy's update left the
// edits in, and that record is not written while the read is owed — so the carry is the only
// keeper: once the read lands and the window after it ends, the task the row holds keeps the
// answer in memory and in the store, and its next send starts nothing again and says what moved.
//
// The negative control owed-read-start-carry removes startRan's carryStart in the rereadWait
// branch. The answer is then lost with the send, and the next prompt omits the moved sentence.
// The issue's mark still prevents another start.
func TestAStartIsCarriedWhereAReadOfTheRowIsOwedBeforeItAnswers(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
	h.m.deps.Store = s
	var refusal error
	// The mark is read before the start. Refuse a turn's write and fail the read after it here,
	// so the claim read is already owed before the start answers.
	mark.oweAtRead = func() {
		h.store.fail("ReadClaim", brokenConnection())
		s.refuseWhere(func(string, Claim) bool { return true })
		refusal = h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
		s.refuseWhere(nil)
	}
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})

	h.must(startedTask("outbox:103"))

	if refusal == nil {
		t.Fatal("control: the turn's start during the send was written, want it refused, or this row proves nothing")
	}
	if lines := h.logs.lines("level=ERROR", "a read of the claim's row is owed", staleEditsCommit); len(lines) != 1 {
		t.Fatalf("control: the adoption's commits were logged as %v, want one Error line of a read owed, or this row proves nothing", lines)
	}
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(0)
	h.m.mu.Lock()
	p, carried, readOwed := copyClaim(h.m.claim).Pending, h.m.carriedStart, h.m.rereadOwed
	h.m.mu.Unlock()
	if p == nil || p.ID != "outbox:103" || p.StartAt.Started != nil || readOwed == "" ||
		carried.task != p.ID || carried.at != nextChangeAt || carried.started == nil || *carried.started != movedTo {
		t.Fatalf("control: memory holds task %+v, carried start %+v and read owed %q, want the answer carried but not kept on outbox:103",
			p, carried, readOwed)
	}

	h.store.fail("ReadClaim", nil)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	h.advance(testProbe) // the read lands, and its window holds the carried write
	h.advance(testProbe) // the window ends, and the carried write lands
	h.wantStartKept("outbox:103", "once the window after the read ends")

	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if sent := h.wantPrompts(1)[0]; sent.Message != startedAndNamed() {
		t.Fatalf("the next send went with %q, want what the one start moved, the task and the commit", sent.Message)
	}
}

// A send whose adoption names commits keeps its task's id, composes its prompt again and writes
// the claim and that task together (leftEdits). Where the store does not take that write for a
// cause the rule owes, the send goes on — one Warn line says the write is made again at the next
// decision — and the prompt it carries holds both what the start moved and the commit. The row
// still holds the task as it was queued, with neither the commit nor the start's answer, so a
// later refused claim write, which builds the machine again over that row, leaves both to the
// carries alone (Machine.carriedStart, Machine.carriedEdits): once the windows end, the task the
// row holds keeps the answer and the record, and its next prompt says both again.
//
// The negative control owed-rewrite-loses-start clears carriedStart after the rewritten write
// becomes owed. The commit survives the later rebuild, but the moved sentence does not.
func TestAStartSurvivesARewrittenTasksOwedWriteAndALaterRefusal(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
	h.m.deps.Store = s
	// The write of the claim with the commit and the task fails for a cause the rule owes: the
	// mark is written after the start and before the adoption.
	mark.owe = func() { h.store.fail("PutDelivery", brokenConnection()) }
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})

	h.must(startedTask("outbox:104"))

	if lines := h.logs.lines("level=WARN", leftEditsOwedLine); len(lines) != 1 {
		t.Fatalf("control: the owed write was logged as %v, want one Warn line, or this row proves nothing", lines)
	}
	rewritten := h.pending()
	if rewritten.ID != "outbox:104" {
		t.Fatalf("the adoption moved the task to %s, want its one id outbox:104", rewritten.ID)
	}
	h.wantCalls("StartAtBranch", 1)
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != rewritten.ID || sent.Message != startedAndNamed() {
		t.Fatalf("the send went with %+v, want %s behind what the start moved and the commit", sent, rewritten.ID)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || stored.ID != "outbox:104" ||
		stored.StartAt.Started != nil || len(h.store.load(h.token).LeftEdits.Commits) != 0 {
		t.Fatalf("control: the row holds %+v, want the task as it was queued, with neither the commit nor the answer", stored)
	}

	// The later event first repairs the owed write. Refuse that repair before the turn starts,
	// so the machine is built again over the old row rather than writing the rewritten task.
	h.store.fail("PutDelivery", nil)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	s.refuseWhere(func(string, Claim) bool { return true })
	refused := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
	s.refuseWhere(nil)
	if refused == nil {
		t.Fatal("control: the later repair was not refused, or this row proves nothing")
	}

	h.advance(testProbe) // the window after the refusal ends, and the carried writes land
	h.wantStartKept("outbox:104", "once the window after the later refusal ends")
	h.wantLeftEdits([]string{staleEditsCommit}, "", "once the window after the later refusal ends")

	h.observe(runtime.Alive)
	h.wantCalls("StartAtBranch", 1)
	if next := h.wantPrompts(2)[1]; next.Message != startedAndNamed() {
		t.Fatalf("the recovered prompt is %q, want what the one start moved, the task and the commit", next.Message)
	}
}

// An adoption that names commits for a task that is no longer the send's writes the record on the
// claim alone (leftEdits, the branch where nothing moves). A refused write ends the send without
// a prompt or an outcome. The earlier start's carry survives an owed confirmation and the task's
// replacement, but the reread then drops it because the stored task has another id. The commits
// remain the claim's record across that rebuild. The replacement's own prompt names those commits
// and says nothing of what the replaced task's start moved.
//
// The negative control replaced-refusal-prompts removes the early return after the refused
// !moves write. The ended send then emits its old prompt and outcome, which this row forbids.
func TestAReplacedTasksRefusedCommitWriteKeepsTheCommitsAndNotTheStartsAnswer(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	owed := brokenConnection()
	s := &refusingStore{memStore: h.store, err: owed, now: h.clock.Now}
	h.m.deps.Store = s
	replacement := startedTask("outbox:106")
	replacement.Task = "implement the replacement task"
	var confirmation, replaced error
	var before carriedStart
	var asked int
	// The confirmation's write is owed, so it cannot clear the start's carry. Retirement and
	// the replacement's PutDelivery still succeed because neither uses PutClaimAndDelivery.
	mark.owe = func() {
		s.refuseWhere(func(method string, _ Claim) bool { return method == "PutClaimAndDelivery" })
		confirmation = h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
		replaced = h.m.Handle(h.ctx, replacement)
		h.m.mu.Lock()
		before = h.m.carriedStart
		h.m.mu.Unlock()
		s.mu.Lock()
		s.err = checkRefusal()
		s.mu.Unlock()
		s.refuseWhere(func(method string, c Claim) bool {
			return (method == "PutClaim" || method == "PutClaimAndDelivery") && len(c.LeftEdits.Commits) > 0
		})
		asked = s.mark()
	}
	h.rt.ScriptStartAtBranch(movedTo)
	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{EditsCommits: []string{staleEditsCommit}})

	h.must(startedTask("outbox:105"))

	s.refuseWhere(nil)
	if !errors.Is(confirmation, owed) {
		t.Fatalf("control: the confirmation returned %v, want its owed write error %v", confirmation, owed)
	}
	if replaced != nil {
		t.Fatalf("queue the replacement after the owed confirmation: %v", replaced)
	}
	if before.task != "outbox:105" || before.at != nextChangeAt || before.started == nil || *before.started != movedTo {
		t.Fatalf("control: before the !moves refusal the carry is %+v, want outbox:105's live start answer", before)
	}
	s.wantOneRefusalLast(t, asked, "PutClaim")
	h.m.mu.Lock()
	after, inFlight := h.m.carriedStart, h.m.send
	h.m.mu.Unlock()
	if after.started != nil || inFlight != nil || len(h.outstanding()) != 0 {
		t.Fatalf("after the replacement was reread, carry is %+v, send is %+v and outstanding prompts are %v, want none",
			after, inFlight, h.outstanding())
	}
	if p := h.pending(); p.ID != replacement.ID {
		t.Fatalf("control: the pending task is %+v, want the replacement %s, or this row proves nothing", p, replacement.ID)
	}
	if lines := h.logs.lines("level=ERROR", refusedEditsLine, staleEditsCommit); len(lines) != 1 {
		t.Fatalf("control: the refused write of the commits was logged as %v, want one Error line naming the commit", lines)
	}
	h.wantCalls("StartAtBranch", 1)
	h.wantPrompts(0)

	h.rt.AnswerAdoptWorkingCopy(runtime.Adoption{})
	h.advance(testProbe) // the window after the refusal ends, and the carried write lands
	h.wantLeftEdits([]string{staleEditsCommit}, "", "once the window after the refusal ends")

	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantCalls("StartAtBranch", 1)
	p, stored := h.pending(), h.store.load(h.token).Pending
	if p.ID != replacement.ID || p.StartAt.Started != nil || stored == nil || stored.StartAt.Started != nil {
		t.Fatalf("the replacement is %+v in memory and %+v in the store, want no answer of the ended send's start", p, stored)
	}
	want := replacement.Task + "\n\n" + staleEditsSentence([]string{staleEditsCommit})
	if sent := h.wantPrompts(1)[0]; sent.DeliveryID != replacement.ID || sent.Message != want {
		t.Fatalf("the replacement was sent %+v, want %q", sent, want)
	}
}

// Where a send's start answers with no task pending at all, startRan keeps nothing and carries
// nothing, and the send's outcome is the one keeper left (fenceOutcome): a newer task's
// retirement of the pending one that the rule owes drops that task from memory while the row
// keeps it, and the refused claim write after it builds the machine again over that row, so the
// task is back, still owing the start that ran for it, when the acknowledgement arrives. The
// fence keeps the answer there, and the task's next send starts nothing again and says what moved.
//
// The negative control outcome-start-keep removes fenceOutcome's keepStarted. No other keeper
// saw a pending task, so the answer is lost and the next prompt omits the moved sentence.
func TestAStartIsKeptByItsOutcomeWhereAnOwedRetirementDroppedItsTask(t *testing.T) {
	mark := &branchMark{}
	h := identityHarness(t, mark.wire)
	s := &refusingStore{memStore: h.store, err: checkRefusal(), now: h.clock.Now}
	h.m.deps.Store = s
	h.rt.ScriptStartAtBranch(movedTo)
	gated := newGatedConn()
	h.conns.Register(h.token, gated)
	newer := startedTask("outbox:108")
	newer.Task = "implement the newer task"
	start := holdStartAnswer(h)

	if err := h.m.Handle(h.ctx, startedTask("outbox:107")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the start's answer before the owed retirement", start.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	owed := brokenConnection()
	h.store.fail("RetireDelivery", owed)
	if err := h.m.Handle(h.ctx, newer); !errors.Is(err, owed) {
		t.Fatalf("control: the newer task's retirement returned %v, want its owed error %v", err, owed)
	}
	if p := h.claim().Pending; p != nil {
		t.Fatalf("control: the owed retirement left %+v pending before the start answers", p)
	}
	start.release <- struct{}{}
	sent := waitFor(t, "the prompt of the send whose task the owed retirement dropped", gated.entered)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("control: the claim holds %+v, want the owed retirement to have dropped it from memory", p)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || stored.ID != sent {
		t.Fatalf("control: the row holds %+v, want the dropped task %s, which the owed retirement did not delete", stored, sent)
	}
	h.m.mu.Lock()
	carried := h.m.carriedStart
	h.m.mu.Unlock()
	if carried.started != nil {
		t.Fatalf("control: startRan carried %+v with no pending task, want the outcome to be the only keeper", carried)
	}
	// Refuse the retirement's repair before it can delete the stored task. The event is
	// dropped at that repair, and the reread restores the old confirmed task instead.
	s.refuseWhere(func(method string, _ Claim) bool { return method == "RetireDelivery" })
	refused := h.m.Handle(h.ctx, StreamTurnStart{Claim: h.token})
	s.refuseWhere(nil)
	h.store.fail("RetireDelivery", nil)
	if !errors.Is(refused, s.err) {
		t.Fatalf("control: the retirement's repair returned %v, want its refusal %v", refused, s.err)
	}
	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() || p.StartAt.Started != nil {
		t.Fatalf("the rebuilt claim holds %+v, want confirmed task %s back from the row, still owing its start", p, sent)
	}

	h.conns.Register(h.token, h.conn)
	gated.release <- struct{}{}
	h.m.Wait()

	h.wantCalls("StartAtBranch", 1)
	if p := h.claim().Pending; p == nil || p.StartAt.Started == nil || *p.StartAt.Started != movedTo {
		t.Fatalf("the acknowledgement left %+v, want the start's answer %+v kept by the fence", p, movedTo)
	}
	// The reread's window withholds writes. Let it end before the no-turn result takes the
	// confirmation back. A working claim reads that result as busy and waits for its turn's end.
	h.clock.Advance(testProbe)
	if err := h.m.Handle(h.ctx, StreamPromptResult{Claim: h.token, DeliveryID: sent,
		Outcome: runtime.OutcomeNoTurnRun, Error: "the command ran locally"}); err != nil {
		t.Fatal(err)
	}
	next := h.pending()
	if next.ID != sent || !next.ConfirmedAt.IsZero() {
		t.Fatalf("control: the no-turn result left %+v, want %s under its one id with its confirmation taken back", next, sent)
	}
	h.wantStartKept(next.ID, "after the late acknowledgement kept the answer")
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantCalls("StartAtBranch", 1)
	if retry := h.wantPrompts(1)[0]; retry.DeliveryID != next.ID || retry.Message != startedPrompt(nextChangeTask().Task) {
		t.Fatalf("the next prompt was %+v, want %s behind what the one start moved", retry, next.ID)
	}
}
