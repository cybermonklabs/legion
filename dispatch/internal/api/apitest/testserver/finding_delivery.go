//go:build testhooks

package testserver

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type HeldFinding struct {
	TaskSettlementFixture
	Intent model.DeliveryIntent
	Finish func()
}

func NewHeldFinding(t *testing.T) HeldFinding {
	t.Helper()
	f := NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-finding-implementer")
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Implemented work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	test := f.Take(t, "test", f.Team)
	tester := f.Worker(t, "session-finding-tester")
	testBinding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, FailedBuild())
	legacyFix := f.TakeLegacyCIFix(t, "work", work)
	view := f.Workflow(t)
	if len(view.CIFailures) != 1 || view.CIFailures[0].Source != work || view.CIFailures[0].Fix != legacyFix {
		t.Fatalf("the failed build started the fixes %+v, want one of %s", view.CIFailures, work)
	}
	fix, fixer := view.CIFailures[0].Fix, f.Worker(t, apitest.TourRecipient)
	fixBinding := f.ConfirmAt(t, fix, fixer, apitest.TaskWorkflowHead)
	finding := f.ReportFor(t, test, testBinding, tester, report.Facts{
		Summary: "A case still fails", Verdict: "fail", FailedTasks: []string{"work"}, Commit: apitest.TaskWorkflowHead, Body: "{}",
	})
	intents, err := ReadDeliveryIntents(t.Context(), f.Database.Pool, `state = 'pending' and event_id in (
		select id from events where issue_key = $1 and type = $2 and payload->>'receipt' = $3)`, f.Issue.Key, report.Event, finding.ID)
	if err != nil || len(intents) != 1 || !strings.HasPrefix(intents[0].DedupeID, legionkit.TaskFixFindingIntentPrefix) {
		t.Fatalf("the finding %s wrote the intents %+v (%v), want one of its own key", finding.ID, intents, err)
	}
	return HeldFinding{TaskSettlementFixture: f, Intent: intents[0], Finish: func() {
		t.Helper()
		f.ReportFor(t, fix, fixBinding, fixer, report.Facts{Summary: "Finished the fix", Commit: apitest.TaskWorkflowHead, Verdict: "pass", Body: "{}"})
	}}
}

// RelayCheckedPast relays the finding with its check held until bound after the finding's creation has passed.
func (f HeldFinding) RelayCheckedPast(t *testing.T, bound time.Duration) {
	t.Helper()
	const left = 3 * time.Second
	if _, err := f.Database.Pool.Exec(t.Context(), `
		with aged as (
			update delivery_intents set created_at = now() - make_interval(secs => $2) where id = $1 returning post_id
		)
		update message_deliveries d set created_at = now() - make_interval(secs => $2) from aged where d.message_id = aged.post_id
	`, f.Intent.ID, (bound - left).Seconds()); err != nil {
		t.Fatalf("age the finding to its bound less %s: %v", left, err)
	}
	aged, err := ReadDeliveryIntents(t.Context(), f.Database.Pool, `id = $1`, f.Intent.ID)
	if err != nil || len(aged) != 1 {
		t.Fatalf("read the aged intent: %+v, %v", aged, err)
	}
	hold, err := f.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of the check: %v", err)
	}
	defer func() { _ = hold.Rollback(t.Context()) }()
	if _, err := hold.Exec(t.Context(), `lock table workflow_task_attempts in access exclusive mode`); err != nil {
		t.Fatalf("hold the read of the workflow: %v", err)
	}
	result := make(chan error, 1)
	go func() {
		outcome, err := api.ServerBackgroundForTest(f.Served).RelayIntent(t.Context(), aged[0], nil, model.Fence{})
		if err == nil && !outcome.Settled {
			err = fmt.Errorf("the relay answered %+v, want the finding settled", outcome)
		}
		result <- err
	}()
	testwait.UntilBeforeAnswer(t, "the finding's check to wait for the workflow", "the relay", result, func() (bool, bool) {
		var waits bool
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_locks where relation = 'workflow_task_attempts'::regclass and not granted
			               and database = (select oid from pg_database where datname = current_database()))
		`).Scan(&waits); err != nil {
			t.Fatalf("read who waits for the workflow: %v", err)
		}
		return waits, waits
	})
	if _, err := f.Database.Pool.Exec(t.Context(), `
		select pg_sleep(greatest(extract(epoch from created_at + make_interval(secs => $2) - clock_timestamp())::float8, 0) + 0.1)
		from delivery_intents where id = $1
	`, f.Intent.ID, bound.Seconds()); err != nil {
		t.Fatalf("wait for the finding's bound: %v", err)
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatalf("let the check go on: %v", err)
	}
	if err := testwait.Receive(t, "the relay of the finding to end", result); err != nil {
		t.Fatal(err)
	}
}
