package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// S5 (INFRA-3570): each automatic take of a merge the engine still makes outside the transition
// into verifying ends only its own task where that merge is before the last (several merges, PLANS
// D2), and lets the issue enter verifying only at the last selected task's merge. The tests below
// cover the engine's own callers of the take: the engine-written entry into merging
// (startMove's mergeClosesAtMove and closeMerged), the take of a lingering tree's member
// (takeMerge's lingering branch), the link recheck (closeAwaitingMerge) and the boot's sweep
// (sweepMerged). GitHub's merge event itself is several merges' own test.

// s5Sibling is how a case places task b beside task a, whose own pull request merges to main: still
// at work, so a's merge is before the last (early); done at its merge with its own pull request
// merged, so a's is the last; at its merge with its own pull request merged too; or absent, so a is
// the plan's one task.
type s5Sibling struct {
	name  string
	b     *planTask
	early bool
}

func s5BesideA(state record.TaskState, place record.TaskPlace) *planTask {
	return &planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: state, place: place}
}

var s5AtMergePlace = record.TaskPlace{Kind: record.PlaceMerge}

// s5Siblings are the cases every door runs: b still working at its first step, b done at its merge,
// and a plan of a alone.
func s5Siblings() []s5Sibling {
	return []s5Sibling{
		{name: "before-the-last", early: true, b: s5BesideA(record.TaskRunning, stepPlace(1))},
		{name: "the-last", b: s5BesideA(record.TaskDone, s5AtMergePlace)},
		{name: "the-only-task"},
	}
}

// s5TaskA is task a, one implementer's step, standing as state at place.
func s5TaskA(state record.TaskState, place record.TaskPlace) planTask {
	return planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: state, place: place}
}

// s5Merges seeds issue's plan at its generation: a, and the sibling's b where it has one, each
// needing no other task, so each merges its own pull request; each task's own open pull request on
// a branch of its own (#44 for a, #45 for b, at head-<task>, into main); a task at its merge with
// its steps passed at that head; the run started on the line of the retro beside the merge; and the
// pull request of each task of merged, and of a b done at its merge, merged to main (merge-<task>,
// at stepClock). It answers each task's pull request as seeded.
func s5Merges(t *testing.T, pool *pgxpool.Pool, issue record.Issue, a planTask, sibling s5Sibling, merged ...string) map[string]record.PullRequest {
	t.Helper()
	tasks := []planTask{a}
	if sibling.b != nil {
		tasks = append(tasks, *sibling.b)
		if sibling.b.state == record.TaskDone {
			merged = append(merged, sibling.b.id)
		}
	}
	seedTasks(t, pool, issue.Key, issue.Generation, tasks...)
	records := record.NewStore()
	pulls := map[string]record.PullRequest{}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		// The issue's branch holds only its tasks' own pull requests, not stepRoot's #42.
		if err := records.DeletePullRequest(ctx, tx, "sjawhar/legion", 42); err != nil {
			return err
		}
		for i, task := range tasks {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, task.id))
			if err != nil {
				return err
			}
			pulls[task.id] = record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 44 + i,
				Branch: branch, Base: "main", HeadSHA: "head-" + task.id, Failing: []string{}}
			if task.place.Kind == record.PlaceMerge {
				if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task.id, "head-"+task.id); err != nil {
					return err
				}
			}
		}
		return records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, stepClock, true)
	})
	for _, id := range merged {
		pr := pulls[id]
		pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, "merge-"+id, stepClock
		pulls[id] = pr
	}
	for _, task := range tasks {
		seedPR(t, pool, pulls[task.id])
	}
	return pulls
}

// s5EndsOnlyItsTask fails unless what came after mark ended a alone: a done, b still running, the
// issue standing at want, where b puts it, and at status, written by no status write after mark,
// with no merger of a started and no read of the close's checks queued.
func s5EndsOnlyItsTask(t *testing.T, pool *pgxpool.Pool, issue record.Issue, status string, mark int64, want phase.Phase, after string) {
	t.Helper()
	if a := mergeTaskState(t, pool, issue, "a"); a != record.TaskDone {
		t.Fatalf("after %s task a stands %q, want done: its own pull request merged to main", after, a)
	}
	if b := mergeTaskState(t, pool, issue, "b"); b != record.TaskRunning {
		t.Fatalf("after %s task b stands %q, want running: a merge before the last ends its own task alone", after, b)
	}
	if got := storedIssue(t, pool, issue.Key); got.Phase != want || got.Status != status {
		t.Fatalf("after %s %s stands %s at status %q, want %s at %q: a merge before the last does not move the issue", after, issue.Key, got.Phase, got.Status, want, status)
	}
	if writes := rowsSince(t, pool, issue.Key, "dispatch_status", mark); len(writes) != 0 {
		t.Fatalf("after %s %s has %d status writes, want none", after, issue.Key, len(writes))
	}
	if reads := rowsSince(t, pool, issue.Key, string(record.OutboxKindCloseRead), mark); len(reads) != 0 {
		t.Fatalf("after %s %s queued %d reads of its close's checks, want none: its close does not wait yet", after, issue.Key, len(reads))
	}
	for _, start := range supervisesSince(t, pool, issue.Key, mark) {
		if start.Op == "start" && start.Role == claim.RoleMerger && start.PlanTask == "a" {
			t.Fatalf("after %s a merger of a started: %+v; want none for a merge already made", after, start)
		}
	}
}

// s5VerifiesOnce fails unless what came after mark entered the issue into verifying once: it stands
// in verifying with a done, its architect told close-waits once and its status written testing once.
func s5VerifiesOnce(t *testing.T, pool *pgxpool.Pool, issue record.Issue, mark int64, after string) {
	t.Helper()
	if a := mergeTaskState(t, pool, issue, "a"); a != record.TaskDone {
		t.Fatalf("after %s task a stands %q, want done", after, a)
	}
	if got := storedIssue(t, pool, issue.Key); got.Phase != phase.Verifying || got.Status != "testing" {
		t.Fatalf("after %s %s stands %s at status %q, want verifying at testing: the last selected task merged", after, issue.Key, got.Phase, got.Status)
	}
	if waits := noticesOf(t, pool, issue.Key, "close-waits"); len(waits) != 1 {
		t.Fatalf("after %s %s's close-waits notices are %+v, want one: the issue entered verifying once", after, issue.Key, waits)
	}
	testing := 0
	for _, write := range statusWrites(t, pool, issue.Key) {
		if write.Status == "testing" {
			testing++
		}
	}
	if testing != 1 {
		t.Fatalf("after %s %s has %d testing status writes, want one", after, issue.Key, testing)
	}
	for _, start := range supervisesSince(t, pool, issue.Key, mark) {
		if start.Op == "start" && start.Role == claim.RoleMerger && start.PlanTask == "a" {
			t.Fatalf("after %s a merger of a started: %+v; want none for a merge already made", after, start)
		}
	}
}

// An entry into merging of a task whose own pull request already merged to main takes that merge for
// that task alone: before the last task's merge, a ends done at its merge while b keeps working, and
// the issue stands where b puts it, its status unchanged, with no merger started and no read of its
// close's checks. The last task's merge, and the merge of a plan's one task, verify once. Doors: the
// workflow core's entry (a's implementer reports) and the engine's own written entry (startMove's
// mergeClosesAtMove and its closeMerged), each the move of a's step into its merge.
func TestAMergeEntryBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	for _, door := range []struct {
		name  string
		enter func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
	}{
		{"core-entry", func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
			fact := completedBy(t, key, claim.RoleImplementer, "implementer", "a", "")
			fact.Entry = taskRoleRun(t, pool, engine, key, "a", claim.RoleImplementer).Entry.Entry
			mustTake(t, "a's implementer's report", complete(t, pool, engine, "s5-a-implemented", fact))
			finishRetroWalkAncestry(t, pool, engine, key, "a")
		}},
		{"handed-entry", func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
			taskMovesRaw(t, pool, engine, key, "a", TriggerImplementationReady, "")
		}},
	} {
		for _, sibling := range s5Siblings() {
			t.Run(door.name+"/"+sibling.name, func(t *testing.T) {
				t.Parallel()
				pool, engine := migratedPool(t), noCheckEngine()
				root := stepRoot(t, pool, phase.Implementing)
				s5Merges(t, pool, root, s5TaskA(record.TaskRunning, stepPlace(1)), sibling, "a")
				bootBefore(t, pool, engine)
				status, mark := storedIssue(t, pool, root.Key).Status, lastOutboxID(t, pool)
				door.enter(t, pool, engine, root.Key)
				if sibling.early {
					s5EndsOnlyItsTask(t, pool, root, status, mark, phase.Implementing, "a's entry into its merge")
					return
				}
				s5VerifiesOnce(t, pool, root, mark, "a's entry into its merge")
			})
		}
	}
}

// GitHub's merge of the own pull request of a task standing at its merge takes it for that task
// alone: before the last task's merge, a ends done while b keeps working and the issue stands where
// b puts it, its status unchanged; the same merge under another intake key changes nothing more. The
// last task's merge, and the merge of a plan's one task, verify once.
func TestAMergeBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	for _, sibling := range s5Siblings() {
		t.Run(sibling.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling)
			apply := applyFacts(t, pool, engine)
			bootBefore(t, pool, engine)
			status, mark := storedIssue(t, pool, root.Key).Status, lastOutboxID(t, pool)
			merged := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-a", HeadSHA: "head-a", MergedAt: stepClock}
			mustSpend(t, "GitHub's merge of a's pull request", apply("s5-merged-a", merged))
			after := "GitHub's merge of a's pull request"
			if !sibling.early {
				s5VerifiesOnce(t, pool, root, mark, after)
				return
			}
			s5EndsOnlyItsTask(t, pool, root, status, mark, phase.Implementing, after)
			mustSpend(t, "the same merge under another intake key", apply("s5-merged-a-again", merged))
			s5EndsOnlyItsTask(t, pool, root, status, mark, phase.Implementing, "the same merge under another intake key")
		})
	}
}

// A merge that lands while the tree lingers, of the own pull request of a member's task at its merge
// (takeMerge's lingering branch, which writes the move and the status itself), ends that task alone
// before the last: a done, b where it stood, the member standing where b puts it, its status
// unwritten. The last task's merge, and that of a plan's one task, stand the member in verifying,
// its status testing, once.
func TestALingeringMembersMergeBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	for _, sibling := range s5Siblings() {
		t.Run(sibling.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			until := mergeCloseNow.Add(time.Hour)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 7, Status: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {})
			s5Merges(t, pool, child, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling)
			engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
				Clock: func() time.Time { return mergeCloseNow }}, nil, testCore)
			status, mark := storedIssue(t, pool, child.Key).Status, lastOutboxID(t, pool)
			// GitHub's merge carries no time here: the tree's run started at stepClock, after this rig's clock.
			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "github", "s5-merged-a",
				intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 44, MergeSHA: "merge-a", HeadSHA: "head-a"}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply a's merge in the lingering tree: %v", err)
			}
			if sibling.early {
				s5EndsOnlyItsTask(t, pool, child, status, mark, phase.Implementing, "a's merge in the lingering tree")
				return
			}
			s5VerifiesOnce(t, pool, child, mark, "a's merge in the lingering tree")
		})
	}
}

// A merge of a task's own pull request recorded while a link held the issue's close is taken when the
// link stops holding it, through the link's merge by GitHub's event or by a read of the link
// (judgeMergeWait's closeAwaitingMerge): before the last task's merge it ends a alone, b keeps
// working and the issue stands where b puts it, its status unchanged; at the last task's merge, and
// at a plan's one task's, the issue verifies once.
func TestALinkThatClearsTheHoldOfAMergeBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	mergedAt := stepClock.Add(time.Hour)
	for _, door := range []struct {
		name  string
		clear func(apply func(string, intake.Fact) intake.Result) intake.Result
	}{
		{"linked-merge", func(apply func(string, intake.Fact) intake.Result) intake.Result {
			merged := deployMerged
			merged.MergedAt = mergedAt
			return apply("s5-link-merged", merged)
		}},
		{"link-read-merged", func(apply func(string, intake.Fact) intake.Result) intake.Result {
			return apply("s5-link-read-merged", mergedDeployRead("LEGION-208", mergedAt, mergedAt.Add(time.Minute)))
		}},
	} {
		for _, sibling := range s5Siblings() {
			t.Run(door.name+"/"+sibling.name, func(t *testing.T) {
				t.Parallel()
				pool, engine := migratedPool(t), noCheckEngine()
				root := stepRoot(t, pool, phase.Implementing)
				pulls := s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling)
				apply := applyFacts(t, pool, engine)
				linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
				// a's pull request merged while the link held the close, as the release before took it.
				merged := pulls["a"]
				merged.State, merged.MergeSHA, merged.MergedAt = record.PullRequestMerged, "merge-a", stepClock
				seedPR(t, pool, merged)
				if a := mergeTaskState(t, pool, root, "a"); a != record.TaskRunning {
					t.Fatalf("premise: a stands %q before the link stops holding, want running at its merge", a)
				}
				status, mark := storedIssue(t, pool, root.Key).Status, lastOutboxID(t, pool)
				mustSpend(t, "the link's merge", door.clear(apply))
				if sibling.early {
					s5EndsOnlyItsTask(t, pool, root, status, mark, phase.Implementing, "the merge of the link that held the close")
					return
				}
				s5VerifiesOnce(t, pool, root, mark, "the merge of the link that held the close")
			})
		}
	}
}

// The boot's sweep takes the merge of each task that stands at its merge with its own pull request
// already merged to main, each through its own merge run's pull request: a while b still works ends
// a alone, b running and the issue standing where b puts it, its status unchanged; a and b both at
// their merges both end, and the issue verifies once; the last task's merge, and a plan's one task's,
// verify once.
func TestBootRecheckTakesEachTasksSelectedMerge(t *testing.T) {
	t.Parallel()
	for _, sibling := range append(s5Siblings(), s5Sibling{name: "both-at-their-merges", b: s5BesideA(record.TaskRunning, s5AtMergePlace)}) {
		t.Run(sibling.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			merged := []string{"a"}
			atMerge := []string{"a"}
			if sibling.b != nil && sibling.b.state == record.TaskRunning && sibling.b.place == s5AtMergePlace {
				merged, atMerge = append(merged, "b"), append(atMerge, "b")
			}
			s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling, merged...)
			for i, task := range atMerge {
				merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber+i))
				seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: task, Kind: record.PlaceMerge}, merger,
					record.RunEntry{Entry: int64(i + 1), Task: "Merge the pull request of task " + task + "."}, stepClock, true)
			}
			status, mark := storedIssue(t, pool, root.Key).Status, lastOutboxID(t, pool)
			// The boot applies with no pass of these tests' own before it: that pass reopens runs the
			// release before left, and two tasks at their merges are this boot's to take.
			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			if sibling.early {
				s5EndsOnlyItsTask(t, pool, root, status, mark, phase.Implementing, "the boot")
				return
			}
			if sibling.b != nil {
				if b := mergeTaskState(t, pool, root, "b"); b != record.TaskDone {
					t.Fatalf("after the boot task b stands %q, want done", b)
				}
			}
			s5VerifiesOnce(t, pool, root, mark, "the boot")
		})
	}
}
