package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// stepChecker is a role the deployment defines: no phase of Legion's is its, so a step of it runs
// as the phase step, and the plan rows name it as the role of the issue's running step
// (record.Issue.Running).
const stepChecker claim.Role = "checker"

// seedCheckerStep writes key's plan `implementer checker` at generation, of the type
// implementation and testing, with its task waiting. The issue's seed (seedIssueAt) then
// places it at checker's step 2 and opens that step's run.
func seedCheckerStep(t *testing.T, pool *store.Pool, records record.Store, key string, generation uint64) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: generation, Task: "a", Position: 2, Role: string(stepChecker), Type: "testing"},
		}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the checker's step of %s: %v", key, err)
	}
}

// openBackstops is the roles whose backstop of key is armed and has not fired, in role order.
func openBackstops(t *testing.T, pool *store.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select role from pod_wake_backstops where issue = $1 and not fired order by role`, key)
	if err != nil {
		t.Fatalf("read the backstops of %s: %v", key, err)
	}
	armed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the backstops of %s: %v", key, err)
	}
	return armed
}

// The release of an issue's pod arms the backstop of the worker of the issue's open phase, and at
// step that worker is the role of the running step, read with the issue (workflow.OpenWorkers):
// the released checker of an issue at step 2 of `implementer checker` gets the backstop, and the
// released implementer of the step before it gets none. The checker's claim must serve the
// issue's current run, as a phase worker's must: one serving an earlier run gets none. The issue
// is read as the release's teardown reads it before it arms (outbox.issue), so its running role
// comes from its plan rows.
func TestTheReleaseOfAPodAtStepArmsTheDeploymentRolesBackstop(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, c := range []struct {
		name    string
		serving uint64
		want    []string
	}{
		{"a checker serving the current run", 2, []string{string(stepChecker)}},
		{"a checker serving an earlier run", 1, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedCheckerStep(t, pool, records, key, 2)
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "root", Phase: phase.Step, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			st := outboxTreeStore(t, pool, key)
			for _, released := range []struct {
				role    claim.Role
				serving uint64
			}{{claim.RoleImplementer, 2}, {stepChecker, c.serving}} {
				if err := st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, key, released.role), Project: "legion", Tree: key,
					Issue: key, Role: released.role, TreeEpoch: 1, Generation: 2, ServingGeneration: released.serving,
					State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
					Session: "ses-" + string(released.role), SessionFile: "/tmp/" + string(released.role) + ".jsonl",
					PluginContract: api.DaemonAPIVersion()}); err != nil {
					t.Fatalf("seed the released %s: %v", released.role, err)
				}
			}
			runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", trees: st,
				backstop: time.Hour, log: quietLogger(), now: time.Now}

			issue, err := runner.issue(ctx, key)
			if err != nil {
				t.Fatalf("read %s as the teardown does: %v", key, err)
			}
			if err := runner.armBackstops(ctx, issue); err != nil {
				t.Fatalf("arm the backstops of %s's release: %v", key, err)
			}
			if armed := openBackstops(t, pool, key); !slices.Equal(armed, c.want) {
				t.Fatalf("the release of %s's pod armed the backstops of %v, want %v", key, armed, c.want)
			}
		})
	}
}

// The release of an issue's pod at the owner's own step arms the owner's backstop: the owner does
// that step as a worker of its role would, and may wait on something no CI settlement reports, a
// deploy say, so the backstop is what brings it back. On `implementer:owner tester` at step 1 the
// released owner (record.OwnerClaim), matched by its token whatever run its claim served last,
// gets the backstop, and the released implementer, which works no step there, gets none. The
// owner's acceptance holds too: at `implementer acceptance:owner` at step 2 the release arms the
// owner's backstop, and the released implementer gets none, since the general rule arms the owner
// at every place of its own (workflow.BackstopTarget, record.Issue.OwnersPlace). The plan is
// written with its task waiting, and the issue's seed (seedIssueAt) places it at the step of the
// phase it stands in, as the test above seeds the checker's step.
//
// The control of the step is the release that armed the worker of the open phase alone, none at
// the owner's place; the control of the acceptance is the release that armed the owner at a step
// or a retro of its own and never at its acceptance.
func TestTheReleaseOfAPodAtTheOwnersStepArmsTheOwnersBackstop(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		second record.PlanStep
		at     int
		stands phase.Phase
	}{
		{"the owner's implementer step", record.PlanStep{Role: "tester", Type: "testing"}, 1, phase.Implementing},
		{"the owner's acceptance", record.PlanStep{Role: "acceptance", AgentKey: "owner", Type: "review"}, 2, phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			first := record.PlanStep{Role: "implementer", Type: "implementation"}
			if tc.at == 1 {
				first.AgentKey = "owner"
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				v := record.PlanVersion{Issue: key, Generation: 2, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
				task := record.PlanTask{Issue: key, Generation: 2, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
				var placed []record.PlanStep
				for i, step := range []record.PlanStep{first, tc.second} {
					step.Issue, step.Generation, step.Task, step.Position = key, 2, "a", i+1
					placed = append(placed, step)
				}
				return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, placed))
			}); err != nil {
				t.Fatalf("seed the plan of %s: %v", key, err)
			}
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "root", Phase: tc.stands, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			st := outboxTreeStore(t, pool, key)
			for _, released := range []struct {
				role    claim.Role
				serving uint64
			}{{claim.RoleImplementer, 2}, {claim.RoleArchitect, 0}} {
				if err := st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, key, released.role), Project: "legion", Tree: key,
					Issue: key, Role: released.role, TreeEpoch: 1, Generation: 2, ServingGeneration: released.serving,
					State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
					Session: "ses-" + string(released.role), SessionFile: "/tmp/" + string(released.role) + ".jsonl",
					PluginContract: api.DaemonAPIVersion()}); err != nil {
					t.Fatalf("seed the released %s: %v", released.role, err)
				}
			}
			runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", trees: st,
				backstop: time.Hour, log: quietLogger(), now: time.Now}

			issue, err := runner.issue(ctx, key)
			if err != nil {
				t.Fatalf("read %s as the teardown does: %v", key, err)
			}
			if err := runner.armBackstops(ctx, issue); err != nil {
				t.Fatalf("arm the backstops of %s's release: %v", key, err)
			}
			if armed, want := openBackstops(t, pool, key), []string{string(claim.RoleArchitect)}; !slices.Equal(armed, want) {
				t.Fatalf("the release of %s's pod at %s armed the backstops of %v, want %v", key, tc.name, armed, want)
			}
		})
	}
}

// A pause's stop arms the backstop of the worker of the issue's open phase, and at step that
// worker is the role of the running step, read with the issue (workflow.OpenWorkers), which the
// phase alone does not name. With the task of `implementer checker` at the checker's step 2, the
// stopped checker gets the backstop and the stopped implementer gets none. With the task of
// `implementer checker linter` at the linter's step 3 (e-step 5a's plan, seedStepStartPlan), the
// linter gets it, and neither the implementer nor the checker does.
func TestAPauseStopAtStepArmsTheBackstopOfTheRoleOfTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   int
		role claim.Role
	}{
		{"implementer checker at step 2", 2, stepChecker},
		{"implementer checker linter at step 3", 3, stepStartLinter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseRig(t)
			records := record.NewStore()
			issue := podIssueRecord()
			issue.Phase, issue.Generation = phase.Step, 2
			if tc.at == 2 {
				seedCheckerStep(t, r.pool, records, pauseIssue, 2)
			} else {
				seedStepStartPlan(t, r.pool, records, pauseIssue, 2)
			}
			putOutboxIssue(t, r.pool, records, issue)
			if tc.at == 3 {
				if err := moveStepStartTask(t, context.Background(), r.pool, records, issue, record.TaskPlace{Kind: record.PlaceStep, Position: 3}, stepStartLinter); err != nil {
					t.Fatalf("move task to step 3: %v", err)
				}
			}
			var stopped []supervise.Claim
			for _, role := range []claim.Role{claim.RoleImplementer, stepChecker, stepStartLinter} {
				c := r.claim(role, supervise.StateIdle)
				c.Generation, c.ServingGeneration = 2, 2
				if err := r.st.PutClaim(r.ctx, c); err != nil {
					t.Fatalf("seed the %s's claim: %v", role, err)
				}
				c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
				stopped = append(stopped, c)
			}
			held := r.pauseLegion()
			for _, c := range stopped {
				r.mustStop(c, supervise.PauseStop{Pause: held.ID})
			}
			if armed, want := openBackstops(t, r.pool, pauseIssue), []string{string(tc.role)}; !slices.Equal(armed, want) {
				t.Fatalf("the pause's stops of %s (%s) armed %v, want %v", pauseIssue, tc.name, armed, want)
			}
		})
	}
}
