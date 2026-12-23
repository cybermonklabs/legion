package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// pullRequestHead is the head of an issue's pull request as a test's record holds it: the daemon
// reads it at each reviewer launch (specs.reviewCommits) and at each send to a reviewer
// (supervise.Deps.ReviewHead), as workflowRuntime.reviewCommits and workflowRuntime.reviewHead
// serve them in production from one record (recordedReviewPR).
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

// A reviewer process can outlive its round. If the pull request head moves,
// the supervisor starts a process at the new head before it sends the next
// round. The first process never receives that round.
func TestAReviewersNextRoundWaitsForAProcessAtTheNewHead(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const first, second = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	recorded := &pullRequestHead{head: first}
	var mu sync.Mutex
	var clones []string
	cloned := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(clones)
	}
	repo := ghrepo.MustParse("acme/widgets")
	builder := specs{
		stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		reviewCommits: func(ctx context.Context, issue string, role claim.Role, token claim.Token, _ time.Time) (string, string, error) {
			head, err := recorded.read(ctx, issue, role, token)
			return head, "", err
		},
		prepareReview: func(_ context.Context, _ string, _ ghrepo.Repository, _, _, at string) error {
			mu.Lock()
			defer mu.Unlock()
			clones = append(clones, at)
			return nil
		},
		reviewGit: "/usr/bin/git",
	}

	ctx := context.Background()
	rt, conns := fake.NewRuntime(), fake.NewConns()
	sup := newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: &outboxClaimStore{}, Specs: builder, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		ReviewHead:     recorded.read,
	}
	t.Cleanup(sup.stop)
	token, err := claim.NewToken("legion", "LEGION-209", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-209", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the reviewer's claim: %v", err)
	}
	conn := fake.NewConn()
	conns.Register(token, conn)
	handle := func(events ...supervise.Event) {
		t.Helper()
		for _, ev := range events {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}
	ready := func() {
		t.Helper()
		generation := machine.Claim().Generation
		handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer",
			SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"})
	}

	handle(supervise.RequestSpawn{Claim: token})
	ready()
	handle(supervise.RequestDeliver{Claim: token, Task: "review round one", Phase: phase.Reviewing, Generation: 1})
	handle(supervise.StreamTurnStart{Claim: token}, supervise.StreamTurnEnd{Claim: token})
	if got := cloned(); !slices.Equal(got, []string{first}) {
		t.Fatalf("the reviewer prepared %q, want once at the first head", got)
	}
	if prompts := conn.Prompts(); len(prompts) != 1 || !strings.Contains(prompts[0].Message, "review round one") {
		t.Fatalf("the reviewer was sent %+v, want round one", prompts)
	}

	// The implementer pushes the review's fixes; the reviewer's next round is handed to it.
	recorded.set(second)
	handle(supervise.RequestDeliver{Claim: token, Task: "review round two", Phase: phase.Reviewing, Generation: 1})
	if prompts := conn.Prompts(); len(prompts) != 1 {
		t.Fatalf("round two reached the process launched at the first head: %+v", prompts)
	}
	if got := cloned(); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("the reviewer prepared %q, want the first head and then the second", got)
	}
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != second || resumes[0].Spec.ResumeSessionFile != "/sessions/reviewer.jsonl" {
		t.Fatalf("the reviewer was resumed %+v, want once, on its session, at the second head", resumes)
	}

	ready()
	prompts := conn.Prompts()
	if len(prompts) != 2 || !strings.Contains(prompts[1].Message, "review round two") {
		t.Fatalf("the reviewer was sent %+v, want round two once its process at the second head is ready", prompts)
	}
}

// A reviewer's claim outlives its step. In merging, a merge-forward request starts a turn at
// the old launch head; its end must relaunch the same session with the issue's new head and base.
func TestAReviewersTurnInMergingRelaunchesAtTheIssuesNewHead(t *testing.T) {
	t.Parallel()
	const first = "1111111111111111111111111111111111111111"
	const second = "2222222222222222222222222222222222222222"
	const base = "3333333333333333333333333333333333333333"
	pool := isolatedOutboxPool(t)
	token := seedMergingReviewer(t, pool, first)
	ctx := context.Background()
	github := reviewBasesServer(t, base, openOn(86, "legion/CAPTURE-1", second))
	w := readRuntime(pool, github, quietLogger())
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	builder := specs{
		stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		reviewCommits:   w.reviewCommits,
	}
	rt, conns := fake.NewRuntime(), fake.NewConns()
	sup := newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: &outboxClaimStore{}, Specs: builder, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		ReviewHead:     w.reviewHead,
	}
	t.Cleanup(sup.stop)
	live := liveClaim(1, token, sup.deps.PluginContract)
	live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", "CAPTURE-1", "CAPTURE-1", claim.RoleReviewer, supervise.StateIdle
	live.ReviewLaunchHead, live.ReviewLaunchGeneration = first, live.Generation
	machine, _, err := createPinnedForTest(t, sup, ctx, live, "")
	if err != nil {
		t.Fatalf("re-adopt the reviewer past its step: %v", err)
	}
	conn := fake.NewConn()
	conns.Register(token, conn)
	handle := func(events ...supervise.Event) {
		t.Helper()
		for _, ev := range events {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	}

	handle(supervise.StreamTurnStart{Claim: token})
	recordCapture(t, pool, func(pr *record.PullRequest) { pr.HeadSHA = second })
	handle(supervise.StreamTurnEnd{Claim: token})
	resumes := rt.CallsOf("Resume")
	if len(resumes) != 1 {
		t.Fatalf("the reviewer's turn in merging resumed it %d times; want once at the new head", len(resumes))
	}
	launch := resumes[0].Spec
	if launch.ReviewHead != second || launch.ReviewBase != base || launch.ResumeSessionFile != live.SessionFile {
		t.Fatalf("the reviewer's relaunch = head %q, base %q, session %q; want %s, %s, %s",
			launch.ReviewHead, launch.ReviewBase, launch.ResumeSessionFile, second, base, live.SessionFile)
	}
	if launch.Env[workspace.ReviewHeadEnv] != second || launch.Env[workspace.ReviewBaseEnv] != base {
		t.Fatalf("the reviewer's relaunch environment = %+v; want the new head and base", launch.Env)
	}
	if sent := conn.Prompts(); len(sent) != 0 {
		t.Fatalf("the old reviewer process was sent %+v before the relaunch was ready; want nothing", sent)
	}
	generation := machine.Claim().Generation
	handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: live.Session,
		SessionFile: live.SessionFile, PluginContract: sup.deps.PluginContract},
		supervise.RequestReady{Claim: token, Generation: generation, Session: live.Session})
	if holds, err := machine.ReviewHeadHolds(ctx); err != nil || !holds {
		t.Fatalf("the relaunched reviewer's head holds = %t, %v; want true at the new head", holds, err)
	}
	if got := machine.Claim(); got.ReviewLaunchHead != second || got.ReviewLaunchGeneration != got.Generation {
		t.Fatalf("the reviewer records launch head %q at generation %d; want %s at %d",
			got.ReviewLaunchHead, got.ReviewLaunchGeneration, second, got.Generation)
	}
}

// headSpecs builds every launch as outboxSpecs does, giving a review role the head its record
// holds at that build, as the daemon's own spec builder does (specs.reviewCommits). commits is the
// reader of the roles' commit policy, by which the review roles are read
// (plan.RoleCommits.ReviewsRecordedHead).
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

// A reviewer holding no task whose pod an idle release took at the head its process was launched
// at, and which a message over Envoy wakes once its pull request's head has moved, is launched at
// the moved head, and the first prompt that process is sent ends with the reviewer's contract
// naming that head. Without it the newest contract the reviewer was given names the head it was
// released at, and its handoff names a head Legion no longer records. The control is the same wake
// at the head it was released at: its launch records nothing, and it is sent nothing, since any
// contract a prompt gave it before names that head.
func TestAReviewerWokenAtAMovedHeadAfterAnIdleReleaseIsGivenItsHead(t *testing.T) {
	t.Parallel()
	const released, moved = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, woken := range []string{moved, released} {
		t.Run("woken at "+woken, func(t *testing.T) {
			t.Parallel()
			recorded := &pullRequestHead{head: released}
			ctx := context.Background()
			conns := fake.NewConns()
			sup := newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
			sup.deps = supervise.Deps{
				Runtime: fake.NewRuntime(), Conns: conns, Store: &outboxClaimStore{}, Specs: headSpecs{recorded: recorded}, Clock: stillClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				RefreshGate:    supervise.NewRefreshGate(0),
				ReviewHead:     recorded.read,
			}
			t.Cleanup(sup.stop)
			token := mustClaimToken(t, "LEGION-209", claim.RoleReviewer)
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-209", Role: claim.RoleReviewer, State: supervise.StateQueued}, "")
			if err != nil {
				t.Fatalf("create the reviewer's claim: %v", err)
			}
			conn := fake.NewConn()
			conns.Register(token, conn)
			handle := func(ev supervise.Event) {
				t.Helper()
				if err := machine.Handle(ctx, ev); err != nil {
					t.Fatalf("handle %T: %v", ev, err)
				}
				machine.Wait()
			}
			ready := func() {
				t.Helper()
				generation := machine.Claim().Generation
				handle(supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-reviewer",
					SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()})
				handle(supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-reviewer"})
			}

			handle(supervise.RequestSpawn{Claim: token})
			ready()
			if prompts := conn.Prompts(); len(prompts) != 0 {
				t.Fatalf("the reviewer holding no task was sent %+v at its first launch, want nothing", prompts)
			}
			handle(supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByReleased, Reason: "the issue's pod was idle"})
			recorded.set(woken)
			handle(supervise.RequestRuleResume{Claim: token, Reason: "a message over Envoy reached the released reviewer"})
			if c := machine.Claim(); c.ReviewLaunchHead != woken || c.Generation != 2 {
				t.Fatalf("the woken reviewer was launched at %q, generation %d, want %s, generation 2", c.ReviewLaunchHead, c.Generation, woken)
			}
			ready()
			prompts := conn.Prompts()
			if woken == released {
				if len(prompts) != 0 {
					t.Fatalf("the reviewer woken at %s, the head it was released at, was sent %+v, want nothing", released, prompts)
				}
				return
			}
			if len(prompts) == 0 {
				t.Fatalf("the reviewer woken at %s was sent nothing, so the newest contract it was given names %s: want its first prompt to name %s", moved, released, moved)
			}
			if want := machine.Claim().ReviewContract(false); !strings.HasSuffix(prompts[0].Message, want) || !strings.Contains(want, moved) {
				t.Fatalf("the first prompt to the reviewer woken at %s is %q, want it to end with the contract naming that head, %q",
					moved, prompts[0].Message, want)
			}
		})
	}
}

// A message the daemon holds for a reviewer — a merge forward's hold or landed message — reaches
// the reviewer's session through Envoy, not through a send of the reviewer's machine, so it is held
// to the same rule as a task: while the process the reviewer runs was launched at another head than
// the one its record holds, the row publishes nothing and waits, the reviewer is started again at
// the record's head, and the row publishes once that process is ready. The reviewer here is
// re-adopted from a row that records no launch head, as an earlier release's launch leaves it
// (supervise.Claim.ReviewLaunchHead), so it is started again too. A review role the issue's plan
// defines is held to the same rule: its process stands at the old head, and it is started again at
// the record's head before the row publishes.
func TestAMessageHeldForAReviewerWaitsForAProcessAtTheRecordedHead(t *testing.T) {
	t.Parallel()
	testHeldReviewMessageAtHead(t, claim.RoleReviewer, nil)
}

func TestHeldLandedMessagesWaitForPlanReviewRoleHeads(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			testHeldReviewMessageAtHead(t, role, roleCommits(planRolesFixture("LEGION-208", map[claim.Role]stepplan.Type{role: stepplan.TypeReview}, nil)))
		})
	}
}

// planRolesFixture is a deployment and the daemon's reader of a role of a plan (planRoleReader) for
// a test of a role an issue's plan defines: the deployment is Legion's roles
// (config.Config.Deployment), and the plan of issue defines each role of planned, of its type,
// which no other issue's plan defines. Where unread is not nil and holds an error, every read
// fails with it.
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

// planCriticCommits is the daemon's reader of whether a role commits in its phase (roleCommits)
// over Legion's roles and the plan of the issue, which defines critic of the type planned
// (planRolesFixture).
func planCriticCommits(planned stepplan.Type) stepplan.RoleCommits {
	return roleCommits(planRolesFixture("LEGION-208", map[claim.Role]stepplan.Type{"critic": planned}, nil))
}

// reviewsOf is whether role is a review role on issue by the reader sup's machines read
// (supervise.Deps.RoleCommits; no supervisor reads Legion's built-in roles), which every caller of
// deliverHeld reads once for its attempt (heldMessage.reviews).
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

// A message the daemon holds for a role the issue's plan defines is fenced by the plan's type,
// which the caller reads for the message's issue through the daemon's reader
// (supervise.Deps.RoleCommits, heldMessage.reviews): the plan's critic of type review is held as a
// review role is, its process at the old head started again at the record's head before the row
// publishes, and the plan's critic of type testing is told at once, its process left as it is.
func TestAMessageHeldForAPlanReviewRoleWaitsForAProcessAtTheRecordedHead(t *testing.T) {
	t.Parallel()
	t.Run("the plan's review role", func(t *testing.T) {
		t.Parallel()
		testHeldReviewMessageAtHead(t, "critic", planCriticCommits(stepplan.TypeReview))
	})
	t.Run("the plan's testing role", func(t *testing.T) {
		t.Parallel()
		h := newHeldLanding(t, "critic", planCriticCommits(stepplan.TypeTesting))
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

// The two heads of a held landing (newHeldLanding), each spelled as GitHub spells a head, so the
// contract a reviewer is given names one (reviewround.IsHead): the head the role's process was
// launched at, and the head the merge forward landed, which the record holds.
const heldLaunchedHead, heldLandedHead = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"

// heldLanding is a merge forward's landed message of the issue held for role, whose claim is idle
// in a process launched at heldLaunchedHead while the record holds heldLandedHead, with what a
// test reads of it: the built-in reviewer's process is an earlier release's, which records no
// launch head. commits is the reader of whether a role commits in its phase (nil reads the
// built-in roles), which the supervisor's machines and the held message read
// (heldMessage.reviews).
type heldLanding struct {
	sup       *supervisor
	rt        *fake.Runtime
	publisher *holderPublisher
	machine   *supervise.Machine
	live      supervise.Claim
	held      heldMessage
	// attempt is one attempt of the outbox to deliver the message, which waits for the machine's
	// decisions it raised.
	attempt func() error
}

// seedRoleStep writes the test issue's plan at generation 1: task a, waiting, of the one step of role,
// of the type typ. An issue at step stands there only on a plan that names that step, which the
// issue's seed (runnerOn) then places, opening its run.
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

func newHeldLanding(t *testing.T, role claim.Role, commits stepplan.RoleCommits) heldLanding {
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
	recorded := &pullRequestHead{head: heldLandedHead}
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
		// A custom role's process records the launch that started it, at the old head. The
		// built-in control keeps the earlier-release process with no launch record.
		live.ReviewLaunchHead, live.ReviewLaunchGeneration = heldLaunchedHead, live.Generation
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, live, "")
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())

	payload := record.MergeForwardMessage{Role: role, Step: record.MergeForwardLanded, Head: heldLaunchedHead, Landed: heldLandedHead,
		Base: "main", Phase: at, PullRequest: 86}
	row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", payload, time.Now()))
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: at}
	held := heldMessage{issue: issue, token: token, role: role, what: "the merge-forward landed message of LEGION-208",
		message: "read what changed since " + heldLaunchedHead + " and go on at " + heldLandedHead, attributes: []any{"row", row.ID},
		claimEnded: "ended", delivered: "delivered", reviews: reviewsOf(t, sup, "LEGION-208", role)}
	return heldLanding{sup: sup, rt: sup.deps.Runtime.(*fake.Runtime), publisher: publisher, machine: machine, live: live, held: held,
		attempt: func() error {
			t.Helper()
			err := runner.deliverHeld(ctx, row, held)
			testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
			return err
		}}
}

// testHeldReviewMessageAtHead holds a merge forward's landed message for role, a review role by
// commits (the reader of whether a role commits in its phase; nil reads the built-in roles), whose
// process stands at the old head (newHeldLanding), and requires the row to wait while the role is
// started again at the record's head and to publish once that process is ready.
func testHeldReviewMessageAtHead(t *testing.T, role claim.Role, commits stepplan.RoleCommits) {
	t.Helper()
	h := newHeldLanding(t, role, commits)
	if err := h.attempt(); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the first attempt = %v, want a wait for the reviewer at %s", err, heldLandedHead)
	}
	if attempts, _ := h.publisher.snapshot(); attempts != 0 {
		t.Fatalf("the first attempt published %d times to the reviewer at an unknown head, want none", attempts)
	}
	resumes := h.rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != heldLandedHead {
		t.Fatalf("the reviewer was resumed %+v, want once, at %s", resumes, heldLandedHead)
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
		t.Fatalf("the attempt once the reviewer is ready at %s = %v, want the message published", heldLandedHead, err)
	}
	// The reviewer's contract is built from a claim held at the head the reviewer was started again
	// at: a launch head the relaunch left stale fails here, where an expectation read off the claim
	// under test would carry it too.
	want := h.held.message
	if role == claim.RoleReviewer {
		relaunched := h.machine.Claim()
		relaunched.ReviewLaunchHead = heldLandedHead
		want += relaunched.ReviewContract(false)
	}
	_, delivered := h.publisher.snapshot()
	if len(delivered) != 1 || delivered[0].message != want {
		t.Fatalf("delivered %+v, want once %q: the message, and for the reviewer the contract naming %s", delivered, want, heldLandedHead)
	}
	if resumes := h.rt.CallsOf("Resume"); len(resumes) != 1 {
		t.Fatalf("the reviewer was resumed %d times, want once", len(resumes))
	}
}

// A held message's reviewer contract follows the role of the claim it is held for, as each send of
// that claim's machine composes it (supervise's Delivery.message), not the role the row names: a
// row an older release stored can name one role while it goes to a claim of another. A message to
// the reviewer's claim under another role's name ends with the reviewer's contract, naming the head
// its process was launched at; a message to another role's claim under the reviewer's name ends
// with no contract.
func TestAHeldMessagesReviewerContractFollowsTheRoleOfTheClaimItIsHeldFor(t *testing.T) {
	t.Parallel()
	const launched = "1111111111111111111111111111111111111111"
	for _, tc := range []struct {
		name             string
		claimRole, named claim.Role
		contract         bool
	}{
		{name: "the reviewer's claim under the tester's name", claimRole: claim.RoleReviewer, named: claim.RoleTester, contract: true},
		{name: "the tester's claim under the reviewer's name", claimRole: claim.RoleTester, named: claim.RoleReviewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, sup, _ := runnerIn(t, phase.Reviewing, "in_progress", publisher, quietLogger())
			recorded := &pullRequestHead{head: launched}
			sup.deps.ReviewHead = recorded.read

			ctx := context.Background()
			token := mustClaimToken(t, "LEGION-208", tc.claimRole)
			live := liveClaim(1, token, sup.deps.PluginContract)
			live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", "LEGION-208", "LEGION-208", tc.claimRole, supervise.StateIdle
			live.ReviewLaunchHead, live.ReviewLaunchGeneration = launched, live.Generation
			if _, _, err := createPinnedForTest(t, sup, ctx, live, ""); err != nil {
				t.Fatalf("create the %s's claim: %v", tc.claimRole, err)
			}
			sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())

			row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208",
				record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardHold, Head: launched,
					Base: "main", Phase: phase.Reviewing, PullRequest: 86, Why: record.ConflictCheckNotGreen}, time.Now()))
			held := heldMessage{issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing},
				token: token, role: tc.named, what: "the merge-forward hold of LEGION-208", message: "hold the workspace",
				attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered"}
			if err := runner.deliverHeld(ctx, row, held); err != nil {
				t.Fatalf("the attempt = %v, want the message published", err)
			}
			_, delivered := publisher.snapshot()
			if len(delivered) != 1 {
				t.Fatalf("delivered %+v, want the message once", delivered)
			}
			want := held.message
			if tc.contract {
				want += reviewround.Contract(launched, false) + "\n\n" + reviewround.LaunchHeadLabel + ": " + launched + "."
			}
			if delivered[0].message != want {
				t.Fatalf("the message held for the %s's claim under the %s's name is %q, want %q", tc.claimRole, tc.named, delivered[0].message, want)
			}
			baseKey := record.OutboxPublishKey(row.ID, row.CreatedAt)
			if tc.contract {
				if !strings.HasPrefix(delivered[0].key, baseKey+":") {
					t.Fatalf("the reviewer contract was sent under %q, want a new key derived from %s", delivered[0].key, baseKey)
				}
			} else if delivered[0].key != baseKey {
				t.Fatalf("the unchanged message was sent under %q, want %q", delivered[0].key, baseKey)
			}
		})
	}
}

// A held message is published under a key of its row that follows the text it composes: an
// attempt that composes the same text again repeats the key, so the listener and the plugin take
// it for the copy they hold, and an attempt whose text changed while the row waited for the
// reviewer's session goes under a new key, so the corrected copy is not dropped as that copy.
func TestAHeldMessageWhoseTextChangedIsPublishedUnderANewKey(t *testing.T) {
	t.Parallel()
	const launched, moved = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	publisher := &holderPublisher{}
	publisher.holdBy(func() string { return "ses-another" })
	runner, sup, _ := runnerIn(t, phase.Reviewing, "in_progress", publisher, quietLogger())
	recorded := &pullRequestHead{head: launched}
	sup.deps.ReviewHead = recorded.read
	sup.deps.Specs = headSpecs{recorded: recorded}
	runner.queueWorkerEvent = (&workflowRuntime{records: runner.records, dispatchProject: "LEGION", stateRun: stateTestRun}).queueWorkerEvent

	ctx := context.Background()
	token := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	live := liveClaim(1, token, sup.deps.PluginContract)
	live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", "LEGION-208", "LEGION-208", claim.RoleReviewer, supervise.StateIdle
	live.ReviewLaunchHead, live.ReviewLaunchGeneration = launched, live.Generation
	machine, _, err := createPinnedForTest(t, sup, ctx, live, "")
	if err != nil {
		t.Fatalf("create the reviewer's claim: %v", err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())

	payload := record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardHold, Head: launched,
		Base: "main", Phase: phase.Reviewing, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	row := leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", payload, time.Now()))
	held := heldMessage{issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Repo: "acme/widgets", Phase: phase.Reviewing},
		token: token, role: claim.RoleReviewer, what: "the merge-forward hold of LEGION-208", message: "hold the workspace",
		attributes: []any{"row", row.ID}, claimEnded: "ended", delivered: "delivered", reviews: true}
	claimRow := func(id int64) record.OutboxRow {
		t.Helper()
		var next record.OutboxRow
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			var found bool
			var err error
			next, found, err = runner.records.ClaimRow(ctx, tx, id, time.Now().UTC(), outboxLease)
			if err == nil && !found {
				return errors.New("the held row was not ready to claim")
			}
			return err
		}); err != nil {
			t.Fatalf("claim row %d: %v", id, err)
		}
		return next
	}
	replace := func(what string) {
		t.Helper()
		before, _ := publisher.snapshot()
		runner.settle(ctx, row, runner.deliverHeld(ctx, row, held))
		if after, _ := publisher.snapshot(); before != after {
			t.Fatalf("%s sent %d publishes before it queued the fresh row, want none", what, after-before)
		}
		var id int64
		if err := runner.pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = $2", row.Issue, row.Kind).Scan(&id); err != nil {
			t.Fatalf("%s has no fresh row: %v", what, err)
		}
		if id == row.ID || outboxRowsOfKind(t, runner.pool, row.Issue, row.Kind) != 1 {
			t.Fatalf("%s must replace row %d with one new row, found row %d", what, row.ID, id)
		}
		row = claimRow(id)
	}
	attempt := func(what string) outboxPublish {
		t.Helper()
		err := runner.deliverHeld(ctx, row, held)
		if !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("%s = %v, want a wait for the reviewer's session, since the listener stored it for ses-another", what, err)
		}
		_, delivered := publisher.snapshot()
		published := delivered[len(delivered)-1]
		if baseKey := record.OutboxPublishKey(row.ID, row.CreatedAt); !strings.HasPrefix(published.key, baseKey+":") {
			t.Fatalf("%s went under key %q, want a new key derived from %s", what, published.key, baseKey)
		}
		if err := runner.retryAt(ctx, row, time.Now().UTC(), err); err != nil {
			t.Fatalf("%s could not return the leased row: %v", what, err)
		}
		row = claimRow(row.ID)
		return published
	}

	// The first publish reaches an earlier holder while its worker-lane write is owed.
	// The normal retry commits that write; another publish under the same key records no duplicate.
	refuseWorkerNotices(t, runner.pool, 1)
	first := attempt("the first attempt")
	again := attempt("the attempt that composes the same text")
	if again.message != first.message || again.key != first.key {
		t.Fatalf("the attempt that composes the same text went under key %q, want the first attempt's %q", again.key, first.key)
	}
	wantFirstNotice := workerevent.TextDigest(first.message)
	if notices := eventsOfKind(workerLane(t, runner.pool), workerevent.Notice); len(notices) != 1 || notices[0].TextSHA256 != wantFirstNotice {
		t.Fatalf("same-head retries did not leave exactly the first accepted notice: %+v", notices)
	}
	recorded.set(moved)
	if err := runner.deliverHeld(ctx, row, held); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("attempt while the recorded head moves: %v, want a wait for the reviewer to relaunch", err)
	}
	testwait.Returns(t, "reviewer relaunch", machine.Wait)
	if n, _ := publisher.snapshot(); n != 2 {
		t.Fatalf("attempt while the head moves published %d times total, want only the first two", n)
	}
	generation := machine.Claim().Generation
	if generation <= live.Generation {
		t.Fatal("the reviewer did not relaunch at the moved head")
	}
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: live.Session, SessionFile: live.SessionFile, PluginContract: sup.deps.PluginContract},
		supervise.RequestReady{Claim: token, Generation: generation, Session: live.Session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for reviewer at moved head: %v", ev, err)
		}
	}
	testwait.Returns(t, "reviewer ready at moved head", machine.Wait)
	replace("the first attempt after the reviewer relaunched")
	publisher.holdBy(func() string { return live.Session })
	before, _ := publisher.snapshot()
	if err := runner.deliverHeld(ctx, row, held); err != nil {
		t.Fatalf("deliver the fresh row to the relaunched reviewer: %v", err)
	}
	runner.settle(ctx, row, nil)
	after, delivered := publisher.snapshot()
	if after != before+1 {
		t.Fatalf("the fresh row sent %d notices to the relaunched reviewer, want one", after-before)
	}
	atMovedHead := delivered[len(delivered)-1]
	if atMovedHead.holder != live.Session || atMovedHead.key == first.key ||
		!strings.Contains(atMovedHead.message, moved) || strings.Contains(atMovedHead.message, launched) {
		t.Fatalf("the reviewer at the moved head got %+v, want one notice under a new key naming only the moved head", atMovedHead)
	}
	if notices := eventsOfKind(workerLane(t, runner.pool), workerevent.Notice); len(notices) != 2 ||
		notices[0].TextSHA256 != wantFirstNotice || notices[1].TextSHA256 != workerevent.TextDigest(atMovedHead.message) {
		t.Fatalf("worker lane must keep the old acceptance and the new one exactly once: %+v", notices)
	}
	publisher.holdBy(func() string { return "ses-another" })
	row = leasedOutboxRow(t, runner.pool, runner.records, mustOutboxRow(t, row.Issue, payload, time.Now()))
	attempt("an outstanding notice of the moved head")
	held.message = "hold the workspace until the merge forward lands"
	replace("the attempt whose text changed")
	changed := attempt("the attempt whose text changed")
	if changed.message == first.message || changed.key == first.key {
		t.Fatalf("the attempt whose text changed went under key %q with the first attempt's key %q, want a new key for its new text",
			changed.key, first.key)
	}
	sup.deps.CommentReviews = true
	replace("the attempt with a new reviewer contract")
	comment := attempt("the attempt with a new reviewer contract")
	if comment.key == changed.key || !strings.Contains(comment.message, "Submit each review as a `COMMENT`") {
		t.Fatalf("the new reviewer contract went under key %q with the previous attempt's key %q, want a new key and the comment contract",
			comment.key, changed.key)
	}
}
