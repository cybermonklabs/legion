package store_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const lastStepMigration = 20261208192307
const retroHead = "1111111111111111111111111111111111111111"

type lastStepRig struct {
	t       *testing.T
	st      *store.Store
	records *record.Postgres
	engine  *workflow.Engine
	booted  bool
}

func releaseBeforeLastStep(t *testing.T) *lastStepRig {
	t.Helper()
	st, err := store.Open(t.Context(), testdb.Database(t, "legion_last_step_upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	return &lastStepRig{t: t, st: st, records: records, engine: workflow.New(records, workflow.Config{Project: "LEGION", Repositories: refusedRepositories{}, Steps: config.DesignGateRootIssues.Steps(), Clock: time.Now, ProductionCheckRole: claim.RoleTester, ProductionCheckBound: time.Hour}, slog.New(slog.DiscardHandler))}
}
func (r *lastStepRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}
func (r *lastStepRig) write(what string, put func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.st.Pool(), put); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}
func (r *lastStepRig) issue(key, parent string, at phase.Phase, hold *record.Hold) {
	r.t.Helper()
	status := workflow.PhaseStatus(at)
	if hold != nil {
		status = workflow.PhaseStatus(hold.From)
	}
	issue := record.Issue{Key: key, Repo: refusedRepo, DefaultBranch: "main", GitHubRepo: refusedRepo, Project: "LEGION", Tree: key, Title: key, Phase: at, Hold: hold, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}
	if parent != "" {
		issue.Parent, issue.Tree, issue.Rank = &parent, parent, "V"
	}
	r.write("record "+key, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, r.records, issue, at); err != nil {
			return err
		}
		if parent != "" {
			return nil
		}
		_, err := r.records.OpenTreeLifecycle(ctx, tx, "legion", key, treelifecycle.AuthorityWorkflow)
		return err
	})
}
func (r *lastStepRig) plan(key, task, kind string, position int, words ...string) {
	r.t.Helper()
	owner, err := record.OwnerClaim(record.Issue{Key: key, Project: "LEGION"})
	if err != nil {
		r.t.Fatal(err)
	}
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, len(words))
	for i, word := range words {
		role, agentKey, _ := strings.Cut(word, ":")
		steps[i] = record.PlanStep{Issue: key, Generation: 1, Task: task, Position: i + 1, Role: role, AgentKey: agentKey, Type: roles[role].Type}
	}
	r.write("plan "+key, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		at := issue.Phase
		if kind == record.PlaceStep {
			at = plan.RunsAs(steps[position-1].Role)
		} else if kind == record.PlaceRetro {
			at = phase.Retro
		} else if kind == record.PlaceMerge {
			at = phase.Merging
		}
		if issue.Hold != nil {
			at = phase.Held
		}
		if err := r.records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Now()},
			[]record.PlanTask{{Issue: key, Generation: 1, Task: task, PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		_, err = recordtest.SeedAt(ctx, tx, r.records, *issue, at)
		return err
	})
}
func (r *lastStepRig) run(key, task, kind string, position int, starts int64, mark record.StepRun) {
	r.t.Helper()
	r.write("run "+key, func(ctx context.Context, tx pgx.Tx) error {
		id, err := recordtest.TaskOf(ctx, tx, r.records, key, 1, task)
		if err != nil {
			return err
		}
		place := record.TaskPlace{Kind: kind, Position: position}
		latest, found, err := r.records.LatestRun(ctx, tx, key, place.StepPlace(task))
		if err != nil {
			return err
		}
		for !found || latest.Ref.Starts() < starts {
			if found && latest.Mark == record.RunOpen {
				if _, _, err := r.records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
					return err
				}
			}
			stored, err := r.records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			step, planned := record.StepOfPlace(stored.Steps[task], place)
			role := record.PlaceRole(kind, step)
			token, err := record.StepRunClaim("legion", key, role, step, planned)
			if err != nil {
				return err
			}
			latest, err = r.records.StartRun(ctx, tx, id, place, record.RunStart{Claim: token, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: task, Kind: kind, Step: position, Role: string(record.ReportRole(stored.Steps[task], place)), Agent: string(token), Generation: 1}
			}})
			if err != nil {
				return err
			}
			found = true
		}
		if latest.Ref.Starts() != starts {
			return fmt.Errorf("run %s/%s/%s/%d is %d, want %d", key, task, kind, position, latest.Ref.Starts(), starts)
		}
		if mark == record.RunOpen && latest.Mark != record.RunOpen {
			return fmt.Errorf("run %+v is ended: an immutable attempt cannot reopen", latest.Ref)
		}
		if mark == record.RunEnded && latest.Mark == record.RunOpen {
			_, _, err = r.records.EndRun(ctx, tx, latest.Ref, "")
		}
		return err
	})
}
func (r *lastStepRig) passedDefault(key string) {
	r.t.Helper()
	r.run(key, "default", record.PlaceStep, 5, 1, record.RunEnded)
	if r.phaseOf(key) == phase.Retro {
		r.run(key, "default", record.PlaceRetro, 0, 1, record.RunOpen)
	}
}
func (r *lastStepRig) pullRequest(key string) {
	r.t.Helper()
	r.write("PR "+key, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: refusedRepo, Number: 42, Branch: claim.IssueBranch(key), State: record.PullRequestOpen, HeadSHA: retroHead, Base: "main", Failing: []string{}, CheckRuns: []record.AttemptRun{}})
	})
}
func (r *lastStepRig) dropPullRequest(key string) {
	r.t.Helper()
	r.exec(`delete from pull_requests where issue=$1`, key)
}

// Seed through the current prerequisite's real helpers, then remove only this
// migration's nullable additions and version before its first boot. The seeded
// tasks and runs are as the schema before this migration holds them, converted defaults among them.
func (r *lastStepRig) boot() int {
	r.t.Helper()
	if !r.booted {
		r.exec(`alter table plan_tasks drop constraint plan_tasks_last_pass_shape;
			alter table plan_tasks drop column last_pass_generation, drop column last_pass_place, drop column last_pass_starts;
			alter table step_starts drop column passed_with_pull_request;
			delete from schema_version where version=20261208192307`)
		r.booted = true
	}
	applied, err := r.st.Migrate(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return applied
}
func (r *lastStepRig) wayBack() {
	r.t.Helper()
	raw, err := os.ReadFile("owner_steps_way_back_extract.txt")
	if err != nil {
		r.t.Fatal(err)
	}
	body := string(raw)
	for strings.HasPrefix(body, "#") {
		_, body, _ = strings.Cut(body, "\n")
	}
	r.exec(strings.ReplaceAll(body, "<PROJECT>", "LEGION"))
}
func (r *lastStepRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.st.Pool(), "api", id, fact, r.engine)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s = %+v,%v", id, result.Refusal, err)
	}
}
func (r *lastStepRig) signOff(key string) {
	r.t.Helper()
	var entry record.StepEntry
	r.write("open acceptance", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = r.records.OpenStep(ctx, tx, key)
		return err
	})
	owner, err := record.OwnerClaim(record.Issue{Key: key, Project: "LEGION"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.apply("sign-off-"+key, intake.SignOff{Issue: key, By: owner, Generation: 1, Entry: entry, Commit: retroHead})
}
func (r *lastStepRig) mergerMovesBack(key string) {
	r.t.Helper()
	r.apply("merger-back-"+key, intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Retro, Reason: "the retro missed a finding"})
}
func (r *lastStepRig) endRetro(key string) {
	r.t.Helper()
	if got := r.phaseOf(key); got != phase.Retro {
		r.t.Fatalf("before end %s is %s, want retro", key, got)
	}
	var run record.Run
	r.write("retro run", func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.records.RetroStepRun(ctx, tx, key, 1)
		if err == nil && !found {
			return fmt.Errorf("no actual retro of %s", key)
		}
		return err
	})
	r.apply("retro-"+key, intake.HandoffComplete{Issue: key, Task: run.Ref.Task().String(), Claim: run.Claim, Role: claim.Role(run.Kept.Role), Generation: 1, Entry: run.Entry.Entry, Summary: "retro done", Commit: retroHead})
}
func (r *lastStepRig) latest(key, task string, position int) record.Run {
	r.t.Helper()
	var run record.Run
	r.write("read actual run", func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = r.records.LatestRun(ctx, tx, key, record.ReportedPlace(position).StepPlace(task))
		if err == nil && !found {
			return fmt.Errorf("no run of %s/%s/%d", key, task, position)
		}
		return err
	})
	return run
}
func (r *lastStepRig) phaseOf(key string) phase.Phase {
	r.t.Helper()
	var at phase.Phase
	if err := r.st.Pool().QueryRow(r.t.Context(), `select phase from issues where key=$1`, key).Scan(&at); err != nil {
		r.t.Fatal(err)
	}
	return at
}
func (r *lastStepRig) mergerStarts(key string) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where issue=$1 and kind='supervise' and payload->>'op'='start' and payload->>'role'='merger'`, key).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}
func (r *lastStepRig) assertMerging(key string) {
	r.t.Helper()
	if at := r.phaseOf(key); at != phase.Merging || r.mergerStarts(key) == 0 {
		r.t.Fatalf("%s ended in %s with %d merger starts", key, at, r.mergerStarts(key))
	}
}
func (r *lastStepRig) assertDoneWithNoMerge(key string) {
	r.t.Helper()
	if at := r.phaseOf(key); at != phase.Done || r.mergerStarts(key) != 0 {
		r.t.Fatalf("%s ended in %s with %d merger starts", key, at, r.mergerStarts(key))
	}
	var checks int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from production_checks where issue=$1`, key).Scan(&checks); err != nil {
		r.t.Fatal(err)
	}
	if checks != 0 {
		r.t.Fatalf("no-PR close opened %d production checks", checks)
	}
}

func TestATaskInItsRetroAtTheUpgradeKeepsWhetherItHadAPullRequest(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, present := range []bool{true, false} {
		t.Run(fmt.Sprint("retro, PR at upgrade: ", present), func(t *testing.T) {
			t.Parallel()
			r := releaseBeforeLastStep(t)
			r.issue(key, "", phase.Retro, nil)
			r.passedDefault(key)
			if present {
				r.pullRequest(key)
			}
			if applied := r.boot(); applied != 1 {
				t.Fatalf("upgrade applied %d migrations, want one", applied)
			}
			if present {
				r.dropPullRequest(key)
			} else {
				r.pullRequest(key)
			}
			r.endRetro(key)
			if present {
				r.assertMerging(key)
			} else {
				r.assertDoneWithNoMerge(key)
			}
		})
	}
	t.Run("parent held before retro retains its upgrade decision", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForChildren})
		r.plan(key, "a", record.PlaceRetro, 0, "implementer", "reviewer")
		r.run(key, "a", record.PlaceStep, 2, 1, record.RunEnded)
		r.issue("LEGION-209", key, phase.Implementing, nil)
		r.pullRequest(key)
		r.boot()
		r.dropPullRequest(key)
		r.apply("child-done", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: refusedRepo, Seq: 2, Type: "issue.updated", Status: "done", Title: "child", Parent: key, Rank: "V"})
		r.endRetro(key)
		r.assertMerging(key)
	})
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprint("merger return, originally held: ", held), func(t *testing.T) {
			t.Parallel()
			r := releaseBeforeLastStep(t)
			at := phase.Merging
			var hold *record.Hold
			if held {
				at, hold = phase.Held, &record.Hold{From: phase.Merging}
			}
			r.issue(key, "", at, hold)
			r.passedDefault(key)
			r.pullRequest(key)
			r.boot()
			if held {
				r.apply("retry", intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "the merger is back"})
				if got := r.phaseOf(key); got != phase.Merging {
					t.Fatalf("retry leaves %s", got)
				}
			}
			r.mergerMovesBack(key)
			r.dropPullRequest(key)
			r.endRetro(key)
			r.assertMerging(key)
		})
	}
}

func TestAValueIsReadOnlyForTheRunThatWroteIt(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	accepting := func(t *testing.T) *lastStepRig {
		t.Helper()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Accepting, nil)
		r.run(key, "default", record.PlaceStep, 5, 1, record.RunOpen)
		return r
	}
	rollForward := func(r *lastStepRig) {
		r.t.Helper()
		if count := r.boot(); count != 0 {
			r.t.Fatalf("roll-forward reran %d migrations", count)
		}
	}
	t.Run("earlier release started the last step again", func(t *testing.T) {
		t.Parallel()
		r := accepting(t)
		r.boot()
		r.signOff(key)
		r.wayBack()
		r.pullRequest(key)
		r.run(key, "default", record.PlaceStep, 5, 2, record.RunEnded)
		rollForward(r)
		r.endRetro(key)
		r.assertMerging(key)
	})
	t.Run("same actual run after roll-forward", func(t *testing.T) {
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
	t.Run("last step still open at upgrade gets no decision", func(t *testing.T) {
		t.Parallel()
		r := accepting(t)
		r.boot()
		r.wayBack()
		r.pullRequest(key)
		r.write("earlier release passed acceptance", func(ctx context.Context, tx pgx.Tx) error {
			issue, err := r.records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			_, err = recordtest.SeedAt(ctx, tx, r.records, *issue, phase.Retro)
			return err
		})
		rollForward(r)
		r.endRetro(key)
		r.assertMerging(key)
	})
	t.Run("replacement task at the same place and first attempt", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.issue(key, "", phase.Accepting, nil)
		r.plan(key, "a", record.PlaceStep, 2, "implementer", "acceptance:owner")
		r.run(key, "a", record.PlaceStep, 2, 1, record.RunOpen)
		r.boot()
		r.signOff(key)
		original := r.latest(key, "a", 2)
		r.write("the original run keeps its no-PR decision", func(ctx context.Context, tx pgx.Tx) error {
			value, err := r.records.LastStepPassed(ctx, tx, original.Ref)
			if err == nil && (value == nil || *value) {
				return fmt.Errorf("original decision = %v, want false", value)
			}
			return err
		})
		r.wayBack()
		// The earlier release writes a genuinely different task through the same store.
		r.plan(key, "b", record.PlaceRetro, 0, "implementer", "acceptance:owner")
		r.run(key, "b", record.PlaceStep, 2, 1, record.RunEnded)
		replacement := r.latest(key, "b", 2)
		if replacement.Ref.Task() == original.Ref.Task() || replacement.Ref.Generation() != original.Ref.Generation() ||
			replacement.Ref.Position() != original.Ref.Position() || replacement.Ref.Starts() != original.Ref.Starts() {
			t.Fatalf("replacement %+v does not differ only by its actual task from %+v", replacement.Ref, original.Ref)
		}
		r.pullRequest(key)
		rollForward(r)
		r.endRetro(key)
		r.assertMerging(key)
	})
	t.Run("no decision and no PR", func(t *testing.T) {
		t.Parallel()
		r := releaseBeforeLastStep(t)
		r.boot()
		r.issue(key, "", phase.Retro, nil)
		r.passedDefault(key)
		r.endRetro(key)
		r.assertDoneWithNoMerge(key)
	})
}
