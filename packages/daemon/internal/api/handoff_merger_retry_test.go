package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A merger whose claim has served no run completes the merge from its unread merging task while
// the issue is in verifying, and the completion is recorded. The claim's next send then drops that
// task, since the issue has left merging, so the claim holds no task and serves no run. The same
// completion sent again, while the issue stays in verifying on the generation that merged, is
// answered from the completion the record holds: HANDOFF_ALREADY_RECORDED, and nothing more is
// recorded.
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

// The same merger's completion is recorded and the claim's next send drops its merging task. The
// issue's next change then starts (workflow.Engine.StartNextChange), which raises the issue to
// generation 2 and clears generation 1's facts, the handoff and the step of the merger's phases
// row among them (record.Store.ClearChangeGeneration). The same completion sent again is of a
// generation the issue has left: it is refused HANDOFF_NO_RUN, with a reason that names generation
// 1, the recorded completion's, and generation 2, the issue's, and nothing is recorded.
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

// A merger whose unread merging task its claim's next send dropped before it completed has no
// completion recorded and holds no task, so its completion belongs to no run: it is refused
// HANDOFF_NO_RUN with the reason of a claim that holds no task, and nothing is recorded. The claim
// still serves no run after the drop. Without a recorded completion, its call keeps the no-task
// refusal.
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

// A merger whose claim has served no run reports the merge of its pull request from its unread
// merging task while the issue is in verifying. GitHub confirms the pull request merged at the
// reported head and merge commit (Options.ConfirmReportedMerge), and the completion is recorded
// with its receipt of generation 1. The claim's next send then drops that task, so the claim holds
// no task and serves no run. A report that names another repository, another pull request or
// another merge commit repeats no report the record holds, whatever the receipt says of the
// commit: it is refused, GitHub is not asked, and nothing is recorded. The same report sent again,
// while the issue stays in verifying on the generation that merged, is answered as received, as the
// route answers every merge report it already took (200): GitHub is not asked again, and nothing
// more is recorded.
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

// A merger whose unread merging task its claim's next send dropped before it reported the merge
// holds no task and has no receipt. Its merge report, though it names the merge the record holds,
// is refused: GitHub is not asked, nothing is recorded, and the issue still owes the merger's
// completion.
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

// The same merger's merge report is taken and the claim's next send drops its merging task. The
// issue's next change then starts (workflow.Engine.StartNextChange), which raises the issue to
// generation 2. The same report sent again is of a generation the issue has left: it is refused,
// GitHub is not asked again, nothing is recorded, and the receipt stays of generation 1.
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

// mergerHoldingItsUnreadMergeTask is statusHarness with its merger holding the merging task of
// generation 1 unread (unreadMergeTaskHeld).
func mergerHoldingItsUnreadMergeTask(t *testing.T) (*harness, []intake.Handler, liveClaim) {
	t.Helper()
	h, handlers, _ := statusHarness(t)
	return h, handlers, unreadMergeTaskHeld(t, h, handlers, 1)
}

// theMergeCommit is the merge commit of GitHub's merge of statusRoot's pull request #42 of
// acme/widgets at defectHead (mergeThePullRequest).
var theMergeCommit = strings.Repeat("c", 40)

// mergerReportingItsMerge is mergerHoldingItsUnreadMergeTask on a status harness whose GitHub
// confirms a reported merge (Options.ConfirmReportedMerge) only for pull request #42 of
// acme/widgets merged at defectHead with theMergeCommit, the merge mergeThePullRequest applied, as
// the daemon's read compares GitHub's answer (daemon's confirmReportedMerge). That merge already
// stands, so the stand-in applies no fact of its own. asked counts each report put to GitHub.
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

// mergeReport is the merger's report, from merger's claim with a grant of its own, that pull
// request number of repo merged at defectHead with mergeCommit.
func mergeReport(t *testing.T, merger liveClaim, repo string, number int, mergeCommit string) HandoffCompleteRequest {
	t.Helper()
	return HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead,
		MergedPullRequest: &MergedPullRequestReport{Repo: repo, Number: number, MergeCommit: mergeCommit}}
}

// mergeReportLeftTheRecord fails the test unless the record is as before holds it
// (mergerRetryStateOf) and GitHub was asked to confirm wantAsked merge reports in all.
func mergeReportLeftTheRecord(t *testing.T, h *harness, merger liveClaim, before mergerRetryState, asked *atomic.Int32, wantAsked int32) {
	t.Helper()
	if after := mergerRetryStateOf(t, h, merger); !reflect.DeepEqual(after, before) {
		t.Fatalf("the record after the merge report = %+v, want it as the report found it, %+v", after, before)
	}
	if got := asked.Load(); got != wantAsked {
		t.Fatalf("GitHub was asked to confirm %d merge reports, want %d: only a report from the merger's current merge run is put to GitHub", got, wantAsked)
	}
}

// mergerRetryState is what a retry of the merger's completion must leave as it found it: the
// issue's record, the merger's phases row, the issue's outbox rows by kind, the merger's processed
// API completions and its receipt's generation.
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

// apiMergerCompletions is each merger's completion of statusRoot the route's fact intake marked
// processed under source api.
func apiMergerCompletions(t *testing.T, h *harness) []string {
	t.Helper()
	var keys []string
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "select event_id from processed_events where source = 'api' and event_id like $1 order by event_id",
			"handoff:"+statusRoot+":%:"+string(claim.RoleMerger)+":%")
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

// mergerReceipt is the generation of the receipt of the merger's completion at defectHead
// (record.ReadMergerCompletion), 0 for none.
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

// unreadMergeTaskHeld stands statusRoot at its merge with the merger's claim holding its merging
// task unread (unreadMergeTaskHeldAtTheMerge), then in verifying through that merge
// (mergeThePullRequest), on the status harness h and its handlers, and returns the merger's claim.
func unreadMergeTaskHeld(t *testing.T, h *harness, handlers []intake.Handler, generation uint64) liveClaim {
	t.Helper()
	merger := unreadMergeTaskHeldAtTheMerge(t, h, generation)
	mergeThePullRequest(t, h, handlers)
	return merger
}

// unreadMergeTaskHeldAtTheMerge stands statusRoot at its merge (standAtTheMerge) on the status
// harness h, and returns the merger's claim, which has served no run and holds the merging task of
// generation and of entry 1, the entry the merger's run stands on, undelivered and unconfirmed
// (holdingTask). The supervisor drops a task whose step no longer stands, as the daemon wires it
// (wireStepStands), from before the claim is made, so the claim's machine carries that rule. The claim
// has no connection yet, so the task waits unsent and is not put to the rule.
func unreadMergeTaskHeldAtTheMerge(t *testing.T, h *harness, generation uint64) liveClaim {
	t.Helper()
	wireStepStands(h)
	merger := untaskedClaim(t, h, statusRoot, claim.RoleMerger)
	standAtTheMerge(t, h, merger.token)
	holdingTask(t, h, merger, supervise.RequestDeliver{
		ID: "outbox:merge-1", Task: "Merge pull request #42.", Generation: generation, Phase: phase.Merging, Entry: 1})
	return merger
}

// dropTheMergeTaskAtTheNextSend gives the merger's claim a connection and runs a start against it
// that carries no task of its own (supervise.Machine.StartedBy), which sends the task the claim
// holds. The issue has left merging, so that send drops the merging task rather than publish it
// (supervise's dropPhaseLeft). It fails the test unless the claim then holds no task and serves no
// run, not even the run of generation 1's merging that a held merging task backs
// (supervise.Claim.ServingAt), and nothing was published to its role.
func dropTheMergeTaskAtTheNextSend(t *testing.T, h *harness, merger liveClaim) {
	t.Helper()
	hasConnection(h, merger.token)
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
	if published := h.tasks.to(merger.token); len(published) != 0 {
		t.Fatalf("the daemon published %+v, want nothing: the merging task is dropped, not sent", published)
	}
}

// startTheNextChange starts statusRoot's next change in place with the harness's own engine, in a
// transaction of its own over the issue as the record holds it: the one transition that takes an
// issue whose work merged to its next generation and clears the generation it leaves
// (workflow.Engine.StartNextChange). It carries no reason, which the transition does not require.
func startTheNextChange(t *testing.T, h *harness, handlers []intake.Handler) {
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
		issue, err := record.NewStore().Issue(ctx, tx, statusRoot)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("%s is not recorded", statusRoot)
		}
		_, err = engine.StartNextChange(ctx, tx, *issue, nil, workflow.ChangeInPlace(*issue))
		return err
	}); err != nil {
		t.Fatalf("start the next change of %s: %v", statusRoot, err)
	}
}
