package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The stop of a task holds its issue and leaves the role of the step it stopped stopped until the
// task starts again (workflow.StoppedStepRole), whether its architect stopped it (stop_task) or a
// boot did, for a role the deployment no longer defines (stopLostRoles). A claim of that role the
// project release stopped is left to the task's restart (workflow.LeftToTaskRestart): the
// release's line and the dry run's say that the next boot does not start it (bootLeaves), and a
// role message for it waits for no boot's start, so it meets the rule for a role nobody holds:
// published once, refused, and finished undelivered. The implementer, whose step the stop did not
// stop, is still the next boot's to start.
func TestTheReleaseLeavesAClaimOnAStoppedTasksStepToTheTasksRestartAndNoDeliveryWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// role works step 2 of task a, `implementer <role>`, where the issue stands at at.
		role claim.Role
		at   phase.Phase
		// stops is the fact that stops task a, applied by an engine whose deployment is Legion's own.
		stops func(issue record.Issue, architect claim.Token) intake.Fact
	}{
		{name: "a task its architect stopped", role: claim.RoleTester, at: phase.Testing,
			stops: func(issue record.Issue, architect claim.Token) intake.Fact {
				return intake.TaskStopped{Issue: issue.Key, Task: "a", By: architect, Generation: issue.Generation}
			}},
		{name: "a task the boot stopped for a role the deployment lost", role: "checker", at: phase.Step,
			stops: func(record.Issue, claim.Token) intake.Fact { return intake.DaemonBooted{Boot: 1} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			left, started := stoppedByRelease(t, tc.role), stoppedByRelease(t, claim.RoleImplementer)
			rig := newReleaseDeliveryRig(t, left, started)
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: tc.at, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: architect, GivenAt: rig.clock.Now()}
				task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
					State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
				steps := []record.PlanStep{
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
					{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: string(tc.role), Type: "testing"},
				}
				for _, put := range []error{
					rig.records.PutIssue(ctx, tx, issue),
					rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()}),
					rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps),
				} {
					if put != nil {
						return put
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed %s at step 2 of task a: %v", issue.Key, err)
			}
			openTree(t, rig.pool, "LEGION", issue.Tree)
			engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
			if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", tc.stops(issue, architect), engine); err != nil || result.Refusal != nil {
				t.Fatalf("the stop of task a = %+v, %v; want it taken", result.Refusal, err)
			}
			var held *record.Issue
			var stopped claim.Role
			if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
					return err
				}
				stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held)
				return err
			}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || stopped != tc.role {
				t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held for its stopped task, whose step is the %s's",
					issue.Key, held, stopped, err, tc.role)
			}
			// The stop queued its notice and the stop of its step (step_stop). claimToStop refuses
			// only a failed or retired claim, so that step_stop would reach the suspended claim, and
			// the daemon's suspension would take the release's over. The test deletes those rows to
			// keep the claim as the release left it.
			if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
				t.Fatalf("deliver the stop's rows: %v", err)
			}

			var stop []store.ProjectReleaseClaim
			for _, c := range []supervise.Claim{left, started} {
				rig.supervise(t, c)
				stop = append(stop, store.ProjectReleaseClaim{Token: c.Token, Tree: c.Tree, Issue: c.Issue, Role: c.Role, Session: c.Session,
					State: supervise.StateWorking})
			}
			saysEach := func(t *testing.T, lines []api.ReleasedClaim) {
				t.Helper()
				if len(lines) != len(stop) {
					t.Fatalf("the claim lines are %+v, want one for each of the %d claims stopped", lines, len(stop))
				}
				for _, line := range lines {
					if starts := line.Token == started.Token; line.Ended != api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) || line.BootStarts != starts {
						t.Errorf("the line of the %s is %+v, want it ended project_release, which the next boot starts: %t", line.Role, line, starts)
					}
				}
			}
			t.Run("the dry run", func(t *testing.T) {
				r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}}, rig.sup,
					&releasePods{})
				r.bootLeaves = rig.runner.bootLeaves
				view, dry, err := r.Start(ctx, time.Second, true)
				if err != nil || dry || !view.DryRun {
					t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
				}
				saysEach(t, view.Result.Claims)
			})
			t.Run("the release", func(t *testing.T) {
				released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
				saysEach(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
			})

			rig.publisher.setAbsent(notify.RoleTopicPrefix + string(left.Token))
			rig.enqueue(t, record.RoleMessage{Role: string(left.Token), Body: "CI settled at the head"})
			rig.endsUndelivered(t, "for a claim left to its stopped task's restart", 0, 0)
		})
	}
}

// A task stopped at the architect's acceptance stands at no role's step: the architect is the
// owner itself and runs no process of Legion's for that step (workflow.StoppedStepRole), so the
// stop leaves no claim to the task's restart. The architect's claim the project release stopped on
// such an issue is the boot's to start as any other claim is: the release's line and the dry run's
// say that the next boot starts it (bootLeaves), the boot writes its start (startReleaseStopped),
// and a role message for it waits while that start brings the architect back, and reaches it once
// the architect's session holds its role again.
func TestProjectReleaseBootStartsTheArchitectOfATaskStoppedAtItsAcceptance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	architect := stoppedByRelease(t, claim.RoleArchitect)
	rig := newReleaseDeliveryRig(t, architect)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Accepting, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect.Token, GivenAt: rig.clock.Now()}
		task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
		steps := []record.PlanStep{
			{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
			{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: "acceptance", AgentKey: "owner", Type: "review"},
		}
		for _, put := range []error{
			rig.records.PutIssue(ctx, tx, issue),
			rig.records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: rig.clock.Now()}),
			rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed %s at the acceptance of task a: %v", issue.Key, err)
	}
	openTree(t, rig.pool, "LEGION", issue.Tree)
	engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	stop := intake.TaskStopped{Issue: issue.Key, Task: "a", By: architect.Token, Generation: issue.Generation}
	if result, err := intake.ApplyFact(ctx, rig.pool, "test", "stop", stop, engine); err != nil || result.Refusal != nil {
		t.Fatalf("the stop of task a = %+v, %v; want it taken", result.Refusal, err)
	}
	var held *record.Issue
	var stopped claim.Role
	if err := store.TransactWith(ctx, rig.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if held, err = rig.records.Issue(ctx, tx, issue.Key); err != nil || held == nil {
			return err
		}
		stopped, err = workflow.StoppedStepRole(ctx, rig.records, tx, *held)
		return err
	}); err != nil || held == nil || !record.HeldFor(*held, record.HoldTaskStopped) || held.Hold.From != phase.Accepting || stopped != "" {
		t.Fatalf("the premise: %s after the stop is %+v with its stopped step's role %q, %v; want it held from accepting for its stopped task, at no role's step",
			issue.Key, held, stopped, err)
	}
	// The rows the stop queued are not this test's: the outbox below runs the boot's start and the
	// role message alone.
	if _, err := rig.pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("deliver the stop's rows: %v", err)
	}

	machine := rig.supervise(t, architect)
	stopSet := []store.ProjectReleaseClaim{{Token: architect.Token, Tree: architect.Tree, Issue: architect.Issue, Role: architect.Role,
		Session: architect.Session, State: supervise.StateWorking}}
	startsIt := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != 1 || lines[0].Token != architect.Token || lines[0].Ended != api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) || !lines[0].BootStarts {
			t.Errorf("the claim lines are %+v, want the architect's alone, ended project_release, which the next boot starts", lines)
		}
	}
	t.Run("the dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stopSet}}, rig.sup,
			&releasePods{})
		r.bootLeaves = rig.runner.bootLeaves
		view, dry, err := r.Start(ctx, time.Second, true)
		if err != nil || dry || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, dry, err)
		}
		startsIt(t, view.Result.Claims)
	})
	t.Run("the release", func(t *testing.T) {
		released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stopSet}
		startsIt(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
	})

	// The boot reads the claim as the release left it in the store.
	if err := rig.st.PutClaim(ctx, architect); err != nil {
		t.Fatalf("store the architect's claim as the release left it: %v", err)
	}
	if result, err := intake.ApplyFact(ctx, rig.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("the boot = %+v, %v; want it taken", result.Refusal, err)
	}
	rows, err := rig.pool.Query(ctx, `select payload from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue.Key)
	if err != nil {
		t.Fatalf("list the boot's starts: %v", err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the boot's starts: %v", err)
	}
	var starts []record.SuperviseRequest
	for _, payload := range payloads {
		var start record.SuperviseRequest
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode a start %s: %v", payload, err)
		}
		if of, err := start.ClaimOf("legion", issue.Key); err == nil && of == architect.Token {
			starts = append(starts, start)
		}
	}
	if len(starts) != 1 || !starts[0].RuleResume {
		t.Fatalf("the boot's starts of the architect = %+v, want one, resumed by rule: no stopped task leaves the architect to its restart", starts)
	}

	topic := notify.RoleTopicPrefix + string(architect.Token)
	rig.publisher.setAbsent(topic)
	rig.enqueue(t, record.RoleMessage{Role: string(architect.Token), Body: "CI settled at the head"})
	rig.sup.deps.Conns.(*fake.Conns).Register(architect.Token, fake.NewConn())
	rig.waits(t, "while the boot's start brings the architect back")
	if got := machine.Claim(); got.State != supervise.StateLaunching {
		t.Fatalf("after the boot's start the architect is %s by %q, want it launching", got.State, got.SuspendedBy)
	}
	rig.register(t, machine, architect)
	rig.ready(t, machine, architect)
	rig.publisher.setAbsent()
	rig.run(t)
	if attempts, delivered := rig.publisher.snapshot(); attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic {
		t.Fatalf("once the architect is back: %d publish attempts delivered %+v, want the one publish to %s", attempts, delivered, topic)
	}
	if left := outboxRows(t, rig.pool); left != 0 {
		t.Fatalf("once the architect is back: outbox rows left = %d, want the row finished", left)
	}
}
