package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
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

func TestAMergersMergeReportSentAgainAfterItsUnreadMergeTaskWasDroppedIsAnsweredAsReceived(t *testing.T) {
	t.Parallel()
	h, _, merger, asked := mergerReportingItsMerge(t)
	report := mergeReport(t, merger, "acme/widgets", 42, theMergeCommit)
	completion(t, h.complete(report))
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the merge report = %+v, want it to owe no merger completion", statusRoot, stored)
	}
	if found := mergerReceipt(t, h, merger); found != 1 {
		t.Fatalf("the merger's completion receipt after its merge report is of generation %d, want 1", found)
	}
	dropTheMergeTaskAtTheNextSend(t, h, merger)
	before := mergerRetryStateOf(t, h, merger)

	for _, changed := range []MergedPullRequestReport{
		{Repo: "acme/gadgets", Number: 42, MergeCommit: theMergeCommit},
		{Repo: "acme/widgets", Number: 43, MergeCommit: theMergeCommit},
		{Repo: "acme/widgets", Number: 42, MergeCommit: strings.Repeat("d", 40)},
	} {
		answer := h.complete(mergeReport(t, merger, changed.Repo, changed.Number, changed.MergeCommit))
		if answer.Code != http.StatusConflict {
			t.Fatalf("the merge report of %+v after the drop = %d %s, want 409: it repeats no report the record holds", changed, answer.Code, answer.Body)
		}
		mergeReportLeftTheRecord(t, h, merger, before, asked, 1)
	}

	report.GrantID = merger.grant(t)
	if answer := h.complete(report); answer.Code != http.StatusOK {
		t.Fatalf("the same merge report sent again after the drop = %d %s, want 200: the merger's receipt of generation 1 says it was received", answer.Code, answer.Body)
	}
	mergeReportLeftTheRecord(t, h, merger, before, asked, 1)
}

func TestAMergersMergeReportAfterItsUnreadMergeTaskWasDroppedBeforeItReportedIsRefused(t *testing.T) {
	t.Parallel()
	h, _, merger, asked := mergerReportingItsMerge(t)
	dropTheMergeTaskAtTheNextSend(t, h, merger)
	before := mergerRetryStateOf(t, h, merger)
	if !before.issue.MergerCompletionOwed {
		t.Fatalf("the record of %s before the merge report = %+v, want it to owe the merger's completion", statusRoot, before.issue)
	}

	if answer := h.complete(mergeReport(t, merger, "acme/widgets", 42, theMergeCommit)); answer.Code != http.StatusConflict {
		t.Fatalf("the merge report with no receipt after the drop = %d %s, want 409: the claim serves no run", answer.Code, answer.Body)
	}
	mergeReportLeftTheRecord(t, h, merger, before, asked, 0)
}

func TestAMergersMergeReportSentAgainAfterTheNextChangeStartedIsRefused(t *testing.T) {
	t.Parallel()
	h, handlers, merger, asked := mergerReportingItsMerge(t)
	report := mergeReport(t, merger, "acme/widgets", 42, theMergeCommit)
	completion(t, h.complete(report))
	dropTheMergeTaskAtTheNextSend(t, h, merger)
	startTheNextChange(t, h, handlers)
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.Generation != 2 || stored.NextChange != 2 {
		t.Fatalf("the record of %s after its next change's start = %+v, want the change open as generation 2", statusRoot, stored)
	}
	keys := apiMergerCompletions(t, h)

	report.GrantID = merger.grant(t)
	if answer := h.complete(report); answer.Code != http.StatusConflict {
		t.Fatalf("the merge report of generation 1 sent again on generation 2 = %d %s, want 409", answer.Code, answer.Body)
	}
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.Generation != 2 || stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the refusal = %+v, want it still on generation 2, owing no merger completion", statusRoot, stored)
	}
	if after := apiMergerCompletions(t, h); !slices.Equal(after, keys) {
		t.Fatalf("the merger's processed API completions after the refusal = %v, want %v", after, keys)
	}
	if found := mergerReceipt(t, h, merger); found != 1 {
		t.Fatalf("the merger's completion receipt after the refusal is of generation %d, want 1", found)
	}
	if got := asked.Load(); got != 1 {
		t.Fatalf("GitHub was asked to confirm %d merge reports, want the first one alone", got)
	}
}

func TestAnEarlierTaskMergeReportsDoNotChangeTheNextRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		saved bool
	}{
		{name: "first_report_after_the_next_change"},
		{name: "retry_of_a_saved_receipt", saved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key, repo = "LEGION-234", "acme/widgets"
			const taskAHead = "1111111111111111111111111111111111111111"
			const taskAMerge = "2222222222222222222222222222222222222222"
			ctx := t.Context()
			var confirmations atomic.Int32
			h, handlers, _ := statusHarness(t, func(opts *Options) {
				opts.ConfirmReportedMerge = func(context.Context, record.PullRequest, string, string) (bool, error) {
					confirmations.Add(1)
					return true, nil
				}
			})
			h.openTree(t, testDispatchProject, key)
			wireStepStands(h)
			merger := untaskedClaim(t, h, key, claim.RoleMerger)
			seedTwoMergeRuns(t, h, key, repo, merger.token, false)
			holdingTask(t, h, merger, supervise.RequestDeliver{ID: "outbox:first-merge-b", Task: "Merge pull request #42.",
				PlanTask: "b", Role: claim.RoleMerger, Phase: phase.Merging, Generation: 1, Entry: 1})

			observeMerge := func(number int, head, merged string) {
				t.Helper()
				got, err := intake.ApplyFact(ctx, h.store.Pool(), "github", fmt.Sprintf("merged-%d", number), intake.PullRequestMerged{
					Repo: repo, Number: number, HeadSHA: head, MergeSHA: merged, Base: "main", MergedAt: time.Now().UTC(),
				}, handlers...)
				if err != nil || got.Refusal != nil {
					t.Fatalf("observe pull request #%d merged: result %+v, error %v", number, got, err)
				}
			}
			observeMerge(42, defectHead, theMergeCommit)
			if issue := readIssue(t, h, key); issue == nil || issue.Generation != 1 || issue.Phase != phase.Merging {
				t.Fatalf("after task b merged the issue is %+v; want task a still merging in generation 1", issue)
			}
			if tc.saved {
				completion(t, h.complete(HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged b", Commit: defectHead}))
			}

			records := record.NewStore()
			receipt := func() (generation uint64, entry int64) {
				t.Helper()
				if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					var err error
					generation, entry, err = record.ReadMergerCompletion(ctx, tx, key, merger.token, defectHead)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return generation, entry
			}
			var wantGeneration uint64
			var wantEntry int64
			if tc.saved {
				wantGeneration, wantEntry = 1, 1
			}
			if gen, entry := receipt(); gen != wantGeneration || entry != wantEntry {
				t.Fatalf("after b's merge and before a's, b's receipt is generation %d entry %d; want %d/%d", gen, entry, wantGeneration, wantEntry)
			}
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, key, 1, "a")
				pr, err := records.PullRequestOfTask(ctx, tx, task)
				if err != nil {
					return err
				}
				if pr == nil || pr.Number != 41 {
					return fmt.Errorf("task a has no pull request #41")
				}
				pr.HeadSHA = taskAHead
				if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
					return err
				}
				now := time.Now().UTC()
				_, err = records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceMerge}, record.RunStart{
					Claim: merger.token, StartedAt: now, PullRequestRead: true, PullRequest: pr,
					Entry: record.RunEntry{Entry: 2, Task: "Merge pull request #41.", Given: "Merge pull request #41."},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: "a", Kind: record.PlaceMerge, Role: "merger", Generation: 1, StartedAt: &now}
					},
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			observeMerge(41, taskAHead, taskAMerge)
			if issue := readIssue(t, h, key); issue == nil || issue.Generation != 1 || issue.Phase != phase.Verifying {
				t.Fatalf("after both merges the issue is %+v; want generation 1 verifying", issue)
			}
			if tc.saved {
				dropTheMergeTaskAtTheNextSend(t, h, merger)
			}
			startTheNextChangeOf(t, h, handlers, key)
			next := readIssue(t, h, key)
			if next == nil || next.Generation != 2 || next.NextChange != 2 {
				t.Fatalf("after the next change starts the issue is %+v; want generation 2", next)
			}
			next.Phase = phase.Implementing
			h.recordIssue(*next)
			current := untaskedClaim(t, h, key, claim.RoleImplementer)
			run := seedEntryRun(t, h, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the next change."})
			current.worksTask(t, supervise.RequestDeliver{ID: "outbox:current-change-implementation", Task: run.Entry.Task,
				PlanTask: run.Ref.Task().String(), Role: run.Role, Phase: phase.Implementing, Generation: 2, Entry: run.Entry.Entry})
			beforeClaim := current.claimNow(t)
			if beforeClaim.ServingRun() != 2 || beforeClaim.ServingEntry(claim.RoleImplementer) != run.Entry.Entry ||
				run.Ref.Generation() != 2 || run.Mark != record.RunOpen {
				t.Fatalf("the current work is not being served in generation 2: claim %+v, run %+v", beforeClaim, run)
			}
			beforeIssue, beforeRows := readIssue(t, h, key), outboxRows(t, h, key)
			beforeCompletions := apiMergerCompletionsOf(t, h, key)
			unchanged := func() {
				t.Helper()
				if got := readIssue(t, h, key); !reflect.DeepEqual(got, beforeIssue) {
					t.Fatalf("the earlier report changed generation 2's issue from %+v to %+v", beforeIssue, got)
				}
				if got := entryRunOf(t, h, key, claim.RoleImplementer); !reflect.DeepEqual(got, run) {
					t.Fatalf("the earlier report changed generation 2's entry from %+v to %+v", run, got)
				}
				if got := current.claimNow(t); !reflect.DeepEqual(got, beforeClaim) {
					t.Fatalf("the earlier report changed the assignment of generation 2's worker: %+v", got)
				}
				if got := outboxRows(t, h, key); !reflect.DeepEqual(got, beforeRows) {
					t.Fatalf("the earlier report added or removed outbox rows: before %v, after %v", beforeRows, got)
				}
				if got := apiMergerCompletionsOf(t, h, key); !slices.Equal(got, beforeCompletions) {
					t.Fatalf("the earlier report changed the processed completions from %v to %v", beforeCompletions, got)
				}
				if gen, entry := receipt(); gen != wantGeneration || entry != wantEntry {
					t.Fatalf("the earlier report changed b's receipt to %d/%d; want %d/%d", gen, entry, wantGeneration, wantEntry)
				}
			}
			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged b", Commit: defectHead}),
				http.StatusConflict, "HANDOFF_NO_RUN")
			for _, word := range []string{"generation 1", "generation 2", "nothing was recorded"} {
				if !strings.Contains(message, word) {
					t.Fatalf("the earlier completion was refused with %q; want it to name %q", message, word)
				}
			}
			unchanged()
			refused(t, h.complete(mergeReport(t, merger, repo, 42, theMergeCommit)), http.StatusConflict, "MERGE_REPORT_NOT_CURRENT")
			unchanged()
			if got := confirmations.Load(); got != 0 {
				t.Fatalf("the earlier report asked GitHub %d times; want no read after the next change", got)
			}
		})
	}
}

func TestAMergersMergeReportOfAnAlreadyClosedIssueReadsNothingFromGitHub(t *testing.T) {
	t.Parallel()
	h, _, merger, asked := mergerReportingItsMerge(t)
	tag, err := h.store.Pool().Exec(t.Context(), `update issues set phase = 'done', status = 'done' where key = $1`, statusRoot)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("put the already-merged issue in done: %d rows, %v", tag.RowsAffected(), err)
	}
	before := mergerRetryStateOf(t, h, merger)
	if before.issue.Phase != phase.Done {
		t.Fatalf("the issue stands in %s, want done", before.issue.Phase)
	}
	answer := h.complete(mergeReport(t, merger, "acme/widgets", 42, theMergeCommit))
	if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), "CHECK_LOOK_NOT_SERVED") {
		t.Fatalf("the late report answered %d %s, want 409 CHECK_LOOK_NOT_SERVED", answer.Code, answer.Body)
	}
	mergeReportLeftTheRecord(t, h, merger, before, asked, 0)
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

func TestAMergeReportUsesTheMergersOwnRunNotItsSibling(t *testing.T) {
	t.Parallel()
	h, _, _ := statusHarness(t)
	const key, repo = "LEGION-234", "acme/widgets"
	ctx := t.Context()
	records := record.NewStore()
	token, err := claim.NewToken(testProject, key, claim.RoleMerger)
	if err != nil {
		t.Fatal(err)
	}
	seedTwoMergeRuns(t, h, key, repo, token, false)
	srv := &server{pool: h.store.Pool(), records: records, project: testProject}
	pos, err := srv.handoffPosition(ctx, key, claim.RoleMerger, token, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	response := httptest.NewRecorder()
	pr, own, ok := srv.reportedPullRequest(response, req, pos, defectHead, MergedPullRequestReport{Repo: repo, Number: 42, MergeCommit: theMergeCommit})
	if !ok || !own || pr.Number != 42 {
		t.Fatalf("merger's report of #42 uses %+v, own %t, accepted %t; want its run's #42", pr, own, ok)
	}
	response = httptest.NewRecorder()
	_, _, ok = srv.reportedPullRequest(response, req, pos, defectHead, MergedPullRequestReport{Repo: repo, Number: 41, MergeCommit: theMergeCommit})
	if ok || response.Code != http.StatusConflict {
		t.Fatalf("merger's report of its sibling's #41 accepted %t (status %d), want refusal", ok, response.Code)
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

func mergerReportingItsMerge(t *testing.T) (*harness, []intake.Handler, liveClaim, *atomic.Int32) {
	t.Helper()
	asked := new(atomic.Int32)
	h, handlers, _ := statusHarness(t, func(opts *Options) {
		opts.ConfirmReportedMerge = func(_ context.Context, pr record.PullRequest, head, mergeCommit string) (bool, error) {
			asked.Add(1)
			return strings.EqualFold(pr.Repo, "acme/widgets") && pr.Number == 42 && head == defectHead && mergeCommit == theMergeCommit, nil
		}
	})
	return h, handlers, unreadMergeTaskHeld(t, h, handlers, 1), asked
}

func mergeReport(t *testing.T, merger liveClaim, repo string, number int, mergeCommit string) HandoffCompleteRequest {
	t.Helper()
	return HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead,
		MergedPullRequest: &MergedPullRequestReport{Repo: repo, Number: number, MergeCommit: mergeCommit}}
}

func mergeReportLeftTheRecord(t *testing.T, h *harness, merger liveClaim, before mergerRetryState, asked *atomic.Int32, wantAsked int32) {
	t.Helper()
	if after := mergerRetryStateOf(t, h, merger); !reflect.DeepEqual(after, before) {
		t.Fatalf("the record after the merge report = %+v, want it as the report found it, %+v", after, before)
	}
	if got := asked.Load(); got != wantAsked {
		t.Fatalf("GitHub was asked to confirm %d merge reports, want %d: only a report from the merger's current merge run is put to GitHub", got, wantAsked)
	}
}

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
