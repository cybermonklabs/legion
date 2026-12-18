package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// runsStep gives issue, at generation 1, a plan of one task whose steps are line, each named for
// its agent as a plan's write names it (record.NameAgents), the task running at the step place,
// and starts the run of that step under token as the daemon's start writes it (workflow's
// startStep), raising entry (0 for none): so the record names token the claim of the open run of
// the role the plan names at place (record.Run.Role).
func runsStep(t *testing.T, h *harness, issue, task string, line []claim.Role, place int, token claim.Token, entry int64) {
	t.Helper()
	roles := plan.BuiltinRoles()
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: token, GivenAt: at}
		planned := record.PlanTask{Issue: issue, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Build the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}
		steps := make([]record.PlanStep, len(line))
		for i, role := range line {
			steps[i] = record.PlanStep{Issue: issue, Generation: 1, Task: task, Position: i + 1, Role: string(role), Type: roles[string(role)].Type}
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{planned}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		_, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue, 1, task), planned.Place, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: entry},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task, Step: place, Kind: record.PlaceStep, Agent: string(token), Generation: 1, StartedAt: &at}
			}})
		return err
	}); err != nil {
		t.Fatalf("start step %d of %s's task %s under %s: %v", place, issue, task, token, err)
	}
}

// keyedTester records LEGION-209, a child of LEGION-208 testing, and the open run of its tester's
// step, step 2 of task a of `implementer:a tester:a reviewer`, under key a's claim, `…-implementer`,
// on the tester's entry 2: the plan's rows and the run first, and the issue seeded over them
// (recordtest.SeedAt).
func keyedTester(t *testing.T, h *harness, keyed claim.Token) {
	t.Helper()
	ctx := context.Background()
	parent := "LEGION-208"
	runsStep(t, h, "LEGION-209", "a", []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 2, keyed, 2)
	h.recordIssue(record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
		Project: testProject, Title: "LEGION-209", Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: keyed,
			StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the tester's row of LEGION-209: %v", err)
	}
}

// While the tester's step of `implementer:a tester:a reviewer` runs, an operator's spawn of
// (LEGION-209, tester) acts on the claim that works that step, key a's `…-implementer`, which is
// launching, so the spawn is refused as one of a launched claim and launches nothing. A route that
// derived the role's own token would create and launch `…-tester`, a claim that runs no step.
func TestAnOperatorsSpawnOfARoleReachesTheClaimOfItsStepsAgent(t *testing.T) {
	h := newHarness(t)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn the tree's architect = %d; body %s", recorder.Code, recorder.Body)
	}
	worker := SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."}
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn key a's agent = %d; body %s", recorder.Code, recorder.Body)
	}
	keyed, err := claim.NewToken(testProject, "LEGION-209", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	keyedTester(t, h, keyed)

	tester := worker
	tester.Role = claim.RoleTester
	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims", tester), http.StatusConflict,
		"spawn refused: the claim is launching (the claim is already launched)")
	if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 2 {
		t.Fatalf("spawns = %d, want the architect's and key a's agent's alone", len(spawns))
	}
	stale, err := claim.NewToken(testProject, "LEGION-209", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if _, supervised := h.supervisor.Machine(stale); supervised {
		t.Fatalf("the spawn of the tester made the claim %s, which works no step", stale)
	}
}

// While the tester's step of `implementer:a tester:a reviewer` runs, the controller's fresh
// session of (LEGION-209, tester) names the claim that works that step, key a's `…-implementer`:
// it is launching, so the fresh session is refused naming it. A route that derived the role's own
// token would answer that it supervises no claim `…-tester`.
func TestTheControllersFreshSessionOfARoleNamesTheClaimOfItsStepsAgent(t *testing.T) {
	h := freshSessionHarness(t, &phaseRestarter{})
	keyed, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	keyedTester(t, h, keyed)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
		ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleTester)}, nil)

	refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
		unsettledRefusal(keyed, supervise.StateLaunching, wantFreshSessionReaches))
}

// acmeImplementer is the claim ACME's daemon runs on ACME-7, an issue of project ACME, idle in its
// own session.
const acmeImplementer claim.Token = "legion-acme-acme-7-implementer"

// otherProjectsStep records ACME-7 and the open run of its implementer's step as ACME's daemon
// writes them on the database the two projects share: the run of step 2 of task default, under
// ACME's claim, which the claims table holds idle, and the issue over its plan's rows (recordtest.SeedAt). It
// returns that claim as the store holds it.
func otherProjectsStep(t *testing.T, h *harness) supervise.Claim {
	t.Helper()
	runsStep(t, h, "ACME-7", plan.DefaultTask, []claim.Role{claim.RolePlanner, claim.RoleImplementer}, 2, acmeImplementer, 0)
	h.recordIssue(record.Issue{Key: "ACME-7", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "ACME-7",
		Project: "ACME", Title: "ACME-7", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "ACME-7", Role: claim.RoleImplementer, Claim: acmeImplementer,
			StepTask: plan.DefaultTask, StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the implementer's row of ACME-7: %v", err)
	}
	if err := h.store.PutClaim(h.ctx, supervise.Claim{Token: acmeImplementer, Project: "acme", Tree: "ACME-7", Issue: "ACME-7",
		Role: claim.RoleImplementer, Generation: 1, Session: "ses-acme", State: supervise.StateIdle}); err != nil {
		t.Fatalf("put ACME's claim: %v", err)
	}
	return h.stored(acmeImplementer)
}

// wantUntouched holds ACME's claim to what ACME's daemon wrote of it: its project, its session and
// its state.
func wantUntouched(t *testing.T, h *harness, want supervise.Claim) {
	t.Helper()
	if got := h.stored(acmeImplementer); got.Project != want.Project || got.Session != want.Session || got.State != want.State {
		t.Errorf("ACME's claim is now project %q, session %q, %s; want project %q, session %q, %s, as ACME's daemon wrote it",
			got.Project, got.Session, got.State, want.Project, want.Session, want.State)
	}
}

// Two projects' daemons share one database, and the phases table keys a row by issue alone. While
// ACME's implementer works step 2 of ACME-7 in ACME's claim, this daemon's (project legion) reads
// of (ACME-7, implementer) reach its own claim, `legion-legion-acme-7-implementer`: the operator's
// spawn in this daemon's tree LEGION-208 creates and launches it, and the controller's fresh
// session names it, launching. ACME's claim stays as ACME's daemon wrote it. A route that took the
// row's claim would spawn ACME's claim, rewriting its project, session and state (store's
// AdmitClaim), and would tell the controller this daemon supervises no such claim.
func TestAStepRowOfAnotherProjectsIssueNamesThisDaemonsOwnClaim(t *testing.T) {
	local, err := claim.NewToken(testProject, "ACME-7", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("the operator's spawn", func(t *testing.T) {
		h := newHarness(t)
		acme := otherProjectsStep(t, h)
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
			t.Fatalf("spawn the tree's architect = %d; body %s", recorder.Code, recorder.Body)
		}
		worker := SpawnRequest{Tree: "LEGION-208", Issue: "ACME-7", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."}
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", worker); recorder.Code != http.StatusCreated {
			t.Fatalf("spawn (ACME-7, implementer) = %d; body %s", recorder.Code, recorder.Body)
		}
		var spawned []claim.Token
		for _, call := range h.runtime.CallsOf("Spawn") {
			spawned = append(spawned, call.Spec.Claim)
		}
		if len(spawned) != 2 || spawned[1] != local {
			t.Errorf("spawned %v, want the architect's claim and then %s", spawned, local)
		}
		wantUntouched(t, h, acme)
	})
	t.Run("the controller's fresh session", func(t *testing.T) {
		h := freshSessionHarness(t, &phaseRestarter{})
		if launched, _ := h.launchIn("LEGION-208", "ACME-7", claim.RoleImplementer); launched != local {
			t.Fatalf("launched %s, want %s", launched, local)
		}
		acme := otherProjectsStep(t, h)

		recorder := h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
			ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "ACME-7", Role: string(claim.RoleImplementer)}, nil)

		refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
			unsettledRefusal(local, supervise.StateLaunching, wantFreshSessionReaches))
		wantUntouched(t, h, acme)
	})
}

// movesTheTesterStep starts the tester's next run of LEGION-209's task a under another agent,
// `…-reviewer`, at entry 3: the fact that overtakes a route between its read of the step's claim
// and its act on that claim.
func movesTheTesterStep(t *testing.T, h *harness) claim.Token {
	t.Helper()
	later, err := claim.NewToken(testProject, "LEGION-209", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		runs, err := records.OpenRuns(ctx, tx, []string{"LEGION-209"})
		if err != nil {
			return err
		}
		run, found := recordtest.RunOfRole(runs, "LEGION-209", claim.RoleTester)
		if !found {
			return errors.New("the tester has no open run to move")
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		at := run.StartedAt.Add(time.Microsecond)
		_, err = records.StartRun(ctx, tx, run.Ref.Task(), record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()},
			record.RunStart{Claim: later, StartedAt: at, Entry: record.RunEntry{Entry: 3},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Step: 2, Kind: record.PlaceStep, Agent: string(later), Generation: 1, StartedAt: &at}
				}})
		return err
	}); err != nil {
		t.Fatalf("move the tester's step of LEGION-209 to %s: %v", later, err)
	}
	return later
}

// runsReadTwice is the record a spawn reads the step's claim from, which answers the issue's open
// runs twice, to the route's read and to the judgment under the machine's lock
// (supervise.Standing), and fails every read after them: a spawn that names no planTask reads the
// claim of the role's open run from them (workerToken).
type runsReadTwice struct {
	record.Store
	reads *int
}

func (p runsReadTwice) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]record.Run, error) {
	if *p.reads++; *p.reads > 2 {
		return nil, errors.New("the record did not answer")
	}
	return p.Store.OpenRuns(ctx, tx, issues)
}

// An operator's spawn of (LEGION-209, tester) acts on the claim that works the tester's step, and
// a later entry of that step that commits for another agent after the route read the claim and
// before it launched it moves the step from under the request: the spawn is refused 409, launches
// nothing and gives the operator's task to no one, and the claim it had just created is released
// and stays queued, running nothing, so no tree waits on it; the refusal says so. The route reads
// the step's claim again once it holds the claim's machine (supervise.Standing), and the refusal
// is that judgment's: the record here answers no read after it, and a route that read the step
// again to word its answer would answer 500. The control is the same spawn with nothing moving: it
// launches key a's agent as the tester.
func TestAnOperatorsSpawnWhoseStepMovesUnderItLaunchesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		moves bool
	}{
		{name: "control: nothing moves the step while the spawn runs"},
		{name: "a later entry of the step names another agent before the launch", moves: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
				t.Fatalf("spawn the tree's architect = %d; body %s", recorder.Code, recorder.Body)
			}
			keyed, err := claim.NewToken(testProject, "LEGION-209", claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			keyedTester(t, h, keyed)
			var later claim.Token
			if tc.moves {
				h.supervisor.beforeCreate = func() { later = movesTheTesterStep(t, h) }
				h.handler = NewServer("127.0.0.1", 8437, Options{
					Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
					Log:  slog.New(slog.NewTextHandler(h.serverLog, nil)),
					Pool: h.store.Pool(), Record: runsReadTwice{Store: record.NewStore(), reads: new(int)}, Releaser: h.runtime, Trees: h.store,
				}).Handler
			}
			spawns := len(h.runtime.CallsOf("Spawn"))

			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims",
				SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleTester, Prompt: "Reply ready and wait.", Task: "Test it."})
			launched := h.runtime.CallsOf("Spawn")[spawns:]
			if !tc.moves {
				if recorder.Code != http.StatusCreated || len(launched) != 1 || launched[0].Spec.Claim != keyed || launched[0].Spec.Role != claim.RoleTester {
					t.Fatalf("the spawn = %d launching %+v; body %s; want key a's agent %s launched as the tester", recorder.Code, launched, recorder.Body, keyed)
				}
				return
			}
			if recorder.Code != http.StatusConflict {
				t.Fatalf("the spawn = %d; body %s; want 409 on the machine's refusal alone: the step moved to %s", recorder.Code, recorder.Body, later)
			}
			if want := "It released the claim it stored, which stays queued."; !strings.Contains(recorder.Body.String(), want) {
				t.Errorf("the refusal %s does not say %q", recorder.Body, want)
			}
			if len(launched) != 0 || len(h.runtime.CallsOf("Resume")) != 0 {
				t.Fatalf("the spawn launched %+v and resumed %+v, want nothing: the step it was for moved to %s", launched, h.runtime.CallsOf("Resume"), later)
			}
			if m, ok := h.supervisor.Machine(keyed); ok && (m.Claim().State != supervise.StateQueued || m.Claim().Pending != nil) {
				t.Fatalf("the claim the spawn created is %s holding %+v, want it queued holding no task", m.Claim().State, m.Claim().Pending)
			}
		})
	}
}

// afterCreatingClaim lets another request use the machine after Create stores it but before
// the creating request can ask it to launch.
type afterCreatingClaim struct {
	*testSupervisor
	hook func()
}

func (s afterCreatingClaim) Create(ctx context.Context, c supervise.Claim, prompt string) (*supervise.Machine, bool, error) {
	m, created, err := s.testSupervisor.Create(ctx, c, prompt)
	if err == nil && created {
		s.hook()
	}
	return m, created, err
}

func TestARefusedSpawnDoesNotRetireTheClaimAnotherSpawnLaunched(t *testing.T) {
	h := newHarness(t)
	const route = "/legion/v1/operator/claims"
	if got := h.operator(http.MethodPost, route, spawnBody()); got.Code != http.StatusCreated {
		t.Fatalf("spawn the tree's architect = %d %s, want 201", got.Code, got.Body)
	}
	body := SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleTester, Prompt: "Reply ready and wait."}
	token := freshSessionToken(t, body.Issue, body.Role)
	keyedTester(t, h, token)
	sup := afterCreatingClaim{testSupervisor: h.supervisor, hook: func() {
		if got := h.operator(http.MethodPost, route, body); got.Code != http.StatusOK {
			t.Fatalf("spawn the claim the first request stored = %d %s, want 200", got.Code, got.Body)
		}
		movesTheTesterStep(t, h)
	}}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: sup, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
	}).Handler
	first := body
	first.Task = "This task must not be sent."

	got := h.operator(http.MethodPost, route, first)

	if got.Code != http.StatusConflict {
		t.Fatalf("the creating spawn = %d %s after the step moved, want 409", got.Code, got.Body)
	}
	if c := h.stored(token); c.State != supervise.StateLaunching || c.Locator == nil || c.Pending != nil {
		t.Fatalf("the claim is %s with locator %+v and task %+v, want the other spawn's launch with no task", c.State, c.Locator, c.Pending)
	}
	if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 2 || spawns[1].Spec.Claim != token {
		t.Fatalf("spawns = %+v, want the architect's and the second request's only", spawns)
	}
}

// A completion from a claim that does not work its role's step is refused before the route reads
// GitHub (intake.StepWorkerFence). The implementer's run of LEGION-208 names `…-planner`.
// The implementer's own claim, of an earlier plan version, completes while its branch has an open
// pull request the daemon has not recorded: the
// completion is refused HANDOFF_NOT_THE_STEPS_WORKER, GitHub is asked nothing and no pull request
// is recorded. Refused by the workflow alone, after the route's read of GitHub, the completion
// would leave that pull request recorded behind an answer that it changed nothing.
func TestACompletionFromAClaimThatDoesNotWorkItsStepRecordsNoPullRequest(t *testing.T) {
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	worker, err := claim.NewToken(testProject, "LEGION-208", claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	runsStep(t, h, "LEGION-208", "a", []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 1, worker, 2)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.writeHandoff("implement", 2)

	recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: written, HandoffVersion: 2})

	if _, _, pr := handoffRecord(t, h, "LEGION-208"); pr != nil || len(github.serves()) != 0 {
		t.Fatalf("the refused completion recorded the pull request %+v and asked GitHub for %v, want neither: %s works the implementer's step",
			pr, github.serves(), worker)
	}
	refused(t, recorder, http.StatusConflict, "HANDOFF_NOT_THE_STEPS_WORKER")
}

// A completion from a numbered agent of a role whose phases row names no claim is refused before
// the route reads GitHub (intake.StepWorkerFence). The implementer's run of LEGION-208 names the
// role's own claim, while its phases row has Claim "". The numbered agent `…-implementer-2`
// completes while the branch has an open pull request the daemon has not recorded: the completion
// is refused HANDOFF_NOT_THE_STEPS_WORKER, GitHub is asked nothing and no pull request is recorded.
// A route that read the row's raw Claim would find no worker and record the pull request.
func TestACompletionFromANumberedAgentOfAStepWithNoClaimRecordsNoPullRequest(t *testing.T) {
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	numbered, err := claim.AgentToken(testProject, "LEGION-208", claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatal(err)
	}
	second := liveClaimOnRole(t, h, "LEGION-208", numbered, claim.RoleImplementer)
	written := second.writeHandoff("implement", 2)
	run := seedEntryRun(t, h, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 2})
	row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer}
	if _, stored, _ := handoffRecord(t, h, "LEGION-208"); stored != nil {
		row = *stored
	}
	row.Claim, row.StepTask, row.StepPlace = "", run.Ref.Task().String(), run.Ref.Position()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, row)
	}); err != nil {
		t.Fatalf("seed the implementer's step of LEGION-208 with no claim: %v", err)
	}

	recorder := h.complete(HandoffCompleteRequest{GrantID: second.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: written, HandoffVersion: 2})

	if _, _, pr := handoffRecord(t, h, "LEGION-208"); pr != nil || len(github.serves()) != 0 {
		t.Fatalf("the refused completion recorded the pull request %+v and asked GitHub for %v, want neither: the role's own claim works the implementer's step, not %s",
			pr, github.serves(), numbered)
	}
	refused(t, recorder, http.StatusConflict, "HANDOFF_NOT_THE_STEPS_WORKER")
}
