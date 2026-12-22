package supervise

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// recordedHead is the head of the issue's pull request as a test's record holds it, which the
// machine reads through Deps.ReviewHead: a test moves it, and the machine's goroutines read it.
type recordedHead struct {
	mu   sync.Mutex
	head string
	err  error
	read int
}

func (r *recordedHead) set(head string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.head = head
}

func (r *recordedHead) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func (r *recordedHead) reads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.read
}

func (r *recordedHead) answer(context.Context, string, claim.Role, claim.Token) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.read++
	return r.head, r.err
}

// newReviewerHarness is a machine over a queued reviewer's claim whose record holds head, and
// whose launches give the reviewer head (testSpecs.setReviewHead) until the test moves both.
func newReviewerHarness(t *testing.T, head string) (*harness, *recordedHead) {
	t.Helper()
	h := newBareHarness(t)
	recorded := &recordedHead{head: head}
	h.deps.ReviewHead = recorded.answer
	h.specs.setReviewHead(head)
	c := queuedClaim()
	c.Token, c.Role = "legion-LEGION-209-reviewer", claim.RoleReviewer
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, recorded
}

// A reviewer's process was launched for a recorded head (the daemon's spawn spec,
// runtime.SpawnSpec.ReviewHead, which reaches it as LEGION_REVIEW_HEAD). Once the record holds
// another head, a task for that head is not sent to that process: the process is replaced first
// (a relaunch of the same session), and the task goes to the process launched for the record's
// head once it is ready. A task for the head the process was launched for is sent at once, with
// no relaunch.
func TestAReviewersTaskAtAnotherHeadGoesToAProcessLaunchedAtIt(t *testing.T) {
	t.Parallel()
	h, recorded := newReviewerHarness(t, "head-1")
	h.reach(StateIdle)
	h.wantPrompts(1)
	if resumes := h.calls("Resume"); len(resumes) != 0 {
		t.Fatalf("a task at the head the process was launched at relaunched it: %+v", resumes)
	}

	// The implementer pushes, and the reviewer's next round is handed to it.
	recorded.set("head-2")
	h.specs.setReviewHead("head-2")
	h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(1)
	resumes := h.wantCalls("Resume", 1)
	if got := resumes[0].Spec.ReviewHead; got != "head-2" {
		t.Fatalf("the relaunch gave the reviewer head %q, want head-2", got)
	}
	if file := resumes[0].Spec.ResumeSessionFile; file == "" || file != h.claim().SessionFile {
		t.Fatalf("the relaunch resumed session file %q, want the reviewer's own %q", file, h.claim().SessionFile)
	}
	h.wantState(StateLaunching)
	if p := h.pending(); p.Task != "review round two" || !p.DeliveredAt.IsZero() {
		t.Fatalf("the pending delivery is %+v, want the round's task, unsent", p)
	}

	h.relaunched()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(2)
	if !strings.Contains(prompts[1].Message, "review round two") {
		t.Fatalf("the relaunched reviewer was sent %q, want the round's task", prompts[1].Message)
	}
	h.wantCalls("Resume", 1)
}

// A review task changes no working copy: once its process is relaunched at the head the task
// reviews, its send asks the runtime for nothing, as every task's send does.
func TestAReviewTaskLeavesTheWorkingCopyUnchanged(t *testing.T) {
	t.Parallel()
	h, recorded := newReviewerHarness(t, "head-1")
	h.reach(StateIdle)
	h.wantPrompts(1)

	recorded.set("head-2")
	h.specs.setReviewHead("head-2")
	h.must(RequestDeliver{Claim: h.token, Task: "review the new head", Phase: phase.Reviewing})
	h.wantCalls("Resume", 1)
	before := len(h.rt.Methods())
	h.relaunched()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	h.wantPrompts(2)
	if asked := h.rt.Methods()[before:]; len(asked) != 0 {
		t.Fatalf("the review task's send asked the runtime %v, want nothing", asked)
	}
}

// The head a process was launched at is the claim's own record (Claim.ReviewLaunchHead), which
// the store keeps, so a machine a daemon restart rebuilt hands its live reviewer the next task in
// the process it found, where the record's head has not moved, and relaunches it where it has.
// A row that records no launch head for the process the claim records — one a release before this
// one launched — sends the reviewer's next task to a process launched at the record's head. A
// record that holds no head (an issue with no pull request) holds no task back, and a record that
// cannot be read holds the task back, unsent and with no relaunch, until it answers.
func TestAReviewersTaskWaitsForAProcessWhoseHeadTheMachineKnows(t *testing.T) {
	t.Parallel()
	t.Run("after a restart, at the same head", func(t *testing.T) {
		h, _ := newReviewerHarness(t, "head-1")
		h.reach(StateIdle)
		h.restart()
		h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(2)
		h.wantCalls("Resume", 0)
	})
	t.Run("after a restart, at a head that moved", func(t *testing.T) {
		h, recorded := newReviewerHarness(t, "head-1")
		h.reach(StateIdle)
		h.restart()
		recorded.set("head-2")
		h.specs.setReviewHead("head-2")
		h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(1)
		if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-2" {
			t.Fatalf("the relaunch gave the reviewer head %q, want head-2", got)
		}
		h.relaunched()
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(2)
	})
	t.Run("a row an earlier release wrote", func(t *testing.T) {
		h, _ := newReviewerHarness(t, "head-1")
		h.reach(StateIdle)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		earlier := h.store.load(h.token)
		earlier.ReviewLaunchHead, earlier.ReviewLaunchGeneration = "", 0
		if err := h.store.PutClaim(h.ctx, earlier); err != nil {
			t.Fatal(err)
		}
		h.restart()
		h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(1)
		if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-1" {
			t.Fatalf("the relaunch gave the reviewer head %q, want head-1", got)
		}
		h.relaunched()
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(2)
	})
	t.Run("no head recorded", func(t *testing.T) {
		h, _ := newReviewerHarness(t, "")
		h.reach(StateIdle)
		h.restart()
		h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(2)
		h.wantCalls("Resume", 0)
	})
	t.Run("the record does not answer", func(t *testing.T) {
		h, recorded := newReviewerHarness(t, "head-1")
		h.reach(StateIdle)
		recorded.fail(errors.New("the store is down"))
		h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(1)
		h.wantCalls("Resume", 0)
		h.wantState(StateIdle)
		recorded.fail(nil)
		h.observe(runtime.Alive)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(2)
	})
	t.Run("a relaunch whose launch still gives another head is raised once", func(t *testing.T) {
		h, recorded := newReviewerHarness(t, "")
		h.reach(StateIdle)
		recorded.set("head-2")
		h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantCalls("Resume", 1)
		h.relaunched()
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(1)
		h.wantCalls("Resume", 1)
		if lines := h.logs.lines("its launch gave it another", "head=head-2"); len(lines) != 1 {
			t.Fatalf("the refusal logged %q, want one line naming head-2", lines)
		}
		// The record moves on, and the spec builder now gives the reviewer that head.
		recorded.set("head-3")
		h.specs.setReviewHead("head-3")
		h.observe(runtime.Alive)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantCalls("Resume", 2)
		h.relaunched()
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantPrompts(2)
	})
}

// A relaunch raised for a reviewer's head is decided once the decision of its event returns,
// whichever way that decision returns. One that returned before the fence, at its settle, leaves the
// next send free to raise the relaunch again; otherwise every later task of that reviewer would wait
// unsent, with no relaunch, until the daemon restarts. Here the turn ends with the store refusing
// the task's retirement over another delivery in the row (ErrOtherDelivery), so the next settle
// writes the delivery again and retires it; the relaunch's decision meets a store that fails that
// retirement, which is owed and ends the decision at its settle. Once the store takes writes again,
// the reviewer's next round raises the relaunch at the new head and goes to the relaunched process.
func TestARelaunchWhoseDecisionFailedIsRaisedAgain(t *testing.T) {
	t.Parallel()
	h, recorded := newReviewerHarness(t, "head-1")
	h.reach(StateWorking)
	h.store.fail("RetireDelivery", ErrOtherDelivery)
	if err := h.handle(StreamTurnEnd{Claim: h.token}); !errors.Is(err, ErrOtherDelivery) {
		t.Fatalf("turn end over a row holding another delivery returned %v, want the store's refusal", err)
	}
	recorded.set("head-2")
	h.specs.setReviewHead("head-2")

	// A message the daemon holds for the reviewer raises the relaunch, and the decision of the
	// relaunch fails at its settle.
	h.store.fail("RetireDelivery", errBoom)
	if holds, err := h.m.ReviewHeadHolds(h.ctx); err != nil || holds {
		t.Fatalf("ReviewHeadHolds = %t, %v; want the message held while the relaunch runs", holds, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantCalls("Resume", 0)
	if lines := h.logs.lines("the relaunch at the reviewer's head", "boom"); len(lines) != 1 {
		t.Fatalf("the failed relaunch logged %q, want one line naming the store's error", lines)
	}

	// The store takes writes again, and the reviewer's next round is handed to it.
	h.store.fail("RetireDelivery", nil)
	h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-2" {
		t.Fatalf("the relaunch gave the reviewer head %q, want head-2", got)
	}
	h.relaunched()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if prompts := h.wantPrompts(2); !strings.Contains(prompts[1].Message, "review round two") {
		t.Fatalf("the relaunched reviewer was sent %q, want the round's task", prompts[1].Message)
	}
}

// A relaunch raised for one head whose launch read another records that other head, and the next
// time the record holds the first head again the relaunch is raised again rather than refused: the
// refusal of a second relaunch for one head (reviewHeadHolds) is for a launch that still gave the
// reviewer another head when it read the record at that head, not for one that read a record that
// had moved on. Here the relaunch is raised for head-2, the record moves to head-3 before the
// launch reads it, and back to head-2 before anything is sent at head-3.
func TestARelaunchRaisedForAHeadIsRaisedAgainOnceALaunchRecordsAnother(t *testing.T) {
	t.Parallel()
	h, recorded := newReviewerHarness(t, "head-1")
	h.reach(StateIdle)
	recorded.set("head-2")
	h.specs.setReviewHead("head-3")
	h.must(RequestDeliver{Claim: h.token, Task: "review round two"})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-3" {
		t.Fatalf("the relaunch gave the reviewer head %q, want head-3, which the record held when the launch read it", got)
	}
	h.specs.setReviewHead("head-2")
	h.relaunched()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.wantCalls("Resume", 2)[1].Spec.ReviewHead; got != "head-2" {
		t.Fatalf("the second relaunch gave the reviewer head %q, want head-2", got)
	}
	h.relaunched()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if prompts := h.wantPrompts(2); !strings.Contains(prompts[1].Message, "review round two") {
		t.Fatalf("the reviewer launched at head-2 was sent %q, want the round's task", prompts[1].Message)
	}
}

// Only a reviewer's task asks for the head: every other role works the issue's shared workspace,
// which every push reaches, and its task reads no record of a head.
func TestOnlyAReviewersTaskReadsTheHead(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	recorded := &recordedHead{head: "head-1"}
	h.deps.ReviewHead = recorded.answer
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateIdle)
	recorded.set("head-2")
	h.must(RequestDeliver{Claim: h.token, Task: "implement the review's findings"})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(2)
	h.wantCalls("Resume", 0)
	if n := recorded.reads(); n != 0 {
		t.Fatalf("the implementer's sends read the head %d times, want none", n)
	}
}

// A message the daemon holds for a reviewer outside its tasks (internal/daemon's deliverHeld)
// asks the machine the same question (ReviewHeadHolds): at the head the process was launched at
// it holds, and once the record's head has moved it does not, and the reviewer's relaunch at the
// record's head is raised, so the message goes to the process that relaunch starts.
func TestAMessageHeldForAReviewerHoldsOnlyAtTheHeadItsProcessWasLaunchedAt(t *testing.T) {
	t.Parallel()
	h, recorded := newReviewerHarness(t, "head-1")
	h.reach(StateIdle)
	if holds, err := h.m.ReviewHeadHolds(h.ctx); err != nil || !holds {
		t.Fatalf("ReviewHeadHolds at the launch's head = %t, %v; want it to hold", holds, err)
	}
	recorded.set("head-2")
	h.specs.setReviewHead("head-2")
	if holds, err := h.m.ReviewHeadHolds(h.ctx); err != nil || holds {
		t.Fatalf("ReviewHeadHolds once the head moved = %t, %v; want it not to hold", holds, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-2" {
		t.Fatalf("the relaunch gave the reviewer head %q, want head-2", got)
	}
	h.relaunched()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if holds, err := h.m.ReviewHeadHolds(h.ctx); err != nil || !holds {
		t.Fatalf("ReviewHeadHolds once the reviewer runs at head-2 = %t, %v; want it to hold", holds, err)
	}
}

// A reviewer holding no task whose process is started again at a head the record moved to is told
// that head when it comes back: its let-go is recorded though its last turn reported nothing
// running (leftReviewHead), and the relaunch's record ends with the contract naming the new head
// (Delivery.message). That holds for the relaunch a message held for the reviewer raises
// (ReviewHeadHolds) and for a death after the head moved. A death at the head the process was
// launched at records nothing, and the process it starts is sent nothing.
func TestAReviewerStartedAgainAtAMovedHeadWithNoTaskIsToldItsHead(t *testing.T) {
	const launched, merged = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	died := endDied(runtime.Observation{Kind: runtime.Gone})
	for _, tc := range []struct {
		name  string
		moved bool
		end   func(h *harness)
		cause string
	}{
		{name: "the relaunch for a held message", moved: true, cause: endReviewHead, end: func(h *harness) {
			if holds, err := h.m.ReviewHeadHolds(h.ctx); err != nil || holds {
				h.t.Fatalf("ReviewHeadHolds once the head moved = %t, %v; want it not to hold", holds, err)
			}
			h.m.Wait()
		}},
		{name: "a death after the head moved", moved: true, cause: died, end: func(h *harness) { h.observe(runtime.Gone) }},
		{name: "a death at the launch's head", cause: died, end: func(h *harness) { h.observe(runtime.Gone) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, recorded := newReviewerHarness(t, launched)
			h.reach(StateIdle)
			h.reportActivity()
			h.wantPrompts(1)
			if tc.moved {
				recorded.set(merged)
				h.specs.setReviewHead(merged)
			}
			tc.end(h)
			h.wantCalls("Resume", 1)
			h.relaunched()
			h.m.Wait()
			if !tc.moved {
				h.wantPrompts(1)
				return
			}
			said := h.wantPrompts(2)[1].Message
			want := reviewround.Contract(merged, false) + "\n\n" + reviewround.LaunchHeadLabel + ": " + merged + "."
			if !strings.Contains(said, tc.cause) || !strings.HasSuffix(said, want) {
				t.Fatalf("the relaunched reviewer was sent %q, want why it was started again and then %q", said, want)
			}
		})
	}
}

// A merger's or an architect's request reaches a reviewer's session through Envoy, not through a
// send of the daemon's, so it starts a turn in the process the reviewer has, launched for its
// recorded head. Once the record holds another head, the end of that turn starts the process
// again for the record's head, on the same session, and the next process is told why and named
// the head, though the turn left nothing running. Nothing is sent to the old process.
func TestARequestOverEnvoyAtAMovedHeadGoesOnInAProcessAtTheRecordedHead(t *testing.T) {
	t.Parallel()
	const launched, merged = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	h, recorded := newReviewerHarness(t, launched)
	h.reach(StateIdle)
	h.wantPrompts(1)

	// The merge forward lands, and the merger's request starts a turn of the agent's own.
	recorded.set(merged)
	h.specs.setReviewHead(merged)
	h.must(StreamTurnStart{Claim: h.token})
	h.reportActivity()
	h.wantCalls("Resume", 0)
	h.must(StreamTurnEnd{Claim: h.token})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	resumes := h.wantCalls("Resume", 1)
	if got := resumes[0].Spec.ReviewHead; got != merged {
		t.Fatalf("the relaunch gave the reviewer head %q, want %s", got, merged)
	}
	if file := resumes[0].Spec.ResumeSessionFile; file == "" || file != h.claim().SessionFile {
		t.Fatalf("the relaunch resumed session file %q, want the reviewer's own %q", file, h.claim().SessionFile)
	}
	h.wantPrompts(1)

	h.relaunched()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(2)
	if said := prompts[1].Message; !strings.Contains(said, endReviewTurn) || !strings.HasSuffix(said, reviewround.LaunchHeadLabel+": "+merged+".") {
		t.Fatalf("the relaunched reviewer was sent %q, want why it was started again and the recorded head %s", said, merged)
	}
	if c := h.claim(); c.ReviewLaunchHead != merged || c.ReviewLaunchGeneration != c.Generation {
		t.Fatalf("the claim records launch head %q at generation %d, want %s at %d", c.ReviewLaunchHead, c.ReviewLaunchGeneration, merged, c.Generation)
	}
	h.wantCalls("Resume", 1)
}

// The same turn at the head the process was launched at asks the record and relaunches nothing.
func TestAReviewersOwnTurnAtItsLaunchHeadRelaunchesNothing(t *testing.T) {
	t.Parallel()
	const launched = "1111111111111111111111111111111111111111"
	h, recorded := newReviewerHarness(t, launched)
	h.reach(StateIdle)
	reads := recorded.reads()
	h.must(StreamTurnStart{Claim: h.token})
	h.reportActivity()
	h.must(StreamTurnEnd{Claim: h.token})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if recorded.reads() == reads {
		t.Fatal("the end of the reviewer's turn read no head, so it could not have found one moved")
	}
	h.wantCalls("Resume", 0)
	h.wantPrompts(1)
	h.wantState(StateIdle)
}

// The end of another role's turn reads no head and relaunches nothing, however the record moved.
func TestAnotherRolesTurnEndReadsNoReviewHead(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	recorded := &recordedHead{head: "head-1"}
	h.deps.ReviewHead = recorded.answer
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateIdle)
	recorded.set("head-2")
	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantCalls("Resume", 0)
	if n := recorded.reads(); n != 0 {
		t.Fatalf("the implementer's turns read the head %d times, want none", n)
	}
}

// A reviewer's read of the head its record holds that failed holds the task, or raises nothing at
// the end of a turn, and the next send asks again. Its line names the record's failure at Warn, or,
// where the daemon's own stop cut the read short (cutByStop), the stop's cut at Info
// (storeFailureLine): the read of a task's send (reviewTaskHeadUnread) and of a turn's end
// (reviewTurnHeadUnread). The stop, where there is one, comes while the read runs.
func TestAReviewersHeadReadThatFailedSaysWhy(t *testing.T) {
	for _, path := range []struct {
		name string
		// before brings the reviewer, idle, to where the path reads its head; nil reads it from
		// idle.
		before func(h *harness)
		read   func(t *testing.T, h *harness)
		lines  storeFailureLines
	}{
		{
			name: "a task's send",
			read: func(t *testing.T, h *harness) {
				_ = h.m.Handle(h.ctx, RequestDeliver{Claim: h.token, Task: "review round two"})
			},
			lines: reviewTaskHeadUnread,
		},
		{
			name: "a turn's end",
			before: func(h *harness) {
				h.must(StreamTurnStart{Claim: h.token})
				h.reportActivity()
			},
			read: func(t *testing.T, h *harness) {
				_ = h.m.Handle(h.ctx, StreamTurnEnd{Claim: h.token})
			},
			lines: reviewTurnHeadUnread,
		},
	} {
		for _, stopped := range []bool{false, true} {
			name := path.name + ", the record down"
			if stopped {
				name = path.name + ", the daemon's stop"
			}
			t.Run(name, func(t *testing.T) {
				h, recorded := newReviewerHarness(t, "head-1")
				h.reach(StateIdle)
				if path.before != nil {
					path.before(h)
				}
				h.m.Wait()
				if stopped {
					h.m.deps.ReviewHead = func(ctx context.Context, _ string, _ claim.Role, _ claim.Token) (string, error) {
						h.shutdown()
						return "", fmt.Errorf("read the head: %w", ctx.Err())
					}
				} else {
					recorded.fail(errBoom)
				}
				path.read(t, h)
				h.m.Wait()
				h.wantPrompts(1)
				h.wantCalls("Resume", 0)
				wantStoreFailureLine(t, h, path.lines, slog.LevelWarn, stopped)
			})
		}
	}
}

// Each role of type review the claim's issue's plan defines is a review role of its machine, as
// the built-in reviewer is: its launch records the head it was given, and a task sent once the
// record holds another head relaunches it at that head first.
func TestPlanReviewRolesRelaunchAtTheNewReviewHead(t *testing.T) {
	t.Parallel()
	commits := planRolesCommits(queuedClaim().Issue, map[claim.Role]plan.Type{"security-reviewer": plan.TypeReview, "critic": plan.TypeReview})
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			h := newBareHarness(t)
			head := &recordedHead{head: "head-1"}
			h.deps.ReviewHead, h.deps.RoleCommits = head.answer, commits
			h.specs.setReviewHead("head-1")
			c := queuedClaim()
			token, err := claim.NewToken("legion", c.Issue, role)
			if err != nil {
				t.Fatal(err)
			}
			c.Token, c.Role, h.token = token, role, token
			if err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateIdle)
			if got := h.claim().ReviewLaunchHead; got != "head-1" {
				t.Fatalf("%s launch recorded head %q, want head-1", role, got)
			}
			head.set("head-2")
			h.specs.setReviewHead("head-2")
			h.must(RequestDeliver{Claim: token, Task: "review the new head"})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-2" {
				t.Fatalf("%s relaunched at %q, want head-2", role, got)
			}
			h.wantPrompts(1)
			h.relaunched()
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if prompts := h.wantPrompts(2); !strings.Contains(prompts[1].Message, "review the new head") {
				t.Fatalf("%s's new process was sent %q", role, prompts[1].Message)
			}
		})
	}
}

// A role of type review the claim's issue's plan defines is a review role of its machine
// (Deps.RoleCommits, read for the claim's issue): its launch records the head it was given
// (Claim.ReviewLaunchHead), and a task sent once the record holds another head relaunches it at
// that head first, on its session. The plan's role of type testing records no head, and its task
// goes to the process it runs. The role's definition is read once for each launch.
func TestAPlanReviewRoleRelaunchesAtTheNewReviewHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		planned plan.Type
		reviews bool
	}{
		{name: "a review role of the plan", planned: plan.TypeReview, reviews: true},
		{name: "a testing role of the plan", planned: plan.TypeTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
			var reads atomic.Int32
			read := func(_ context.Context, issue string, role claim.Role) (plan.PlanRole, bool, error) {
				reads.Add(1)
				if issue == queuedClaim().Issue && role == "critic" {
					return plan.PlanRole{Name: "critic", Type: tc.planned}, true, nil
				}
				return plan.PlanRole{}, false, nil
			}
			h, head := planCriticHarness(t, deployment, read)
			token := h.token
			h.reach(StateIdle)
			recorded := ""
			if tc.reviews {
				recorded = "head-1"
			}
			if got := h.claim().ReviewLaunchHead; got != recorded {
				t.Fatalf("the critic's launch recorded head %q, want %q", got, recorded)
			}
			head.set("head-2")
			h.specs.setReviewHead("head-2")
			h.must(RequestDeliver{Claim: token, Task: "review the new head", Phase: phase.Step, Generation: 1})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if !tc.reviews {
				h.wantCalls("Resume", 0)
				if prompts := h.wantPrompts(2); !strings.Contains(prompts[1].Message, "review the new head") {
					t.Fatalf("the critic was sent %q, want its phase task", prompts[1].Message)
				}
			} else {
				if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-2" {
					t.Fatalf("the critic relaunched at %q, want head-2", got)
				}
				h.wantPrompts(1)
				h.relaunched()
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				if prompts := h.wantPrompts(2); !strings.Contains(prompts[1].Message, "review the new head") {
					t.Fatalf("the critic's new process was sent %q, want its phase task", prompts[1].Message)
				}
				if got := h.claim().ReviewLaunchHead; got != "head-2" {
					t.Fatalf("the critic's relaunch recorded head %q, want head-2", got)
				}
			}
			if launches := len(h.calls("Spawn")) + len(h.calls("Resume")); int(reads.Load()) != launches {
				t.Errorf("the critic's definition was read %d times, want once for each of its %d launches", reads.Load(), launches)
			}
		})
	}
}

// planCriticHarness is a machine over a queued claim of the critic, whose definition is the role
// read gives of the issue's plan over deployment's (Deps.RoleCommits), and whose record and
// launches hold head-1 until the test moves them. The machine is started.
func planCriticHarness(t *testing.T, deployment plan.Deployment, read func(context.Context, string, claim.Role) (plan.PlanRole, bool, error)) (*harness, *recordedHead) {
	t.Helper()
	h := newBareHarness(t)
	head := &recordedHead{head: "head-1"}
	h.deps.ReviewHead, h.deps.RoleCommits = head.answer, deployment.CommitsOf(read)
	h.specs.setReviewHead("head-1")
	c := queuedClaim()
	token, err := claim.NewToken("legion", c.Issue, "critic")
	if err != nil {
		t.Fatal(err)
	}
	c.Token, c.Role, h.token = token, "critic", token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, head
}

// planRolesCommits is a machine's reader of whether a role commits in its phase (Deps.RoleCommits)
// over Legion's roles and the plan of issue, which defines each role of planned, of its type; no
// other issue's plan defines any.
func planRolesCommits(issue string, planned map[claim.Role]plan.Type) plan.RoleCommits {
	return plan.Deployment{Roles: plan.BuiltinRoles()}.CommitsOf(func(_ context.Context, asked string, role claim.Role) (plan.PlanRole, bool, error) {
		typ, defined := planned[role]
		if asked != issue || !defined {
			return plan.PlanRole{}, false, nil
		}
		return plan.PlanRole{Name: string(role), Type: typ}, true, nil
	})
}

// A later version of the issue's plan changes the type of a role only once the task whose steps
// name it has stopped (plan.RunningChange), and the task's next start hands the role a phase task
// of a new entry, which goes to the process its claim already runs: the critic's step reported
// before the stop, so its process is idle, and nothing launches it again for the new version. That
// task is decided by the type in force at its entry, not by the type the process was launched for,
// both ways: changed from review to testing, the critic's next phase task goes to the process it
// runs; changed from testing to review, the process is started again at the recorded head before
// it is handed the task, as a review role's launch is.
func TestAPlanRolesNewTypeDecidesItsNextEntrysPhaseTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		from, to plan.Type
	}{
		{name: "review to testing", from: plan.TypeReview, to: plan.TypeTesting},
		{name: "testing to review", from: plan.TypeTesting, to: plan.TypeReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var typed atomic.Value
			typed.Store(tc.from)
			read := func(_ context.Context, issue string, role claim.Role) (plan.PlanRole, bool, error) {
				if issue == queuedClaim().Issue && role == "critic" {
					return plan.PlanRole{Name: "critic", Type: typed.Load().(plan.Type)}, true, nil
				}
				return plan.PlanRole{}, false, nil
			}
			h, _ := planCriticHarness(t, plan.Deployment{Roles: plan.BuiltinRoles()}, read)
			h.reach(StateIdle)
			h.must(RequestDeliver{Claim: h.token, Task: "check the first change", Phase: phase.Step, Generation: 1, Entry: 1})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			h.must(StreamTurnStart{Claim: h.token})
			h.must(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
			h.wantCalls("Resume", 0)

			typed.Store(tc.to)
			h.must(RequestDeliver{Claim: h.token, Task: "check the second change", Phase: phase.Step, Generation: 1, Entry: 2})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if tc.to == plan.TypeTesting {
				h.wantCalls("Resume", 0)
			} else {
				if got := h.wantCalls("Resume", 1)[0].Spec.ReviewHead; got != "head-1" {
					t.Fatalf("the critic of type review relaunched at %q, want the recorded head-1", got)
				}
				h.wantPrompts(2)
				h.relaunched()
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				if got := h.claim().ReviewLaunchHead; got != "head-1" {
					t.Fatalf("the critic of type review's relaunch recorded head %q, want head-1", got)
				}
			}
			if prompts := h.wantPrompts(3); !strings.Contains(prompts[2].Message, "check the second change") {
				t.Fatalf("the critic's next entry sent %q, want its phase task", prompts[2].Message)
			}
		})
	}
}

// After a restart, a phase task no prompt carried to an acknowledgement is taken for a turn the
// agent started by itself only where the claim's role reviews no recorded head
// (askFirstNeverTakes), by the definition the issue's plan gives the role: the turn is never the
// task's for the plan's critic of type review; it is the task's, confirmed on the question's word,
// for the plan's critic of type testing. Where the store does not say what the role is, the turn
// is not taken, and the task goes again.
func TestARestartTakesTheAgentsOwnTurnForAPlanRolesTaskOnlyWhereItReviewsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		typ   plan.Type
		err   error
		taken bool
	}{
		{name: "the plan's critic of type review", typ: plan.TypeReview},
		{name: "the plan's critic of type testing", typ: plan.TypeTesting, taken: true},
		{name: "the plan unread", typ: plan.TypeTesting, err: errors.New("the store did not answer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			read := func(_ context.Context, issue string, role claim.Role) (plan.PlanRole, bool, error) {
				if tc.err != nil {
					return plan.PlanRole{}, false, tc.err
				}
				return plan.PlanRole{Name: "critic", Type: tc.typ}, issue == queuedClaim().Issue && role == "critic", nil
			}
			h.deps.RoleCommits = plan.Deployment{Roles: plan.BuiltinRoles()}.CommitsOf(read)
			restored := queuedClaim()
			token, err := claim.NewToken("legion", restored.Issue, "critic")
			if err != nil {
				t.Fatal(err)
			}
			restored.Token, restored.Role, h.token = token, "critic", token
			restored.State, restored.Generation = StateReady, 3
			restored.Session, restored.SessionFile = session, sessionFile
			restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:77",
				Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
			restored.Pending = &Delivery{ID: "outbox:48", Task: "check the change", Phase: phase.Step, Generation: 1, Entry: 1, QueuedAt: epoch}
			if err := h.store.PutClaim(h.ctx, restored); err != nil {
				t.Fatal(err)
			}
			if err := h.store.PutDelivery(h.ctx, token, *restored.Pending); err != nil {
				t.Fatalf("seed the restored delivery: %v", err)
			}
			h.conns.Register(token, h.conn)
			h.conn.SetStreaming(true)
			h.start(restored)

			h.must(StreamTurnStart{Claim: token})

			h.wantState(StateWorking)
			h.wantPrompts(0)
			stored, ok := h.store.delivery(token)
			if !ok {
				t.Fatal("the restored delivery is no longer stored")
			}
			if taken := !stored.ConfirmedAt.IsZero(); taken != tc.taken {
				t.Fatalf("the agent's own turn taken for %s's task = %t, want %t", tc.name, taken, tc.taken)
			}
		})
	}
}
