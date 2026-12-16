package record_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A task operation changes only the task its identity names. Task a stands in three plans: of
// one issue at its generation 3, of another issue at generation 3, and of the first at generation 2,
// each running at its step 1, and each identity is read from its stored plan. Each operation, a
// move to step 2, a hold, a release and a stop, is made on each identity in turn while the other
// two rows stand running or held, so a write that dropped the issue or the generation from its key
// would change one of them. After each, the named row reads what the operation writes, and every
// other field of it and both other rows read as before.
//
// The fault it catches is a task write keyed by the task's name alone, or by its issue and name
// (its control: HoldTask's key taking generation <= $2, which holds generation 2 beside 3).
func TestTaskReferencesKeepIssueAndGeneration(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	targets := []struct {
		issue      string
		generation uint64
	}{{planIssue, 3}, {"LEGION-209", 3}, {planIssue, 2}}
	step1 := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		must(t, recordtest.WriteIssue(ctx, tx, records, issueFixture(planIssue)))
		must(t, recordtest.WriteIssue(ctx, tx, records, issueFixture("LEGION-209")))
		ids := make([]record.TaskID, len(targets))
		want := make([]record.PlanTask, len(targets))
		for i, at := range targets {
			v, tasks, steps := ownersPlan(at.issue, at.generation, 1, planOwner, planGivenAt)
			tasks[0].State, tasks[0].Place = record.TaskRunning, step1
			seedPlan(t, tx, v, tasks, steps)
			id, err := recordtest.TaskOf(ctx, tx, records, at.issue, at.generation, "a")
			must(t, err)
			if id.Issue() != at.issue || id.Generation() != at.generation || id.String() != "a" {
				t.Fatalf("the stored identity of task a of %s at generation %d names %s at generation %d task %s", at.issue, at.generation, id.Issue(), id.Generation(), id.String())
			}
			ids[i], want[i] = id, taskOf(t, tx, at.issue, at.generation, "a")
			if want[i].ID != id || want[i].State != record.TaskRunning || want[i].Place != step1 {
				t.Fatalf("task a of %s at generation %d reads %+v, want %+v running at step 1", at.issue, at.generation, want[i], id)
			}
		}
		if ids[0] == ids[1] || ids[0] == ids[2] || ids[1] == ids[2] {
			t.Fatalf("the identities of the three tasks a are %+v, want three different ones", ids)
		}
		step2 := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		const why = "stopped through its own identity"
		for _, op := range []struct {
			name  string
			write func(record.TaskID) error
			wrote func(*record.PlanTask)
		}{
			{"MoveTask", func(id record.TaskID) error { return records.MoveTask(ctx, tx, id, step2, record.TaskRunning) },
				func(row *record.PlanTask) { row.State, row.Place = record.TaskRunning, step2 }},
			{"HoldTask", func(id record.TaskID) error { return records.HoldTask(ctx, tx, id, record.HoldEscalated) },
				func(row *record.PlanTask) { row.State, row.HoldReason = record.TaskHeld, record.HoldEscalated }},
			{"ReleaseTask", func(id record.TaskID) error { return records.ReleaseTask(ctx, tx, id) },
				func(row *record.PlanTask) { row.State, row.HoldReason = record.TaskRunning, "" }},
			{"StopTask", func(id record.TaskID) error { return records.StopTask(ctx, tx, id, why) },
				func(row *record.PlanTask) { row.State, row.StoppedReason, row.HoldReason = record.TaskStopped, why, "" }},
		} {
			for named, by := range targets {
				must(t, op.write(ids[named]))
				op.wrote(&want[named])
				for i, at := range targets {
					if got := taskOf(t, tx, at.issue, at.generation, "a"); !reflect.DeepEqual(got, want[i]) {
						t.Fatalf("after %s of task a of %s at generation %d, task a of %s at generation %d reads %+v, want %+v",
							op.name, by.issue, by.generation, at.issue, at.generation, got, want[i])
					}
				}
			}
		}
	})
}

// A run's reference names that run, whatever runs after it. Task a's place, step 1, has no run when
// the boot opens one (OpenUncountedStep): attempt 0, a non-zero reference that the run, pull
// request, task-delivery and end operations take. The next start of the place opens attempt 1,
// whose owner-step notice is told and ended. A late end of attempt 0 and a late tell, end and forget
// of its owner-step leave attempt 1 open with its notice marks as they were, and Run of attempt 0
// still reads attempt 0, ended. Task b works on a branch of its own, whose pull request is not a's:
// each run reads the pull request it names (Run.PullRequest), whole and row-only, and b's run keeps
// its pull request after b is given another branch with a pull request of its own.
//
// The fault it catches is a run write or read that reaches the latest run of a place or the task's
// branch now rather than the run its reference names (its control: EndRun keyed by starts >= $6,
// which ends attempt 1 for the late end of attempt 0).
func TestRunReferencesKeepTheirRun(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	const agent claim.Token = "legion-legion-legion-208-implementer"
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		issue := issueFixture(planIssue)
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		implementer := string(claim.RoleImplementer)
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1, BlockText: "Build " + id + ".",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: implementer,
				Type: record.BuiltinDeployment.Roles[implementer].Type})
		}
		seedPlan(t, tx, record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
			Source: record.PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, tasks, steps)
		a, b := tasks[0].ID, tasks[1].ID
		branchA, branchB := tasks[0].Branch, tasks[1].Branch
		if branchA == branchB {
			t.Fatalf("tasks a and b were both given %s, want a branch each", branchA)
		}
		pullRequest := func(number int, branch string) record.PullRequest {
			pr := record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number, Branch: branch,
				HeadSHA: "head-" + branch, State: record.PullRequestOpen, MergeState: record.MergeStateClean, Failing: []string{}}
			must(t, records.PutPullRequest(ctx, tx, pr))
			return pr
		}
		prA, prB := pullRequest(42, branchA), pullRequest(43, branchB)
		readsPullRequest := func(name string, ref record.StepRef, pr record.PullRequest) {
			t.Helper()
			if got, err := records.PullRequestOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number || got.Branch != pr.Branch {
				t.Fatalf("PullRequestOfRun of %s = %+v, %v; want #%d on %s", name, got, err, pr.Number, pr.Branch)
			}
			if got, err := records.PullRequestRowOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number || got.Branch != pr.Branch {
				t.Fatalf("PullRequestRowOfRun of %s = %+v, %v; want #%d on %s", name, got, err, pr.Number, pr.Branch)
			}
		}

		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if _, found, err := records.LatestRun(ctx, tx, issue.Key, place.StepPlace(a.String())); err != nil || found {
			t.Fatalf("the place before boot-open has a run = %t, %v; want none", found, err)
		}
		opened, err := records.OpenUncountedStep(ctx, tx, a, place, record.RunStart{Claim: agent,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "boot-run", Task: ref.Task().String(), Kind: ref.Kind(), Step: ref.Position(), Generation: ref.Generation()}
			}})
		if err != nil || !opened {
			t.Fatalf("OpenUncountedStep = %t, %v; want a new run", opened, err)
		}
		booted, found, err := records.LatestRun(ctx, tx, issue.Key, place.StepPlace(a.String()))
		if err != nil || !found || booted.Ref == (record.StepRef{}) || booted.Ref.Task() != a || booted.Ref.Starts() != 0 {
			t.Fatalf("the boot-opened run = %+v, %t, %v; want a non-zero reference at attempt 0", booted, found, err)
		}
		old := booted.Ref
		if got, found, err := records.Run(ctx, tx, old); err != nil || !found || got.Ref != old || got.Mark != record.RunOpen {
			t.Fatalf("Run of attempt 0 = %+v, %t, %v; want its open run", got, found, err)
		}
		readsPullRequest("attempt 0", old, prA)
		must(t, records.GiveRunTask(ctx, tx, old, "the boot run's task", record.PullRequestSnapshot{}))
		if got, found, err := records.Run(ctx, tx, old); err != nil || !found || got.Entry.Given != "the boot run's task" {
			t.Fatalf("GiveRunTask of attempt 0 left %+v, %t, %v; want its given task", got.Entry, found, err)
		}
		if got, ended, err := records.EndRun(ctx, tx, old, ""); err != nil || !ended || got.Ref != old || got.Mark != record.RunEnded {
			t.Fatalf("EndRun of attempt 0 = %+v, %t, %v; want that run ended", got, ended, err)
		}

		start := func(task record.TaskID, id string) record.StepRef {
			t.Helper()
			run, err := records.StartRun(ctx, tx, task, place, record.RunStart{Claim: agent, StartedAt: at,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: id, Task: ref.Task().String(), Kind: ref.Kind(), Step: ref.Position(), Generation: ref.Generation(), StartedAt: &at}
				}})
			must(t, err)
			return run.Ref
		}
		newer := start(a, "successor-run")
		if newer.Task() != a || newer.Place() != old.Place() || newer.Starts() != 1 {
			t.Fatalf("the start after attempt 0 issued %+v, want attempt 1 of %+v", newer, old.Place())
		}
		told := record.OwnerTold{Launch: 2, Session: "newer-session"}
		must(t, records.MarkOwnerStepTold(ctx, tx, newer, told))
		must(t, records.MarkOwnerStepEnded(ctx, tx, newer, at.Add(time.Minute)))
		marked, found, err := records.Run(ctx, tx, newer)
		if err != nil || !found || marked.Mark != record.RunOpen || marked.OwnerTold != told || !marked.NoticeEndedAt.Equal(at.Add(time.Minute)) {
			t.Fatalf("attempt 1 after its owner-step notice = %+v, %t, %v; want open, told %+v, its notice ended", marked, found, err, told)
		}

		if got, ended, err := records.EndRun(ctx, tx, old, ""); err != nil || ended {
			t.Fatalf("the late EndRun of attempt 0 = %+v, %t, %v; want no run ended", got, ended, err)
		}
		must(t, records.MarkOwnerStepTold(ctx, tx, old, record.OwnerTold{Launch: 9, Session: "late-session"}))
		must(t, records.MarkOwnerStepEnded(ctx, tx, old, at.Add(time.Hour)))
		must(t, records.ForgetOwnerStepTold(ctx, tx, old))
		if got, found, err := records.Run(ctx, tx, newer); err != nil || !found || !reflect.DeepEqual(got, marked) {
			t.Fatalf("attempt 1 after the late writes of attempt 0 = %+v, %t, %v; want it as it was: %+v", got, found, err, marked)
		}
		got, found, err := records.Run(ctx, tx, old)
		if err != nil || !found || got.Ref != old || got.Ref.Starts() != 0 || got.Mark != record.RunEnded || got.Kept.ID != "boot-run" ||
			got.OwnerTold != (record.OwnerTold{}) || !got.NoticeEndedAt.IsZero() {
			t.Fatalf("Run of attempt 0 after attempt 1 started = %+v, %t, %v; want attempt 0 itself, ended, with no owner-step notice marked", got, found, err)
		}

		ofB := start(b, "b-run")
		readsPullRequest("attempt 1 of a", newer, prA)
		readsPullRequest("b's run", ofB, prB)
		// b's next branch comes as the daemon gives one: its owner stops b, a later version removes
		// it, and the version after gives it again, whose start takes the next give of its slug,
		// since GitHub keeps the branch the removed b held.
		if _, _, err := records.EndRun(ctx, tx, ofB, ""); err != nil {
			t.Fatalf("end b's run: %v", err)
		}
		must(t, records.StopTask(ctx, tx, b, "the owner stopped it"))
		version := func(n int, ids ...string) {
			var given []record.PlanTask
			var givenSteps []record.PlanStep
			for _, id := range ids {
				given = append(given, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: n, BlockText: "Build " + id + ".",
					State: record.TaskWaiting})
				givenSteps = append(givenSteps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: implementer,
					Type: record.BuiltinDeployment.Roles[implementer].Type})
			}
			must(t, records.PutPlan(ctx, tx, record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: n, ArtifactID: planAuthor,
				Source: record.PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, given, givenSteps))
		}
		version(2, "a")
		must(t, records.DeleteTasks(ctx, tx, issue.Key, issue.Generation, []string{"b"}))
		version(3, "a", "b")
		_, err = records.StartTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "b").ID, place, at)
		must(t, err)
		replaced := taskOf(t, tx, issue.Key, issue.Generation, "b").Branch
		if replaced == branchA || replaced == branchB {
			t.Fatalf("b's next branch is %s, want one neither task held (a %s, b %s)", replaced, branchA, branchB)
		}
		prNow := pullRequest(44, replaced)
		if got, err := records.PullRequestOfTask(ctx, tx, b); err != nil || got == nil || got.Number != prNow.Number {
			t.Fatalf("PullRequestOfTask of b on its next branch = %+v, %v; want #%d", got, err, prNow.Number)
		}
		readsPullRequest("b's run after b's next branch", ofB, prB)
	})
}

// The store's task operations take a task with no run: a task its start moved to its first step
// before that step's run starts, and one stopped before it ever started. Requiring a StepRef for a
// task operation would refuse these tasks before their first run. The first counted start must issue
// attempt 1, not a pre-run sentinel or attempt 0. The workflow's TestTaskOperationsBeforeTheFirstRun
// holds the same rule on the engine's path.
func TestTaskOpsWorkBeforeAnyRunAndFirstStartIssuesAStepRef(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		issue := issueFixture(planIssue)
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		version, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
		tasks[0].State, tasks[0].Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1,
			BlockText: "A task stopped before its first run.", State: record.TaskWaiting})
		seedPlan(t, tx, version, tasks, steps)
		a, err := recordtest.TaskOf(ctx, tx, records, issue.Key, issue.Generation, "a")
		must(t, err)
		branch, err := records.AssignTaskBranch(ctx, tx, a)
		must(t, err)
		b, err := recordtest.TaskOf(ctx, tx, records, issue.Key, issue.Generation, "b")
		must(t, err)
		pr := record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41, Branch: branch,
			HeadSHA: "head", State: record.PullRequestOpen, MergeState: record.MergeStateClean, Failing: []string{}}
		must(t, records.PutPullRequest(ctx, tx, pr))
		noRuns := func() {
			t.Helper()
			runs, err := records.Runs(ctx, tx, []string{issue.Key})
			must(t, err)
			if len(runs) != 0 {
				t.Fatalf("task operations before any run left %+v, want no runs", runs)
			}
		}
		noRuns()
		must(t, records.HoldTask(ctx, tx, a, record.HoldEscalated))
		if held := taskOf(t, tx, issue.Key, issue.Generation, "a"); held.State != record.TaskHeld || held.Place != tasks[0].Place {
			t.Fatalf("the pre-run hold reads %+v, want held at its first step", held)
		}
		must(t, records.ReleaseTask(ctx, tx, a))
		if released := taskOf(t, tx, issue.Key, issue.Generation, "a"); released.State != record.TaskRunning || released.Place != tasks[0].Place ||
			released.HoldReason != "" || released.HoldOriginUnknown {
			t.Fatalf("the pre-run release reads %+v, want running at its first step with no hold reason", released)
		}
		// A task held at no act is a row an older release left, with no origin of its hold the record
		// knows: no write of this release holds a task there, since none runs there. A release of it
		// leaves it waiting there for its first act, as a task never held waits.
		if _, err := tx.Exec(ctx, `update plan_tasks set state = 'held', running_kind = '', position = 0, hold_origin_unknown = true
			where issue = $1 and generation = $2 and task = 'a'`, issue.Key, int64(issue.Generation)); err != nil {
			t.Fatal(err)
		}
		must(t, records.ReleaseTask(ctx, tx, a))
		if released := taskOf(t, tx, issue.Key, issue.Generation, "a"); released.State != record.TaskWaiting || released.Place.Started() ||
			released.HoldReason != "" || released.HoldOriginUnknown {
			t.Fatalf("the release of a task an older release held at no act reads %+v, want waiting at no act with no hold reason", released)
		}
		if got, err := records.PullRequestOfTask(ctx, tx, a); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestOfTask before a run = %+v, %v; want #%d", got, err, pr.Number)
		}
		if got, err := records.PullRequestRowOfTask(ctx, tx, a); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestRowOfTask before a run = %+v, %v; want #%d", got, err, pr.Number)
		}
		must(t, records.StopTask(ctx, tx, b, "stopped before its first run"))
		if stopped := taskOf(t, tx, issue.Key, issue.Generation, "b"); stopped.State != record.TaskStopped || stopped.Place.Started() {
			t.Fatalf("the pre-run stop reads %+v, want stopped at no act", stopped)
		}
		noRuns()

		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
		started, err := records.StartRun(ctx, tx, a, place, record.RunStart{Claim: "legion-legion-legion-208-implementer", StartedAt: at,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "first-run", Task: ref.Task().String(), Kind: ref.Kind(), Step: ref.Position(), Generation: ref.Generation(), StartedAt: &at}
			}})
		must(t, err)
		ref := started.Ref
		if ref == (record.StepRef{}) || ref.Task() != a || ref.Starts() != 1 {
			t.Fatalf("the first start issued %+v, want a non-zero reference to attempt 1 of %+v", ref, a)
		}
		if got, found, err := records.Run(ctx, tx, ref); err != nil || !found || got.Ref != ref || got.Mark != record.RunOpen {
			t.Fatalf("Run of the first reference = %+v, %t, %v; want its open run", got, found, err)
		}
		if got, err := records.PullRequestOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestOfRun of the first reference = %+v, %v; want #%d", got, err, pr.Number)
		}
		if got, err := records.PullRequestRowOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestRowOfRun of the first reference = %+v, %v; want #%d", got, err, pr.Number)
		}
		if got, ended, err := records.EndRun(ctx, tx, ref, ""); err != nil || !ended || got.Ref != ref || got.Mark != record.RunEnded {
			t.Fatalf("EndRun of the first reference = %+v, %t, %v; want that run ended", got, ended, err)
		}
	})
}
