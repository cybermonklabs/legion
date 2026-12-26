//go:build notice_delivery_daemon_replay

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/modelreplay"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	daemonNoticeReplayModel = "tests/models/notice-delivery/notice_delivery_daemon_replay.qnt"
	daemonNoticeReplayIssue = "LEGION-1"
	daemonNoticeReplayTopic = "notifications.role.legion-legion-legion-1-architect"
)

func TestNoticeDeliveryDaemonModelReplay(t *testing.T) {
	quint := modelreplay.Quint(t)
	for _, tc := range []struct {
		name, module string
		lostAnswer   bool
	}{
		{name: "deliveredOnRepublish", module: "notice_delivery_daemon_republish"},
		{name: "maybeStored", module: "notice_delivery_daemon_maybe_stored", lostAnswer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := modelreplay.RunOptions{Main: daemonNoticeReplayModel, Module: tc.module, Seed: "0x3570", Traces: 1, Samples: 256, Steps: 12}
			traces := quint.Run(t, opts)
			if len(traces) != opts.Traces {
				t.Fatalf("Quint generated %d traces for %s, want %d", len(traces), tc.name, opts.Traces)
			}
			trace := traces[0]
			if last := trace.States[len(trace.States)-1]; !daemonNoticeValue[bool](t, last, "witness") {
				t.Fatalf("Quint trace %s did not reach %s at seed %s (last state %d)", trace.Name, tc.name, opts.Seed, last.Index)
			}
			t.Logf("Quint trace %s reached %s at seed %s", trace.Name, tc.name, opts.Seed)
			replayDaemonNotice(t, trace, tc.lostAnswer)
		})
	}
}

func daemonNoticeValue[T any](t *testing.T, state modelreplay.State, name string) T {
	t.Helper()
	for key, value := range state.Vars {
		if key == name || strings.HasSuffix(key, "::"+name) {
			if typed, ok := value.(T); ok {
				return typed
			}
			t.Fatalf("state %d (%s) has unexpected %s %T: %v", state.Index, state.Action, name, value, value)
		}
	}
	t.Fatalf("state %d (%s) has no %s", state.Index, state.Action, name)
	var zero T
	return zero
}

func replayDaemonNotice(t *testing.T, trace modelreplay.Trace, lostAnswer bool) {
	t.Helper()
	delivery := newCatchUpDelivery(t)
	delivery.putSpecGate(t, "artifact-spec", 7)
	clock := delivery.now.UTC().Truncate(time.Microsecond)
	delivery.runner.now = func() time.Time { return clock }
	listener := &daemonNoticeReplayEndpoint{}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	delivery.runner.notices = notify.New(server.URL, "")

	var rowID int64
	var rowKeyOnWire, firstBody string
	var retryAt time.Time
	var publishes int64
	var firstStatus int

	run := func(status int, sends int) daemonNoticeReplayRequest {
		t.Helper()
		before := listener.respondWith(status)
		if err := delivery.runner.RunOnce(t.Context()); err != nil {
			t.Fatalf("run daemon outbox at %v: %v", clock, err)
		}
		requests := listener.requestsSince(before)
		if len(requests) != sends {
			t.Fatalf("outbox pass sent %d HTTP requests, want %d (row %d, endpoint status %d)", len(requests), sends, rowID, status)
		}
		if sends == 0 {
			return daemonNoticeReplayRequest{}
		}
		return requests[0]
	}
	publish := func(status int) {
		t.Helper()
		got := run(status, 1)
		var request listenerwire.PublishRequest
		if got.err != nil || got.method != http.MethodPost || got.path != "/v1/messages/publish" || json.Unmarshal([]byte(got.body), &request) != nil {
			t.Fatalf("publish carried %s %s with body %q, read error %v", got.method, got.path, got.body, got.err)
		}
		if request.Topic != daemonNoticeReplayTopic || request.DedupeKey != rowKeyOnWire || request.Keep == nil || *request.Keep ||
			request.KeepFor != "" || request.Handoff == nil || *request.Handoff || request.Message != "catch-up on LEGION-1" || request.Payload == nil {
			t.Fatalf("publish of row %d under %s sent the wrong role envelope: %s", rowID, rowKeyOnWire, got.body)
		}
		publishes++
		if publishes != 1 {
			if got.body != firstBody {
				t.Fatalf("retry of row %d changed its first HTTP body\nfirst: %s\nretry: %s", rowID, firstBody, got.body)
			}
			return
		}
		firstBody = got.body
		if !strings.Contains(*request.Payload, `"artifact":"artifact-spec","version":7`) {
			t.Fatalf("first catch-up omits spec version 7: %s", *request.Payload)
		}
		if status == http.StatusOK {
			t.Fatal("the trace reached a successful publish without a refused or ambiguous first publish")
		}
		var attempts int
		var leaseToken, lastError string
		var first record.FirstPublish
		err := delivery.pool.QueryRow(t.Context(), `select attempts, next_at, lease_token, last_error, first_publish
			from outbox where id = $1`, rowID).Scan(&attempts, &retryAt, &leaseToken, &lastError, &first)
		if err != nil {
			t.Fatalf("first publish answered %d: read retained outbox row %d: %v", status, rowID, err)
		}
		noHolder := status == http.StatusNotFound
		if attempts != 1 || leaseToken != "" || !retryAt.After(clock) ||
			!strings.Contains(lastError, fmt.Sprintf("listener returned %d", status)) ||
			strings.Contains(lastError, "holds no role") != noHolder ||
			strings.Contains(lastError, "maybe_stored") == noHolder {
			t.Fatalf("first publish answered %d: row %d has attempts=%d lease=%q next_at=%v last_error=%q; want one released attempt with a future retry and its classified refusal",
				status, rowID, attempts, leaseToken, retryAt, lastError)
		}
		if first.DedupeKey != rowKeyOnWire || first.Message != request.Message || first.Payload != *request.Payload {
			t.Fatalf("row %d did not preserve its first publish in PostgreSQL: %+v", rowID, first)
		}
		delivery.putSpecGate(t, "artifact-spec", 8)
		run(http.StatusOK, 0)
	}

	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		notice := daemonNoticeValue[modelreplay.Record](t, state, "notice")
		if daemonNoticeValue[bool](t, state, "keepFor") || notice["target"] != "role" {
			return fmt.Errorf("expected a notice to the role using keep false, got %v", notice)
		}
		if rowID == 0 && notice["phase"] == "waiting" {
			keptCatchUp(t, delivery.pool, delivery.records, daemonNoticeReplayIssue, 1, clock)
			rows := catchUpRows(t, delivery.pool, daemonNoticeReplayIssue)
			if len(rows) != 1 {
				return fmt.Errorf("raise queued %d PostgreSQL catch-ups, want one", len(rows))
			}
			rowID = rows[0].ID
			rowKeyOnWire = rowKey(t, delivery.pool, rowID)
		}
		answers := daemonNoticeValue[modelreplay.Set](t, state, "answers")
		if len(answers) == 0 {
			return nil
		}
		if len(answers) != 1 || rowID == 0 {
			return fmt.Errorf("expected one answer to a queued notice, got %v for row %d", answers, rowID)
		}
		answer, _ := answers[0].(modelreplay.Record)
		attempt, ok := answer["attempt"].(*big.Int)
		if !ok || !attempt.IsInt64() || attempt.Int64() != publishes+1 || answer["target"] != "role" {
			return fmt.Errorf("expected answer to role publish %d, got %v", publishes+1, answer)
		}
		role := daemonNoticeValue[modelreplay.Record](t, state, "role")
		switch {
		case publishes == 0 && !lostAnswer && role["live"] == false && answer["outcome"] == "failed":
			firstStatus = http.StatusNotFound
			publish(firstStatus)
		case publishes == 0 && lostAnswer && role["live"] == true && answer["outcome"] == "held":
			firstStatus = http.StatusServiceUnavailable
			publish(firstStatus)
		case publishes == 1 && firstStatus == http.StatusNotFound && role["live"] == true && answer["outcome"] == "stored":
			clock = retryAt
			publish(http.StatusOK)
		default:
			return fmt.Errorf("unexpected role answer %v with holder %v after %d publishes", answer, role, publishes)
		}
		if publishes == 2 && outboxRows(t, delivery.pool) != 0 {
			return fmt.Errorf("successful publish did not settle outbox row %d before the model's take", rowID)
		}
		return nil
	})
	if lostAnswer && publishes == 1 && firstStatus == http.StatusServiceUnavailable {
		clock = retryAt
		publish(http.StatusOK)
	}
	if left := outboxRows(t, delivery.pool); publishes != 2 || left != 0 {
		t.Fatalf("after replay, sent %d publishes with %d outbox rows left, want two attempts of row %d and no rows left", publishes, left, rowID)
	}
	clock = clock.Add(outboxLease + time.Minute)
	run(http.StatusOK, 0)
}

type daemonNoticeReplayRequest struct {
	method, path, body string
	err                error
}

type daemonNoticeReplayEndpoint struct {
	mu       sync.Mutex
	status   int
	requests []daemonNoticeReplayRequest
}

func (e *daemonNoticeReplayEndpoint) respondWith(status int) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = status
	return len(e.requests)
}

func (e *daemonNoticeReplayEndpoint) requestsSince(before int) []daemonNoticeReplayRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]daemonNoticeReplayRequest(nil), e.requests[before:]...)
}

func (e *daemonNoticeReplayEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	e.mu.Lock()
	e.requests = append(e.requests, daemonNoticeReplayRequest{method: r.Method, path: r.URL.Path, body: string(body), err: err})
	status := e.status
	e.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		http.Error(w, "unexpected request", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	w.WriteHeader(status)
	switch status {
	case http.StatusNotFound:
		_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{Error: "role is unclaimed", Reason: "unclaimed"})
	case http.StatusServiceUnavailable:
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeMaybeStored,
			Error: "envoy: the message bus did not acknowledge the publish; it may have been stored"})
	case http.StatusOK:
		_ = json.NewEncoder(w).Encode(listenerwire.PublishResponse{Holder: "ses_architect", HolderState: "live"})
	}
}
