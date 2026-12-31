package api

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAMergerWhoseUnreadMergeTaskWasDroppedBeforeItCompletedIsRefusedForHoldingNoTask(t *testing.T) {
	t.Parallel()
	h, _, merger := mergerHoldingItsUnreadMergeTask(t)
	setIssueColumns(t, h, statusRoot, "merger_completion_owed = true")
	dropTheMergeTaskAtTheNextSend(t, h, merger)
	before := mergerRetryStateOf(t, h, merger)
	if !before.issue.MergerCompletionOwed {
		t.Fatal("dropping the unread prompt cleared the retained merger completion")
	}

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}),
		http.StatusConflict, "HANDOFF_NO_RUN")
	if !strings.Contains(message, "does not serve an imported launch") {
		t.Fatalf("the refusal = %q, want it to say the claim serves no imported launch", message)
	}
	assertNoStagedHandoff(t, h, statusRoot)
	if after := mergerRetryStateOf(t, h, merger); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused completion changed the merger's record from %+v to %+v", before, after)
	}
}

func TestAMergersMergeReportIsRefusedAsRetiredAndChangesNothing(t *testing.T) {
	t.Parallel()
	h, handlers, _ := statusHarness(t)
	merger := unreadMergeTaskHeld(t, h, handlers, 1)
	before := mergerRetryStateOf(t, h, merger)
	answer := h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": merger.grant(t), "summary": "merged", "commit": defectHead,
		"mergedPullRequest": map[string]any{"repo": "acme/widgets", "number": 42, "mergeCommit": theMergeCommit},
	}, nil)
	if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), "MERGE_REPORT_RETIRED") {
		t.Fatalf("the merge report answered %d %s, want 400 MERGE_REPORT_RETIRED", answer.Code, answer.Body)
	}
	if after := mergerRetryStateOf(t, h, merger); !reflect.DeepEqual(after, before) {
		t.Fatalf("the record after the merge report = %+v, want it as the report found it, %+v", after, before)
	}
}

func TestALinkedMergerWithoutACompletionRefusesSummaryWithoutAdvancingSibling(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-234", "acme/widgets"
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, key, phase.Implementing)
	seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskRunning})
	merger := untaskedClaim(t, h, key, claim.RoleMerger)
	records := record.NewStore()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{{Repo: repo, Number: 41}})
	}); err != nil {
		t.Fatal(err)
	}
	message := refused(t, h.complete(HandoffCompleteRequest{
		GrantID: merger.grant(t), Summary: "Submitted linked pull request #41 for merging.",
	}), http.StatusConflict, "HANDOFF_NO_RUN")
	if !strings.Contains(message, "does not serve an imported launch") {
		t.Fatalf("the refusal did not explain why the summary was not retained: %q", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the unbound report produced workflow facts: %+v", got)
	}
	if at := issuePhaseOf(t, h, key); at != phase.Implementing {
		t.Fatalf("the linked report advanced the sibling issue to %s", at)
	}
	var reports int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from task_workflow_import_reports where issue = $1`, key).Scan(&reports); err != nil || reports != 0 {
		t.Fatalf("the refused report changed the staged reports: count %d, error %v", reports, err)
	}
}

func seedTwoMergeRuns(t *testing.T, h *harness, key, repo string, token claim.Token, tookB bool) {
	t.Helper()
	ctx, records := t.Context(), record.NewStore()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: key, Tree: key, Project: testProject, Repo: repo, GitHubRepo: repo, DefaultBranch: "main",
			Generation: 1, Phase: phase.Merging, Status: "in_progress"}
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Merging}); err != nil {
			return err
		}
		now := time.Now().UTC()
		place := record.TaskPlace{Kind: record.PlaceMerge}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Work a", Merges: true, State: record.TaskRunning, Place: place},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Work b", Merges: true, State: record.TaskRunning, Place: place},
		}
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key,
			Source: record.PlanSourceOwner, GivenAt: now}
		if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		for i, task := range tasks {
			id := storedTaskID(t, tx, records, key, 1, task.Task)
			branch, err := records.AssignTaskBranch(ctx, tx, id)
			if err != nil {
				return err
			}
			pr := record.PullRequest{Issue: key, Repo: repo, Branch: branch,
				Base: "main", Number: 41 + i, HeadSHA: defectHead, State: record.PullRequestOpen, Generation: 1}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
			if task.Task == "b" {
				run, err := records.StartRun(ctx, tx, id, place, record.RunStart{Claim: token, StartedAt: now,
					Entry: record.RunEntry{Entry: 1, Task: "Merge pull request #42.", Given: "Merge pull request #42."},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: "b", Kind: record.PlaceMerge, Role: "merger", Generation: 1, StartedAt: &now}
					}})
				if err != nil {
					return err
				}
				if tookB {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					if err := records.MoveTask(ctx, tx, id, place, record.TaskDone); err != nil {
						return err
					}
					pr.State, pr.MergeSHA, pr.MergedAt, pr.MergedAsOwn = record.PullRequestMerged, theMergeCommit, now, true
					if err := records.PutPullRequest(ctx, tx, pr); err != nil {
						return err
					}
				}
			}
		}
		return records.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{{Repo: repo, Number: 41}})
	}); err != nil {
		t.Fatal(err)
	}
}

func mergerHoldingItsUnreadMergeTask(t *testing.T) (*harness, []intake.Handler, liveClaim) {
	t.Helper()
	h, handlers, _ := statusHarness(t)
	return h, handlers, unreadMergeTaskHeld(t, h, handlers, 1)
}

var theMergeCommit = strings.Repeat("c", 40)

type mergerRetryState struct {
	issue       record.Issue
	row         record.PhaseRow
	outbox      map[string]int
	completions []string
	receipt     uint64
}

func mergerRetryStateOf(t *testing.T, h *harness, merger liveClaim) mergerRetryState {
	t.Helper()
	issue, row := readIssue(t, h, statusRoot), phaseRowOf(t, h, statusRoot, claim.RoleMerger)
	if issue == nil || row == nil {
		t.Fatalf("the record of %s = %+v and its merger's row = %+v, want both recorded", statusRoot, issue, row)
	}
	return mergerRetryState{issue: *issue, row: *row, outbox: outboxRows(t, h, statusRoot),
		completions: apiMergerCompletions(t, h), receipt: mergerReceipt(t, h, merger)}
}

func apiMergerCompletions(t *testing.T, h *harness) []string {
	t.Helper()
	return apiMergerCompletionsOf(t, h, statusRoot)
}

func apiMergerCompletionsOf(t *testing.T, h *harness, key string) []string {
	t.Helper()
	var keys []string
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select event_id from processed_events
			where source = 'api' and (event_id like $1 or event_id like 'run-report:%') order by event_id`,
			"handoff:"+key+":%:"+string(claim.RoleMerger)+":%")
		if err != nil {
			return err
		}
		keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatalf("read the merger's processed API completions: %v", err)
	}
	return keys
}

func mergerReceipt(t *testing.T, h *harness, merger liveClaim) uint64 {
	t.Helper()
	var generation uint64
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		generation, _, err = record.ReadMergerCompletion(ctx, tx, statusRoot, merger.token, defectHead)
		return err
	}); err != nil {
		t.Fatalf("read the merger's completion receipt: %v", err)
	}
	return generation
}

func unreadMergeTaskHeld(t *testing.T, h *harness, handlers []intake.Handler, generation uint64) liveClaim {
	t.Helper()
	merger := unreadMergeTaskHeldAtTheMerge(t, h, generation)
	mergeThePullRequest(t, h, handlers)
	return merger
}

func unreadMergeTaskHeldAtTheMerge(t *testing.T, h *harness, generation uint64) liveClaim {
	t.Helper()
	wireStepStands(h)
	merger := untaskedClaim(t, h, statusRoot, claim.RoleMerger)
	standAtTheMerge(t, h, merger.token)
	holdingTask(t, h, merger, supervise.RequestDeliver{
		ID: "outbox:merge-1", Task: "Merge pull request #42.", Generation: generation, Phase: phase.Merging, Entry: 1})
	return merger
}

func dropTheMergeTaskAtTheNextSend(t *testing.T, h *harness, merger liveClaim) {
	t.Helper()
	conn := connected(h, merger.token)
	machine, ok := h.supervisor.Machine(merger.token)
	if !ok {
		t.Fatalf("no machine for %s", merger.token)
	}
	if err := machine.StartedBy(h.ctx, machine.Claim().LastStartRow+1, nil); err != nil {
		t.Fatalf("run a start against %s: %v", merger.token, err)
	}
	settled(h, merger.token)
	held := machine.Claim()
	if held.Pending != nil {
		t.Fatalf("the merger's claim holds %+v after its next send, want its merging task dropped: the issue has left merging", held.Pending)
	}
	if run := held.ServingRun(); run != 0 {
		t.Fatalf("the merger's claim serves run %d after the drop, want none: no turn confirmed a task of it", run)
	}
	if run, entry := held.ServingAt(1, phase.Merging, claim.RoleMerger); run != 0 || entry != 0 {
		t.Fatalf("the merger's claim serves run %d and entry %d of generation 1's merging after the drop, want none: it holds no task to back them", run, entry)
	}
	if prompts := conn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the connection was sent %+v, want nothing: the merging task is dropped, not sent", prompts)
	}
}
