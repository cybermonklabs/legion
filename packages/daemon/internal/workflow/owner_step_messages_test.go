package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner at its own acceptance that a step follows is that step's worker, so a merge forward
// asked while it works there holds it and tells it of the landing, addressed by the step's role, as
// a fresh worker of that step is told: the role whose step's run the owner's claim works, and not
// the architect, the role of the place the owner works. On `implementer acceptance:owner tester` in
// accepting, GitHub's read of the conflicting head asks the fresh implementer (path A,
// conflictsAtTheStep) and holds the owner; the landing tells the owner, by the step's role, that
// the merge landed.
//
// The control: on `implementer acceptance tester` the fresh agent of acceptance is held and told,
// under its own claim.
func TestTheOwnerAtItsOwnStepIsHeldAndToldTheMergeLanded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		owner bool
	}{
		{name: "acceptance:owner", steps: []string{"implementer", "acceptance:owner", "tester"}, owner: true},
		{name: "control: a fresh acceptance", steps: []string{"implementer", "acceptance", "tester"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			pr := recordedPR(t, pool, root.Key)
			pr.Base = "main"
			seedPR(t, pool, pr)
			seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(2))
			owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
			// worker is the claim the case's worker works under: the owner's, or the fresh acceptance's own.
			worker := claim.Token(treeRoleToken(t, root.Key, claim.RoleAcceptance))
			if tc.owner {
				worker = owner
			}

			conflictsAtTheStep(t, pool, engine, root.Key)
			asked := mergeForwardMessages(t, pool)
			if got, want := sentOf(t, asked), []sent{{step: record.MergeForwardAsk, role: claim.RoleImplementer, claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))},
				{step: record.MergeForwardHold, role: claim.RoleAcceptance, claim: worker}}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the merge forward queued %+v, want %+v, the hold under the owner's claim: %t", got, want, tc.owner)
			}

			landsForward(t, pool, engine, root.Key)
			landed := mergeForwardMessages(t, pool)[len(asked):]
			if got, want := sentOf(t, landed), []sent{{step: record.MergeForwardLanded, role: claim.RoleAcceptance, claim: worker}}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the landing queued %+v, want %+v, under the owner's claim: %t", got, want, tc.owner)
			}
		})
	}
}

// askedOfChild is LEGION-209, a child of the live tree LEGION-208, at the reviewer's step of
// `implementer:owner reviewer`, the run of step 1 ended under agent (the claim the ask reaches:
// record.MergeForward.Agent, with the implementer's phases row naming it) and the reviewer's step
// open under the reviewer's own claim, its pull request #43 open at head-43, and the merge forward
// asked of agent in reviewing through path R's first half (reviewedAtTheConflict): the reviewer's
// report at the conflicting head with no decision, and GitHub's read after it.
func askedOfChild(t *testing.T, engine *Engine, agent claim.Token) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "LEGION-209", Parent: new("LEGION-208"), Phase: phase.Reviewing, Generation: 4,
		Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	seedStepsAt(t, pool, "LEGION-209", 4, 2, nil, "implementer:owner", "reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: agent, StepTask: "a", StepPlace: 1, Entry: 1})
	seedRun(t, pool, "LEGION-209", 4, "a", 1, agent, false)
	seedRun(t, pool, "LEGION-209", 4, "a", 2, claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleReviewer)), true)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-43", Failing: []string{}})
	reviewedAtTheConflict(t, pool, engine, "LEGION-209", 2)
	return pool
}

// A child set back to todo while it runs is re-entered at its next generation (ReenterChild),
// which clears the merge forward of its pull request with the run (Engine.ClearGeneration). That
// ends a merge forward asked of the owner while the child's architect still runs, so it writes the
// owner's slot back to its own App: one supervise slot_credential of the child's own architect.
//
// The control: the ask of a fresh implementer leaves the owner's slot alone.
func TestAChildSetBackToTodoGivesItsOwnersSlotItsOwnAppBack(t *testing.T) {
	t.Parallel()
	owner := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
	for _, tc := range []struct {
		name   string
		agent  claim.Token
		queued int
	}{
		{name: "an ask of the owner", agent: owner, queued: 1},
		{name: "control: an ask of a fresh implementer", agent: claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleImplementer))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := returnEngine()
			pool := askedOfChild(t, engine, tc.agent)
			personsTodoOnChild(t, pool, engine, "LEGION-209", "LEGION-208")
			if pr := recordedPR(t, pool, "LEGION-209"); pr.MergeForward != nil {
				t.Fatalf("the re-entry left the merge forward %+v, want it cleared with the run: this case proves nothing", pr.MergeForward)
			}
			rows := superviseRowsOf(t, pool, "LEGION-209", "slot_credential")
			if len(rows) != tc.queued {
				t.Fatalf("the re-entry queued the slot_credential rows %+v, want %d", rows, tc.queued)
			}
			for _, row := range rows {
				if row.Claim != owner || row.Role != claim.RoleArchitect || row.Tree != "LEGION-208" {
					t.Fatalf("the slot_credential row %+v, want one of the owner %s, the architect, in the tree LEGION-208", row, owner)
				}
			}
		})
	}
}
