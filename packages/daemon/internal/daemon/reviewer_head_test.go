package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type pullRequestHead struct {
	mu   sync.Mutex
	head string
}

func (p *pullRequestHead) set(head string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.head = head
}

func (p *pullRequestHead) read(context.Context, string, claim.Role, claim.Token) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.head, nil
}

type headSpecs struct {
	recorded *pullRequestHead
	commits  stepplan.RoleCommits
}

func (s headSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := outboxSpecs{}.SpawnSpec(ctx, c)
	if err != nil {
		return spec, err
	}
	if reviews, err := s.commits.ReviewsRecordedHead(ctx, c.Issue, c.Role); err != nil || !reviews {
		return spec, err
	}
	spec.ReviewHead, err = s.recorded.read(ctx, c.Issue, c.Role, c.Token)
	return spec, err
}

func TestAMessageHeldForAReviewerWaitsForAProcessAtTheRecordedHead(t *testing.T) {
	t.Parallel()
	testHeldReviewMessageAtHead(t, claim.RoleReviewer, nil)
}

func TestHeldRoleMessagesWaitForPlanReviewRoleHeads(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			testHeldReviewMessageAtHead(t, role, roleCommits(planRolesFixture("LEGION-208", map[claim.Role]stepplan.Type{role: stepplan.TypeReview}, nil)))
		})
	}
}

func planRolesFixture(issue string, planned map[claim.Role]stepplan.Type, unread *error) (stepplan.Deployment, planRoleReader) {
	deployment := config.Config{}.Deployment()
	return deployment, func(_ context.Context, asked string, role claim.Role) (record.PlanRole, bool, error) {
		if unread != nil && *unread != nil {
			return record.PlanRole{}, false, *unread
		}
		typ, defined := planned[role]
		if asked != issue || !defined {
			return record.PlanRole{}, false, nil
		}
		return record.PlanRole{Issue: issue, Role: string(role), Type: typ, Prompt: "# " + string(role)}, true, nil
	}
}

func planCriticCommits(planned stepplan.Type) stepplan.RoleCommits {
	return roleCommits(planRolesFixture("LEGION-208", map[claim.Role]stepplan.Type{"critic": planned}, nil))
}

func reviewsOf(t *testing.T, sup *supervisor, issue string, role claim.Role) bool {
	t.Helper()
	var commits stepplan.RoleCommits
	if sup != nil {
		commits = sup.deps.RoleCommits
	}
	reviews, err := commits.ReviewsRecordedHead(t.Context(), issue, role)
	if err != nil {
		t.Fatalf("read whether the %s of %s reviews a recorded head: %v", role, issue, err)
	}
	return reviews
}

func TestAMessageHeldForAPlanReviewRoleWaitsForAProcessAtTheRecordedHead(t *testing.T) {
	t.Parallel()
	t.Run("the plan's review role", func(t *testing.T) {
		t.Parallel()
		testHeldReviewMessageAtHead(t, "critic", planCriticCommits(stepplan.TypeReview))
	})
	t.Run("the plan's testing role", func(t *testing.T) {
		t.Parallel()
		h := newHeldReviewMessage(t, "critic", planCriticCommits(stepplan.TypeTesting))
		if err := h.attempt(); err != nil {
			t.Fatalf("the attempt to the plan's testing critic = %v, want the message published at once", err)
		}
		if _, delivered := h.publisher.snapshot(); len(delivered) != 1 || delivered[0].message != h.held.message {
			t.Fatalf("delivered %+v, want the message once", delivered)
		}
		if resumes := h.rt.CallsOf("Resume"); len(resumes) != 0 {
			t.Fatalf("the plan's testing critic was resumed %+v, want its process left as it is", resumes)
		}
	})
}

type heldReviewMessage struct {
	sup       *supervisor
	rt        *fake.Runtime
	publisher *holderPublisher
	machine   *supervise.Machine
	live      supervise.Claim
	held      heldMessage
	attempt   func() error
}

func seedRoleStep(t *testing.T, pool *store.Pool, records record.Store, role claim.Role, typ stepplan.Type) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: "LEGION-208", Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "plan-artifact", GivenBy: mustClaimToken(t, "LEGION-208", claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: "LEGION-208", Generation: 1, Task: "a", PlanVersion: 1, State: record.TaskWaiting}
		steps := []record.PlanStep{{Issue: "LEGION-208", Generation: 1, Task: "a", Position: 1, Role: string(role), Type: typ}}
		return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the %s's plan: %v", role, err)
	}
}

func newHeldReviewMessage(t *testing.T, role claim.Role, commits stepplan.RoleCommits) heldReviewMessage {
	t.Helper()
	at := phase.Reviewing
	if role != claim.RoleReviewer {
		at = phase.Step
	}
	publisher := &holderPublisher{}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	if at == phase.Step {
		typ := stepplan.TypeReview
		if commits != nil {
			reviews, err := commits.ReviewsRecordedHead(t.Context(), "LEGION-208", role)
			if err != nil {
				t.Fatal(err)
			}
			if !reviews {
				typ = stepplan.TypeTesting
			}
		}
		seedRoleStep(t, pool, records, role, typ)
	}
	runner, sup := runnerOn(t, pool, records, at, "in_progress", publisher, quietLogger())
	recorded := &pullRequestHead{head: "sha-2"}
	if commits != nil {
		sup.deps.RoleCommits = commits
	}
	sup.deps.ReviewHead = recorded.read
	sup.deps.Specs = headSpecs{recorded: recorded, commits: sup.deps.RoleCommits}

	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", role)
	live := liveClaim(1, token, sup.deps.PluginContract)
	live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", "LEGION-208", "LEGION-208", role, supervise.StateIdle
	if role != claim.RoleReviewer {
		live.ReviewLaunchHead, live.ReviewLaunchGeneration = "sha-1", live.Generation
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, live, "")
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())

	payload := record.RoleMessage{Role: string(token), Body: "Review the current head sha-2."}
	row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", payload, time.Now()))
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: at}
	held := heldMessage{issue: issue, token: token, role: role, what: "the review message of LEGION-208",
		message: payload.Body, attributes: []any{"row", row.ID},
		claimEnded: "ended", delivered: "delivered", reviews: reviewsOf(t, sup, "LEGION-208", role)}
	return heldReviewMessage{sup: sup, rt: sup.deps.Runtime.(*fake.Runtime), publisher: publisher, machine: machine, live: live, held: held,
		attempt: func() error {
			t.Helper()
			err := runner.deliverHeld(ctx, row, held)
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			return err
		}}
}

func testHeldReviewMessageAtHead(t *testing.T, role claim.Role, commits stepplan.RoleCommits) {
	t.Helper()
	h := newHeldReviewMessage(t, role, commits)
	if err := h.attempt(); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the first attempt = %v, want a wait for the reviewer at sha-2", err)
	}
	if attempts, _ := h.publisher.snapshot(); attempts != 0 {
		t.Fatalf("the first attempt published %d times to the reviewer at an unknown head, want none", attempts)
	}
	resumes := h.rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != "sha-2" {
		t.Fatalf("the reviewer was resumed %+v, want once, at sha-2", resumes)
	}
	if err := h.attempt(); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the attempt while the reviewer launches = %v, want a wait", err)
	}

	ctx := context.Background()
	generation := h.machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: h.live.Token, Generation: generation, Session: h.live.Session, SessionFile: h.live.SessionFile, PluginContract: h.sup.deps.PluginContract},
		supervise.RequestReady{Claim: h.live.Token, Generation: generation, Session: h.live.Session},
	} {
		if err := h.machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.machine.Wait)
	if err := h.attempt(); err != nil {
		t.Fatalf("the attempt once the reviewer is ready at sha-2 = %v, want the message published", err)
	}
	if _, delivered := h.publisher.snapshot(); len(delivered) != 1 || delivered[0].message != h.held.message {
		t.Fatalf("delivered %+v, want the message once", delivered)
	}
	if resumes := h.rt.CallsOf("Resume"); len(resumes) != 1 {
		t.Fatalf("the reviewer was resumed %d times, want once", len(resumes))
	}
}
