package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheIndexCheckNamesTheGateAndMarkReadsOfMountedRoutes(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	artifacts := "/api/v1/issues/" + seed.firstIssue + "/artifacts"
	uploadDocument(t, seed.handler, "/api/v1/issues/"+seed.firstIssue, "notes.md", "# Notes\n\nOne.\n")
	replacement := map[string]any{
		"name": "notes.md", "content": "# Notes\n\nTwo.\n",
		"precondition": uploadBaseNamed(t, seed.handler, artifacts, "notes.md"),
	}
	ctx, sent := storetest.WithOwnRequestStatements(t.Context())
	send := func(method, target string, body any, want int) {
		t.Helper()
		response := httptest.NewRecorder()
		seed.handler.ServeHTTP(response, newDispatchRequest(t, method, target, body, "alice").WithContext(ctx))
		requireGateStatus(t, response, want)
	}
	send(http.MethodGet, "/api/v1/me/replies?kind=reply,agent&state=inbox&limit=10", nil, http.StatusOK)
	send(http.MethodPost, artifacts, replacement, http.StatusCreated)

	faults := sent.LostIndexes(t)

	for _, want := range []struct{ table, column, place, sql string }{
		{table: "graph_tuples", column: "from_id", sql: "with gate_issues as"},
		{table: "asks", column: "anchor", place: "docs.(*Service).openAnchoredMarks (anchor_refresh.go:"},
		{table: "comments", column: "anchor", place: "docs.(*Service).openAnchoredMarks (anchor_refresh.go:"},
	} {
		if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
			return fault.Refused == nil && fault.Table == want.table && slices.Contains(fault.Without, want.column) &&
				strings.Contains(fault.Place, want.place) && strings.Contains(fault.SQL, want.sql)
		}) {
			t.Errorf("the check named no loss of %s.%s: %v", want.table, want.column, faults)
		}
	}
}
