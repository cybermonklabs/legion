package workflow

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements nothing: its one step is the planner's, and the planner names no commit (the route
// asks a commit of the implementer, the merger and a deployment's roles alone, api/handoff.go). A's
// branch holds nothing its base lacks, so the outbox opened no pull request of A
// (daemon/outbox_task_branch.go's openTaskPullRequest), which the deleted row stands for, and A's
// pass is taken at an empty passed head. B, the reviewing task, needs A. A task that passes at no commit
// finishes with no work to join: B's join takes the head of each other input and none of A's, and
// is made at the base where no input holds a head. Once A passed, B waits for its join, the
// task_branch row of that join is queued, the join's inputs are ready (record.StoredPlan.JoinInputs,
// which that row reads before it joins), and the end of the join starts B's step.
//
//   - A is B's only input: B's join takes no head. A needs no task here, a line plan validation
//     refuses (plan's noImplementer) and the record holds all the same.
//   - A needs Z, which implements and passed at head-z: B's join takes Z's head, which B reads
//     through A (record.StoredPlan.ImplementationInputs), and none of A's.
//   - The same two with B a tester in place of a reviewer.
//   - The control: A's planner names A's branch head, so B's join takes A's head beside Z's, as
//     the join of an input with a head is made today.
func TestAReviewingTasksJoinProceedsOnceItsInputPassedAtNoCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		viaZ   bool
		named  bool
		tester bool
	}{
		{name: "A is B's only input"},
		{name: "A needs Z, which passed at its head", viaZ: true},
		{name: "B, a tester, has A as its only input", tester: true},
		{name: "B, a tester, needs A, which needs Z", viaZ: true, tester: true},
		{name: "control: A's planner names A's branch head", viaZ: true, named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tasks []planTask
			if tc.viaZ {
				tasks = append(tasks,
					planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, state: record.TaskRunning, place: stepPlace(1)},
					planTask{id: "a", steps: []string{"planner"}, agents: []claim.Agent{"planner-a"}, needs: []string{"z"}, state: record.TaskWaiting})
			} else {
				tasks = append(tasks, planTask{id: "a", steps: []string{"planner"}, agents: []claim.Agent{"planner-a"}, state: record.TaskRunning, place: stepPlace(1)})
			}
			step, agent, role := "reviewer", claim.Agent("rev-b"), claim.RoleReviewer
			if tc.tester {
				step, agent, role = "tester", "test-b", claim.RoleTester
			}
			tasks = append(tasks, planTask{id: "b", steps: []string{step}, agents: []claim.Agent{agent}, needs: []string{"a"}, state: record.TaskWaiting})
			f := newAttestationFixture(t, tasks...)
			key, ownA := f.issue.Key, f.pulls["a"]
			// newAttestationFixture writes a joined head for every task, which no path writes before
			// a task's first join, and B's first join is the one under test.
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				if err := record.NewStore().DeletePullRequest(t.Context(), tx, ownA.Repo, ownA.Number); err != nil {
					return err
				}
				return record.NewStore().SetJoinedHeads(t.Context(), tx, key, f.issue.Generation, "b", "", nil)
			})
			trace := func(event string) map[string]record.PlanTask {
				t.Helper()
				rows := tasksOf(t, f.pool, f.engine, key)
				for _, id := range []string{"z", "a", "b"} {
					if task, ok := rows[id]; ok {
						t.Logf("after %s: %s = state %s, place %+v, wait %q, join attempt %d, passed head %q, joined head %q, joined inputs %v; its task_branch rows' attempts %v",
							event, id, task.State, task.Place, task.StepWait, task.JoinAttempt, task.PassedHead, task.JoinedHead, task.JoinedInputs,
							joinRowAttempts(t, f.pool, key, id))
					}
				}
				return rows
			}
			if tc.viaZ {
				mustTake(t, "Z's implementation", f.complete("z", claim.RoleImplementer, "impl-z", "", "z-report"))
				joinsEndAll(t, f.pool, f.engine)
				deliverStart(t, f.pool, key, "a", claim.RolePlanner)
			}
			before := trace("A's start")["a"]

			planned := completedBy(t, key, claim.RolePlanner, "planner-a", "a", "")
			planned.Commit, planned.HandoffRecord = "", "a-plan"
			if tc.named {
				planned.Commit = before.JoinedHead
			}
			planned.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RolePlanner).Entry.Entry
			result, err := completionAnswered(t, f, "a-plan", planned)
			t.Logf("A's planner's report at commit %q: error %v, refusal %+v, unspent %t", planned.Commit, err, result.Refusal, result.Unspent)
			passed := trace("A's planner's report")
			a, b := passed["a"], passed["b"]
			if err != nil || result.Refusal != nil || result.Unspent || !a.State.StepsPassed() || a.PassedHead != planned.Commit {
				t.Fatalf("A's planner's report at commit %q: error %v, refusal %+v; A = state %s, passed head %q; want it taken, A past its steps at passed head %q",
					planned.Commit, err, result.Refusal, a.State, a.PassedHead, planned.Commit)
			}
			if b.State != record.TaskRunning || b.Place != stepPlace(1) || b.StepWait != record.StepWaitJoin ||
				!slices.Contains(joinRowAttempts(t, f.pool, key, "b"), b.JoinAttempt) {
				t.Fatalf("after A's pass B = state %s, place %+v, wait %q, join attempt %d; want it running at its %s %+v, waiting for its join, its task_branch row of that attempt queued",
					b.State, b.Place, b.StepWait, b.JoinAttempt, step, stepPlace(1))
			}

			want := map[string]string{}
			if tc.viaZ {
				want["z"] = passed["z"].PassedHead
			}
			if tc.named {
				want["a"] = a.PassedHead
			}
			inputs, ready := noCommitJoinInputs(t, f, "b")
			t.Logf("B's join inputs: %v, ready %t", inputs, ready)
			if !ready || !maps.Equal(inputs, want) {
				t.Errorf("B's join inputs = %v, ready %t; want %v, ready: the task_branch row joins only once they are ready (daemon/outbox_task_branch.go's taskBranch)",
					inputs, ready, want)
			}

			// The head of B's branch once the outbox made the join, at the base where it takes no head.
			head := "head-b-joined"
			joined := intake.TaskJoined{Issue: key, Generation: f.issue.Generation, Task: "b", Branch: b.BranchOf(key), Needs: b.Needs,
				Attempt: b.JoinAttempt, Head: head, SourceHeads: want, Inputs: maps.Clone(want)}
			ended, err := factAnswered(t, f, fmt.Sprintf("b-joined-%d", b.JoinAttempt), joined)
			t.Logf("the end of B's join at %s from %v: error %v, refusal %+v, unspent %t", head, want, err, ended.Refusal, ended.Unspent)
			after := trace("the end of B's join")["b"]
			starts := startsOfTask(t, f.pool, key, role, "b")
			if err != nil || ended.Refusal != nil || after.State != record.TaskRunning || after.StepWait != record.StepWaitNone ||
				after.JoinedHead != head || len(starts) == 0 {
				t.Errorf("after the end of B's join: error %v, refusal %+v; B = state %s, wait %q, joined head %q, %d %s starts queued; want B running with no wait, joined at %s, its %s's start queued",
					err, ended.Refusal, after.State, after.StepWait, after.JoinedHead, len(starts), step, head, step)
			}
		})
	}
}

// A, the planner alone, passes, and B, which tests and merges, needs A. A task that passes at no
// commit finishes: it has no head of its own to read, so A is done once its needs are done, its
// join is current and every attester of it covered it, and no ancestry read of A is asked. B's
// merge's gate waits for every other task to be done (the workflow core's mergeAttested), so B
// reaches its merge once the read of its own head stands (proveTaskHead).
//
//   - A passes at no commit: A is done at its pass, and no read of A is asked.
//   - The control: A passes at its branch head, which still needs its read, as a pass at a head
//     does today: A stays passed, its read asked, until the read of its head stands.
func TestAMergeTaskReachesItsMergeOnceItsInputPassedAtNoCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		named bool
	}{
		{name: "A passes at no commit"},
		{name: "control: A passes at its branch head", named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"planner"}, agents: []claim.Agent{"planner-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, needs: []string{"a"}, state: record.TaskWaiting})
			key, ownA := f.issue.Key, f.pulls["a"]
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				if err := record.NewStore().DeletePullRequest(t.Context(), tx, ownA.Repo, ownA.Number); err != nil {
					return err
				}
				return record.NewStore().SetJoinedHeads(t.Context(), tx, key, f.issue.Generation, "b", "", nil)
			})
			trace := func(event string) map[string]record.PlanTask {
				t.Helper()
				rows := tasksOf(t, f.pool, f.engine, key)
				for _, id := range []string{"a", "b"} {
					task := rows[id]
					t.Logf("after %s: issue in %s; %s = state %s, place %+v, wait %q, passed head %q, joined head %q, joined inputs %v; reads of its head queued %d",
						event, issueAt(t, f.pool, key), id, task.State, task.Place, task.StepWait, task.PassedHead, task.JoinedHead, task.JoinedInputs,
						noCommitReadsOf(t, f, id))
				}
				return rows
			}

			planned := completedBy(t, key, claim.RolePlanner, "planner-a", "a", "")
			planned.Commit, planned.HandoffRecord = "", "a-plan"
			if tc.named {
				planned.Commit = tasksOf(t, f.pool, f.engine, key)["a"].JoinedHead
			}
			planned.Entry = taskRoleRun(t, f.pool, f.engine, key, "a", claim.RolePlanner).Entry.Entry
			result, err := completionAnswered(t, f, "a-plan", planned)
			t.Logf("A's planner's report at commit %q: error %v, refusal %+v, unspent %t", planned.Commit, err, result.Refusal, result.Unspent)
			a := trace("A's planner's report")["a"]
			if err != nil || result.Refusal != nil || result.Unspent || !a.State.StepsPassed() || a.PassedHead != planned.Commit {
				t.Fatalf("A's planner's report at commit %q: error %v, refusal %+v; A = state %s, passed head %q; want it taken, A past its steps at passed head %q",
					planned.Commit, err, result.Refusal, a.State, a.PassedHead, planned.Commit)
			}
			reads := noCommitReadsOf(t, f, "a")
			if tc.named {
				if a.State != record.TaskPassed || reads == 0 {
					t.Fatalf("A passed at %q is %s with %d reads of its head queued; want it passed, its read asked", a.PassedHead, a.State, reads)
				}
				proveTaskHead(t, f.pool, f.engine, key, "a")
				a = trace("the read of A's head")["a"]
			} else if reads != 0 {
				t.Errorf("after A's pass at no commit %d reads of its head are queued; want none: A has no head of its own", reads)
			}
			if a.State != record.TaskDone {
				t.Errorf("A = state %s at passed head %q; want it done", a.State, a.PassedHead)
			}

			b := tasksOf(t, f.pool, f.engine, key)["b"]
			want := map[string]string{}
			if tc.named {
				want["a"] = a.PassedHead
			}
			if inputs, ready := noCommitJoinInputs(t, f, "b"); !ready || !maps.Equal(inputs, want) {
				t.Errorf("B's join inputs = %v, ready %t; want %v, ready", inputs, ready, want)
			}
			head := f.pulls["b"].HeadSHA
			ended, err := factAnswered(t, f, fmt.Sprintf("b-joined-%d", b.JoinAttempt), intake.TaskJoined{Issue: key, Generation: f.issue.Generation,
				Task: "b", Branch: b.BranchOf(key), Needs: b.Needs, Attempt: b.JoinAttempt, Head: head, SourceHeads: want, Inputs: maps.Clone(want)})
			b = trace("the end of B's join")["b"]
			if err != nil || ended.Refusal != nil || b.State != record.TaskRunning || b.StepWait != record.StepWaitNone ||
				len(startsOfTask(t, f.pool, key, claim.RoleTester, "b")) == 0 {
				t.Fatalf("after the end of B's join at %s: error %v, refusal %+v; B = state %s, wait %q; want B's tester started", head, err, ended.Refusal, b.State, b.StepWait)
			}
			deliverStart(t, f.pool, key, "b", claim.RoleTester)
			mustTake(t, "B's tester's pass", f.complete("b", claim.RoleTester, "test-b", "pass", "b-tested"))
			trace("B's tester's pass")
			proveTaskHead(t, f.pool, f.engine, key, "b")
			b = trace("the read of B's head")["b"]
			merge := record.TaskPlace{Kind: record.PlaceMerge}
			if at := issueAt(t, f.pool, key); at != phase.Merging || b.State != record.TaskRunning || b.Place != merge ||
				len(startsOfTask(t, f.pool, key, claim.RoleMerger, "b")) != 1 {
				t.Errorf("after the read of B's head the issue stands in %s and B is %s at %+v, wait %q, with %d merger starts; want merging, B running at its merge %+v, one merger start",
					at, b.State, b.Place, b.StepWait, len(startsOfTask(t, f.pool, key, claim.RoleMerger, "b")), merge)
			}
		})
	}
}

// A implements; M, the task that merges, needs A and its one step is the planner's. A person merges
// A's pull request into main, so M's branch holds nothing main lacks and the outbox opens no pull
// request of M (daemon/outbox_task_branch.go's openTaskPullRequest; M's row is deleted as the state
// it leaves). M's planner passes at no commit, which is M's last step: M has no head of its own, so
// its merge's gate asks no read of it and opens once every other task is done and M's join is current
// and attested (the workflow core's mergeAttested). M reaches its merge, its merger's report asks the
// read of M's branch (the workflow core's read_branch), and once that read finds nothing main lacks
// the merge finishes, M having nothing to merge: the issue stands in verifying.
//
// The control: M's planner names M's branch head, which still needs its read and a current head at
// the gate, as today: M waits at its gate with its read asked until the read of its head stands.
func TestAMergeTaskThatPassedAtNoCommitReachesItsMergeAndItsMergerFinishesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		named bool
	}{
		{name: "M passes at no commit"},
		{name: "control: M passes at its branch head", named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "m", steps: []string{"planner"}, agents: []claim.Agent{"planner-m"}, needs: []string{"a"}, state: record.TaskWaiting})
			key, ownM, pullA := f.issue.Key, f.pulls["m"], f.pulls["a"]
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				if err := record.NewStore().DeletePullRequest(t.Context(), tx, ownM.Repo, ownM.Number); err != nil {
					return err
				}
				return record.NewStore().SetJoinedHeads(t.Context(), tx, key, f.issue.Generation, "m", "", nil)
			})
			apply := applyFactsRaw(t, f.pool, f.engine)
			merge := record.TaskPlace{Kind: record.PlaceMerge}
			trace := func(event string) record.PlanTask {
				t.Helper()
				m := tasksOf(t, f.pool, f.engine, key)["m"]
				t.Logf("after %s: issue in %s; M = state %s, place %+v, wait %q, passed head %q, joined head %q, joined inputs %v; reads of its head queued %d; merger starts %d",
					event, issueAt(t, f.pool, key), m.State, m.Place, m.StepWait, m.PassedHead, m.JoinedHead, m.JoinedInputs,
					noCommitReadsOf(t, f, "m"), len(startsOfTask(t, f.pool, key, claim.RoleMerger, "m")))
				return m
			}

			mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
			mustTake(t, "a person's merge of A's pull request into main", apply("merged-a", intake.PullRequestMerged{
				Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
			joinsEndAll(t, f.pool, f.engine)
			deliverStart(t, f.pool, key, "m", claim.RolePlanner)
			planned := completedBy(t, key, claim.RolePlanner, "planner-m", "m", "")
			planned.Commit, planned.HandoffRecord = "", "m-plan"
			if tc.named {
				planned.Commit = tasksOf(t, f.pool, f.engine, key)["m"].JoinedHead
			}
			planned.Entry = taskRoleRun(t, f.pool, f.engine, key, "m", claim.RolePlanner).Entry.Entry
			result, err := completionAnswered(t, f, "m-plan", planned)
			t.Logf("M's planner's report at commit %q: error %v, refusal %+v, unspent %t", planned.Commit, err, result.Refusal, result.Unspent)
			m := trace("M's planner's report")
			if err != nil || result.Refusal != nil || result.Unspent || m.PassedHead != planned.Commit {
				t.Fatalf("M's planner's report at commit %q: error %v, refusal %+v; M's passed head %q; want it taken at that head",
					planned.Commit, err, result.Refusal, m.PassedHead)
			}
			if tc.named {
				if m.Place == merge || m.StepWait != record.StepWaitAttestation || noCommitReadsOf(t, f, "m") == 0 {
					t.Fatalf("M passed at %q stands at %+v, wait %q, with %d reads of its head queued; want it at its gate, waiting for attestation, its read asked",
						m.PassedHead, m.Place, m.StepWait, noCommitReadsOf(t, f, "m"))
				}
				proveTaskHead(t, f.pool, f.engine, key, "m")
				m = trace("the read of M's head")
			} else if reads := noCommitReadsOf(t, f, "m"); reads != 0 {
				t.Errorf("after M's pass at no commit %d reads of its head are queued; want none: M has no head of its own", reads)
			}
			if at := issueAt(t, f.pool, key); at != phase.Merging || m.State != record.TaskRunning || m.Place != merge ||
				len(startsOfTask(t, f.pool, key, claim.RoleMerger, "m")) != 1 {
				t.Fatalf("the issue stands in %s and M is %s at %+v, wait %q, with %d merger starts; want merging, M running at its merge %+v, one merger start",
					at, m.State, m.Place, m.StepWait, len(startsOfTask(t, f.pool, key, claim.RoleMerger, "m")), merge)
			}

			deliverStart(t, f.pool, key, "m", claim.RoleMerger)
			run := taskRoleRun(t, f.pool, f.engine, key, "m", claim.RoleMerger)
			report := completedBy(t, key, claim.RoleMerger, "merger", "m", "")
			report.Claim, report.Entry, report.HandoffRecord = run.Claim, run.Entry.Entry, "merger-report"
			reported := apply("merger-report", report)
			mustTake(t, "M's merger's report", reported)
			answerBranchReadClear(t, f, apply, "m", "head-m", "the merger's report")
			m = trace("the merger's report and the read of M's branch")
			issue := storedIssue(t, f.pool, key)
			t.Logf("the merger's report: refusal %+v, unspent %t, duplicate %t; issue in %s at %s", reported.Refusal, reported.Unspent, reported.Duplicate,
				issue.Phase, issue.Status)
			if reported.Refusal != nil || reported.Unspent || issue.Phase != phase.Verifying || m.State != record.TaskDone || m.Place != merge {
				t.Errorf("after the merger's report (refusal %+v, unspent %t) the issue stands in %s and M is %s at %+v; want the report taken, the issue in verifying and M done at its merge",
					reported.Refusal, reported.Unspent, issue.Phase, m.State, m.Place)
			}
		})
	}
}

// noCommitReadsOf counts the queued ancestry reads of task's head (record.TaskBranch's
// ReadAttestations rows).
func noCommitReadsOf(t *testing.T, f *attestationFixture, task string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'task_branch' and issue = $1 and payload->>'task' = $2
		and coalesce((payload->>'readAttestations')::boolean, false)`, f.issue.Key, task).Scan(&n); err != nil {
		t.Fatalf("read the queued reads of task %s's head: %v", task, err)
	}
	return n
}

// noCommitJoinInputs is the inputs the join of task takes now and whether they are ready, as the
// task_branch row of that join reads them (record.StoredPlan.JoinInputs).
func noCommitJoinInputs(t *testing.T, f *attestationFixture, task string) (map[string]string, bool) {
	t.Helper()
	var inputs map[string]string
	var ready bool
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, f.issue.Generation)
		if err != nil {
			return err
		}
		inputs, ready = stored.JoinInputs(task)
		return nil
	})
	return inputs, ready
}
