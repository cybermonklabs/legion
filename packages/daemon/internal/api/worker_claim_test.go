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

// keyedTester records LEGION-209, a child of LEGION-208 testing, its plan `implementer:a tester:a
// reviewer` with task a running at its tester's step, and its tester row as that step leaves it:
// it names key a's claim, `…-implementer`, and runs step 2 of task a. The worker of the tester's
// step is read from that step's own row (record.RoleStepsClaim over the running steps), so the
// plan is what makes the row the step's. Where beside is true, the plan holds a task b too,
// `implementer tester reviewer`, standing at its reviewer's step, and the tester's row of b's
// tester's step, which started after a's and so stands on a higher entry, 3, names the tester's own
// claim, `…-tester`, on which b's tester, the role's second agent, which has no name, ran.
func keyedTester(t *testing.T, h *harness, keyed claim.Token, beside bool) {
	t.Helper()
	ctx := context.Background()
	parent := "LEGION-208"
	h.recordIssue(record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
		Project: testProject, Title: "LEGION-209", Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "in_progress"})
	architect, err := claim.NewToken(testProject, parent, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken(testProject, "LEGION-209", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	roles := plan.BuiltinRoles()
	ids := []string{"a"}
	if beside {
		ids = append(ids, "b")
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: planDoc, Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range ids {
			tasks = append(tasks, record.PlanTask{Issue: "LEGION-209", Generation: 1, Task: id, PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting})
			for i, role := range []string{"implementer", "tester", "reviewer"} {
				steps = append(steps, record.PlanStep{Issue: "LEGION-209", Generation: 1, Task: id, Position: i + 1, Role: role, Type: roles[role].Type})
			}
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, "LEGION-209", 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: keyed,
			StepTask: "a", StepPlace: 2, Entry: 2}); err != nil {
			return err
		}
		if !beside {
			return nil
		}
		if err := records.MoveTask(ctx, tx, "LEGION-209", 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 3}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: own,
			StepTask: "b", StepPlace: 2, Entry: 3})
	}); err != nil {
		t.Fatalf("seed the plan and the tester's rows of LEGION-209: %v", err)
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
	keyedTester(t, h, keyed, false)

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

// While the tester's step of task a runs on key a's claim, `…-implementer`, an operator's spawn of
// (LEGION-209, tester) acts on that claim, though the tester's latest row is another task's: task
// b's tester's step started after a's, so its row stands on a higher entry, and it names the
// tester's own claim, `…-tester`, but b's step has ended at its reviewer's. Key a's claim is
// launching, so the spawn is refused as one of a launched claim and launches nothing.
//
// The fault it catches is the claim read from the role's latest row whatever step runs
// (record.StepClaim over record.RowNamingNoTask), under which the spawn creates and launches
// `…-tester`, the claim of b's ended step.
func TestAnOperatorsSpawnOfARoleReachesTheClaimOfItsRunningStepNotOfItsLatestRow(t *testing.T) {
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
	keyedTester(t, h, keyed, true)

	tester := worker
	tester.Role = claim.RoleTester
	wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims", tester), http.StatusConflict,
		"spawn refused: the claim is launching (the claim is already launched)")
	if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 2 {
		t.Fatalf("spawns = %d, want the architect's and key a's agent's alone", len(spawns))
	}
	own, err := claim.NewToken(testProject, "LEGION-209", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if _, supervised := h.supervisor.Machine(own); supervised {
		t.Fatalf("the spawn of the tester made the claim %s of b's ended step", own)
	}
}

// While the tester's step of `implementer:a tester:a reviewer` runs, the controller's fresh
// session of (LEGION-209, tester) names the claim that works that step, key a's `…-implementer`:
// it is launching, so the fresh session is refused naming it. A route that derived the role's own
// token would answer that it supervises no claim `…-tester`.
func TestTheControllersFreshSessionOfARoleNamesTheClaimOfItsStepsAgent(t *testing.T) {
	h := freshSessionHarness(t, &phaseRestarter{})
	keyed, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	keyedTester(t, h, keyed, false)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
		ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleTester)}, nil)

	refusedSaying(t, recorder, http.StatusConflict, claimUnsettled,
		unsettledRefusal(keyed, supervise.StateLaunching, wantFreshSessionReaches))
}

// acmeImplementer is the claim ACME's daemon runs on ACME-7, an issue of project ACME, idle in its
// own session.
const acmeImplementer claim.Token = "legion-acme-acme-7-implementer"

// otherProjectsStep records ACME-7 and its implementer row as ACME's daemon writes them on the
// database the two projects share: the row runs step 2 of task default and names ACME's claim,
// which the claims table holds idle. It returns that claim as the store holds it.
func otherProjectsStep(t *testing.T, h *harness) supervise.Claim {
	t.Helper()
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
