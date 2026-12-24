package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEngineJournalReadErrorKeepsLastCompletedPage(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	pool := isolatedOutboxPool(t)
	status, labels := engineJournalStatusFact(), engineJournalLabelsFact(`true`)
	reader := engineJournalReader(t,
		engineJournalStep{next: 1, events: []json.RawMessage{status}},
		engineJournalStep{after: 1, status: http.StatusServiceUnavailable},
		engineJournalStep{after: 1, next: 2, events: []json.RawMessage{labels}},
	)
	w := &workflowRuntime{pool: pool, dispatchProject: "TEST", engineEvents: reader}
	var readErr *dispatch.Error
	if err := deliverEngineJournalHint(ctx, w, labels); !errors.As(err, &readErr) || readErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("journal read failure = %v, want Dispatch HTTP 503", err)
	}
	requireEngineJournalProjection(t, ctx, w, 1, 1, "in_progress", false)

	restarted := &workflowRuntime{pool: pool, dispatchProject: "TEST", engineEvents: reader}
	if err := deliverEngineJournalHint(ctx, restarted, labels); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, restarted, 2, 2, "in_progress", true)
}

func TestEngineJournalMidPageErrorReplaysUncheckpointedPage(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	status, labels := engineJournalStatusFact(), engineJournalLabelsFact(`true`)
	reader := engineJournalReader(t,
		engineJournalStep{next: 3, events: []json.RawMessage{status, engineJournalLabelsFact(`"bad-label"`), engineJournalStatusAt(3, "in_review")}},
		engineJournalStep{next: 3, events: []json.RawMessage{status, labels, engineJournalStatusAt(3, "in_review")}},
	)
	w := &workflowRuntime{pool: isolatedOutboxPool(t), dispatchProject: "TEST", engineEvents: reader}
	trigger := engineJournalStatusAt(3, "in_review")
	var badLabel *json.UnmarshalTypeError
	if err := deliverEngineJournalHint(ctx, w, trigger); !errors.As(err, &badLabel) || badLabel.Field != "payload.legion" {
		t.Fatalf("mid-page error = %v, want invalid label payload", err)
	}
	requireEngineJournalProjection(t, ctx, w, 0, 1, "in_progress", false)

	if err := deliverEngineJournalHint(ctx, w, trigger); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, w, 3, 3, "in_review", true)
}

func TestEngineJournalReadsAllPagesThroughDelivery(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	status, labels := engineJournalStatusFact(), engineJournalLabelsFact(`true`)
	reader := engineJournalReader(t,
		engineJournalStep{next: 1, events: []json.RawMessage{status}},
		engineJournalStep{after: 1, next: 2, events: []json.RawMessage{labels}},
	)
	w := &workflowRuntime{pool: isolatedOutboxPool(t), dispatchProject: "TEST", engineEvents: reader}
	if err := deliverEngineJournalHint(ctx, w, labels); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, w, 2, 2, "in_progress", true)
	if err := deliverEngineJournalHint(ctx, w, labels); err != nil {
		t.Fatalf("redelivering the checkpointed hint: %v", err)
	}
	requireEngineJournalProjection(t, ctx, w, 2, 2, "in_progress", true)
}

func TestEngineJournalRejectsANonAdvancingNonemptyPage(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	status, labels := engineJournalStatusFact(), engineJournalLabelsFact(`true`)
	reader := engineJournalReader(t,
		engineJournalStep{next: 1, events: []json.RawMessage{status}},
		engineJournalStep{after: 1, next: 1, events: []json.RawMessage{labels}},
		engineJournalStep{after: 1, next: 2, events: []json.RawMessage{labels}},
	)
	w := &workflowRuntime{pool: isolatedOutboxPool(t), dispatchProject: "TEST", engineEvents: reader}
	if err := deliverEngineJournalHint(ctx, w, labels); err == nil || !strings.Contains(err.Error(), "page did not advance") {
		t.Fatalf("non-advancing journal page error = %v", err)
	}
	requireEngineJournalProjection(t, ctx, w, 1, 1, "in_progress", false)
	if err := deliverEngineJournalHint(ctx, w, labels); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, w, 2, 2, "in_progress", true)
}

func deliverEngineJournalHint(ctx context.Context, w *workflowRuntime, wire []byte) error {
	cursor, err := record.EngineFeedCursor(ctx, w.pool, w.dispatchProject)
	if err != nil {
		return err
	}
	return w.consumeEngineDelivery(ctx, &cursor, "", wire)
}

type engineJournalStep struct {
	after, next int64
	status      int
	events      []json.RawMessage
	onRead      func()
}

func engineJournalReader(t *testing.T, steps ...engineJournalStep) *dispatch.HTTPClient {
	t.Helper()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1) - 1)
		q := r.URL.Query()
		if i >= len(steps) || r.Method != http.MethodGet || r.URL.Path != "/api/v2/engine/events" ||
			q.Get("project") != "TEST" || q.Get("limit") != "500" || q.Get("after") != strconv.FormatInt(steps[i].after, 10) {
			t.Errorf("journal read %d: unexpected %s %s", i+1, r.Method, r.URL)
			http.Error(w, "unexpected journal request", http.StatusBadRequest)
			return
		}
		step := steps[i]
		if step.onRead != nil {
			step.onRead()
		}
		if step.status != 0 {
			http.Error(w, "journal unavailable", step.status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(engineevent.EngineEventsPage{Events: step.events, NextAfter: step.next}); err != nil {
			t.Errorf("write journal page: %v", err)
		}
	}))
	t.Cleanup(func() {
		server.Close()
		if observed := int(calls.Load()); observed != len(steps) {
			t.Errorf("read %d journal pages, want %d", observed, len(steps))
		}
	})
	return dispatch.New(server.URL, 1, nil)
}

func requireEngineJournalProjection(t *testing.T, ctx context.Context, w *workflowRuntime, after, seq int64, status string, legion bool) {
	t.Helper()
	if cursor, err := record.EngineFeedCursor(ctx, w.pool, "TEST"); err != nil || cursor != after {
		t.Fatalf("durable cursor = %d (%v), want %d", cursor, err, after)
	}
	row, found, err := record.ReadEngineIssue(ctx, w.pool, "TEST-215")
	if err != nil || !found || row.Status != status || row.AppliedEventSeq != seq || row.Legion != legion {
		t.Fatalf("issue projection = %+v, found %v (%v), want status %s and event %d, legion=%v", row, found, err, status, seq, legion)
	}
}

func engineJournalStatusFact() json.RawMessage {
	return engineJournalStatusAt(1, "in_progress")
}

func engineJournalStatusAt(seq int, status string) json.RawMessage {
	return engineJournalFact(seq, "issue.status_changed", fmt.Sprintf(`{"old_status":"backlog","new_status":%q,"writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":2}`, status))
}

func engineJournalLabelsFact(value string) json.RawMessage {
	return engineJournalFact(2, "issue.labels_changed", `{"legion":`+value+`}`)
}

func engineJournalFact(seq int, kind, payload string) json.RawMessage {
	return fmt.Appendf(nil, `{"event_id":"journal-%d","event_seq":%d,"type":%q,"issue_key":"TEST-215","project":"TEST","revision":10,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":%s}`, seq, seq, kind, payload)
}
