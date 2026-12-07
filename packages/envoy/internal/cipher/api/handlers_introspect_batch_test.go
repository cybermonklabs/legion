package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestBatchLogsHoldUncheckableCauseOnce verifies that writeIntrospectionBatchResults logs the
// person and underlying Verdict.Err for HOLD_UNCHECKABLE while keeping per-code deduplication and
// returning only the safe public words in the HTTP response body.
func TestBatchLogsHoldUncheckableCauseOnce(t *testing.T) {
	// Not parallel: captures the process-wide default logger.
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)

	cause := errors.New("standing table query failed: dial tcp 10.0.0.9:5432: connection refused")
	first := &oauth.HoldUncheckableError{Verdict: hold.Verdict{
		Kind:   hold.Uncheckable,
		Person: "dave@example.com",
		Err:    cause,
	}}
	second := &oauth.HoldUncheckableError{Verdict: hold.Verdict{
		Kind:   hold.Uncheckable,
		Person: "erin@example.com",
		Err:    errors.New("second cause suppressed by per-code deduplication"),
	}}

	w := httptest.NewRecorder()
	writeIntrospectionBatchResults(w, []oauth.IntrospectionResult{
		{Err: first},
		{Err: second},
	})

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	var got oauthwire.IntrospectionBatch
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got.Results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(got.Results))
	}
	for i, item := range got.Results {
		if item.Error == nil || item.Error.Status != http.StatusServiceUnavailable || item.Error.Code != hold.CodeUncheckable {
			t.Fatalf("result[%d] = %+v, want 503 %s", i, item, hold.CodeUncheckable)
		}
		if strings.Contains(item.Error.Message, cause.Error()) {
			t.Fatalf("result[%d] leaked underlying error in response message: %q", i, item.Error.Message)
		}
	}

	records := capture.Records()
	var holdLogs []slog.Record
	for _, rec := range records {
		if rec.Level == slog.LevelError {
			holdLogs = append(holdLogs, rec)
		}
	}
	if len(holdLogs) != 1 {
		t.Fatalf("logged %d error records, want 1 (per-code deduplication)", len(holdLogs))
	}
	attrs := map[string]string{}
	holdLogs[0].Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	if attrs["person"] != "dave@example.com" {
		t.Errorf("logged person = %q, want %q", attrs["person"], "dave@example.com")
	}
	if !strings.Contains(attrs["error"], cause.Error()) {
		t.Errorf("logged error = %q, want underlying Verdict.Err containing %q", attrs["error"], cause.Error())
	}
}
