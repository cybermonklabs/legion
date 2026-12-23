package workflow

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func pullRequestCloses(t *testing.T, pool *pgxpool.Pool) []record.TaskPullRequestsClose {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 order by id`, string(record.OutboxKindTaskPullRequestsClose))
	var payloads [][]byte
	if err == nil {
		payloads, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	}
	if err != nil {
		t.Fatalf("read the rows that close pull requests: %v", err)
	}
	closes := make([]record.TaskPullRequestsClose, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &closes[i]); err != nil {
			t.Fatalf("decode a row that closes pull requests: %v", err)
		}
	}
	return closes
}

func mergesAfterTwo(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	step := func(task string, agent claim.Agent) record.PlanStep {
		return record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: agent}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), GivenAt: stepClock}
		a := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 1, BlockText: "Do a.",
			State: record.TaskStopped, Place: stepPlace(1), StoppedReason: "the owner stopped it"}
		if err := recordtest.PutPlan(ctx, tx, records, version, []record.PlanTask{a}, []record.PlanStep{step("a", "implementer")}); err != nil {
			return err
		}
		version.Version = 2
		given := []record.PlanTask{
			{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 2, BlockText: "Do a.", Needs: []string{"b", "c"}, State: record.TaskWaiting},
			{Issue: root.Key, Generation: root.Generation, Task: "b", PlanVersion: 2, BlockText: "Do b.", State: record.TaskWaiting},
			{Issue: root.Key, Generation: root.Generation, Task: "c", PlanVersion: 2, BlockText: "Do c.", State: record.TaskWaiting},
		}
		if err := records.PutPlan(ctx, tx, version, given, []record.PlanStep{step("a", "implementer"), step("b", "implementer-2"), step("c", "implementer-3")}); err != nil {
			return err
		}
		aID := storedTaskID(t, tx, records, root.Key, root.Generation, "a")
		if err := records.MoveTask(ctx, tx, aID, record.TaskPlace{}, record.TaskWaiting); err != nil {
			return err
		}
		if err := records.PutReturnCounts(ctx, tx, root.Key, root.Generation, "a", record.ReturnCounts{Pass: 1}); err != nil {
			return err
		}
		return recordtest.PutTasks(ctx, tx, records, stepClock, []record.PlanTask{
			{Issue: root.Key, Generation: root.Generation, Task: "b", State: record.TaskDone, Place: stepPlace(1)},
			{Issue: root.Key, Generation: root.Generation, Task: "c", State: record.TaskDone, Place: stepPlace(1)},
			{Issue: root.Key, Generation: root.Generation, Task: "a", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}},
		})
	})
	standAsRows(t, pool, root.Key)
	assertTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	for task, number := range map[string]int{"b": 45, "c": 46} {
		branch := claim.IssueBranch(root.Key) + "." + task
		assertTaskBranch(t, pool, root.Key, task, branch)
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
			t.Fatalf("after %s %s's architect holds %s %+v, want none: Legion closed the pull request itself after the work it holds merged", after, key, kind, told)
		}
	}
	if reads := branchReadsOf(t, pool, key); len(reads) != 0 {
		t.Fatalf("after %s the outbox holds the branch reads %+v, want none: nothing of a close without a merge is left to decide", after, reads)
	}
}

func TestLegionsCloseOfTheOtherTasksPullRequestsAfterTheMergeTellsNobody(t *testing.T) {
	t.Parallel()

	t.Run("Legion's own close after the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		mustTake(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		want := []record.TaskPullRequestsClose{{Generation: 1, Numbers: []int{45, 46}, Comment: "Merged in #42."}}
		if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, want) {
			t.Fatalf("premise: the rows that close pull requests after the merge of #42 = %+v, want %+v", closes, want)
		}
		mustTake(t, "Legion's close of #45", apply("closed-45", closeOf(45, 2)))
		toldNoClose(t, pool, "LEGION-208", "Legion's close of #45")
		mustTake(t, "Legion's close of #46", apply("closed-46", closeOf(46, 3)))
		toldNoClose(t, pool, "LEGION-208", "Legion's close of #46")
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 46); pr == nil || pr.State != record.PullRequestClosed {
			t.Fatalf("after Legion's close of #46 the record holds %+v, want it closed", pr)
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
}
