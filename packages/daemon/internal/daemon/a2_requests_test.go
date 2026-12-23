package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func newEngineRequestFixture(t *testing.T) (*workflowRuntime, *fake.Runtime, *engineevent.WorkSessionRequestedEngine) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	sup, rt := newOutboxSupervisor(t, "test", t.TempDir())
	w := &workflowRuntime{pool: pool, dispatchProject: "TEST", records: record.NewStore(), outbox: &outbox{supervisor: sup}, log: quietLogger()}
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: "TEST-215", Project: "TEST", Status: "in_progress", Revision: 10,
			RunEpoch: 2, Mode: "a2", ModeEpoch: 1, Legion: true, AppliedEventSeq: 9})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fact := &engineevent.WorkSessionRequestedEngine{Project: "TEST", IssueKey: "TEST-215", RunEpoch: 2, Mode: "a2", ModeEpoch: 1, Revision: 10}
	fact.Payload.RequestID = "00000000-0000-4000-8000-000000000001"
	fact.Payload.RuntimeHandle = "rh_00000000-0000-4000-8000-000000000009"
	fact.Payload.Role = "implementer"
	return w, rt, fact
}

func TestA2StartsOnlyRequestedSessions(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, drop := range []string{"run", "mode"} {
		old := *fact
		if drop == "run" {
			old.RunEpoch--
		} else {
			old.ModeEpoch++
		}
		if err := w.applyA2SessionRequest(ctx, &old); err != nil {
			t.Fatal(err)
		}
		if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
			t.Fatalf("a mismatched-%s-epoch request invoked %d launches", drop, len(calls))
		}
	}
	if err := w.applyA2SessionRequest(ctx, fact); err != nil {
		t.Fatal(err)
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("the current request invoked %d launches, want one", len(calls))
	}
	const pass = `{"event_id":"dispatch-26","event_seq":26,"type":"work.report_recorded","issue_key":"TEST-215","project":"TEST","revision":11,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"obligation_id":"00000000-0000-4000-8000-000000000012","request_id":"00000000-0000-4000-8000-000000000001","session_attempt":"00000000-0000-4000-8000-000000000013","outcome":"pass","work_round":1,"late":false}}`
	if err := w.applyEngineMessage(ctx, []byte(pass)); err != nil {
		t.Fatal(err)
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("an A2 pass with no successor request invoked %d total launches, want one", len(calls))
	}
}

func TestA2RequestRetrySameIDStartsOnce(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for range 2 {
		if err := w.applyA2SessionRequest(ctx, fact); err != nil {
			t.Fatal(err)
		}
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("two deliveries of a request invoked %d launches, want one", len(calls))
	}
}
