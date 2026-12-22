package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// S5 (INFRA-3570): an issue a person moved out of the workflow short of its close (backlog, icebox
// or triage) takes no merge at a link or at the boot (recheckMerges): no task's take and no
// issue-final decision enters it into verifying, so no testing status is written over the person's
// move. Each case stands the issue at its last take's moment while a link or this process's boot
// holds the close, then records the person's backlog as admission records a person's move behind
// the engine (recordTheStatusAMoveShows), then clears that hold:
//   - the last take: a stands at its merge, its own pull request merged while the hold stood, and b
//     is done at its merge;
//   - the issue-final decision: a took its own merge early while b, which never started
//     (s5UnstartedB), was unfinished; b was stopped before a's merge and version 2 of the plan
//     dropped it, so no task stands at its merge. b holds no implementation work, which a version
//     may not remove (removalRefusal).
//
// Controls: the issue-final decision whose status reads done, the status the workflow writes itself
// at a derived done (putScopeAt), still enters the issue into verifying once at each door. A done
// takes the issue out of the workflow too (record.OutOfWorkflow), so these cases fail where the
// guard reads that whole rule. The same doors with the issue's status left in the workflow verify
// once in TestALinkThatClearsTheHoldOfAMergeBeforeTheLastEndsItsTaskAndNotTheIssue,
// TestBootRecheckTakesEachTasksSelectedMerge and TestLinkOrBootClearsAnIssueWithNoMergeCandidate.
//
// The fault it catches: a recheck that reads no status of the issue, under which each backlog case
// enters verifying and writes testing over the person's backlog.
func TestAnIssueAPersonMovedOutOfTheWorkflowTakesNoMergeAtALinkOrTheBoot(t *testing.T) {
	t.Parallel()
	mergedAt := stepClock.Add(time.Hour)
	const boot = "s5-moved-out-boot"
	for _, tc := range []struct {
		name string
		// final: the issue-final decision's shape, else the last take's. boot: the boot holds the
		// close and its fact clears it, else a link holds it and the link's merge clears it.
		final, boot bool
		// status is the status recorded on the issue before the door; verifies says the door enters
		// the issue into verifying once.
		status   string
		verifies bool
	}{
		{name: "the-last-take/link/backlog", status: "backlog"},
		{name: "the-last-take/boot/backlog", boot: true, status: "backlog"},
		{name: "the-issue-final-decision/link/backlog", final: true, status: "backlog"},
		{name: "the-issue-final-decision/boot/backlog", final: true, boot: true, status: "backlog"},
		{name: "the-issue-final-decision/link/the-derived-done", final: true, status: record.DoneStatus, verifies: true},
		{name: "the-issue-final-decision/boot/the-derived-done", final: true, boot: true, status: record.DoneStatus, verifies: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			apply := applyFacts(t, pool, engine)
			var door func() intake.Result
			switch {
			case !tc.final && !tc.boot:
				// As TestALinkThatClearsTheHoldOfAMergeBeforeTheLastEndsItsTaskAndNotTheIssue/linked-merge/the-last.
				pulls := s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), s5Siblings()[1])
				linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
				merged := pulls["a"]
				merged.State, merged.MergeSHA, merged.MergedAt = record.PullRequestMerged, "merge-a", stepClock
				seedPR(t, pool, merged)
			case !tc.final:
				// As TestBootRecheckTakesEachTasksSelectedMerge/the-last.
				s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), s5Siblings()[1], "a")
				merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
				seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceMerge}, merger,
					record.RunEntry{Entry: 1, Task: "Merge the pull request of task a."}, stepClock, true)
			default:
				// As TestLinkOrBootClearsAnIssueWithNoMergeCandidate's linked-merge and boot cases: b never
				// started, and is stopped before a's merge, since a waiting b that needs nothing would start
				// at a's take.
				pulls := s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), s5UnstartedB())
				stopTasks(t, pool, root.Key, root.Generation, "b")
				if tc.boot {
					engine.AwaitBoot("api", boot)
				} else {
					linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
				}
				own := pulls["a"]
				mustSpend(t, "GitHub's merge of a's own pull request", apply("s5-moved-out-a-merged", intake.PullRequestMerged{Repo: own.Repo,
					Number: own.Number, MergeSHA: "merge-a", HeadSHA: "head-a", MergedAt: stepClock.Add(30 * time.Minute)}))
				if a, b := mergeTaskState(t, pool, root, "a"), mergeTaskState(t, pool, root, "b"); a != record.TaskDone || b != record.TaskStopped {
					t.Fatalf("premise: after a's merge a stands %q and b %q, want a done early and b stopped", a, b)
				}
				mustTake(t, "version 2, which drops b", apply("s5-moved-out-version-2", laterVersion(t, root.Key, root.Generation, 2,
					plan.Task{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}}})))
				if n := s5PlanTasks(t, pool, root, "b"); n != 0 {
					t.Fatalf("premise: version 2 left %d rows of b, want b dropped from the plan", n)
				}
			}
			switch {
			case tc.boot && !tc.final:
				// The boot applies with no pass of these tests' own before it, as
				// TestBootRecheckTakesEachTasksSelectedMerge applies it.
				door = func() intake.Result {
					result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{})
					if err != nil {
						t.Fatalf("apply the boot: %v", err)
					}
					return result
				}
			case tc.boot:
				door = func() intake.Result { return apply(boot, intake.DaemonBooted{Boot: 1}) }
			default:
				door = func() intake.Result {
					merged := deployMerged
					merged.MergedAt = mergedAt
					return apply("s5-moved-out-link-merged", merged)
				}
			}
			s5NotVerifying(t, pool, root, "the issue's last take's moment, while a hold stands")
			if tc.status == record.DoneStatus {
				execSQL(t, pool, "update issues set status = $2 where key = $1", root.Key, tc.status)
			} else {
				recordTheStatusAMoveShows(t, pool, root.Key, tc.status)
			}
			mark := lastOutboxID(t, pool)
			mustSpend(t, "the door that clears the hold", door())
			if tc.verifies {
				s5VerifiesOnce(t, pool, root, mark, "the door that cleared the last hold of an issue at its derived done")
				return
			}
			s5NotVerifying(t, pool, root, "the door that cleared the last hold of an issue a person moved to "+tc.status)
			if got := storedIssue(t, pool, root.Key).Status; got != tc.status {
				t.Fatalf("after the door %s's status is %q, want the person's %q", root.Key, got, tc.status)
			}
			if !tc.final {
				if a := mergeTaskState(t, pool, root, "a"); a != record.TaskRunning {
					t.Fatalf("after the door task a stands %q, want running at its merge: an issue moved out of the workflow takes no merge", a)
				}
			}
		})
	}
}

// recordedMerges is a door to the workflow core that keeps the key of each merge event the engine
// raises (CoreEvents.Merge) and hands every event on to the door it wraps.
type recordedMerges struct {
	CoreEvents
	keys []string
}

func (r *recordedMerges) Merge(ctx context.Context, tx pgx.Tx, issue, key, task string, pr *record.PullRequest, cause string, at time.Time) (record.MergeDecision, error) {
	r.keys = append(r.keys, key)
	return r.CoreEvents.Merge(ctx, tx, issue, key, task, pr, cause, at)
}

// rechecksOf is each key of keys that names a merge_recheck or the merge_final of issue
// (recheckMerges).
func rechecksOf(keys []string, issue string) []string {
	var rechecks []string
	for _, key := range keys {
		if strings.HasPrefix(key, "merge_recheck:"+issue+":") || strings.HasPrefix(key, "merge_final:"+issue+":") {
			rechecks = append(rechecks, key)
		}
	}
	return rechecks
}

// S5 (INFRA-3570): a change of the links of an issue at work, no task of which stands at its merge
// and whose tasks have not all finished their steps, asks the workflow core nothing (recheckMerges):
// no task's merge is to recheck, and the core's issue-final decision decides nothing while a task is
// unfinished, so the engine loads no core for it. a and b both work at their first steps; the link of
// acme/deploy#6990 and its read each judge the issue's merge wait again (judgeMergeWait).
//
// Control: the same door once every selected task is finished, a done at its merge after its early
// take and b, which never started (s5UnstartedB) and was stopped before a's merge, dropped by
// version 2, asks the core's issue-final decision (merge_final), which enters the issue into
// verifying once: the recorder sees the ask the case at work must not make.
//
// The fault it catches: a recheck that asks the issue-final decision of every issue no task of which
// stands at its merge, under which the link and its read of the issue at work each load the core.
func TestALinkChangeOfAnIssueAtWorkAsksTheCoreNoMergeRecheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		finished bool
	}{
		{name: "at-work"},
		{name: "every-task-finished", finished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			door := &recordedMerges{CoreEvents: engine.coreEvents}
			engine.coreEvents = door
			root := stepRoot(t, pool, phase.Implementing)
			apply := applyFacts(t, pool, engine)
			if !tc.finished {
				s5Merges(t, pool, root, s5TaskA(record.TaskRunning, stepPlace(1)), s5Siblings()[0])
				linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
				if a, b := mergeTaskState(t, pool, root, "a"), mergeTaskState(t, pool, root, "b"); a != record.TaskRunning || b != record.TaskRunning {
					t.Fatalf("premise: after the link a stands %q and b %q, want both running at their first steps", a, b)
				}
				if asked := rechecksOf(door.keys, root.Key); len(asked) != 0 {
					t.Fatalf("the link of %s and its read asked the workflow core %v, want nothing: no task of %s stands at its merge and its tasks still work",
						linkedPR, asked, root.Key)
				}
				return
			}
			pulls := s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), s5UnstartedB())
			stopTasks(t, pool, root.Key, root.Generation, "b")
			linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
			own := pulls["a"]
			mustSpend(t, "GitHub's merge of a's own pull request", apply("s5-asks-a-merged", intake.PullRequestMerged{Repo: own.Repo,
				Number: own.Number, MergeSHA: "merge-a", HeadSHA: "head-a", MergedAt: stepClock.Add(30 * time.Minute)}))
			mustTake(t, "version 2, which drops b", apply("s5-asks-version-2", laterVersion(t, root.Key, root.Generation, 2,
				plan.Task{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}}})))
			if a, n := mergeTaskState(t, pool, root, "a"), s5PlanTasks(t, pool, root, "b"); a != record.TaskDone || n != 0 {
				t.Fatalf("premise: a stands %q and version 2 left %d rows of b, want a done at its merge and b dropped", a, n)
			}
			asked, mark := len(door.keys), lastOutboxID(t, pool)
			merged := deployMerged
			merged.MergedAt = stepClock.Add(time.Hour)
			mustSpend(t, "the merge of "+linkedPR, apply("s5-asks-link-merged", merged))
			final := fmt.Sprintf("merge_final:%s:%d", root.Key, root.Generation)
			if got := rechecksOf(door.keys[asked:], root.Key); !slices.Contains(got, final) {
				t.Fatalf("the merge of %s asked the workflow core %v, want its issue-final decision %s: every selected task of %s is finished",
					linkedPR, got, final, root.Key)
			}
			s5VerifiesOnce(t, pool, root, mark, "the merge of the link that held the issue-final decision")
		})
	}
}
