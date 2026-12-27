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

func newReviewerHarness(t *testing.T, head string) (*harness, *recordedHead) {
	t.Helper()
	h := newBareHarness(t)
	recorded := &recordedHead{head: head}
	h.deps.ReviewHead = recorded.answer
	h.specs.setReviewHead(head)
	c := queuedClaim()
	c.Token, c.Role = "legion-LEGION-209-reviewer", claim.RoleReviewer
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, recorded
}

func TestAReviewersTaskAtAnotherHeadGoesToAProcessLaunchedAtIt(t *testing.T) {
	t.Parallel()
	h, recorded := newReviewerHarness(t, "head-1")
	h.reach(StateIdle)
	h.wantPrompts(1)
	if resumes := h.calls("Resume"); len(resumes) != 0 {
		t.Fatalf("a task at the head the process was launched at relaunched it: %+v", resumes)
	}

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
		if _, err := h.store.PutClaim(h.ctx, earlier); err != nil {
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

	h.store.fail("RetireDelivery", errBoom)
	if holds, err := h.m.ReviewHeadHolds(h.ctx); err != nil || holds {
		t.Fatalf("ReviewHeadHolds = %t, %v; want the message held while the relaunch runs", holds, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantCalls("Resume", 0)
	if lines := h.logs.lines("the relaunch at the reviewer's head", "boom"); len(lines) != 1 {
		t.Fatalf("the failed relaunch logged %q, want one line naming the store's error", lines)
	}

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

func TestOnlyAReviewersTaskReadsTheHead(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	recorded := &recordedHead{head: "head-1"}
	h.deps.ReviewHead = recorded.answer
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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

func TestARequestOverEnvoyAtAMovedHeadGoesOnInAProcessAtTheRecordedHead(t *testing.T) {
	t.Parallel()
	const launched, merged = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	h, recorded := newReviewerHarness(t, launched)
	h.reach(StateIdle)
	h.wantPrompts(1)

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

func TestAnotherRolesTurnEndReadsNoReviewHead(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	recorded := &recordedHead{head: "head-1"}
	h.deps.ReviewHead = recorded.answer
	c := queuedClaim()
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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

func TestAReviewersHeadReadThatFailedSaysWhy(t *testing.T) {
	for _, path := range []struct {
		name   string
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
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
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
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, head
}

func planRolesCommits(issue string, planned map[claim.Role]plan.Type) plan.RoleCommits {
	return plan.Deployment{Roles: plan.BuiltinRoles()}.CommitsOf(func(_ context.Context, asked string, role claim.Role) (plan.PlanRole, bool, error) {
		typ, defined := planned[role]
		if asked != issue || !defined {
			return plan.PlanRole{}, false, nil
		}
		return plan.PlanRole{Name: string(role), Type: typ}, true, nil
	})
}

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

func TestARestartTakesTheAgentsOwnTurnForAPlanRolesTaskOnlyWhereAPromptCarriedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		typ          plan.Type
		err          error
		acknowledged bool
		start        bool
		taken        bool
	}{
		{name: "the plan's critic of type review", typ: plan.TypeReview},
		{name: "the plan's critic of type testing", typ: plan.TypeTesting},
		{name: "the plan unread", typ: plan.TypeTesting, err: errors.New("the store did not answer")},
		{name: "the plan's critic of type testing, whose task a prompt carried to an acknowledgement", typ: plan.TypeTesting, acknowledged: true, taken: true},
		{name: "an acknowledged task of a next change, whose prompt carried its start line", typ: plan.TypeTesting, acknowledged: true, start: true, taken: true},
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
			if tc.acknowledged {
				restored.Pending.DeliveredAt = epoch
			}
			if tc.start {
				restored.Pending.StartAt = nextChangeAt
			}
			if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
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

func TestACommittingRoleTakesItsTaskWithoutReadingWhichBranchItPrepares(t *testing.T) {
	t.Parallel()
	reviewer := queuedClaim()
	reviewer.Role = claim.RoleReviewer
	for _, tc := range []struct {
		claim Claim
		reads bool
	}{{queuedClaim(), false}, {testerClaim(), false}, {reviewer, true}} {
		t.Run(string(tc.claim.Role), func(t *testing.T) {
			t.Parallel()
			var h *harness
			if tc.reads {
				h, _ = newReviewerHarness(t, "head-1")
			} else {
				h = newHarnessOf(t, tc.claim)
			}
			h.reach(StateIdle)
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			var reads atomic.Int32
			h.m.deps.BranchPreparation = func(context.Context, string, claim.Role, claim.Token) (string, error) {
				reads.Add(1)
				return "", errBoom
			}
			base := len(h.prompts())
			h.must(RequestDeliver{Claim: h.token, Task: "the next task", Entry: 7})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			if tc.reads {
				if reads.Load() == 0 {
					t.Fatalf("UNKNOWN: the reviewer's delivery at a new entry read no branch, so this test cannot see a read")
				}
				return
			}
			if got := h.wantPrompts(base + 1)[base].Message; !strings.Contains(got, "the next task") {
				t.Errorf("the %s was sent %q, want the next task", tc.claim.Role, got)
			}
			if n := reads.Load(); n != 0 {
				t.Errorf("the %s's delivery read which branch its step prepares %d times, want none: its role commits, so the branch cannot change the answer", tc.claim.Role, n)
			}
		})
	}
}

func TestAReviewerWhoseStepPreparesItsBranchTakesItsTaskWithoutARecordedHead(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	head := &recordedHead{head: "head-1"}
	h.deps.ReviewHead = head.answer
	h.specs.setReviewHead("head-1")
	c := queuedClaim()
	token, err := claim.NewToken("legion", c.Issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	c.Token, c.Role, h.token = token, claim.RoleReviewer, token
	h.deps.BranchPreparation = func(_ context.Context, issue string, _ claim.Role, asked claim.Token) (string, error) {
		if issue == c.Issue && asked == token {
			return "legion/" + c.Issue, nil
		}
		return "", nil
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateIdle)
	if got := h.claim().ReviewLaunchHead; got != "" {
		t.Errorf("the preparing reviewer's launch recorded the review head %q, want none: its step prepares its task's branch, so it commits", got)
	}
	head.set("head-2")
	h.specs.setReviewHead("head-2")
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: token, Task: "prepare the branch", Entry: 7})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantCalls("Resume", 0)
	if got := h.wantPrompts(base + 1)[base].Message; !strings.Contains(got, "prepare the branch") {
		t.Errorf("the preparing reviewer was sent %q, want its task", got)
	}
}
