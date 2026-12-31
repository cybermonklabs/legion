//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func NewHeadRuleRig(t *testing.T) apitest.HeadRuleRig {
	t.Helper()
	handler, database := ResultsGitHubAnswering(t, map[string]bool{apitest.CiJobRepository: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := IssueInRepository(t, handler, "ACME", apitest.CiJobRepository, "A change in several pull requests")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.HeadRuleVerification)
	return apitest.HeadRuleRig{Handler: handler, Database: database, Issue: issue.Key}
}
