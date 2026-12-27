package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func pullRequestCloses(t *testing.T, pool *pgxpool.Pool) []outboxRow {
	t.Helper()
	return issueOutboxOf(t, pool, "LEGION-208", "task_pull_requests_close")
}

func mergesAfterTwo(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b", "c"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskDone},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	for task, number := range map[string]int{"b": 45, "c": 46} {
		branch := claim.IssueBranch(root.Key) + "." + task
		seedTaskBranch(t, pool, root.Key, task, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: number,
			Branch: branch, HeadSHA: "head-" + task, Failing: []string{}})
	}
	return pool, applyFacts(t, pool, noCheckEngine())
}

func closeOf(number, minutes int) intake.PullRequestClosed {
	return intake.PullRequestClosed{Repo: "sjawhar/legion", Number: number, HeadSHA: "head-" + map[int]string{45: "b", 46: "c"}[number],
		UpdatedAt: linkedAt.Add(time.Duration(minutes) * time.Minute)}
}

func toldNoClose(t *testing.T, pool *pgxpool.Pool, key, after string) {
	t.Helper()
	for _, kind := range []record.NoticeKind{"pr-closed-others-open", "pr-closed-unmerged"} {
		if told := noticesOf(t, pool, key, kind); len(told) != 0 {
			t.Fatalf("after %s %s's architect holds %s %+v, want none: the work it holds merged", after, key, kind, told)
		}
	}
	if reads := branchReadsOf(t, pool, key); len(reads) != 0 {
		t.Fatalf("after %s the outbox holds the branch reads %+v, want none: nothing of a close without a merge is left to decide", after, reads)
	}
}

func TestSiblingPullRequestCloseAfterTheMergeTellsNobody(t *testing.T) {
	t.Parallel()

	t.Run("the merger closes obsolete work after the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		fact := ownMergedFact()
		fact.Base = "main"
		mustTake(t, "the merge of #42", apply("merged-42", fact))
		if closes := pullRequestCloses(t, pool); len(closes) != 0 {
			t.Fatalf("the daemon queued sibling closes %+v; want none", closes)
		}
		mustTake(t, "the merger's close of #45", apply("closed-45", closeOf(45, 2)))
		toldNoClose(t, pool, "LEGION-208", "the merger's close of #45")
		mustTake(t, "the merger's close of #46", apply("closed-46", closeOf(46, 3)))
		toldNoClose(t, pool, "LEGION-208", "the merger's close of #46")
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 46); pr == nil || pr.State != record.PullRequestClosed {
			t.Fatalf("after the merger closes #46 the record holds %+v, want it closed", pr)
		}
	})

	t.Run("a person's close before the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
		told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open")
		if len(told) != 1 {
			t.Fatalf("a person's close of #45 sent pr-closed-others-open %+v, want one: #42 and #46 are still open", told)
		}
		for _, name := range []string{"sjawhar/legion#45", "sjawhar/legion#42", "sjawhar/legion#46"} {
			if !strings.Contains(told[0].Reason, name) {
				t.Fatalf("the notice of a person's close of #45 = %q, want it to name %s", told[0].Reason, name)
			}
		}
	})

	for _, tc := range []struct{ name, base, commit string }{
		{"an intermediate merge", "release", "8037bc518ba01c556f25cf93d75b203105bcd6b2"},
		{"a merge without a recorded commit", "main", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, apply := mergesAfterTwo(t)
			pr := storedPullRequest(t, pool, "sjawhar/legion", 42)
			if pr == nil || pr.Task != "a" {
				t.Fatalf("the merging task's pull request = %+v", pr)
			}
			pr.State, pr.Base, pr.MergeSHA = record.PullRequestMerged, tc.base, tc.commit
			pr.MergedAt, pr.MergedAsOwn = linkedAt, true
			seedPR(t, pool, *pr)
			mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
			told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open")
			if len(told) != 1 || !strings.Contains(told[0].Reason, "sjawhar/legion#46") {
				t.Fatalf("the notice after closing #45 = %+v; want one naming the still-open #46", told)
			}
		})
	}
}
