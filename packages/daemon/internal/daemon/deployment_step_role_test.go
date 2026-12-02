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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// stepChecker is a role the deployment defines: no phase of Legion's is its, so a step of it runs
// as the phase step, and the plan rows name it as the issue's running role (record.Issue.StepRole).
const stepChecker claim.Role = "checker"

// seedCheckerStep writes key's plan `implementer checker` at generation, of the type
// implementation and testing, its one task running at the checker's step 2, so the store reads
// key's running role as the checker.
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
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, key, generation, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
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
// step that worker is the role of the running step, read with the issue (workflow.OpenRoleOf):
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
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "root", Phase: phase.Step, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			seedCheckerStep(t, pool, records, key, 2)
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

// A pause's stop arms the backstop of the worker of the issue's open phase, and at step that
// worker is the role of the running step, read with the issue (workflow.OpenRoleOf), which the
// phase alone does not name. With the task of `implementer checker` at the checker's step 2, the
// stopped checker gets the backstop and the stopped implementer gets none. With the task of
// `implementer checker linter` at the linter's step 3 (e-step 5a's plan, seedStepStartPlan), the
// linter gets it, and neither the implementer nor the checker does.
func TestAPauseStopAtStepArmsTheBackstopOfTheRoleOfTheStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		seed  func(t *testing.T, pool *store.Pool, records record.Store)
		roles []claim.Role
		want  claim.Role
	}{
		{"the task of implementer checker at the checker's step 2", func(t *testing.T, pool *store.Pool, records record.Store) {
			seedCheckerStep(t, pool, records, pauseIssue, 2)
		}, []claim.Role{claim.RoleImplementer, stepChecker}, stepChecker},
		{"the task of implementer checker linter at the linter's step 3", func(t *testing.T, pool *store.Pool, records record.Store) {
			seedStepStartPlan(t, pool, records, 3)
		}, []claim.Role{claim.RoleImplementer, stepChecker, stepStartLinter}, stepStartLinter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseRig(t)
			records := record.NewStore()
			issue := podIssueRecord()
			issue.Phase, issue.Generation = phase.Step, 2
			putOutboxIssue(t, r.pool, records, issue)
			tc.seed(t, r.pool, records)
			stopped := make([]supervise.Claim, 0, len(tc.roles))
			for _, role := range tc.roles {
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
			if armed, want := openBackstops(t, r.pool, pauseIssue), []string{string(tc.want)}; !slices.Equal(armed, want) {
				t.Fatalf("the pause's stops of %s (%s) armed the backstops of %v, want %v, the role of the running step", pauseIssue, tc.name, armed, want)
			}
		})
	}
}

// The pod start gate puts first the worker of the issue's open phase among the starts no request
// raised (supervise.Deps.PhaseRole, workflowRuntime.phaseRole), and at step that worker is the role
// of the running step, read with the issue, which the phase alone does not name: the checker with
// the task of `implementer checker` at step 2, and the linter with the task of `implementer checker
// linter` at step 3 (e-step 5a's plan). The control is the issue at implementing, whose
// implementer the phase names.
func TestPhaseRoleAnswersTheRoleOfTheRunningStep(t *testing.T) {
	t.Parallel()
	const key = stepStartKey
	for _, tc := range []struct {
		name  string
		phase phase.Phase
		seed  func(t *testing.T, pool *store.Pool, records record.Store)
		want  claim.Role
	}{
		{"the task at the checker's step 2", phase.Step, func(t *testing.T, pool *store.Pool, records record.Store) {
			seedCheckerStep(t, pool, records, key, 2)
		}, stepChecker},
		{"the task of implementer checker linter at the linter's step 3", phase.Step, func(t *testing.T, pool *store.Pool, records record.Store) {
			seedStepStartPlan(t, pool, records, 3)
		}, stepStartLinter},
		{"the control: implementing", phase.Implementing, nil, claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: key, Title: "Workflow", Phase: tc.phase, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			if tc.seed != nil {
				tc.seed(t, pool, records)
			}
			got, err := (&workflowRuntime{pool: pool, records: records}).phaseRole(context.Background(), key)
			if err != nil {
				t.Fatalf("phaseRole: %v", err)
			}
			if got != tc.want {
				t.Fatalf("phaseRole of %s (%s) = %q, want %q, the worker of its open phase", key, tc.name, got, tc.want)
			}
		})
	}
}
