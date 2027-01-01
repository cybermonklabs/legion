package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"
)

func givenReportLaunchForTest(ctx context.Context, h *harness, run string) (record.ReportLaunch, bool, error) {
	var launch record.ReportLaunch
	var found bool
	err := store.TransactWith(ctx, h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, found, err = record.GivenReportLaunch(ctx, tx, run)
		return err
	})
	return launch, found, err
}

func TestAForwardedReportRefusalTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := testStore(t).Pool(), record.NewStore()
	const issue = "LEGION-208"
	const run = "00000000-0000-4000-8000-000000000001"
	write := report.Submission{
		Launch: 1, BindingID: "00000000-0000-4000-8000-000000000002", Session: "ses-tester",
		Facts: report.Facts{Summary: "Tests pass.", Verdict: "pass"},
	}
	key, err := dispatch.ForwardReportKey(issue, run, write)
	if err != nil {
		t.Fatal(err)
	}
	assertRecorded := func(wantNotices int, wantMarked bool, wantReason string) {
		t.Helper()
		rows, err := pool.Query(ctx, `
			select payload->>'reason' from outbox
			where issue = $1 and kind = 'notice' and payload->>'kind' = 'message-refused'
				and payload->>'role' = 'architect'`, issue)
		if err != nil {
			t.Fatal(err)
		}
		reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if len(reasons) != wantNotices || wantNotices == 1 && reasons[0] != wantReason {
			t.Fatalf("architect notices = %q, want %d with reason %q", reasons, wantNotices, wantReason)
		}
		var marked bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from processed_events
			where source = 'dispatch-report-refused' and event_id = $1)`, key).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		if marked != wantMarked {
			t.Fatalf("recorded refusal under %s = %t, want %t", key, marked, wantMarked)
		}
	}
	keep := func(err error) {
		t.Helper()
		if err := KeepForwardReportRefusal(ctx, pool, records, issue, run, write, err, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for _, answer := range []*dispatch.Error{
		{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyInFlight, Echoed: true},
		{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"},
		{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Echoed: true},
		{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route for PUT /reports", Echoed: true},
	} {
		keep(answer)
		assertRecorded(0, false, "")
	}

	const reason = "The submitted launch has been replaced."
	first := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: reason, Echoed: true}
	keep(fmt.Errorf("forward report: %w", first))
	const notice = "Dispatch refused a forwarded task report. " + reason
	assertRecorded(1, true, notice)

	replay := *first
	replay.Replayed = true
	keep(&replay)
	assertRecorded(1, true, notice)
}
