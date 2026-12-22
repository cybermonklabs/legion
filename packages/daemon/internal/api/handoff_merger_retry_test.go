package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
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

// mergerHoldingItsUnreadMergeTask is statusHarness with its merger holding the merging task of
// generation 1 unread (unreadMergeTaskHeld).
func mergerHoldingItsUnreadMergeTask(t *testing.T) (*harness, []intake.Handler, liveClaim) {
	t.Helper()
	h, handlers, _ := statusHarness(t)
	return h, handlers, unreadMergeTaskHeld(t, h, handlers, 1)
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
// holds. The issue has left merging, so that send drops the merging task rather than send it
// (supervise's dropPhaseLeft). It fails the test unless the claim then holds no task and serves no
// run, not even the run of generation 1's merging that a held merging task backs
// (supervise.Claim.ServingAt), and the connection was sent nothing.
func dropTheMergeTaskAtTheNextSend(t *testing.T, h *harness, merger liveClaim) {
	t.Helper()
	conn := connected(h, merger.token)
	machine, ok := h.supervisor.Machine(merger.token)
	if !ok {
		t.Fatalf("no machine for %s", merger.token)
	}
	if err := machine.StartedBy(h.ctx, supervise.StartRow{ID: machine.Claim().LastStartRow + 1}); err != nil {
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
