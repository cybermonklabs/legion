//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (tour *RouteTour) PublishRoleHolders(t *testing.T, issue apitest.TourIssue, holders []issues.IssueRoleHolderForTest) issues.IssueRoleHoldersForTest {
	t.Helper()
	published := tour.Send(t, tour.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set"}),
		RoleHolderPublication(issue, holders), "")
	if published.Code != http.StatusOK {
		t.Fatalf("publish the role holders of %s: %d %s", issue.Key, published.Code, published.Body.String())
	}
	return apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, published)
}

func (tour *RouteTour) AnswersWhileTheIssueLockIsHeld(t *testing.T, issueKey string, republished *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	holding, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue: %v", err)
	}
	defer holding.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), holding, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- tour.Serve(republished) }()
	return testwait.Receive(t, "the publication's answer while another transaction holds the issue's owner lock: "+
		"one that waits on the lock writes, where an equal publication writes nothing", answered)
}

func (tour *RouteTour) PublishRoleHolderSessionSet(t *testing.T, issue apitest.TourIssue, holders []legionkit.IssueRoleHolderSetEntryForTest) legionkit.IssueRoleHolderSetForTest {
	t.Helper()
	published := tour.Send(t, tour.StepRoute(t, TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set"}),
		RoleHolderPublication(issue, holders), "")
	if published.Code != http.StatusOK {
		t.Fatalf("publish the by-session set of %s: %d %s", issue.Key, published.Code, published.Body.String())
	}
	return apitest.DecodeBody[legionkit.IssueRoleHolderSetForTest](t, published)
}

var TourHolders = []issues.IssueRoleHolderForTest{
	{Role: "implementer", Session: "ses-tour-implementer"},
	{Role: "tester", Session: "ses-tour-tester"},
}

func TourSessionHolders(issue apitest.TourIssue) []legionkit.IssueRoleHolderSetEntryForTest {
	return []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "implementer", Session: "ses-tour-implementer"},
		{Role: "tester", Session: "ses-tour-tester-a", Claim: ClaimTokenOf(issue.Key, "tester"), WorksStep: true},
		{Role: "tester", Session: "ses-tour-tester-z"},
	}
}
