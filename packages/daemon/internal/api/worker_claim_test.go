package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// runsStep gives issue, at generation 1, a plan of one task whose steps are line, the task running
// at the step place, and starts the run of that step under token as the daemon's start writes it
// (workflow's startStep), raising entry (0 for none): so the record names token the claim of the
// open run of the role the plan names at place (record.Run.Role, which OpenRunOfRole reads).
func runsStep(t *testing.T, h *harness, issue, task string, line []claim.Role, place int, token claim.Token, entry int64) {
	t.Helper()
	types := map[claim.Role]plan.Type{claim.RolePlanner: plan.TypePlanning, claim.RoleImplementer: plan.TypeImplementation,
		claim.RoleTester: plan.TypeTesting, claim.RoleReviewer: plan.TypeReview}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: token, GivenAt: at}
		planned := record.PlanTask{Issue: issue, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Build the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}
		steps := make([]record.PlanStep, len(line))
		for i, role := range line {
			steps[i] = record.PlanStep{Issue: issue, Generation: 1, Task: task, Position: i + 1, Role: string(role), Type: types[role]}
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{planned}, steps); err != nil {
			return err
		}
		stepPlace := planned.Place.StepPlace(task)
		_, err := records.StartRun(ctx, tx, issue, stepPlace, record.RunStart{Claim: token, Generation: 1, StartedAt: at,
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
	runsStep(t, h, "ACME-7", "default", []claim.Role{claim.RolePlanner, claim.RoleImplementer}, 2, acmeImplementer, 0)
	h.recordIssue(record.Issue{Key: "ACME-7", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "ACME-7",
		Project: "ACME", Title: "ACME-7", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: "ACME-7", Role: claim.RoleImplementer, Claim: acmeImplementer,
			StepTask: "default", StepPlace: 2})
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
