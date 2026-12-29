package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// W16 probe: not for commit. Dumps the inputs the merger's next send decides its drop from.
func TestW16ProbeMergerDropInputs(t *testing.T) {
	h, _, merger := mergerHoldingItsUnreadMergeTask(t)
	issue := readIssue(t, h, statusRoot)
	t.Logf("PROBE issue phase=%s generation=%d mergerCompletionOwed=%v slotBinding=%+v", issue.Phase, issue.Generation, issue.MergerCompletionOwed, issue.SlotBinding)
	rows, err := h.store.Pool().Query(context.Background(), `select task, kind, place, starts, claim, entry, coalesce(entry_task, ''), coalesce(given_task, ''), run
		from step_starts where issue = $1 order by task, kind, place, starts`, statusRoot)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var task, kind, claimed, entryTask, given, run string
		var place, starts, entry int64
		if err := rows.Scan(&task, &kind, &place, &starts, &claimed, &entry, &entryTask, &given, &run); err != nil {
			t.Fatal(err)
		}
		t.Logf("PROBE step_start task=%q kind=%s place=%d starts=%d claim=%s entry=%d entryTask=%q given=%q run=%s", task, kind, place, starts, claimed, entry, entryTask, given, run)
	}
	rows.Close()
	machine, _ := h.supervisor.Machine(merger.token)
	held := machine.Claim()
	if held.Pending == nil {
		t.Fatalf("PROBE the claim holds no pending task before the send")
	}
	d := *held.Pending
	stands, err := h.supervisor.deps.StepStands(context.Background(), held, d)
	t.Logf("PROBE pending id=%s phase=%s generation=%d entry=%d; deps.StepStands=%v err=%v", d.ID, d.Phase, d.Generation, d.Entry, stands, err)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		direct, err := record.NewStore().StepStands(ctx, tx, statusRoot, 1, merger.token, d.Phase, "")
		t.Logf("PROBE record.StepStands(gen 1, %s, %s)=%v err=%v", merger.token, d.Phase, direct, err)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if h.supervisor.deps.DeliveryWaits != nil {
		t.Logf("PROBE deps.DeliveryWaits=%v", h.supervisor.deps.DeliveryWaits(held, false, supervise.PendingTaskHold))
	}
	t.Logf("PROBE claim state=%s", held.State)
}
