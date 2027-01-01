//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequireIssueCreateRefused(t *testing.T, database *store.Store, response *httptest.ResponseRecorder, before map[string]int64) {
	t.Helper()
	apitest.RequireRefused(t, response, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
	_, message := RefusalOf(t, response)
	if !strings.Contains(message, model.ScopeIssueCreate) {
		t.Errorf("refusal %q names no issue-create scope", message)
	}
	if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
		t.Errorf("challenge = %q, want %q", got, want)
	}
	after := apitest.IssueCreateRowCounts(t, database)
	for table, want := range before {
		if got := after[table]; got != want {
			t.Errorf("refused create changed %s from %d rows to %d", table, want, got)
		}
	}
}

func (r *BrokerTokenRig) RequireCreateRefused(t *testing.T, request func() *http.Request) {
	t.Helper()
	AwaitBackgroundWrites(t, r.Served)
	before := apitest.IssueCreateRowCounts(t, r.Database)
	response := r.Serve(request())
	AwaitBackgroundWrites(t, r.Served)
	RequireIssueCreateRefused(t, r.Database, response, before)
}
