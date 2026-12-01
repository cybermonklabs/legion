package store_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// lastStepMigration is the version of 20261129221754_last_step_pull_request, the migration that
// adds the issue's stored "had a pull request when its last step passed" and the run it names.
const lastStepMigration = 20261129221754

// retroHead is the commit each retro of these tests ends on.
const retroHead = "1111111111111111111111111111111111111111"

// servedRepository serves sjawhar/legion at main, the repository every issue here is on.
type servedRepository struct{}

func (servedRepository) ResolveRepository(resolved string) (workflow.Resolution, error) {
	return workflow.Resolution{Repo: resolved, DefaultBranch: "main", GitHubRepo: resolved}, nil
}

// lastStepRig is a database migrated through lastStepMigration-1 and seeded with this release's
// record.Store writers, whose writes touch only columns that schema holds, and the engine of
// this release that runs on it once it boots (boot). Production checks are on, so a close that
// opened one would show it.
type lastStepRig struct {
	t       *testing.T
	st      *store.Store
	records record.Store
	engine  *workflow.Engine
}

func releaseBeforeLastStep(t *testing.T) *lastStepRig {
	t.Helper()
	st := store.EmptyStore(t)
	store.MigrateThrough(t, st, lastStepMigration-1)
	records := record.NewStore()
	return &lastStepRig{t: t, st: st, records: records, engine: workflow.New(records, workflow.Config{Project: "LEGION",
		Repositories: servedRepository{}, Steps: config.DesignGateRootIssues.Steps(), Clock: time.Now,
		ProductionCheckRole: claim.RoleTester, ProductionCheckBound: time.Hour}, slog.New(slog.DiscardHandler))}
}

func (r *lastStepRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

func (r *lastStepRig) write(what string, put func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), put); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

// issue records key, a root whose tree runs under the workflow, or a child of parent where parent
// is not "", standing at at, or held with hold where hold is not nil, at generation 1.
func (r *lastStepRig) issue(key, parent string, at phase.Phase, hold *record.Hold) {
	r.t.Helper()
	status := workflow.PhaseStatus(at)
	if hold != nil {
		status = workflow.PhaseStatus(hold.From)
	}
	issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "LEGION", Tree: key,
		Title: key, Phase: at, Hold: hold, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}
	if parent != "" {
		issue.Parent, issue.Tree, issue.Rank = &parent, parent, "V"
	}
	r.write("record "+key, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, issue); err != nil || parent != "" {
			return err
		}
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return err
		}
		_, err = r.records.OpenTreeLifecycle(ctx, tx, project, key, treelifecycle.AuthorityWorkflow)
		return err
	})
}

// run writes the run of key's place, task, kind and place, with its count of starts and where it
// stands ('open' or 'ended'), by plain SQL in the columns of the release before.
func (r *lastStepRig) run(key, task, kind string, place int, starts int64, run string) {
	r.t.Helper()
	r.exec(`insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
		values ($1, $2, $3, $4, $5, '', $6, now() - interval '1 hour', jsonb_build_object('generation', 1))
		on conflict (issue, task, kind, place) do update set starts = excluded.starts, run = excluded.run`, key, task, kind, place, starts, run)
}

// passedDefault is key on the default steps whose last step, step 5, the owner's acceptance, has
// passed once: its run ended, and its retro's run open.
func (r *lastStepRig) passedDefault(key string) {
	r.t.Helper()
	r.run(key, plan.DefaultTask, "step", 5, 1, "ended")
	r.run(key, plan.DefaultTask, "retro", 0, 1, "open")
}

// plan records key's plan at generation 1: one task, task, whose steps are words, standing at
// place where its running kind is kind.
func (r *lastStepRig) plan(key, task, kind string, place int, words ...string) {
	r.t.Helper()
	owner, err := record.OwnerClaim(record.Issue{Key: key, Project: "LEGION"})
	if err != nil {
		r.t.Fatal(err)
	}
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, agentKey, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task, Position: i + 1, Role: role, AgentKey: agentKey, Type: roles[role].Type})
	}
	r.write("record the plan of "+key, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Now()},
			[]record.PlanTask{{Issue: key, Generation: 1, Task: task, PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}},
			record.NameAgents(nil, nil, nil, steps))
	})
	r.exec(`update plan_tasks set state = 'running', running_kind = $3, position = $4 where issue = $1 and task = $2`, key, task, kind, place)
}

// pullRequest records key's open pull request sjawhar/legion#42.
func (r *lastStepRig) pullRequest(key string) {
	r.t.Helper()
	r.write("record the pull request of "+key, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + key,
			State: record.PullRequestOpen, HeadSHA: retroHead, Base: "main", Failing: []string{}, CheckRuns: []record.AttemptRun{}})
	})
}

// dropPullRequest removes key's pull request record, as a rename collision does.
func (r *lastStepRig) dropPullRequest(key string) {
	r.t.Helper()
	r.exec(`delete from pull_requests where issue = $1`, key)
}

// boot is this release's boot on the database: its Migrate, which answers how many migrations it
// applied.
func (r *lastStepRig) boot() int {
	r.t.Helper()
	applied, err := r.st.Migrate(context.Background())
	if err != nil {
		r.t.Fatalf("boot on this release: %v", err)
	}
	return applied
}

// wayBack runs the operator's way-back statements for the project LEGION, as the operator runs
// them with its daemon stopped (store.OwnerStepsOfAnyRoleWayBack).
func (r *lastStepRig) wayBack() {
	r.t.Helper()
	r.exec(strings.ReplaceAll(store.OwnerStepsOfAnyRoleWayBack(r.t), "<PROJECT>", "LEGION"))
}

// apply applies fact through this release's engine, as the daemon applies one, and fails unless it
// is taken.
func (r *lastStepRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	if result, err := intake.ApplyFact(context.Background(), r.st.Pool(), "api", id, fact, r.engine); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v, %v; want it taken", id, result.Refusal, err)
	}
}

// signOff is the owner's sign_off of key's acceptance, at the entry its open step stands on: the
// pass of the task's last step.
func (r *lastStepRig) signOff(key string) {
	r.t.Helper()
	var entry record.StepEntry
	r.write("read the open step of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = r.records.OpenStep(ctx, tx, key)
		return err
	})
	owner, err := record.OwnerClaim(record.Issue{Key: key, Project: "LEGION"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.apply("sign-off-"+key, intake.SignOff{Issue: key, By: owner, Generation: 1, Entry: entry})
}

// mergerMovesBack is the merger's move of key back out of merging to its retro.
func (r *lastStepRig) mergerMovesBack(key string) {
	r.t.Helper()
	r.apply("merger-moves-back-"+key, intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Retro, Reason: "the retro missed a finding"})
}

// endRetro is the implementer's completion of key's retro, the move out of it.
func (r *lastStepRig) endRetro(key string) {
	r.t.Helper()
	if at := r.phaseOf(key); at != phase.Retro {
		r.t.Fatalf("%s stands in %s before its retro's end, want retro", key, at)
	}
	r.apply("retro-"+key, intake.HandoffComplete{Issue: key, Role: claim.RoleImplementer, Generation: 1, Summary: "retro done", Commit: retroHead})
}

func (r *lastStepRig) phaseOf(key string) phase.Phase {
	r.t.Helper()
	var at string
	if err := r.st.Pool().QueryRow(context.Background(), `select phase from issues where key = $1`, key).Scan(&at); err != nil {
		r.t.Fatalf("read the phase of %s: %v", key, err)
	}
	return phase.Phase(at)
}

// mergerStarts is how many starts of the merger key's outbox holds.
func (r *lastStepRig) mergerStarts(key string) int {
	r.t.Helper()
	var starts int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'merger'`, key).Scan(&starts); err != nil {
		r.t.Fatalf("read the merger's starts of %s: %v", key, err)
	}
	return starts
}

// assertMerging fails unless key's retro's end moved it to its merge, with a merger started.
func (r *lastStepRig) assertMerging(key string) {
	r.t.Helper()
	if at := r.phaseOf(key); at != phase.Merging {
		r.t.Fatalf("%s after its retro's end stands in %s, want merging", key, at)
	}
	if r.mergerStarts(key) == 0 {
		r.t.Fatalf("%s moved to merging with no start of its merger", key)
	}
}

// assertDoneWithNoMerge fails unless key's retro's end made it done, with no merger started and no
// production check.
func (r *lastStepRig) assertDoneWithNoMerge(key string) {
	r.t.Helper()
	if at := r.phaseOf(key); at != phase.Done {
		r.t.Fatalf("%s after its retro's end stands in %s, want done", key, at)
	}
	if starts := r.mergerStarts(key); starts != 0 {
		r.t.Fatalf("%s's retro's end wrote %d starts of the merger, want none", key, starts)
	}
	var check *record.ProductionCheck
	r.write("read the production check of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = r.records.ProductionCheck(ctx, tx, key)
		return err
	})
	if check != nil {
		r.t.Fatalf("%s holds the production check %+v, want none: its task has no merge", key, check)
	}
}

// An issue whose task's last step had passed when lastStepMigration ran keeps whether it had a pull
// request record then, for the run of that step the migration read: the migration fills the value
// from the record and the current run of the last step of the issue's current task, and the move
// out of the retro reads it, whatever happens to the record after the boot. Each row seeds a
// database migrated through lastStepMigration-1 (step_starts by plain SQL, and the issue, plan,
// tree lifecycle and pull-request rows through record.Store writers, whose writes touch only
// columns that schema holds), boots this release (its Migrate), and runs the rest through this
// release's engine. An issue standing in its retro with a record moves to merging after the record
// is removed, and one with no record is done after a record is put, with no merger and no
// production check. A parent held before its retro for its children (held with From retro, as
// TestAParentMovedBackOutOfMergingIsToldTheMoveThatHeldIt holds one) with a record moves to
// merging once its child leaves and its retro ends, its record removed. An issue standing in
// merging, and one held from merging that the operator's retry releases, move back to the retro by
// their merger and to merging again at its end, their record removed. The controls are three
// mutations of the migration: one that fills nothing (the first row ends done), one that fills the
// issues in retro and held from it alone (the fourth row ends done), and one that skips the issues
// held from merging (the fifth row ends done).
func TestATaskInItsRetroAtTheUpgradeKeepsWhetherItHadAPullRequest(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	t.Run("1 in its retro with a record, the record removed after the upgrade: merging", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Retro, nil)
		r.passedDefault(key)
		r.pullRequest(key)
		r.boot()
		r.dropPullRequest(key)
		r.endRetro(key)
		r.assertMerging(key)
	})

	t.Run("2 in its retro with no record, a record put after the upgrade: done", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Retro, nil)
		r.passedDefault(key)
		r.boot()
		r.pullRequest(key)
		r.endRetro(key)
		r.assertDoneWithNoMerge(key)
	})

	t.Run("3 a parent held before its retro with a record, removed, its child's leave: merging", func(t *testing.T) {
		t.Parallel()
		const child = "LEGION-209"
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren})
		r.plan(key, "a", "retro", 0, "implementer", "reviewer")
		r.run(key, "a", "step", 2, 1, "ended")
		r.issue(child, key, phase.Implementing, nil)
		r.pullRequest(key)
		r.boot()
		r.dropPullRequest(key)
		r.apply("child-done", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "done",
			Title: child, Parent: key, Rank: "V"})
		r.endRetro(key)
		r.assertMerging(key)
	})

	t.Run("4 in merging, moved back by its merger, its record removed: merging", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Merging, nil)
		r.passedDefault(key)
		r.pullRequest(key)
		r.boot()
		r.mergerMovesBack(key)
		r.dropPullRequest(key)
		r.endRetro(key)
		r.assertMerging(key)
	})

	t.Run("5 held from merging, the operator's retry, moved back by its merger, its record removed: merging", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Held, &record.Hold{From: phase.Merging})
		r.passedDefault(key)
		r.pullRequest(key)
		r.boot()
		r.apply("retry-"+key, intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "the merger is back"})
		if at := r.phaseOf(key); at != phase.Merging {
			t.Fatalf("%s after the operator's retry stands in %s, want merging", key, at)
		}
		r.mergerMovesBack(key)
		r.dropPullRequest(key)
		r.endRetro(key)
		r.assertMerging(key)
	})
}

// A value stored on an issue is read only for the run that wrote it: the issue's current task has
// the task id it names, and that task's last step the same kind, place and count of starts. The
// operator's way-back statements (owner_steps_way_back_extract.txt) leave these columns, and the
// migration runs once for a database, so a roll forward finds the value written before the
// rollback. Each row runs over a database migrated through lastStepMigration-1, then changes rows
// between the way back and the roll forward using plain SQL and record.Store writes that touch
// none of the new columns.
//
// Row 1: the last step passes under this release with no record (the value is no pull request for
// run 1); after the way back the release before puts a record and starts and passes the last step
// again (run 2); the boot applies nothing; the retro ends at merging, by the record. Row 2: the
// last step passes with a record (run 1); after the way back the boot finds the same run; the
// record is removed; the retro ends at merging, by the value. Row 3: the last step is open with no
// record when the migration runs, which writes no value for it; after the way back the release
// before puts a record and passes that run into the retro; the retro ends at merging. Row 4: task
// a's last step passes with no record (task a's run 1); after the way back the release before
// replaces task a with task b, of the same steps, puts a record and passes task b's last step, run
// 1 of the same kind and place; the retro ends at merging, by the record. And an issue with no
// value and no record at the move out of the retro is done, with no merger and no production check.
// The controls: a reader that ignores the run (row 1 ends done), a reader that compares the place
// and the count but not the task id (row 4 ends done), a way back that clears the columns (row 2
// ends done), and a migration that fills every issue row (row 3 ends done).
func TestAValueIsReadOnlyForTheRunThatWroteIt(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	// accepting is key on the default steps at the owner's acceptance, its last step's run 1 open,
	// on the database of the release before.
	accepting := func(t *testing.T) *lastStepRig {
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Accepting, nil)
		r.run(key, plan.DefaultTask, "step", 5, 1, "open")
		return r
	}
	rollForward := func(r *lastStepRig) {
		r.t.Helper()
		if applied := r.boot(); applied != 0 {
			r.t.Fatalf("the roll forward applied %d migrations, want none: each ran once for the database before the rollback", applied)
		}
	}

	t.Run("1 the release before started the last step again", func(t *testing.T) {
		t.Parallel()
		r := accepting(t)
		r.boot()
		r.signOff(key)
		r.wayBack()
		r.pullRequest(key)
		r.exec(`update step_starts set starts = starts + 1 where issue = $1 and task = $2 and kind = 'step' and place = 5`, key, plan.DefaultTask)
		rollForward(r)
		r.endRetro(key)
		r.assertMerging(key)
	})

	t.Run("2 the same run after the roll forward", func(t *testing.T) {
		t.Parallel()
		r := accepting(t)
		r.boot()
		r.pullRequest(key)
		r.signOff(key)
		r.wayBack()
		rollForward(r)
		r.dropPullRequest(key)
		r.endRetro(key)
		r.assertMerging(key)
	})

	t.Run("3 the last step open at the migration", func(t *testing.T) {
		t.Parallel()
		r := accepting(t)
		r.boot()
		r.wayBack()
		r.pullRequest(key)
		r.exec(`update issues set phase = 'retro', status = $2 where key = $1`, key, workflow.PhaseStatus(phase.Retro))
		r.run(key, plan.DefaultTask, "step", 5, 1, "ended")
		r.run(key, plan.DefaultTask, "retro", 0, 1, "open")
		rollForward(r)
		r.endRetro(key)
		r.assertMerging(key)
	})

	t.Run("4 a task of another id in place of the stopped one", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Accepting, nil)
		r.plan(key, "a", "step", 2, "implementer", "acceptance:owner")
		r.run(key, "a", "step", 2, 1, "open")
		r.boot()
		r.signOff(key)
		r.wayBack()
		// The release before replaces task a by task b, as restartTask starts a later version's task
		// of another id: b's rows are a's under b's id, a's go, and b's last step runs once and passes.
		r.exec(`insert into plan_tasks select (jsonb_populate_record(null::plan_tasks, to_jsonb(t) || '{"task": "b"}')).*
			from plan_tasks t where issue = $1 and task = 'a'`, key)
		r.exec(`insert into plan_steps select (jsonb_populate_record(null::plan_steps, to_jsonb(s) || '{"task": "b"}')).*
			from plan_steps s where issue = $1 and task = 'a'`, key)
		r.exec(`delete from plan_tasks where issue = $1 and task = 'a'`, key)
		r.run(key, "b", "step", 2, 1, "ended")
		r.pullRequest(key)
		rollForward(r)
		r.endRetro(key)
		r.assertMerging(key)
	})

	t.Run("no value and no record at the move out of the retro: done", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.boot()
		r.issue(key, "", phase.Retro, nil)
		r.passedDefault(key)
		r.endRetro(key)
		r.assertDoneWithNoMerge(key)
	})
}
