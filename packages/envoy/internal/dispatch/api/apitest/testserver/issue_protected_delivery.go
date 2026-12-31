//go:build testhooks

package testserver

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func RequireListedEligibility(t *testing.T, handler http.Handler, what, dependent string, eligible bool, unmet []string) {
	t.Helper()
	path := "/api/v2/issues/" + dependent + "/workflow"
	got := apitest.DecodeBody[apitest.Rule7Snapshot](t, apitest.WantStatus(t, "read "+path,
		apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)).Admission
	if got == nil || got.Eligible != eligible || !slices.Equal(got.BlockedBy, unmet) {
		t.Errorf("%s: workflow admission of %s is %+v, want eligible %t and blocked_by %#v", what, dependent, got, eligible, unmet)
	}
	RequireIssueAndListEligibility(t, handler, what, dependent, eligible, unmet)
}

func RequireIssueAndListEligibility(t *testing.T, handler http.Handler, what, dependent string, eligible bool, unmet []string) {
	t.Helper()
	issuePath, listPath := "/api/v2/issues/"+dependent, "/api/v2/issues?key="+dependent
	items := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, "list "+listPath,
		apitest.DispatchRequest(t, handler, http.MethodGet, listPath, nil, "alice"), http.StatusOK)).Items
	if len(items) != 1 {
		t.Fatalf("%s: GET %s lists %d issues, want %s alone", what, listPath, len(items), dependent)
	}
	for read, got := range map[string]model.IssueEligibility{
		"issue": apitest.DecodeBody[model.IssueEligibility](t, apitest.WantStatus(t, "read "+issuePath,
			apitest.DispatchRequest(t, handler, http.MethodGet, issuePath, nil, "alice"), http.StatusOK)),
		"list": items[0].IssueEligibility,
		"/api/v2 list": listedV2Issue(t, handler,
			"/api/v2/issues?limit=250&project="+core.LegionProjectOfForTest(dependent), dependent).IssueEligibility,
	} {
		if got.Eligible == nil || *got.Eligible != eligible || got.UnmetBlockers == nil || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s: %s eligibility of %s is %+v, want eligible %t and unmet_blockers %#v", what, read, dependent, got, eligible, unmet)
		}
	}
}

func listedV2Issue(t *testing.T, handler http.Handler, target, key string) apitest.V2IssueListTestItem {
	t.Helper()
	page := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, "read "+target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
	for _, item := range page.Items {
		if item.Key == key {
			return item
		}
	}
	t.Fatalf("GET %s answers no %s among its %d issues", target, key, len(page.Items))
	return apitest.V2IssueListTestItem{}
}
