package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed step whose report names no step and that has no step of the type implementation
// before it runs again itself (R7 of the amendment, dispatch://INFRA-3570/comment/cc4ed4c8-6817-4d74-9144-2e779edfc585):
// its agent is started again with its report, and the rerun counts the task's pass, the attempt's
// identity in the completion's key, and no round, no move pair, no hook and no notice
// (dispatch://INFRA-3570/comment/c8416581-2cac-492c-85ef-d7502c095c32). In `critic implementer`,
// the critic's fail leaves the task at the critic's step, running, starts the critic once more with
// its report and not the implementer, and the critic's step record says failed, returned to step
// 1. Three such fails count three passes, no round and no pair, and send no pr-blocked notice,
// though the critic's type is review and review_round_cap is 3. In `tester implementer`, the
// tester's fail starts the tester again and counts one pass.
//
// The faults it catches are a failed step with no step to return to that its task leaves standing
// where no agent works it (its control: Walk.returnTarget answering no place for a step with no
// step of the type implementation before it, under which no start of the critic is written), and
// a rerun counted as a return (its control: recordPass run for the rerun, under which the round
// and the pair rise and the third fail tells the owner).
func TestAFailedStepWithNoImplementationBeforeItRunsAgainItself(t *testing.T) {
	t.Parallel()
	t.Run("a step of a role the deployment defines, of the type review", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"critic": "review"}, "critic", "implementer")
		const report = "The design misses the rollback."

		stepVerdict(t, pool, engine, root.Key, "critic", "fail", report)

		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
		starts := roleStartsOf(t, pool, root.Key, "critic")
		if len(starts) != 1 || !strings.Contains(starts[0].Task, report) {
			t.Fatalf("the critic's starts = %+v, want one whose task holds its report %q", starts, report)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("the implementer's starts = %+v, want none: no step of the type implementation stands before the critic", starts)
		}
		if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 1 || counts.Rounds != 0 || len(counts.BackwardMoves) != 0 {
			t.Fatalf("the task counts %+v, want one pass and no round or pair: a rerun counts the task's pass alone", counts)
		}
		if end := lastEndOfStep(t, pool, root.Key, 1); resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != 1 {
			t.Fatalf("the critic's step record = %+v (result %q), want failed and returned to step 1", end, resultOf(end))
		}

		stepVerdict(t, pool, engine, root.Key, "critic", "fail", report+" Again.")
		stepVerdict(t, pool, engine, root.Key, "critic", "fail", report+" Still.")
		if blocked := noticesOf(t, pool, root.Key, "pr-blocked"); len(blocked) != 0 {
			t.Fatalf("the pr-blocked notices = %+v, want none: a rerun tells no owner", blocked)
		}
		if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 3 || counts.Rounds != 0 || len(counts.BackwardMoves) != 0 {
			t.Fatalf("the task counts after three reruns %+v, want three passes and no round or pair", counts)
		}
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	})

	t.Run("Legion's tester before the implementer", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "tester", "implementer")

		if result := applyFacts(t, pool, engine)("tester-fail", failedTest(t, root.Key, 0, "test-1")); result.Refusal != nil {
			t.Fatalf("the tester's fail was refused: %+v", result.Refusal)
		}

		assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(1))
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 || !strings.Contains(starts[0].Task, "Tester's verdict: fail.") {
			t.Fatalf("the tester's starts = %+v, want one whose task holds its own fail", starts)
		}
		if counts := taskOf(t, pool, engine, root.Key).Counts; counts.Pass != 1 || counts.Rounds != 0 {
			t.Fatalf("the task counts %+v, want one pass and no round", counts)
		}
	})
}

// The rerun's limit rides the task each rerun of a step is given, which every role receives, a role
// of the deployment among them, since such a role reads no prompt of Legion's: the task says that
// the step failed and runs again itself, which run of the step it is, and that from run 3 on its
// agent fails it no more and tells the task's owner on Envoy what blocks it (the owner's rule of
// three, dispatch://INFRA-3570/comment/c8416581-2cac-492c-85ef-d7502c095c32). The first attempt
// is the gate's start, so the rerun after its fail is run 2. In `critic implementer` (the critic a
// role of the deployment) and in `tester implementer` (Legion's tester) alike.
//
// The fault it catches is a rerun whose task carries no limit, so its agent fails it again with no
// end (its control: the reason of the rerun left as the transition's, under which no task names
// its run).
func TestTheTaskOfARerunCarriesItsRunAndTheLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		role   claim.Role
		steps  []string
		typ    string
		engine func() *Engine
	}{
		{name: "a role the deployment defines", role: "critic", steps: []string{"critic", "implementer"}, typ: "review", engine: deploymentEngine},
		{name: "Legion's tester", role: claim.RoleTester, steps: []string{"tester", "implementer"}, engine: returnEngine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := tc.engine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			if tc.typ != "" {
				if _, err := pool.Exec(t.Context(), "update plan_steps set type = $2 where issue = $1 and role = $3", root.Key, tc.typ, string(tc.role)); err != nil {
					t.Fatalf("store the type of the %s: %v", tc.role, err)
				}
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			trigger := TriggerStepFailed
			if tc.role == claim.RoleTester {
				trigger = TriggerTesterFailed
			}
			taskMovesRaw(t, pool, engine, root.Key, "a", trigger, "the change does not hold")

			starts := roleStartsOf(t, pool, root.Key, tc.role)
			if len(starts) == 0 {
				t.Fatalf("the %s's fail queued no start of it", tc.role)
			}
			task := starts[len(starts)-1].Task
			for _, want := range []string{"failed and runs again itself", "This is run 2 of step 1.", "From run 3 on,", "tell the owner of task a on Envoy"} {
				if !strings.Contains(task, want) {
					t.Fatalf("the task of the %s's rerun = %q, want it to hold %q", tc.role, task, want)
				}
			}
		})
	}
}

// The run a rerun's task names counts the step's own runs of this generation (record.Store.
// StepReruns): a run of the place at an earlier generation counts nothing, and neither does a
// relaunch on another role profile, which ends the step's run and starts it again under the same
// claim and entry (splitAtProfile). In `critic implementer` (the critic a role of the deployment),
// on an issue at generation 2 whose step 1 ran at generation 1, with the gate's first run of the
// critic split once and the run of its first rerun split once, the critic's first fail is told run
// 2, and its second fail run 3.
//
// The faults it catches are the run counted by the place's starts across every generation and
// split (its control: the run taken as the failed run's count of starts and one, under which the
// first fail is told run 4), and a split rerun counted twice (its control: each row of the place
// counted, not each claim and entry, under which the second fail is told run 4).
func TestARerunCountsOnlyTheStepsOwnRunsOfThisGeneration(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})
	seedStepsPlan(t, pool, root.Key, 1, "critic", "implementer")
	seedStepsPlan(t, pool, root.Key, root.Generation, "critic", "implementer")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and role = 'critic'", root.Key); err != nil {
		t.Fatalf("store the type of the critic: %v", err)
	}
	critic := claim.Token(treeRoleToken(t, root.Key, "critic"))
	records := record.NewStore()
	restart := func(tx pgx.Tx, task record.TaskID, entry record.RunEntry) (record.Run, error) {
		return records.StartRun(t.Context(), tx, task, stepPlace(1), record.RunStart{Claim: critic, StartedAt: stepClock, Entry: entry,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), Task: "a", Step: 1,
					Kind: record.PlaceStep, Role: "critic", Type: "review", Agent: string(critic), Generation: ref.Generation()}
			}})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		earlier, err := restart(tx, storedTaskID(t, tx, records, root.Key, 1, "a"), record.RunEntry{Entry: 1})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(t.Context(), tx, earlier.Ref, "")
		return err
	})
	// splitOpenRun ends the critic's one open run and starts it again under its claim and entry, as
	// splitAtProfile does at a relaunch on another role profile.
	splitOpenRun := func() {
		t.Helper()
		seedRecord(t, pool, func(tx pgx.Tx) error {
			runs, err := records.OpenRuns(t.Context(), tx, []string{root.Key})
			if err != nil || len(runs) != 1 || runs[0].Claim != critic || runs[0].Ref.Generation() != root.Generation {
				t.Fatalf("the open runs of %s = %+v, %v; want the critic's one run at generation %d", root.Key, runs, err, root.Generation)
			}
			if _, _, err := records.EndRun(t.Context(), tx, runs[0].Ref, ""); err != nil {
				return err
			}
			_, err = restart(tx, runs[0].Ref.Task(), runs[0].Entry)
			return err
		})
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	// Before each fail, the run it fails is split: the gate's first run, then the first rerun's.
	for _, want := range []string{"This is run 2 of step 1.", "This is run 3 of step 1."} {
		splitOpenRun()
		taskMovesRaw(t, pool, engine, root.Key, "a", TriggerStepFailed, "the change does not hold")
		starts := roleStartsOf(t, pool, root.Key, "critic")
		if len(starts) == 0 || !strings.Contains(starts[len(starts)-1].Task, want) {
			t.Fatalf("the critic's starts after its fail = %+v, want the last one's task to hold %q", starts, want)
		}
	}
}

// A return into a step from a later step starts the step's count again, as a move back from another
// phase does: a run of the step counts as a rerun only where the task's run before it is a run of
// the same step (record.Store.StepReruns), and a later step that sends the work back runs as the
// same phase. In `critic implementer checker` (critic and checker roles of the deployment, so both
// run as step), the critic passes, the implementer builds, and the checker fails naming step 1: the
// critic runs again at step 1, a move back from step that is no rerun, and its first fail after
// that return is told run 2. The engine's clock moves before each fact, as a clock does in
// production, since the task's runs are ordered by their starts.
//
// The fault it catches is a return from a later step of the same phase counted as a rerun (its
// control: every run of the step moved back from its phase counted as a rerun, under which that
// fail is told run 3, and the agent tells the owner after one fail).
func TestAReturnFromALaterStepStartsTheRerunCountAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock = clock.Now
	later := func() { clock.now = clock.now.Add(time.Minute) }
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "critic", "implementer", "checker")
	for role, typ := range map[string]string{"critic": "review", "checker": "testing"} {
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = $3 where issue = $1 and task = 'a' and role = $2", root.Key, role, typ); err != nil {
			t.Fatalf("store the type of the %s: %v", role, err)
		}
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	later()
	stepVerdict(t, pool, engine, root.Key, "critic", "pass", "The design holds.")
	later()
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
	later()
	fail := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: wakeTokenOf(t, root.Key, "checker"),
		Summary: "The critique missed the rollback.", Commit: stepHead, Verdict: "fail", HandoffVersion: 1, ReturnTo: 1}
	if result := applyFacts(t, pool, engine)("checker-fail-return-to-1", fail); result.Refusal != nil {
		t.Fatalf("the checker's fail naming step 1 was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	if starts := roleStartsOf(t, pool, root.Key, "critic"); len(starts) == 0 || strings.Contains(starts[len(starts)-1].Task, "runs again itself") {
		t.Fatalf("the critic's starts after the checker's return = %+v, want the last one a return, not a rerun", starts)
	}

	later()
	stepVerdict(t, pool, engine, root.Key, "critic", "fail", "The design misses the rollback.")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	starts := roleStartsOf(t, pool, root.Key, "critic")
	if len(starts) == 0 {
		t.Fatal("the critic's fail queued no start of it")
	}
	task := starts[len(starts)-1].Task
	for _, want := range []string{"failed and runs again itself", "This is run 2 of step 1."} {
		if !strings.Contains(task, want) {
			t.Fatalf("the task of the critic's first rerun after the checker's return = %q, want it to hold %q", task, want)
		}
	}
}

// Each fail of a rerun is a completion of its own attempt, so it takes a key of its own: the
// completion route keys a completion by the task's pass and, for phase step, which keeps no handoff
// record, by its commit (api/handoff.go), and a rerun of a step with no step of the type
// implementation before it runs at the same commit. The rerun counts the task's pass, so its fail's
// key differs from the first fail's. In `critic implementer` (the critic a role of the deployment of
// type review, which runs as step), the critic's first fail at the claim's entry is taken; the
// first fail sent again names the entry the rerun moved past and is refused, moving nothing; the
// rerun's fail at its own entry, at the same commit, is taken, and the critic runs again. Each fact
// is applied under the key the route builds for it (routeFail), not one that names the summary.
//
// The fault it catches is the rerun's fail answered as already received under the first fail's key
// (its control: the rerun's pass not counted, under which the second fail is a duplicate and the
// critic never runs a third time).
func TestEachFailOfARerunTakesAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "critic", "implementer")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and role = 'critic'", root.Key); err != nil {
		t.Fatalf("store the type of the critic: %v", err)
	}
	// The gate's opening starts the critic's first attempt, which raises its entry.
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	first := roleEntryRowOf(t, pool, engine, root.Key, "critic").Entry
	if first == 0 {
		t.Fatal("the critic's first attempt raised no entry")
	}

	if result := routeFail(t, pool, engine, root.Key, "critic", first); result.Refusal != nil || result.Duplicate {
		t.Fatalf("the critic's first fail = %+v, want it taken", result)
	}
	if pass := taskOf(t, pool, engine, root.Key).Counts.Pass; pass != 1 {
		t.Errorf("the task's pass after the first fail = %d, want 1", pass)
	}
	second := roleEntryRowOf(t, pool, engine, root.Key, "critic").Entry
	if second <= first {
		t.Fatalf("the rerun's entry = %d, want past the first attempt's %d", second, first)
	}

	if result := routeFail(t, pool, engine, root.Key, "critic", first); result.Refusal == nil && !result.Duplicate {
		t.Fatalf("the first fail sent again = %+v, want it refused or answered as received", result)
	}
	if starts := len(roleStartsOf(t, pool, root.Key, "critic")); starts != 1 {
		t.Fatalf("after the first fail sent again the critic has %d starts, want 1: nothing moved", starts)
	}
	if pass := taskOf(t, pool, engine, root.Key).Counts.Pass; pass != 1 {
		t.Errorf("after the first fail sent again the pass is %d, want 1", pass)
	}

	if result := routeFail(t, pool, engine, root.Key, "critic", second); result.Refusal != nil || result.Duplicate {
		t.Fatalf("the rerun's fail at the same commit = %+v, want it taken as the attempt it is", result)
	}
	// The rerun's start raises the critic's entry again; its queued start, which takes the place of
	// the undelivered one before it (record.Postgres.EnqueueStart), names that entry.
	third := roleEntryRowOf(t, pool, engine, root.Key, "critic").Entry
	starts := roleStartsOf(t, pool, root.Key, "critic")
	if third <= second || len(starts) == 0 || starts[len(starts)-1].Entry != third {
		t.Fatalf("after the rerun's fail the critic's entry is %d (the rerun's was %d) and its starts are %+v, want a third entry whose start is queued: the step runs again",
			third, second, starts)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
	if end := lastEndOfStep(t, pool, root.Key, 1); resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != 1 {
		t.Fatalf("the critic's step record = %+v (result %q), want failed and returned to step 1", end, resultOf(end))
	}
}

// routeFail applies role's fail of key's task a at its step, at the commit stepHead and the
// claim's entry, under the event id the completion route builds for it (api/handoff.go): the
// issue, the tree's and the issue's generation, the serving run, the role, the phase step, the task
// and its pass as the store holds it now, the commit (phase step keeps no handoff record) and the
// verdict. It answers the result, a duplicate among them.
func routeFail(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, entry int64) intake.Result {
	t.Helper()
	pass := taskOf(t, pool, engine, key).Counts.Pass
	id := fmt.Sprintf("handoff:%s:1:1:1:%s:%s:a:%d:%s:fail", key, role, phase.Step, pass, stepHead)
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: wakeTokenOf(t, key, role),
		Summary: "The design misses the rollback.", Commit: stepHead, Verdict: "fail", Entry: entry}
	return applyFacts(t, pool, engine)(id, fact)
}

// A step that attests the tasks its task needs, whose run attests none of them, has no work to
// return when it fails: its run is of the rules before task attestation (record.RunRetro.TaskAttestations
// false, which migratedPool's runs take), so its report names no input. Its fail records a defect
// of the issue, as report_defect records one, which the issue's next change carries (R22 of the
// amendment, dispatch://INFRA-3570/comment/cc4ed4c8-6817-4d74-9144-2e779edfc585), and its step
// counts as passed: task b, `tester` needing a, which is done, moves on from its tester's step to
// its owner's retro, its tester is started nothing, and the tester's step record ends passed, with
// the defect carrying what failed.
//
// The fault it catches is an attesting step's fail that leaves its task standing at that step (its
// control: the defect's path left out of transition, under which task b stands at its tester's
// step and no defect is recorded).
func TestAFailOfAnAttestingStepWhoseRunAttestsNoTaskRecordsADefect(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	testerBefore := len(roleStartsOf(t, pool, root.Key, claim.RoleTester))

	taskMovesRaw(t, pool, engine, root.Key, "b", TriggerTesterFailed, "the widget does not render")

	if b := tasksOf(t, pool, engine, root.Key)["b"]; b.Place.Kind == record.PlaceStep {
		t.Fatalf("task b is %s at %+v, want it past its tester's step: the fail counts as the step's pass", b.State, b.Place)
	}
	if got := len(roleStartsOf(t, pool, root.Key, claim.RoleTester)); got != testerBefore {
		t.Fatalf("the fail wrote %d starts of the tester, want none", got-testerBefore)
	}
	var open []record.Defect
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = engine.store.OpenDefects(ctx, tx, root.Key)
		return err
	})
	if len(open) != 1 || open[0].Kind != record.DefectKindDefect || open[0].Generation != root.Generation || open[0].Role != claim.RoleTester ||
		!strings.Contains(open[0].Text, "task b") || !strings.Contains(open[0].Text, "step 1 (tester)") {
		t.Fatalf("the open defects of %s = %+v, want one reported defect of generation %d by the tester naming task b and step 1 (tester)", root.Key, open, root.Generation)
	}
	if end := lastEndOfStep(t, pool, root.Key, 1); resultOf(end) != "passed" || end.ReturnedTo != nil {
		t.Fatalf("the tester's step record = %+v (result %q), want passed and returned nowhere", end, resultOf(end))
	}
}
