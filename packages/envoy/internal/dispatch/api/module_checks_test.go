package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-checks holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-checks",
	"GET /api/v1/ci-verification",
	"GET /api/v2/ci-reconcile-passes",
	"GET /api/v2/ci-verification",
	"GET /api/v2/issues/{key}/checks",
	"POST /api/v2/issues/{key}/results",
	"POST /api/v2/issues/{key}/results/dry-run",
	"PUT /api/v2/results/{id}/state",
)

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/ci-reconcile-passes": {from: "GET /api/v1/ci-reconcile/passes", target: "/api/v2/ci-reconcile-passes"},
	"GET /api/v2/issues/{key}/checks": {from: "GET /api/v1/issues/{key}/results", target: "/api/v2/issues/$issue/checks", change: func(checks *rowDrive) {
		for index, member := range checks.volatile {
			if index == 0 {
				checks.volatile = append([]volatileMember(nil), checks.volatile...)
			}
			checks.volatile[index].path = strings.Replace(member.path, "checks.", "items.", 1)
		}
	}},
})

// The CI verification stamp's head is of driveRepo, the drive issue's repository by its
// project's default, and the drive's CI reader stamps every head (stampedCIStamps); the read
// resolves that repository through the walk of the issue's chain (refs.IssueRepoTerms).
var _ = AddReadRowDrives(driveAtBothVersions("/ci-verification", "/ci-verification?issue=$issue&owner=acme&repo=widgets&number=17&sha="+strings.Repeat("a", 40), `\brepo_chain\b`))

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v2/issues/{key}/checks": sentAt(issueDocument, issueTarget("v2", "/checks"), nil),
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	"GET /api/v2/issues/{key}/checks": answerLive,
})

var _ = AddDocumentReachingRoutes([]string{
	"GET /api/v2/issues/{key}/checks",
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/ci-verification", class: noVersion, handler: "(*server).getCIVerification"},
	{route: "GET /api/v2/ci-reconcile-passes", class: noVersion, handler: "(*server).listCIReconcilePassesV2"},
	{route: "GET /api/v2/ci-verification", class: noVersion, handler: "(*server).getCIVerification"},
	// Read.AsOf is asOfNoHistory (declaredRead -> v2AsOf) and issueChecksV2Query does not declare as_of; asOfGate refuses as_of so checkBlocksAtTheCut and versionAtTheCut are unreachable and only live Docs.TextWithBlocks runs.
	{route: "GET /api/v2/issues/{key}/checks", class: noVersion, handler: "(*server).listIssueChecksV2"},
})

var _ = AddTourSteps("issues-checks", issuesChecksTourSteps)

// issuesChecksTourSteps are the route tour's steps of an issue's checks and results: each route,
// and the checks read with the commit at= names.
func issuesChecksTourSteps() []tourStep {
	alice := tourPerson("alice")
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	withChecks := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			tour.result(t, issue)
			return tourRequest{Path: map[string]string{"key": issue.Key}, Query: query, As: alice}
		}
	}
	// recordsResult is the request of the result record and its dry run: k1 passing at the head
	// commit, on an issue whose Verification document holds tourChecks.
	recordsResult := func(t *testing.T, tour *routeTour) tourRequest {
		issue := tour.issue(t)
		tour.issueDocument(t, issue.Key, "verification.md", tourChecks)
		return tourRequest{Path: map[string]string{"key": issue.Key}, Body: resultBody("k1", "pass", headCommit, nil), As: alice}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/checks", Status: http.StatusOK,
			Setup: withChecks(nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/checks", Name: "compared with the commit at names", Status: http.StatusOK,
			Setup: withChecks(url.Values{"at": {headCommit}}), Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/results", Status: http.StatusCreated,
			Setup: recordsResult, Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/results/dry-run", Status: http.StatusOK,
			Setup: recordsResult, Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/results/{id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"id": tour.result(t, tour.issue(t))},
					Body: map[string]any{"state": "retracted", "reason": "The tour ran it at the wrong commit."}, As: alice,
				}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ResultNotFound}},
		},
	}
}

var _ = AddTourSteps("misc-checks", miscChecksTourSteps)

// miscChecksTourSteps are the route tour's steps of the CI verification and the CI reconcile
// passes.
func miscChecksTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			// A head of the repository the toured issue's project defaults to, which the tour's CI
			// reader stamps (stampedCIStamps).
			Method: http.MethodGet, Pattern: "/ci-verification", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				project, _, _ := strings.Cut(issue.Key, "-")
				setDefaultRepository(t, tour.handler, project, "acme/widgets")
				return tourRequest{Query: url.Values{
					"issue": {issue.Key}, "owner": {"acme"}, "repo": {"widgets"}, "number": {"17"},
					"sha": {"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci-reconcile-passes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				endedCIPass(t, tour.database, uuid.NewString(), time.Minute, "complete")
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
	}
}

var _ = AddDelegationComputationRows(map[string]bool{
	"POST /api/v2/issues/{key}/results/dry-run": true,
})
