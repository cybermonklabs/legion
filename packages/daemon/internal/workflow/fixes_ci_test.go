package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The first plan alone selects whether a run takes fixes, for default rows, an owner's plan
// carried from generation 0 and an owner's current-generation plan. Nil deliberately expects
// false, independently of the production constant: activation changes that expectation with the
// constant. No fix-specific constructor may turn this test's nil into an opt-in.
func TestARunThatStartsUnderThisReleaseTakesTheFlag(t *testing.T) {
	t.Parallel()
	for _, option := range []struct {
		name  string
		value *bool
		want  bool
	}{
		{"nil/default", nil, false},
		{"explicit false", new(false), false},
		{"explicit true", new(true), true},
	} {
		for _, shape := range []struct {
			name            string
			ownerGeneration *uint64
			task            string
		}{
			{"the default rows", nil, plan.DefaultTask},
			{"an owner's plan carried from generation 0", new(uint64(0)), "a"},
			{"an owner's current-generation plan", new(uint64(1)), "a"},
		} {
			t.Run(option.name+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := engineRunningByDefault(t, "implementer", "reviewer")
				engine.cfg.FixesCI = option.value
				const key = "LEGION-208"
				if shape.ownerGeneration != nil && *shape.ownerGeneration == 0 {
					recordedAt(t, pool, "LEGION-207", "LEGION-207")
				} else {
					stepRoot(t, pool, phase.Admitted)
				}
				if shape.ownerGeneration != nil {
					generation := *shape.ownerGeneration
					mustTake(t, "version 1 before the first step", applyFacts(t, pool, engine)(planID(key, generation, 1),
						ownersPlan(t, key, generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
					if waiting := planStandingOf(t, pool, engine, key, generation).task(t); waiting.FixesCI {
						t.Fatalf("the plan before the first step = %+v, want fixes_ci false", waiting)
					}
					if generation == 0 {
						recordedAt(t, pool, key, "LEGION-207")
					}
				}
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: statesRepo, Number: 42,
					Branch: "legion/" + key, HeadSHA: fixHead, Failing: []string{}})

				firstStep(t, pool, engine, key)

				if task := taskOf(t, pool, engine, key); task.Task != shape.task || task.FixesCI != option.want {
					t.Fatalf("the task after the first step = %+v, want %s with fixes_ci %t", task, shape.task, option.want)
				}
				move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
				assertPhase(t, pool, phase.Reviewing)
				r := &fixRig{t: t, pool: pool, engine: engine}
				r.assertFixAfterCIFailure(shape.task, option.want)
			})
		}
	}
}

// A running task and its replacement keep the first plan's stored choice across a boot with the
// opposite configuration. Neither an enabled replacement engine nor a later owner plan opts an
// off run in; an off engine still starts a concrete fix on a marked replacement task.
func TestARunningRunOfTheReleaseBeforeKeepsNoFlag(t *testing.T) {
	t.Parallel()
	for _, startsEnabled := range []bool{false, true} {
		name := "off to on stays off"
		if startsEnabled {
			name = "on to off stays on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine := engineRunningByDefault(t, "implementer", "reviewer")
			engine.cfg.FixesCI = new(startsEnabled)
			r := newFixRig(t, engine, nil)
			root := issueOf(t, r.pool, r.engine, "LEGION-208")
			if running := taskOf(t, r.pool, r.engine, root.Key); running.FixesCI != startsEnabled {
				t.Fatalf("the running task = %+v, want fixes_ci %t", running, startsEnabled)
			}

			r.restartWithFixesCI(!startsEnabled)
			mustTake(t, "the replacement engine's boot", r.apply("boot", intake.DaemonBooted{Boot: 1}))
			if running := taskOf(t, r.pool, r.engine, root.Key); running.FixesCI != startsEnabled {
				t.Fatalf("the running task after the boot = %+v, want fixes_ci %t", running, startsEnabled)
			}
			mustTake(t, "the owner's stop of default", r.apply("stop", ownersStop(t, root, plan.DefaultTask)))
			mustTake(t, "version 1 replacing default by a", r.apply(planID(root.Key, root.Generation, 1),
				ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
			if task := taskOf(t, r.pool, r.engine, root.Key); task.Task != "a" || task.FixesCI != startsEnabled {
				t.Fatalf("the replacement task = %+v, want a with its run's fixes_ci %t", task, startsEnabled)
			}
			move(t, r.pool, r.engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			assertPhase(t, r.pool, phase.Reviewing)
			r.assertFixAfterCIFailure("a", startsEnabled)
		})
	}
}

// Before work starts, replacement, addition and removal must carry both the value and its
// settled bit. Removing the last old task cannot turn a settled-off choice into a fresh one.
func TestUnstartedPlanChangesKeepTheSettledFixChoice(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := engineRunningByDefault(t, "implementer", "reviewer")
			engine.cfg.FixesCI = new(enabled)
			root := stepRoot(t, pool, phase.Admitted)
			r := &fixRig{t: t, pool: pool, engine: engine}
			mustTake(t, "the stop before work", r.apply("stop", ownersStop(t, root, plan.DefaultTask)))
			r.restartWithFixesCI(!enabled)
			for i, block := range []plan.Task{
				givenTask(t, "Build the widget.", "implementer", "reviewer"),
				givenTask(t, "Build the widget and its gadget.", "implementer", "reviewer"),
				keyed(t, "b", "", []string{"implementer", "reviewer"}),
			} {
				version := i + 1
				mustTake(t, "the changed plan", r.apply(planID(root.Key, root.Generation, version),
					ownersPlan(t, root.Key, root.Generation, version, block)))
				stored := planStandingOf(t, pool, r.engine, root.Key, root.Generation).plan
				if len(stored.Tasks) != 1 {
					t.Fatalf("version %d holds %d tasks, want one", version, len(stored.Tasks))
				}
				for _, task := range stored.Tasks {
					if task.FixesCI != enabled || !task.FixesSettled || task.State != record.TaskWaiting || task.Place.Started() {
						t.Fatalf("version %d task = %+v, want waiting at no act with settled fixes_ci %t", version, task, enabled)
					}
				}
			}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: statesRepo, Number: 42,
				Branch: "legion/" + root.Key, HeadSHA: fixHead, Failing: []string{}})
			firstStep(t, pool, r.engine, root.Key)
			if task := taskOf(t, pool, r.engine, root.Key); task.Task != "b" || task.FixesCI != enabled {
				t.Fatalf("the first step's task = %+v, want b with fixes_ci %t", task, enabled)
			}
			move(t, pool, r.engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			r.assertFixAfterCIFailure("b", enabled)
		})
	}
}

// A hand-over retains both facts of its ongoing run. A fresh run clears both facts before its
// first plan selects, including a previously enabled plan copied under an off configuration.
func TestAPlanCarryKeepsOnlyTheOngoingRunsFixChoice(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		for _, carried := range []bool{false, true} {
			t.Run(fmt.Sprintf("enabled=%t/carried=%t", enabled, carried), func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := engineRunningByDefault(t, "implementer", "reviewer")
				engine.cfg.FixesCI = new(enabled)
				root := stepRoot(t, pool, phase.Admitted)
				mustTake(t, "the owner's plan", applyFacts(t, pool, engine)(planID(root.Key, 1, 1),
					ownersPlan(t, root.Key, 1, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
				firstPlan(t, pool, engine, root.Key)
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.store.CarryPlan(ctx, tx, root.Key, 1, 2, carried)
				})
				execSQL(t, pool, `update issues set generation = 2 where key = $1`, root.Key)
				engine = withFixesCI(engine, !enabled)
				firstStep(t, pool, engine, root.Key)
				want := !enabled
				if carried {
					want = enabled
				}
				if task := taskOf(t, pool, engine, root.Key); task.Generation != 2 || task.FixesCI != want || !task.FixesSettled {
					t.Fatalf("the copied plan's first task = %+v, want generation 2 with settled fixes_ci %t", task, want)
				}
			})
		}
	}
}

// withFixesCI rebuilds the engine with the given first-choice setting and no boot side effects.
func withFixesCI(engine *Engine, fixesCI bool) *Engine {
	cfg := engine.cfg
	cfg.FixesCI = new(fixesCI)
	return New(engine.store, cfg, engine.log)
}

// restartWithFixesCI rebuilds the rig's engine with fixesCI against the same database pool and
// marks the pool for a fresh boot pass.
func (r *fixRig) restartWithFixesCI(fixesCI bool) {
	r.t.Helper()
	r.engine = withFixesCI(r.engine, fixesCI)
	rebooted(r.t, r.pool)
}

// assertNoFixWork checks stored and queued effects without applying another fact.
func (r *fixRig) assertNoFixWork() {
	r.t.Helper()
	assertStrings(r.t, "the fixes", r.fixes(), nil)
	assertStrings(r.t, "the failures", r.failures(), nil)
	if reads, starts := r.jobReads(), r.fixStarts(); len(reads) != 0 || len(starts) != 0 {
		r.t.Fatalf("the unmarked run queued job reads %+v and fix starts %+v, want neither", reads, starts)
	}
}

// assertFixAfterCIFailure applies a failed current-head check through intake, then answers its
// queued job read as the outbox does. A positive case must reach a running fix and its concrete
// implementation start; a negative one must queue neither a fix nor a job read nor a fix start.
func (r *fixRig) assertFixAfterCIFailure(task string, want bool) {
	r.t.Helper()
	r.fails(fixHead, "k-ci")
	if !want {
		r.assertNoFixWork()
		return
	}
	assertStrings(r.t, "the fixes before the job read", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
	assertStrings(r.t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1)})
	if reads := r.jobReads(); !reflect.DeepEqual(reads, oneJobRead(task, "k-ci")) {
		r.t.Fatalf("the job reads = %+v, want %+v", reads, oneJobRead(task, "k-ci"))
	}
	mustTake(r.t, "the failed job's read", r.apply("job-read", intake.FixJobRead{Key: "LEGION-208", Generation: 1,
		Task: task, Fix: 1, Name: "unit", URL: fixPage}))
	var fix *record.TaskFix
	applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		fix, err = r.engine.store.LatestFix(ctx, tx, "LEGION-208", 1, task)
		return err
	})
	if fix == nil || fix.State != record.FixRunning || fix.Task != task || fix.Generation != 1 || fix.Fix != 1 ||
		fix.Check != "k-ci" || fix.Head != fixHead || fix.Place != 1 || fix.JobName != "unit" || fix.JobURL != fixPage {
		r.t.Fatalf("the fix after the job read = %+v, want running fix 1 of %s at step 1 for k-ci at %s with its failed job", fix, task, fixHead)
	}
	starts := r.fixStarts()
	if len(starts) != 1 || starts[0].PlanTask != task || starts[0].Generation != 1 || starts[0].Fix != 1 ||
		starts[0].FixFrom != fixHead || starts[0].Role != claim.RoleImplementer || starts[0].Phase != phase.Implementing || starts[0].Entry != fix.Entry {
		r.t.Fatalf("the fix starts = %+v, want one start of %s's fix 1 at its implementation entry %d from %s", starts, task, fix.Entry, fixHead)
	}
}
