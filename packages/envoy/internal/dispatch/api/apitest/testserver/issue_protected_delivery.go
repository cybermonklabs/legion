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
	for read, got := range map[string]model.IssueEligibility{
		"issue": apitest.ReadTestIssue(t, handler, dependent).IssueEligibility,
		"list":  apitest.ListedIssue(t, handler, "/api/v1/issues?project="+core.LegionProjectOfForTest(dependent), dependent).IssueEligibility,
	} {
		if got.Eligible == nil || *got.Eligible != eligible || got.UnmetBlockers == nil || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s: %s eligibility of %s is %+v, want eligible %t and unmet_blockers %#v", what, read, dependent, got, eligible, unmet)
		}
	}
}
