package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAMergersRetryAfterItsUnreadMergeTaskWasDroppedIsAnsweredAsAlreadyRecorded(t *testing.T) {
	t.Parallel()
	h, _, merger := mergerHoldingItsUnreadMergeTask(t)
	request := HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}
	completion(t, h.complete(request))
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the completion = %+v, want it to owe no merger completion", statusRoot, stored)
	}
	dropTheMergeTaskAtTheNextSend(t, h, merger)

	request.GrantID = merger.grant(t)
	refused(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.Generation != 1 || stored.Phase != phase.Verifying || stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the retry = %+v, want it in verifying on generation 1, owing no merger completion", statusRoot, stored)
	}
	if got := recordedCompletions(t, h, claim.RoleMerger); got != 1 {
		t.Fatalf("the merger's completions recorded as processed = %d, want the first one alone", got)
	}
}

func TestAMergersRetryAfterTheNextChangeStartedIsRefusedNamingBothGenerations(t *testing.T) {
	t.Parallel()
	h, handlers, merger := mergerHoldingItsUnreadMergeTask(t)
	request := HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}
	completion(t, h.complete(request))
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.MergerCompletionOwed || stored.Generation != 1 {
		t.Fatalf("the record of %s after the completion = %+v, want generation 1 owing no merger completion", statusRoot, stored)
	}
	dropTheMergeTaskAtTheNextSend(t, h, merger)
	startTheNextChange(t, h, handlers)
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.Generation != 2 || stored.NextChange != 2 {
		t.Fatalf("the record of %s after its next change's start = %+v, want the change open as generation 2", statusRoot, stored)
	}

	request.GrantID = merger.grant(t)
	message := refused(t, h.complete(request), http.StatusConflict, "HANDOFF_NO_RUN")
	for _, want := range []string{"generation 1", "generation 2", "nothing was recorded"} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal = %q, want it to say %q", message, want)
		}
	}
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.Generation != 2 || stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the refusal = %+v, want it still on generation 2, owing no merger completion", statusRoot, stored)
	}
	if got := recordedCompletions(t, h, claim.RoleMerger); got != 1 {
		t.Fatalf("the merger's completions recorded as processed = %d, want the first one alone", got)
	}
}

func TestAMergerWhoseUnreadMergeTaskWasDroppedBeforeItCompletedIsRefusedForHoldingNoTask(t *testing.T) {
	t.Parallel()
	h, _, merger := mergerHoldingItsUnreadMergeTask(t)
	dropTheMergeTaskAtTheNextSend(t, h, merger)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}),
		http.StatusConflict, "HANDOFF_NO_RUN")
	for _, want := range []string{"this claim holds no task at all, and LEGION-208 is on generation 1 in verifying", "nothing was recorded"} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal = %q, want it to say %q", message, want)
		}
	}
	if stored := readIssue(t, h, statusRoot); stored == nil || !stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the refusal = %+v, want it still to owe the merger's completion", statusRoot, stored)
	}
	if got := recordedCompletions(t, h, claim.RoleMerger); got != 0 {
		t.Fatalf("the refused completion was recorded as processed %d times, want none", got)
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

func TestAMergerCanCompleteItsTakenTaskWhileASiblingStillMerges(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-234", "acme/widgets"
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	merger := untaskedClaim(t, h, key, claim.RoleMerger)
	seedTwoMergeRuns(t, h, key, repo, merger.token, true)
	if at := issuePhaseOf(t, h, key); at != phase.Merging {
		t.Fatalf("before the report the issue phase is %s, want merging for task a", at)
	}
	merger.worksTask(t, supervise.RequestDeliver{Task: "Merge pull request #42.", PlanTask: "b", ID: "outbox:merge-b",
		Generation: 1, Phase: phase.Merging, Entry: 1})
	completion(t, h.complete(HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged task b", Commit: defectHead}))
	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("the late merger completion recorded %#v, want one fact", got)
	}
	if fact, ok := got[0].(intake.HandoffComplete); !ok || fact.Task != "b" || fact.Entry != 1 {
		t.Fatalf("the late merger completed %#v, want entry 1 of task b only", got[0])
	}
	if at := issuePhaseOf(t, h, key); at != phase.Merging {
		t.Fatalf("issue phase after reporting b = %s, want merging for its sibling a", at)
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
		rows, err := tx.Query(ctx, "select event_id from processed_events where source = 'api' and event_id like $1 order by event_id",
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
	if err := machine.StartedBy(h.ctx, machine.Claim().LastStartRow+1, nil, nil); err != nil {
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

func startTheNextChange(t *testing.T, h *harness, handlers []intake.Handler) {
	t.Helper()
	startTheNextChangeOf(t, h, handlers, statusRoot)
}

func startTheNextChangeOf(t *testing.T, h *harness, handlers []intake.Handler, key string) {
	t.Helper()
	var engine *workflow.Engine
	for _, handler := range handlers {
		if found, ok := handler.(*workflow.Engine); ok {
			engine = found
		}
	}
	if engine == nil {
		t.Fatal("the harness's handlers hold no workflow engine")
	}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("%s is not recorded", key)
		}
		_, err = engine.StartNextChange(ctx, tx, *issue, nil, workflow.ChangeInPlace(*issue))
		return err
	}); err != nil {
		t.Fatalf("start the next change of %s: %v", key, err)
	}
}
