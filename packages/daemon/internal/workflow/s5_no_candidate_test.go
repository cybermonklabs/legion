package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// S5 (INFRA-3570, s5-plan.md:74,103,105,173): once no task of an issue stands at its merge, the
// workflow core's issue-final decision alone moves the issue into verifying. Task a takes its own
// merge early, while b, which never started (s5UnstartedB), is unfinished, and the owner cancels b:
// b's stop, before a's merge, and version 2 of the plan, which holds a alone. b holds no
// implementation work, which a version may not remove (removalRefusal). No task is left at its
// merge, so no merge recheck of a task can move the issue; where a link or this process's boot held
// the close, the door that clears the last hold (the link's merge by GitHub's event, the read of the
// link merged, the boot) enters the issue into verifying once, with no second take, no merger and no
// second taken merge.
//
// Controls: b still selected and running at its first step, so the issue has unfinished work, and
// another hold of the close that still stands (the boot, still to apply after the link merged; or
// an open link the boot finds), so the issue cannot verify. Where the boot was the hold left, its
// fact then verifies once.
//
// The fault it catches: the recheck of the issue's merges returning when no task stands at its merge
// (recheckMerges before the issue-final decision), under which a, the plan's last selected task,
// stands done with its merge taken and the issue never enters verifying.
func TestLinkOrBootClearsAnIssueWithNoMergeCandidate(t *testing.T) {
	t.Parallel()
	mergedAt := stepClock.Add(time.Hour)
	const boot = "s5-no-candidate-boot"
	bootFact := func(links *intake.BootLinks) func(apply func(string, intake.Fact) intake.Result) intake.Result {
		return func(apply func(string, intake.Fact) intake.Result) intake.Result {
			return apply(boot, intake.DaemonBooted{Boot: 1, Links: links})
		}
	}
	other := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7000}
	for _, tc := range []struct {
		name string
		// link: a link holds the close from before a's merge. bootHolds: this process's boot is
		// still to apply until clear (or after it, where boot alone clears it). namesOther: a run of
		// the plan names other, the link the boot finds open, so it holds the close (s5NamesLink).
		link, bootHolds, namesOther bool
		// cancel: b is stopped and version 2 drops it.
		cancel bool
		clear  func(apply func(string, intake.Fact) intake.Result) intake.Result
		// verifies: clear enters the issue into verifying; bootAfter: where it does not, the boot
		// applies next and does.
		verifies, bootAfter bool
	}{
		{name: "linked-merge", link: true, cancel: true, verifies: true, clear: func(apply func(string, intake.Fact) intake.Result) intake.Result {
			merged := deployMerged
			merged.MergedAt = mergedAt
			return apply("s5-no-candidate-link-merged", merged)
		}},
		{name: "link-read-merged", link: true, cancel: true, verifies: true, clear: func(apply func(string, intake.Fact) intake.Result) intake.Result {
			return apply("s5-no-candidate-link-read", mergedDeployRead("LEGION-208", mergedAt, mergedAt.Add(time.Minute)))
		}},
		{name: "boot", bootHolds: true, cancel: true, verifies: true, clear: bootFact(nil)},
		{name: "linked-merge/b-still-selected", link: true, clear: func(apply func(string, intake.Fact) intake.Result) intake.Result {
			merged := deployMerged
			merged.MergedAt = mergedAt
			return apply("s5-no-candidate-link-merged", merged)
		}},
		{name: "boot/b-still-selected", bootHolds: true, clear: bootFact(nil)},
		{name: "linked-merge/the-boot-still-holds", link: true, bootHolds: true, cancel: true, bootAfter: true,
			clear: func(apply func(string, intake.Fact) intake.Result) intake.Result {
				merged := deployMerged
				merged.MergedAt = mergedAt
				return apply("s5-no-candidate-link-merged", merged)
			}},
		{name: "boot/finds-another-open-link", bootHolds: true, namesOther: true, cancel: true, clear: bootFact(&intake.BootLinks{
			Issues: map[string]intake.IssueLinks{"LEGION-208": {Seq: 2, Links: []intake.PullRequestLink{other}}},
			Reads:  []intake.PullRequestLinkReadDone{linkRead("LEGION-208", other.Repo, other.Number, record.PullRequestOpen, "fix/other")}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			sibling, b := s5Siblings()[0], record.TaskRunning
			if tc.cancel {
				sibling, b = s5UnstartedB(), record.TaskStopped
			}
			pulls := s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling)
			if tc.cancel {
				stopTasks(t, pool, root.Key, root.Generation, "b")
			}
			apply := applyFacts(t, pool, engine)
			if tc.link {
				s5LinkDeploy(t, pool, apply, root.Key, 2)
			}
			if tc.namesOther {
				s5NamesLink(t, pool, root.Key, other)
			}
			if tc.bootHolds {
				engine.AwaitBoot("api", boot)
			}
			own := pulls["a"]
			mustSpend(t, "GitHub's merge of a's own pull request", apply("s5-no-candidate-a-merged", intake.PullRequestMerged{Repo: own.Repo,
				Number: own.Number, MergeSHA: "merge-a", HeadSHA: "head-a", MergedAt: stepClock.Add(30 * time.Minute)}))
			if gotA, gotB := mergeTaskState(t, pool, root, "a"), mergeTaskState(t, pool, root, "b"); gotA != record.TaskDone || gotB != b {
				t.Fatalf("premise: after a's merge a stands %q and b %q, want a done early and b %q", gotA, gotB, b)
			}
			if tc.cancel {
				mustTake(t, "version 2, which drops b", apply("s5-no-candidate-version-2", laterVersion(t, root.Key, root.Generation, 2,
					plan.Task{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}}})))
				if n := s5PlanTasks(t, pool, root, "b"); n != 0 {
					t.Fatalf("premise: version 2 left %d rows of b, want b dropped from the plan", n)
				}
			}
			s5NotVerifying(t, pool, root, "the cancel of b, while a hold stands")
			mark := lastOutboxID(t, pool)
			mustSpend(t, "the door that clears the hold", tc.clear(apply))
			if !tc.verifies {
				s5NotVerifying(t, pool, root, "the hold's door, while the issue still has a hold or unfinished work")
				if !tc.bootAfter {
					return
				}
				mustSpend(t, "the boot, the hold left", bootFact(nil)(apply))
			}
			s5VerifiesOnce(t, pool, root, mark, "the door that cleared the last hold")
			if n := s5TakenMerges(t, pool, root); n != 1 {
				t.Fatalf("%s holds %d taken merges, want a's alone: the move into verifying takes no merge", root.Key, n)
			}
			for _, start := range supervisesSince(t, pool, root.Key, mark) {
				if start.Op == "start" && start.Role == claim.RoleMerger {
					t.Fatalf("the move into verifying started a merger: %+v; want none", start)
				}
			}
		})
	}
}

// s5NotVerifying fails unless issue stands out of verifying after after, its architect told no
// close-waits and its status written testing never.
func s5NotVerifying(t *testing.T, pool *pgxpool.Pool, issue record.Issue, after string) {
	t.Helper()
	if got := storedIssue(t, pool, issue.Key); got.Phase == phase.Verifying || got.OwnState == record.IssueVerifying {
		t.Fatalf("after %s %s stands in %s (own state %q), want it out of verifying", after, issue.Key, got.Phase, got.OwnState)
	}
	if waits := noticesOf(t, pool, issue.Key, "close-waits"); len(waits) != 0 {
		t.Fatalf("after %s %s's close-waits notices are %+v, want none", after, issue.Key, waits)
	}
	for _, write := range statusWrites(t, pool, issue.Key) {
		if write.Status == "testing" {
			t.Fatalf("after %s %s's status was written testing: %+v", after, issue.Key, write)
		}
	}
}

// s5PlanTasks is the number of rows of task in issue's plan at its generation.
func s5PlanTasks(t *testing.T, pool *pgxpool.Pool, issue record.Issue, task string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		issue.Key, int64(issue.Generation), task).Scan(&n); err != nil {
		t.Fatalf("count the rows of task %s of %s: %v", task, issue.Key, err)
	}
	return n
}

// s5TakenMerges is the number of merges the tasks of issue took at its generation, as the record
// marks each take (record.TakenMergeSource).
func s5TakenMerges(t *testing.T, pool *pgxpool.Pool, issue record.Issue) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where source = $1 and starts_with(event_id, $2)`,
		record.TakenMergeSource, fmt.Sprintf("%s:%d:", issue.Key, issue.Generation)).Scan(&n); err != nil {
		t.Fatalf("count the taken merges of %s: %v", issue.Key, err)
	}
	return n
}
