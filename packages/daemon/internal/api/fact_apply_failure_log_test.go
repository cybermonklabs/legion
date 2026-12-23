package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// The 500 FACT_APPLY_FAILED answer names no cause, so the daemon's log is the one place an
// operator can read why PostgreSQL refused the fact.
func TestAFactRouteWhoseApplyFailsLogsItsCause(t *testing.T) {
	t.Parallel()
	refusedByPostgres := errors.New(`ERROR: new row for relation "defects" violates check constraint "defects_carried_task_check" (SQLSTATE 23514)`)
	var logged testlog.Buffer
	testServer := &server{
		log:      slog.New(slog.NewJSONHandler(&logged, nil)),
		stopping: context.Background(),
		pool:     testStore(t).Pool(),
		handlers: []intake.Handler{&factRecorder{err: refusedByPostgres}},
	}
	recorder := httptest.NewRecorder()

	testServer.applyFact(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/plans/register", nil),
		"api:test:1", intake.CloseRoot{Issue: "LEGION-208", Reason: "moot"}, struct{}{})

	if message := refused(t, recorder, http.StatusInternalServerError, "FACT_APPLY_FAILED"); message != "could not apply fact" {
		t.Errorf("the refusal says %q, want %q", message, "could not apply fact")
	}
	var errorRecords []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("the server logged %q, which is not a JSON record: %v", line, err)
		}
		if record["level"] == "ERROR" {
			errorRecords = append(errorRecords, record)
		}
	}
	if len(errorRecords) != 1 {
		t.Fatalf("the log holds %d records at ERROR, want the one naming the apply's cause; log:\n%s", len(errorRecords), logged.String())
	}
	if got := errorRecords[0]["error"]; got != refusedByPostgres.Error() {
		t.Errorf("the record's error = %v, want %q", got, refusedByPostgres.Error())
	}
	if got := errorRecords[0]["event"]; got != "api:test:1" {
		t.Errorf("the record's event = %v, want %q", got, "api:test:1")
	}
}
