// results_head_rule_rig_test.go is the Dispatch the tests of the head rule of a `before_merge`
// check build (newHeadRuleRig): an issue of a repository whose Verification document holds one
// check, k1, read through a GitHub that holds every commit. The tests hold the route's answer as
// cybermonklabs/legion#4230 writes it, and the rig is made of helpers its earlier rounds hold too,
// so each test builds at a commit before the rule and fails there on its own assertion.
package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ciJobRepository = "example-org/example-repo"
	ciJobCommit     = "0123456789abcdef0123456789abcdef01234567"
	ciJobHead       = "fedcba9876543210fedcba9876543210fedcba98"
)

var headRuleVerification = ciCheckBlock("k1", `negative_control="A build whose server does not build."`)

type headRuleRig struct {
	handler  http.Handler
	database *store.Store
	issue    string
}

func newHeadRuleRig(t *testing.T) headRuleRig {
	t.Helper()
	handler, database := resultsGitHubAnswering(t, map[string]bool{ciJobRepository: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "ACME", ciJobRepository, "A change in several pull requests")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", headRuleVerification)
	return headRuleRig{handler: handler, database: database, issue: issue.Key}
}
