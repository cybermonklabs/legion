package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// childStandsAt is LEGION-209, a child of the tree root LEGION-208, standing in at at step place
// of the plan whose steps are words, with each role's type in types stored for it (seedStepsAt),
// each step's phases row naming the claim rows gives its place, and pull request #43 open at
// head-43. Its current place has a stored run: under the child's own architect claim where its
// plan gives the step to the owner, and otherwise under the claim rows names at that place. The
// phases rows are written apart from that run, so a row can name another claim than the run's.
func childStandsAt(t *testing.T, at phase.Phase, place int, types map[string]string, words []string, rows []claim.Token) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: new("LEGION-208"), Phase: phase.Admitted, Generation: 4, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	seedStepsAt(t, pool, "LEGION-209", 4, place, types, words...)
	for i, role := range standingSteps(words) {
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: role, Claim: rows[i], StepTask: "a", StepPlace: i + 1})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		stored, err := records.Plan(ctx, tx, "LEGION-209", 4)
		if err != nil {
			return err
		}
		task, ok := stored.TaskOf("a")
		if !ok {
			t.Fatal("the plan of LEGION-209 holds no task a")
		}
		step := stored.Steps["a"][place-1]
		worker := rows[place-1]
		if step.PlanAgent().Owner() {
			worker = subArchitect(t, "LEGION-209")
		}
		if _, err := records.AssignTaskBranch(ctx, tx, "LEGION-209", 4, "a"); err != nil {
			return err
		}
		id := task.ID
		_, err = records.StartRun(ctx, tx, id, record.ReportedPlace(place), record.RunStart{Claim: worker, Entry: record.RunEntry{Entry: 1, Task: "work the current step"}, Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: StepID("LEGION-209", 4, ref.Place(), ref.Starts()), Task: "a", Kind: record.PlaceStep, Step: place, Role: step.Role, Type: string(step.Type), Agent: string(worker), Generation: 4}
		}})
		return err
	})
	if got := issueAt(t, pool, "LEGION-209"); got != at {
		t.Fatalf("child stands at %s, want %s", got, at)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-43", Failing: []string{}})
	return pool
}

// A hook's prompt to a role the deployment defines reaches the worker on that role's step: at a
// step the owner works (`critic:owner`), the owner's own claim (record.OwnerClaim), whatever the
// role's phases row names. The run's start names the owner, so the first case seeds a phase row
// naming the architect above, which does not do the step, to hold the prompt to the run's claim
// rather than to that row. LEGION-209, a child back at the critic's step of `implementer
// critic:owner acceptance` from its acceptance, whose critic row names LEGION-208's architect:
// the firing of a hook that names the critic prompts LEGION-209's own architect.
//
// The controls: the same child whose critic row names its own architect, which the prompt reaches
// too, so the first case fails only where the prompt follows the row to the architect above; and
// the child at the step of a fresh critic (`implementer critic acceptance`), whose run
// names an agent of its own, which the prompt reaches.
func TestAHookPromptToADeploymentRoleAtTheOwnersStepReachesTheOwnerWhateverItsRowNames(t *testing.T) {
	t.Parallel()
	owner := subArchitect(t, "LEGION-209")
	above := architectOf(t)
	implementer := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleImplementer))
	acceptance := claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleAcceptance))
	fresh := agentClaim(t, "LEGION-209", "critic-2")
	const critic claim.Role = "critic"
	for _, tc := range []struct {
		name      string
		words     []string
		row, want claim.Token
	}{
		{"stale row names ancestor", []string{"implementer", "critic:owner", "acceptance"}, above, owner},
		{"control: row names owner", []string{"implementer", "critic:owner", "acceptance"}, owner, owner},
		{"control: fresh critic's kept claim", []string{"implementer", "critic", "acceptance"}, fresh, fresh},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := childStandsAt(t, phase.Step, 2, map[string]string{"critic": "review"}, tc.words, []claim.Token{implementer, tc.row, acceptance})
			engine := returnEngine()
			hook := Hook{Name: "critic-loop", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{critic}, Prompt: "Say what the round missed."}
			onStored(t, pool, engine, "LEGION-209", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				s, err := firstScope(ctx, tx, engine, issue)
				if err != nil {
					return err
				}
				return engine.fireHook(ctx, tx, s, hook, phase.Accepting, phase.Step, 1, map[string]int{phase.Pair(phase.Accepting, phase.Step): 1}, nil)
			})
			if prompts := hookPrompts(t, pool); len(prompts) != 1 || prompts[0].Role != critic || prompts[0].Claim != tc.want {
				t.Fatalf("hook prompts = %+v, want critic on %s", prompts, tc.want)
			}
		})
	}
}
