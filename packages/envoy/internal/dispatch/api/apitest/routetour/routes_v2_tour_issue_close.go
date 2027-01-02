//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("issue-close", issueCloseTourSteps) }

func issueCloseTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodGet, Pattern: "/issues/{key}/close", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, As: testserver.TourPerson("alice")}
		},
		Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}, {
		Method: http.MethodPost, Pattern: "/issues/{key}/close", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			apitest.SeedExec(t, tour.Database, "the default branch of the toured repository",
				`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.TourCloseRepo)
			apitest.WriteKnownMergeOnBase(t, tour.Database, apitest.TourCloseRepo, 1000+int(tour.Keys.Add(1)), apitest.HeadCommit, issue.Key, "main", apitest.MergeCommit)
			return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, tour.Database, issue.Key).LastSeq,
			}, As: testserver.TourPerson("alice")}
		},
		Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}
