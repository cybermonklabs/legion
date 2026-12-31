package supervise

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func newReviewerHarness(t *testing.T, head string) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.specs.setReviewHead(head)
	c := queuedClaim()
	c.Token, c.Role = "legion-LEGION-209-reviewer", claim.RoleReviewer
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func TestANativeReviewProcessKeepsItsPlacedHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		native  bool
		recover bool
	}{
		{name: "legacy review"},
		{name: "bound native review", native: true},
		{name: "bound replacement with standalone notice", native: true, recover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBareHarness(t)
			c := queuedClaim()
			c.Token, c.Role = "legion-LEGION-209-reviewer", claim.RoleReviewer
			if tc.recover {
				c.Generation = 1
				c.EndedWork = EndedWork{At: epoch, Cause: endDisplaced, Generation: c.Generation, Turn: true, TaskTurn: true}
			}
			generation := c.Generation + 1
			h.deps.TaskProcessHeld = func(_ context.Context, c Claim) (bool, error) {
				return tc.native && c.Token == h.token && c.Generation == generation && c.Locator != nil, nil
			}
			h.specs.setReviewHead("assigned-task-head")
			h.token = c.Token
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateRegistered)
			h.ready()
			if tc.recover {
				testwait.Returns(t, "the recovery delivery to settle", h.m.Wait)
				sent := h.wantPrompts(1)[0]
				if !relaunchTask(sent.DeliveryID) || !strings.Contains(sent.Message, RelaunchSentence(c.EndedWork)) {
					t.Fatalf("the replacement received %q, want its standalone recovery notice", sent.Message)
				}
				h.wantCalls("Resume", 0)
			}

			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			h.m.mu.Lock()
			reviews, err := h.m.reviewsRecordedHead(h.ctx)
			h.m.mu.Unlock()
			if err != nil || reviews == tc.native {
				t.Fatalf("the process reviews the recorded head = %t, error %v, want %t: a bound native review keeps the head it was placed at",
					reviews, err, !tc.native)
			}
			if got := h.claim().ReviewLaunchHead; got != "assigned-task-head" {
				t.Fatalf("the launch recorded head %q, want the placed assigned-task-head", got)
			}
			h.wantCalls("Resume", 0)
		})
	}
}

func TestAReviewTaskLeavesTheWorkingCopyUnchanged(t *testing.T) {
	t.Parallel()
	h := newReviewerHarness(t, "head-1")
	h.reach(StateIdle)
	h.wantPrompts(1)

	before := len(h.rt.Methods())
	h.must(RequestDeliver{Claim: h.token, Task: "review the new head", Phase: phase.Reviewing})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	h.wantPrompts(2)
	if asked := h.rt.Methods()[before:]; len(asked) != 0 {
		t.Fatalf("the review task's send asked the runtime %v, want nothing", asked)
	}
}

func TestAPlanRolesLaunchRecordsTheReviewHeadOnlyWhereItsTypeReviews(t *testing.T) {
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
			h := planCriticHarness(t, deployment, read)
			token := h.token
			h.reach(StateIdle)
			recorded := ""
			if tc.reviews {
				recorded = "head-1"
			}
			if got := h.claim().ReviewLaunchHead; got != recorded {
				t.Fatalf("the critic's launch recorded head %q, want %q", got, recorded)
			}
			h.must(RequestDeliver{Claim: token, Task: "review the new head", Phase: phase.Step, Generation: 1})
			testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
			h.wantCalls("Resume", 0)
			if prompts := h.wantPrompts(2); !strings.Contains(prompts[1].Message, "review the new head") {
				t.Fatalf("the critic was sent %q, want its phase task", prompts[1].Message)
			}
			if launches := len(h.calls("Spawn")) + len(h.calls("Resume")); int(reads.Load()) != launches {
				t.Errorf("the critic's definition was read %d times, want once for each of its %d launches", reads.Load(), launches)
			}
		})
	}
}

func planCriticHarness(t *testing.T, deployment plan.Deployment, read func(context.Context, string, claim.Role) (plan.PlanRole, bool, error)) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.RoleCommits = deployment.CommitsOf(read)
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
	return h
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
			h := planCriticHarness(t, plan.Deployment{Roles: plan.BuiltinRoles()}, read)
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
			h.wantCalls("Resume", 0)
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
