//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type EventLogRow struct {
	ID         int64   `json:"id"`
	Type       string  `json:"type"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	Project    string  `json:"project"`
}

func ReadEventLogPage(t *testing.T, handler http.Handler, query string) ([]EventLogRow, map[int64]json.RawMessage) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	raw := DecodeBody[[]json.RawMessage](t, response)
	rows := make([]EventLogRow, len(raw))
	byID := make(map[int64]json.RawMessage, len(raw))
	for index, event := range raw {
		if err := json.Unmarshal(event, &rows[index]); err != nil {
			t.Fatalf("decode event %s: %v", event, err)
		}
		byID[rows[index].ID] = event
	}
	return rows, byID
}

func ReadEventLogBehindHorizon(t *testing.T, handler http.Handler, database *store.Store, what string, holds func([]EventLogRow) bool) ([]EventLogRow, map[int64]json.RawMessage) {
	t.Helper()
	type page struct {
		rows []EventLogRow
		byID map[int64]json.RawMessage
	}
	read := AwaitHorizonRead(t, database, what, func() page {
		rows, byID := ReadEventLogPage(t, handler, "")
		return page{rows: rows, byID: byID}
	}, func(read page) bool { return holds(read.rows) }, func(read page) string { return fmt.Sprintf("%+v", read.rows) })
	return read.rows, read.byID
}
