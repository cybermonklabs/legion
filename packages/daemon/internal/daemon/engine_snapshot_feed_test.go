package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEngineFeedRecoversGapFromSnapshot(t *testing.T) {
	if os.Getenv("LEGION_TEST_ENGINE_SKIP_SNAPSHOT") == "1" {
		t.Setenv("LEGION_ENGINEFAULT_POINT", "skip-snapshot-after-gap")
		if !enginefault.SkipSnapshotAfterGap() {
			t.Fatal("the gap control requires the enginefault build tag")
		}
	}
	const project = "TEST"
	const issue = "TEST-215"
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/engine/snapshot" || r.URL.Query().Get("project") != project {
			t.Errorf("unexpected Dispatch call: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		seq, epoch := int64(5), int64(2)
		if reads.Add(1) > 1 {
			seq, epoch = 8, 3
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(engineevent.EngineSnapshot{
			Project: project, Watermark: seq, Rank: engineevent.EngineSnapshotRank{OrderedKeys: []string{}},
			Issues: []engineevent.EngineSnapshotIssue{{IssueKey: issue, Status: "todo", Revision: seq, RunEpoch: epoch,
				Mode: "a2", ModeEpoch: 1, ModeState: "active", CreatedAt: "2026-01-01T00:00:00Z"}},
			Obligations: []engineevent.EngineSnapshotObligation{}, SessionRequests: []engineevent.EngineSnapshotSessionRequest{},
			Plans: []engineevent.EngineSnapshotPlan{}, ArchitectAuthority: []engineevent.EngineSnapshotAuthority{},
		}); err != nil {
			t.Errorf("write snapshot: %v", err)
		}
	}))
	defer server.Close()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	pool := isolatedOutboxPool(t)
	var journal engineTestJournal
	w := &workflowRuntime{pool: pool, dispatchProject: project, engineEvents: &journal, log: quietLogger(),
		dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)}
	watermark, err := w.loadEngineSnapshot(ctx, 0)
	if err != nil || watermark != 5 {
		t.Fatalf("boot watermark = %d, error %v; want 5", watermark, err)
	}
	readIssue := func(seq, epoch int64, status string) {
		t.Helper()
		row, found, err := record.ReadEngineIssue(ctx, pool, issue)
		if err != nil || !found || row.Status != status || row.RunEpoch != epoch || row.AppliedEventSeq != seq || watermark != seq {
			t.Fatalf("projection = %+v, found %v, error %v, cursor %d; want %s at epoch %d and sequence %d", row, found, err, watermark, status, epoch, seq)
		}
	}
	readIssue(5, 2, "todo")
	status := func(seq, revision, epoch int, value string) error {
		subject := "notifications.dispatch.engine.TEST.TEST-215.issue.status_changed"
		wire := fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"issue.status_changed","issue_key":"TEST-215","project":"TEST","revision":%d,"run_epoch":%d,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":"todo","new_status":%q,"writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":2}}`, seq, seq, revision, epoch, value)
		journal = append(journal, wire)
		return w.consumeEngineDelivery(ctx, &watermark, subject, wire)
	}
	if err := status(5, 50, 1, "backlog"); err != nil {
		t.Fatal(err)
	}
	readIssue(5, 2, "todo")
	if err := status(8, 7, 2, "testing"); err != nil {
		t.Fatal(err)
	}
	readIssue(8, 3, "todo")
	if err := status(9, 9, 3, "in_progress"); err != nil {
		t.Fatal(err)
	}
	readIssue(9, 3, "in_progress")
	if reads.Load() != 2 {
		t.Fatalf("Dispatch snapshot reads = %d, want boot and gap only", reads.Load())
	}
}

func TestEngineFeedIgnoresMisplacedCheckSettlements(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const project = "TEST"
	w := &workflowRuntime{dispatchProject: project}
	var watermark int64
	check := []byte(`{"event_id":"dispatch-decoy","event_seq":7,"type":"check.state_changed","issue_key":"TEST-215","project":"TEST","revision":6,"run_epoch":1,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{}}`)
	const checkSubject = "notifications.dispatch.engine.TEST.TEST-215.check.state_changed"
	// Neither a Dispatch client nor a database exists on this path.
	for range 35_256 {
		if err := w.consumeEngineDelivery(ctx, &watermark, checkSubject, check); err != nil {
			t.Fatal(err)
		}
	}
	if watermark != 0 {
		t.Fatalf("the check burst moved the engine watermark to %d", watermark)
	}
	w.pool = isolatedOutboxPool(t)
	event := []byte(`{"event_id":"dispatch-1","event_seq":1,"type":"issue.eligibility_changed","issue_key":"TEST-216","project":"TEST","revision":8,"run_epoch":1,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"eligible":true,"eligibility_revision":5}}`)
	w.engineEvents = &engineTestJournal{event}
	if err := w.consumeEngineDelivery(ctx, &watermark, "notifications.dispatch.engine.TEST.TEST-216.issue.eligibility_changed", event); err != nil {
		t.Fatal(err)
	}
	row, found, err := record.ReadEngineIssue(ctx, w.pool, "TEST-216")
	if err != nil || !found || !row.Eligible || row.EligibilityRevision != 5 || watermark != 1 {
		t.Fatalf("eligible issue = %+v, found %t, error %v, watermark %d", row, found, err, watermark)
	}
}
