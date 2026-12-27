package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const streamRefusal = "envoy: the message bus stream refused the message, and refuses it however often it is sent: " +
	"bus: the stream did not acknowledge storing the forward: nats: invalid operation on sealed stream"

func streamRefusedLine(t *testing.T, logs string, fields map[string]any) map[string]any {
	t.Helper()
	lines := loggedLines(t, logs, `"level":"ERROR"`)
	if len(lines) != 1 {
		t.Fatalf("ERROR lines = %v in\n%s\nwant exactly one, naming the stream's refusal", lines, logs)
	}
	line := lines[0]
	if line["refusal"] != streamRefusal {
		t.Fatalf("the ERROR line %v carries refusal %q, want the stream's refusal %q", line, line["refusal"], streamRefusal)
	}
	for key, want := range fields {
		if line[key] != want {
			t.Fatalf("the ERROR line %v carries %s = %v, want %v", line, key, line[key], want)
		}
	}
	return line
}

func settleFinalAnswer(t *testing.T, runner *outbox, logs *syncBuffer, row record.OutboxRow, err error) {
	t.Helper()
	if !permanentRefusal(row, err) {
		t.Fatalf("the run of row %d = %v, want its final answer, on which its settle ends the row", row.ID, err)
	}
	if lines := loggedLines(t, logs.String(), `"level":"ERROR"`); len(lines) != 0 {
		t.Fatalf("ERROR lines %v before the settle of row %d, want none: the row's finish logs the line once it commits", lines, row.ID)
	}
	runner.settle(context.Background(), row, err)
	if outboxRowStands(t, runner.pool, row.ID) {
		t.Fatalf("row %d stands after its settle, want it ended", row.ID)
	}
}

func TestARoleMessageTheStreamRefusesEndsWithOneError(t *testing.T) {
	t.Parallel()
	var publishes atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			http.NotFound(w, req)
			return
		}
		publishes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"code":"`+listenerwire.CodeStreamRefused+`","error":"`+streamRefusal+`"}`)
	}))
	t.Cleanup(listener.Close)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", record.RoleMessage{Role: "implementer", Body: "CI settled at head"}, time.Now()))
	logs := &syncBuffer{}
	runner := &outbox{pool: pool, records: records, log: jsonLogger(logs), now: time.Now,
		notices: notify.NewWithTransport(listener.URL, listener.Client().Transport)}

	err := runner.execute(context.Background(), row)
	if got := publishes.Load(); got != 1 {
		t.Fatalf("the listener was sent %d publishes, want the one the stream refused", got)
	}
	settleFinalAnswer(t, runner, logs, row, err)
	streamRefusedLine(t, logs.String(), map[string]any{"row": float64(row.ID), "issue": row.Issue, "role": "implementer"})
}

func TestARoleMessageRetriesA401AndDeliversOnItsNextGoodAnswer(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	type publishObservation struct {
		Request listenerwire.PublishRequest
		Status  int
	}
	var sent []publishObservation
	var delivered []string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			http.NotFound(w, req)
			return
		}
		var message listenerwire.PublishRequest
		if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		status := http.StatusOK
		if len(sent) == 0 {
			status = http.StatusUnauthorized
		}
		sent = append(sent, publishObservation{Request: message, Status: status})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusUnauthorized {
			_, _ = io.WriteString(w, `{"error":"unauthorized"}`)
			return
		}
		delivered = append(delivered, message.Message)
		_, _ = io.WriteString(w, `{"holder":"ses-implementer","holder_state":"live"}`)
	}))
	t.Cleanup(listener.Close)
	logs := &syncBuffer{}
	rig, issue, payload := roleMessageFlowRig(t, notify.NewWithTransport(listener.URL, listener.Client().Transport), jsonLogger(logs))
	now := time.Now().UTC().Truncate(time.Microsecond)
	id := enqueueRoleAnswerRow(t, rig, issue, payload, now)
	key := rig.keyOf(t, id)
	rig.runner.now = func() time.Time { return now }
	firstErr := rig.runner.RunOnce(t.Context())
	due := now.Add(2 * time.Minute)
	var queuedAfterFirst, attempts int
	queryErr := rig.pool.QueryRow(t.Context(), `select count(*),coalesce(max(next_at),$2),coalesce(max(attempts),0) from outbox where id=$1`,
		id, now.Add(2*time.Minute)).Scan(&queuedAfterFirst, &due, &attempts)
	rig.runner.now = func() time.Time { return due.Add(-time.Microsecond) }
	beforeErr := rig.runner.RunOnce(t.Context())
	mu.Lock()
	before, deliveredBefore := len(sent), len(delivered)
	mu.Unlock()
	rig.runner.now = func() time.Time { return due }
	retryErr := rig.runner.RunOnce(t.Context())
	var queuedAfterRetry int
	finalQueryErr := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where id=$1`, id).Scan(&queuedAfterRetry)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("HTTP publishes = %+v; deliveries = %q; queued after first = %d; queued after retry = %d",
		sent, delivered, queuedAfterFirst, queuedAfterRetry)
	if len(delivered) != 1 {
		t.Fatalf("the stored role message was not delivered: HTTP publishes = %+v, deliveries = %q, queued after first = %d; want same-key 401 then 200 and one delivery",
			sent, delivered, queuedAfterFirst)
	}
	if firstErr != nil || queryErr != nil || beforeErr != nil || retryErr != nil || finalQueryErr != nil {
		t.Fatalf("collect recovery observations: first=%v query=%v before=%v retry=%v final query=%v",
			firstErr, queryErr, beforeErr, retryErr, finalQueryErr)
	}
	if queuedAfterFirst != 1 || attempts != 1 || !due.After(now) {
		t.Errorf("after the 401: queued=%d attempts=%d due=%s, want one stored row with one attempt and its backoff after %s",
			queuedAfterFirst, attempts, due, now)
	}
	if before != 1 || deliveredBefore != 0 {
		t.Errorf("before the retry: %d sends and %d deliveries, want one refused send and no delivery", before, deliveredBefore)
	}
	if queuedAfterRetry != 0 {
		t.Errorf("queued after the good answer = %d, want the delivered row finished", queuedAfterRetry)
	}
	if len(sent) != 2 || sent[0].Status != http.StatusUnauthorized || sent[1].Status != http.StatusOK || delivered[0] != "CI settled at head sha-1" {
		t.Fatalf("HTTP publishes = %+v, deliveries = %q, want 401 then 200 and the role message delivered once", sent, delivered)
	}
	for _, published := range sent {
		message := published.Request
		if message.Topic != rig.topic || message.DedupeKey != key || message.Message != delivered[0] {
			t.Errorf("published %+v, want the same role message on %s under its stored key %q", message, rig.topic, key)
		}
	}
	lines := loggedLines(t, logs.String(), `"level":"ERROR"`)
	if len(lines) != 1 || lines[0]["msg"] != "outbox row failed" {
		t.Fatalf("ERROR lines = %v, want only the failed 401 attempt, not a terminal refusal", lines)
	}
}
