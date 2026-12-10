package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A merger's completion that a workflow from before the completion receipt took keeps its
// processed API key and no receipt (record.MarkMergerCompletion). The claim's next send drops its
// merging task, and the next change starts, which moves the issue to generation 2 and clears the
// merger's row. Nothing the route reads then names the completion's generation, so the retry keeps
// the refusal of a claim that holds no task, HANDOFF_NO_RUN on generation 2, names no generation 1,
// and changes nothing.
func TestAMergersClearedLegacyRetryKeepsTheNoTaskRefusal(t *testing.T) {
	t.Parallel()
	h, handlers, merger, legacy := legacyMergerHoldingItsUnreadMergeTask(t, 1)
	request := HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}
	completion(t, h.complete(request))
	legacyCompletionTaken(t, h, merger, legacy, 1)
	dropTheMergeTaskAtTheNextSend(t, h, merger)
	startTheNextChange(t, h, handlers)

	request.GrantID = merger.grant(t)
	before := mergerRetryStateOf(t, h, merger)
	if before.issue.Generation != 2 || before.issue.NextChange != 2 || before.row.Completed() {
		t.Fatalf("after the next change's start, %s = %+v and its merger's row = %+v, want generation 2 and the row's handoff cleared",
			statusRoot, before.issue, before.row)
	}
	message := refused(t, h.complete(request), http.StatusConflict, "HANDOFF_NO_RUN")
	held := fmt.Sprintf("this claim holds no task at all, and %s is on generation 2 in %s", statusRoot, before.issue.Phase)
	if want := noRunCompletion(statusRoot, 2, before.issue.Phase, held); message != want {
		t.Fatalf("the refusal = %q, want the refusal of a claim that holds no task, %q", message, want)
	}
	if strings.Contains(message, "generation 1") {
		t.Fatalf("the refusal = %q, want it to name no generation 1: no record the route reads holds it", message)
	}
	legacyRetryChangedNothing(t, h, merger, legacy, before, 0)
}

// The same legacy completion, its merging task dropped, while the issue stays in verifying on
// generation 1: the merger's row still records the completion, with a completion time after the
// issue's newest entry into verifying (recordedMergerCompletion), so the retry is answered from
// that row, HANDOFF_ALREADY_RECORDED, and changes nothing.
func TestAMergersLegacyRetryOnItsRecordedGenerationIsAlreadyRecorded(t *testing.T) {
	t.Parallel()
	h, _, merger, legacy := legacyMergerHoldingItsUnreadMergeTask(t, 1)
	request := HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}
	completion(t, h.complete(request))
	legacyCompletionTaken(t, h, merger, legacy, 1)
	dropTheMergeTaskAtTheNextSend(t, h, merger)

	request.GrantID = merger.grant(t)
	before := mergerRetryStateOf(t, h, merger)
	if before.issue.Generation != 1 || before.issue.Phase != phase.Verifying || before.issue.MergerCompletionOwed ||
		!before.row.Completed() || before.row.Claim != merger.token || before.row.HandoffCommit != defectHead {
		t.Fatalf("after the drop, %s = %+v and its merger's row = %+v, want verifying on generation 1 and the row recording the completion",
			statusRoot, before.issue, before.row)
	}
	refused(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	legacyRetryChangedNothing(t, h, merger, legacy, before, 0)
}

// A legacy completion of the issue's current generation, 2, outranks an older receipt of the same
// claim and commit: a receipt of generation 1, kept as earlier history (record.MarkMergerCompletion).
// With its merging task dropped and the issue in verifying on generation 2, the merger's row
// records the completion with a completion time after the issue's newest entry into verifying
// (recordedMergerCompletion), so the retry is answered from that row, HANDOFF_ALREADY_RECORDED,
// not refused as generation 1's completion, and changes nothing.
func TestAMergersLegacyRetryOnItsRecordedGenerationOutranksAnOlderReceipt(t *testing.T) {
	t.Parallel()
	h, _, merger, legacy := legacyMergerHoldingItsUnreadMergeTask(t, 2)
	request := HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}
	completion(t, h.complete(request))
	legacyCompletionTaken(t, h, merger, legacy, 2)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.MarkMergerCompletion(ctx, record.NewStore(), tx, statusRoot, merger.token, defectHead, 1, 1)
	}); err != nil {
		t.Fatalf("keep the receipt of the merger's completion of generation 1: %v", err)
	}
	dropTheMergeTaskAtTheNextSend(t, h, merger)

	request.GrantID = merger.grant(t)
	before := mergerRetryStateOf(t, h, merger)
	if before.issue.Generation != 2 || before.issue.Phase != phase.Verifying || before.issue.MergerCompletionOwed ||
		!before.row.Completed() || before.row.Claim != merger.token || before.row.HandoffCommit != defectHead || before.receipt != 1 {
		t.Fatalf("after the drop, %s = %+v, its merger's row = %+v and its receipt is of generation %d, want verifying on generation 2, the row recording the completion and generation 1's receipt",
			statusRoot, before.issue, before.row, before.receipt)
	}
	refused(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	legacyRetryChangedNothing(t, h, merger, legacy, before, 1)
}

// legacyMergerStore is the record store of a workflow from before the merger's completion receipt:
// it drops each mark under a merger-completed: source (record.MarkMergerCompletion), keeping its
// source and event in dropped, and hands every other call to the store it embeds.
type legacyMergerStore struct {
	record.Store
	mu      sync.Mutex
	dropped []string
}

func (s *legacyMergerStore) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if !strings.HasPrefix(source, "merger-completed:") {
		return s.Store.MarkProcessed(ctx, tx, source, eventID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropped = append(s.dropped, source+" "+eventID)
	return true, nil
}

// droppedMarks is each mark the store dropped, as its source and its event.
func (s *legacyMergerStore) droppedMarks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.dropped)
}

// legacyMergerHoldingItsUnreadMergeTask is mergerHoldingItsUnreadMergeTask over legacyMergerHarness,
// with statusRoot on generation and the merging task of that generation (unreadMergeTaskHeld). A
// generation other than 1 is written before the claim is made, in place, as a next change leaves a
// root (setIssue raises no tree run).
func legacyMergerHoldingItsUnreadMergeTask(t *testing.T, generation uint64) (*harness, []intake.Handler, liveClaim, *legacyMergerStore) {
	t.Helper()
	h, handlers, legacy := legacyMergerHarness(t)
	if generation != 1 {
		setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Generation = generation })
	}
	return h, handlers, unreadMergeTaskHeld(t, h, handlers, generation), legacy
}

// legacyMergerHarness is statusHarness whose workflow engine writes through a legacyMergerStore,
// which it returns beside the harness's handlers. Its handlers are statusHarness's
// (statusHandlers) with the engine alone over the legacy store: the mirror and admission keep the
// store the route reads.
func legacyMergerHarness(t *testing.T) (*harness, []intake.Handler, *legacyMergerStore) {
	t.Helper()
	var legacy *legacyMergerStore
	var handlers []intake.Handler
	h, _, _ := statusHarness(t, func(opts *Options) {
		legacy = &legacyMergerStore{Store: opts.Record}
		handlers = statusHandlers(opts.Record, legacy)
		opts.Handlers = handlers
	})
	return h, handlers, legacy
}

// legacyCompletionTaken fails the test unless the workflow took the merger's first completion and
// the legacy store dropped its receipt: the issue owes no merger completion on generation, the
// merger's one processed API completion is recorded, the receipt of generation and entry 1 is the
// one mark dropped, and record.ReadMergerCompletion finds no receipt.
func legacyCompletionTaken(t *testing.T, h *harness, merger liveClaim, legacy *legacyMergerStore, generation uint64) {
	t.Helper()
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.Generation != generation || stored.Phase != phase.Verifying || stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the completion = %+v, want it in verifying on generation %d, owing no merger completion", statusRoot, stored, generation)
	}
	if keys := apiMergerCompletions(t, h); len(keys) != 1 {
		t.Fatalf("the merger's processed API completions = %v, want the first one alone", keys)
	}
	want := []string{fmt.Sprintf("merger-completed:%s:%s:%s %d:1", statusRoot, merger.token, defectHead, generation)}
	if dropped := legacy.droppedMarks(); !reflect.DeepEqual(dropped, want) {
		t.Fatalf("the marks the legacy store dropped = %v, want the completion's receipt alone, %v", dropped, want)
	}
	if found := mergerReceipt(t, h, merger); found != 0 {
		t.Fatalf("the merger's completion receipt is of generation %d, want none", found)
	}
}

// legacyRetryChangedNothing fails the test unless the retry left the record as before holds it,
// with the first completion's API key alone and the receipt of generation receipt (0 for none),
// and took no further receipt mark.
func legacyRetryChangedNothing(t *testing.T, h *harness, merger liveClaim, legacy *legacyMergerStore, before mergerRetryState, receipt uint64) {
	t.Helper()
	after := mergerRetryStateOf(t, h, merger)
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("the record after the retry = %+v, want it as the retry found it, %+v", after, before)
	}
	if dropped := legacy.droppedMarks(); len(after.completions) != 1 || after.receipt != receipt || len(dropped) != 1 {
		t.Fatalf("after the retry the merger's processed API completions = %v, its receipt's generation %d and the marks dropped %v, want the first completion's key and receipt mark alone and the receipt of generation %d",
			after.completions, after.receipt, dropped, receipt)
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
