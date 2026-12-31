//go:build notice_delivery_daemon_replay

package daemon

import (
	"context"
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

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/modelreplay"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	daemonNoticeReplayModel  = "tests/models/notice-delivery/notice_delivery_daemon_replay.qnt"
	daemonNoticeReplayIssue  = "LEGION-1"
	daemonNoticeReplayTopic  = "notifications.role.legion-legion-legion-1-architect"
	daemonNoticeNoHTTPReply  = 0
	daemonNoticeFirstBackoff = time.Second
)

func TestNoticeDeliveryDaemonModelReplay(t *testing.T) {
	quint := modelreplay.Quint(t)
	for _, tc := range []struct {
		name, module string
		firstStatus  int
		firstErrors  []string
	}{
		{name: "deliveredOnRepublish", module: "notice_delivery_daemon_republish", firstStatus: http.StatusNotFound,
			firstErrors: []string{"listener returned 404", "holds no role"}},
		{name: "maybeStored", module: "notice_delivery_daemon_maybe_stored", firstStatus: http.StatusServiceUnavailable,
			firstErrors: []string{"listener returned 503", "maybe_stored"}},
		{name: "lostHTTPReply", module: "notice_delivery_daemon_maybe_stored", firstStatus: daemonNoticeNoHTTPReply,
			firstErrors: []string{"EOF"}},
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
			replayDaemonNotice(t, trace, tc.firstStatus, tc.firstErrors)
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

func replayDaemonNotice(t *testing.T, trace modelreplay.Trace, firstStatus int, firstErrors []string) {
	t.Helper()
	delivery := newCatchUpDelivery(t)
	delivery.putSpecGate(t, "artifact-spec", 6)
	clock := delivery.now.UTC().Truncate(time.Microsecond)
	delivery.runner.now = func() time.Time { return clock }
	listener := &daemonNoticeReplayEndpoint{
		readFirstPublish: func(ctx context.Context, rowID int64) (record.FirstPublish, error) {
			var first record.FirstPublish
			err := delivery.pool.QueryRow(ctx, "select first_publish from outbox where id = $1", rowID).Scan(&first)
			return first, err
		},
	}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	delivery.runner.notices = notify.New(server.URL, "")

	var rowID int64
	var rowKeyOnWire, firstBody string
	var firstPublish record.FirstPublish
	var retryAt time.Time
	var publishes int64

	run := func(status int, sends int) daemonNoticeReplayRequest {
		t.Helper()
		before := listener.respondWith(status, rowID)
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
	observeProducer := func() error {
		wantRows := 0
		if rowID != 0 && publishes < 2 {
			wantRows = 1
		}
		if got := outboxRows(t, delivery.pool); got != wantRows {
			return fmt.Errorf("outbox has %d rows, want %d after %d HTTP sends for row %d", got, wantRows, publishes, rowID)
		}
		if wantRows == 0 {
			return nil
		}
		var attempts, refusals int64
		var nextAt time.Time
		var leaseToken, lastError string
		var hasFirst bool
		var first record.FirstPublish
		err := delivery.pool.QueryRow(t.Context(), `select attempts, refusals, next_at, lease_token, last_error,
			first_publish is not null, coalesce(first_publish, '{}'::jsonb)
			from outbox where id = $1`, rowID).Scan(&attempts, &refusals, &nextAt, &leaseToken, &lastError, &hasFirst, &first)
		if err != nil {
			return fmt.Errorf("read retained outbox row %d: %w", rowID, err)
		}
		if attempts != publishes || leaseToken != "" {
			return fmt.Errorf("row %d has attempts=%d lease=%q, want %d released attempts", rowID, attempts, leaseToken, publishes)
		}
		if publishes == 0 {
			if hasFirst || refusals != 0 || nextAt.After(clock) || lastError != "" {
				return fmt.Errorf("unsent row %d has first publish=%v refusals=%d next_at=%v last_error=%q", rowID, hasFirst, refusals, nextAt, lastError)
			}
			return nil
		}
		if !nextAt.Equal(retryAt) {
			return fmt.Errorf("row %d retries at %v after the first send, want %v", rowID, nextAt, retryAt)
		}
		for _, expected := range firstErrors {
			if !strings.Contains(lastError, expected) {
				return fmt.Errorf("row %d retained error %q after the first send, want %q", rowID, lastError, expected)
			}
		}
		if firstStatus == http.StatusNotFound {
			if hasFirst || refusals != 1 {
				return fmt.Errorf("row %d after a definitive refusal has first publish=%v refusals=%d, want no first publish and one refusal", rowID, hasFirst, refusals)
			}
		} else if !hasFirst || refusals != 0 || first != firstPublish {
			return fmt.Errorf("row %d after an uncertain publish has first publish=%+v refusals=%d, want %+v and no refusal", rowID, first, refusals, firstPublish)
		}
		return nil
	}
	publish := func(status int) {
		t.Helper()
		got := run(status, 1)
		var request listenerwire.PublishRequest
		if got.err != nil || got.method != http.MethodPost || got.path != "/v1/messages/publish" || json.Unmarshal([]byte(got.body), &request) != nil {
			t.Fatalf("publish carried %s %s with body %q, read error %v", got.method, got.path, got.body, got.err)
		}
		wantKey := rowKeyOnWire
		if publishes == 1 && firstStatus == http.StatusNotFound {
			wantKey += ":r1"
		}
		if request.Topic != daemonNoticeReplayTopic || request.DedupeKey != wantKey || request.Keep == nil || *request.Keep ||
			request.KeepFor != "" || request.SourceSession != "" || request.Handoff == nil || *request.Handoff ||
			request.Message != "catch-up on LEGION-1" || request.Payload == nil {
			t.Fatalf("publish of row %d under %s sent the wrong role envelope: %s", rowID, wantKey, got.body)
		}
		want := record.FirstPublish{DedupeKey: wantKey, Message: request.Message, Payload: *request.Payload}
		if got.recordErr != nil || got.recorded != want {
			t.Fatalf("row %d had first publish %+v when the HTTP request arrived, want %+v (read error %v)", rowID, got.recorded, want, got.recordErr)
		}
		publishes++
		if publishes != 1 {
			if firstStatus == http.StatusNotFound {
				if !strings.Contains(*request.Payload, `"artifact":"artifact-spec","version":8`) {
					t.Fatalf("recomposed catch-up after a refusal omits spec version 8: %s", *request.Payload)
				}
			} else if got.body != firstBody {
				t.Fatalf("retry of row %d changed its first HTTP body\nfirst: %s\nretry: %s", rowID, firstBody, got.body)
			}
			return
		}
		if !strings.Contains(*request.Payload, `"artifact":"artifact-spec","version":7`) {
			t.Fatalf("first catch-up omits spec version 7: %s", *request.Payload)
		}
		if status == http.StatusOK {
			t.Fatal("the trace reached a successful publish without a refused or ambiguous first publish")
		}
		firstBody = got.body
		firstPublish = want
		retryAt = clock.Add(daemonNoticeFirstBackoff)
		delivery.putSpecGate(t, "artifact-spec", 8)
	}

	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		notice := daemonNoticeValue[modelreplay.Record](t, state, "notice")
		if daemonNoticeValue[bool](t, state, "keepFor") || notice["target"] != "role" {
			return fmt.Errorf("expected a notice to the role using keep false, got %v", notice)
		}
		modelRows := daemonNoticeValue[modelreplay.Set](t, state, "rows")
		if rowID == 0 && len(modelRows) != 0 {
			if len(modelRows) != 1 || notice["phase"] != "waiting" {
				return fmt.Errorf("expected one new model row for a waiting notice, got %v and %v", modelRows, notice)
			}
			keptCatchUp(t, delivery.pool, delivery.records, daemonNoticeReplayIssue, 1, clock)
			rows := catchUpRows(t, delivery.pool, daemonNoticeReplayIssue)
			if len(rows) != 1 {
				return fmt.Errorf("raise queued %d PostgreSQL catch-ups, want one", len(rows))
			}
			rowID = rows[0].ID
			rowKeyOnWire = rowKey(t, delivery.pool, rowID)
			delivery.putSpecGate(t, "artifact-spec", 7)
		}
		answers := daemonNoticeValue[modelreplay.Set](t, state, "answers")
		if len(answers) == 0 {
			if publishes == 1 {
				clock = retryAt.Add(-time.Microsecond)
			}
			if publishes != 0 {
				run(http.StatusOK, 0)
			}
			return observeProducer()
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
		case publishes == 0 && firstStatus == http.StatusNotFound && role["live"] == false && answer["outcome"] == "failed":
			publish(firstStatus)
		case publishes == 0 && firstStatus != http.StatusNotFound && role["live"] == true && answer["outcome"] == "held":
			publish(firstStatus)
		case publishes == 1 && firstStatus == http.StatusNotFound && role["live"] == true && answer["outcome"] == "stored":
			if notice["phase"] != "waiting" {
				return fmt.Errorf("the stored answer must precede the model's receipt: %v", notice)
			}
			clock = retryAt
			publish(http.StatusOK)
		default:
			return fmt.Errorf("unexpected role answer %v with holder %v after %d publishes", answer, role, publishes)
		}
		return observeProducer()
	})
	last := trace.States[len(trace.States)-1]
	if firstStatus != http.StatusNotFound && publishes == 1 {
		notice := daemonNoticeValue[modelreplay.Record](t, last, "notice")
		if notice["phase"] != "waiting" || notice["held"] != true {
			t.Fatalf("the model must wait for a receipt after a lost answer: %v", notice)
		}
		clock = retryAt
		publish(http.StatusOK)
	}
	if publishes != 2 {
		t.Fatalf("after replay, sent %d publishes, want two attempts of row %d", publishes, rowID)
	}
	if err := observeProducer(); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(outboxLease + time.Minute)
	run(http.StatusOK, 0)
}

type daemonNoticeReplayRequest struct {
	method, path, body string
	err                error
	recorded           record.FirstPublish
	recordErr          error
}

type daemonNoticeReplayEndpoint struct {
	mu               sync.Mutex
	status           int
	rowID            int64
	requests         []daemonNoticeReplayRequest
	readFirstPublish func(context.Context, int64) (record.FirstPublish, error)
}

func (e *daemonNoticeReplayEndpoint) respondWith(status int, rowID int64) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = status
	e.rowID = rowID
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
	status, rowID := e.status, e.rowID
	e.mu.Unlock()
	first, recordErr := e.readFirstPublish(r.Context(), rowID)
	e.mu.Lock()
	e.requests = append(e.requests, daemonNoticeReplayRequest{
		method: r.Method, path: r.URL.Path, body: string(body), err: err, recorded: first, recordErr: recordErr,
	})
	e.mu.Unlock()
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
		http.Error(w, "unexpected request", http.StatusNotFound)
		return
	}
	if status == daemonNoticeNoHTTPReply {
		panic(http.ErrAbortHandler)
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
