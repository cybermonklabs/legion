package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// pendingRelayBroker answers the pending protocol over HTTP, never supplying traversal counts.
// Each request of a relay starts at the first page, including a v2 request for a later offset.
// reset changes the answer between serial requests; the mutex also guards its HTTP goroutine.
type pendingRelayBroker struct {
	rows   []wire.PendingEntry
	mu     sync.Mutex
	mode   string
	called int
}

const pendingRelayFailure = `{"code":"INTERNAL","error":"later page failed"}`
const pendingRelayPagingRequired = `{"code":"PENDING_PAGING_REQUIRED","error":"send explicit pages"}`

func (b *pendingRelayBroker) reset(mode string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mode, b.called = mode, 0
}

func (b *pendingRelayBroker) calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.called
}

func (b *pendingRelayBroker) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	b.mu.Lock()
	b.called++
	mode := b.mode
	b.mu.Unlock()
	query := r.URL.Query()
	if r.Method != http.MethodGet || r.URL.Path != "/v1/pending" || query.Get("limit") != "100" ||
		query.Get("approver") != "alice" || !slices.Equal(query["state"], []string{"pending", "expired"}) ||
		r.Header.Get("Authorization") != "Bearer "+credentialTestAccountToken {
		t.Errorf("unexpected broker call: %s %s, headers %v", r.Method, r.URL, r.Header)
		http.Error(w, "unexpected broker call", http.StatusBadRequest)
		return
	}
	start := 0
	if after := query.Get("after"); after != "" {
		var err error
		start, err = strconv.Atoi(after)
		if err != nil || start <= 0 || start%100 != 0 || start >= len(b.rows) {
			t.Errorf("unexpected continuation %q", after)
			http.Error(w, "unexpected continuation", http.StatusBadRequest)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if mode == "legacy_409" {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, pendingRelayPagingRequired)
		return
	}
	if mode == "later_error" && start != 0 {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, pendingRelayFailure)
		return
	}
	rows := b.rows
	if mode == "empty" {
		rows = rows[:0]
	}
	if mode == "old_complete" || mode == "new_then_old_complete" && start != 0 {
		if err := json.NewEncoder(w).Encode(wire.PendingResponse{Pending: rows}); err != nil {
			t.Errorf("write old complete answer: %v", err)
		}
		return
	}
	end := min(start+100, len(rows))
	next := ""
	if end < len(rows) {
		next = strconv.Itoa(end)
	}
	if err := json.NewEncoder(w).Encode(wire.PendingResponse{Pending: rows[start:end], NextAfter: &next}); err != nil {
		t.Errorf("write pending page: %v", err)
	}
}

// pendingRelayRequest drives the registered router, its real client and its access-log wrapper.
// Only its request record is returned; setup and background service records cannot stand in for it.
func pendingRelayRequest(t *testing.T, handler http.Handler, target string) (*httptest.ResponseRecorder, slog.Record) {
	t.Helper()
	var records logtest.Recorder
	restore := logtest.Swap(t, &records)
	defer restore()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	var requests []slog.Record
	for _, record := range records.Records() {
		if record.Message == accesslog.Message {
			requests = append(requests, record)
		}
	}
	if len(requests) != 1 {
		t.Fatalf("%s wrote %d request records, want one", target, len(requests))
	}
	return response, requests[0]
}

func pendingRelayText(t *testing.T, record slog.Record) string {
	t.Helper()
	var logged logtest.Buffer
	if err := slog.NewTextHandler(&logged, nil).Handle(context.Background(), record.Clone()); err != nil {
		t.Fatal(err)
	}
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("rendered %d request lines: %s", len(lines), logged.String())
	}
	return lines[0]
}

func requirePendingRelayFields(t *testing.T, line string, rows, pages int, continuationLeft bool, status int) {
	t.Helper()
	for field, want := range map[string]string{
		"pending_rows": strconv.Itoa(rows), "pending_pages": strconv.Itoa(pages),
		"pending_continuation_left": strconv.FormatBool(continuationLeft), "status": strconv.Itoa(status),
	} {
		if got, found := horizontest.Field(line, field); !found || got != want {
			t.Errorf("request line %s = %q (present %t), want %q: %s", field, got, found, want, line)
		}
	}
	accesslogtest.Timings(t, line)
}

func pendingRelayIDs(rows []wire.PendingEntry) []string {
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].RecordID
	}
	return ids
}

func TestPendingRelaysRecordActualTraversal(t *testing.T) {
	// Not parallel: logtest.Swap captures the default logger for each real routed request.
	broker := &pendingRelayBroker{rows: make([]wire.PendingEntry, 251)}
	for i := range broker.rows {
		id := fmt.Sprintf("record-%03d", i)
		broker.rows[i] = wire.PendingEntry{
			RecordID: id, Kind: "agent_secret", Identifiers: []string{id},
			RequestedAt: time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC),
			ApproveURL:  "https://broker.example/approve/" + id,
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { broker.serve(t, w, r) }))
	testcleanup.Add(t, upstream.Close)
	handler := newCredentialTestHandler(t, upstream.URL)
	const v1 = "/api/v1/credential-requests?approver=me"
	const v2 = "/api/v2/credential-requests?limit=100&offset=0"
	var v1Record slog.Record
	for _, test := range []struct {
		name, mode, target string
		start, end, calls  int
	}{
		{"v1", "pages", v1, 0, 251, 3},
		{"v2_first", "pages", v2, 0, 100, 3},
		{"v2_last", "pages", "/api/v2/credential-requests?limit=100&offset=200", 200, 251, 3},
		{"old_complete", "old_complete", v1, 0, 251, 1},
		{"new_then_old_complete", "new_then_old_complete", v1, 0, 251, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			broker.reset(test.mode)
			response, record := pendingRelayRequest(t, handler, test.target)
			if response.Code != http.StatusOK {
				t.Fatalf("%s = %d %s", test.target, response.Code, response.Body.String())
			}
			var answer struct {
				Pending []wire.PendingEntry `json:"pending"`
				Items   []wire.PendingEntry `json:"items"`
				Total   int                 `json:"total"`
				Offset  int                 `json:"offset"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			rows := answer.Pending
			if strings.HasPrefix(test.target, "/api/v2/") {
				rows = answer.Items
				if answer.Total != len(broker.rows) || answer.Offset != test.start {
					t.Errorf("v2 changed offset paging: %s", response.Body.String())
				}
			}
			if got, want := pendingRelayIDs(rows), pendingRelayIDs(broker.rows[test.start:test.end]); !slices.Equal(got, want) {
				t.Errorf("response ids = %v, want broker ids %v", got, want)
			}
			if calls := broker.calls(); calls != test.calls {
				t.Errorf("broker received %d calls, want %d", calls, test.calls)
			}
			decoded := len(broker.rows)
			if test.mode == "new_then_old_complete" {
				// The client also decoded the 100-row explicit page that the complete answer replaced.
				decoded += 100
			}
			requirePendingRelayFields(t, pendingRelayText(t, record), decoded, test.calls, false, response.Code)
			if test.name == "v1" {
				v1Record = record.Clone()
			}
		})
	}
	for _, mode := range []string{"empty", "later_error", "legacy_409"} {
		t.Run(mode, func(t *testing.T) {
			for _, route := range []struct{ name, target string }{{"v1", v1}, {"v2", v2}} {
				t.Run(route.name, func(t *testing.T) {
					broker.reset(mode)
					response, record := pendingRelayRequest(t, handler, route.target)
					rows, pages, calls, status, continuationLeft := 0, 1, 1, http.StatusOK, false
					switch mode {
					case "empty":
						var answer struct {
							Pending []wire.PendingEntry `json:"pending"`
							Items   []wire.PendingEntry `json:"items"`
						}
						if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
							t.Fatal(err)
						}
						if len(answer.Pending) != 0 || len(answer.Items) != 0 || strings.TrimSpace(response.Body.String()) == "null" {
							t.Errorf("empty list = %s, want no rows and not brokerless null", response.Body.String())
						}
					case "later_error", "legacy_409":
						wantBody := pendingRelayFailure
						rows, pages, calls, status, continuationLeft = 100, 1, 2, http.StatusInternalServerError, true
						if mode == "legacy_409" {
							wantBody = pendingRelayPagingRequired
							rows, pages, calls, status, continuationLeft = 0, 0, 1, http.StatusConflict, false
						}
						if route.name == "v1" {
							if response.Body.String() != wantBody {
								t.Errorf("v1 refusal = %s, want verbatim %s", response.Body.String(), wantBody)
							}
						} else {
							var got, want map[string]any
							if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
								t.Fatal(err)
							}
							if err := json.Unmarshal([]byte(wantBody), &want); err != nil {
								t.Fatal(err)
							}
							if got["code"] != want["code"] || got["error"] != want["error"] || got["items"] != nil || got["pending"] != nil {
								t.Errorf("v2 refusal = %s, want %s without a partial list", response.Body.String(), wantBody)
							}
						}
					}
					if response.Code != status || broker.calls() != calls {
						t.Errorf("response = %d %s, broker calls %d; want status %d, calls %d", response.Code, response.Body.String(), broker.calls(), status, calls)
					}
					requirePendingRelayFields(t, pendingRelayText(t, record), rows, pages, continuationLeft, status)
				})
			}
		})
	}
	t.Run("brokerless", func(t *testing.T) {
		withoutBroker := newCredentialTestHandler(t, "")
		response, record := pendingRelayRequest(t, withoutBroker, v1)
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "null" {
			t.Fatalf("brokerless v1 = %d %s, want 200 null", response.Code, response.Body.String())
		}
		requirePendingRelayFields(t, pendingRelayText(t, record), 0, 0, false, response.Code)
		response, record = pendingRelayRequest(t, withoutBroker, v2)
		if response.Code != http.StatusNotFound || decodeBody[struct {
			Code string `json:"code"`
		}](t, response).Code != "FEATURE_OFF" {
			t.Fatalf("brokerless v2 = %d %s, want 404 FEATURE_OFF", response.Code, response.Body.String())
		}
		if line := pendingRelayText(t, record); strings.Contains(line, "pending_") {
			t.Errorf("brokerless v2 noted a traversal: %s", line)
		}
	})
	t.Run("logger_formats", func(t *testing.T) {
		if v1Record.Message != accesslog.Message {
			t.Fatal("the v1 case did not capture an actual request record")
		}
		for _, format := range []struct {
			name string
			new  func(io.Writer) slog.Handler
		}{
			{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
			{"json", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
			{"cloud", logging.NewCloudHandler},
		} {
			t.Run(format.name, func(t *testing.T) {
				var logged logtest.Buffer
				if err := format.new(&logged).Handle(context.Background(), v1Record.Clone()); err != nil {
					t.Fatal(err)
				}
				if format.name == "text" {
					requirePendingRelayFields(t, strings.TrimSpace(logged.String()), len(broker.rows), 3, false, http.StatusOK)
				} else {
					lines := logtest.JSONLines(t, logged.String())
					if len(lines) != 1 {
						t.Fatalf("rendered %d JSON lines, want one", len(lines))
					}
					line := lines[0]
					if line["pending_rows"] != float64(len(broker.rows)) || line["pending_pages"] != float64(3) || line["pending_continuation_left"] != false {
						t.Errorf("rendering lost actual traversal fields: %s", logged.String())
					}
				}
				if dir := os.Getenv("PENDING_RELAY_CAPTURE_DIR"); dir != "" {
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, format.name+".log"), []byte(logged.String()), 0600); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	})
}
