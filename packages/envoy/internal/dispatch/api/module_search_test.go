package api

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
)

// The routes module dispatch-search holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-search",
	"GET /api/v1/search-records",
	"GET /api/v2/related-check-stats",
	"GET /api/v2/search-coverage",
	"GET /api/v2/search-records",
	"GET /api/v2/search-results",
	"POST /api/v1/search-records/{id}/opened-hits",
	"POST /api/v2/projects/{key}/related-searches",
	"POST /api/v2/search-records/{id}/opened-hits",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/search-records": {target: "/api/v1/search-records?real_callers=true&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z",
		statement: statementOf(`\bfrom\s+search_records\s+r\s+where\b`)},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/search-records":      {from: "GET /api/v1/search-records"},
	"GET /api/v2/search-coverage":     {from: "GET /api/v1/search/coverage", target: "/api/v2/search-coverage"},
	"GET /api/v2/related-check-stats": {from: "GET /api/v1/related-checks", target: "/api/v2/related-check-stats"},
	"GET /api/v2/search-results":      {from: "GET /api/v1/search/results", target: "/api/v2/search-results?q=drive"},
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	// An opened hit is a row of search_opened_hits under a search's record, no node of the graph
	// and no row of a project-owned kind. One row serves both versions (declareRow), so neither
	// path is a route postCalls holds, and no /api/v1 row there answers for it: it is called with
	// the empty body, as every row that can create no such row is (noObject).
	"POST /api/v2/search-records/{id}/opened-hits": {postCall: noObject},
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	// The command bar's own report of a hit a person opened from a search's answer: no agent tool
	// opens a hit, so no tool of the catalogue performs it.
	"POST /api/v1/search-records/{id}/opened-hits",
})

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v2/search-results":                   sentAt(bothDocuments, nil, nil),
	"POST /api/v2/projects/{key}/related-searches": sentAt(bothDocuments, projectTarget("v2", "/related-searches"), fixed(relatedText)),
})

var _ = AddDeletedListings(map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v2/search-results":                   {documentHit, true},
	"POST /api/v2/projects/{key}/related-searches": {documentHit, true},
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	"GET /api/v2/search-results":                   answerListed,
	"POST /api/v2/projects/{key}/related-searches": answerListed,
})

var _ = AddDocumentReachingRoutes([]string{
	"GET /api/v2/search-results",
	"POST /api/v2/projects/{key}/related-searches",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/search-results": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
		{Name: "a number_project that is no project key", Change: refusalQuery("number_project", "lower"), Code: apicode.InvalidNumberProject},
		{Name: "a status that is no issue status", Change: refusalQuery("status", "nope"), Code: apicode.InvalidStatus},
		{Name: "an author that is no actor id", Change: refusalQuery("author", "has space"), Code: apicode.InvalidAuthor},
	},
	"GET /api/v2/search-records": {
		{Name: "an after that is no time and id", Change: refusalQuery("after", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "no window", Change: refusalWithoutWindow, Code: apicode.SearchRecordsWindowOver24Hours},
		{Name: "a window of 24 hours and one second", Change: refusalWindowOverADay, Code: apicode.SearchRecordsWindowOver24Hours},
	},
	"POST /api/v2/search-records/{id}/opened-hits": {
		{Name: "an id that is no uuid", Change: refusalPath("id", "not-a-uuid"), Code: apicode.SearchRecordNotFound},
		{Name: "another person's search", Change: refusalAsBob, Code: apicode.SearchRecordNotYours},
		{Name: "a hit the search did not answer at that rank", Change: refusalBody("id", "a-hit-the-search-never-answered"), Code: apicode.OpenedHitNotAtRank},
	},
	"GET /api/v2/related-check-stats": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
	},
})

var _ = AddStoredTextReads(map[string]storedTextRead{
	"POST /api/v2/projects/{key}/related-searches": {
		target: "/api/v2/projects/$project/related-searches",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
})

var _ = AddNoTextAtPath(map[string]map[string]string{
	"POST /api/v2/projects/{key}/related-searches": {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	// Calls readSearchRecordItems -> refs.TargetNodes -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v1/search-records", class: versionMetadata, handler: "(*server).listSearchRecords"},
	{route: "GET /api/v2/related-check-stats", class: noVersion, handler: "(*server).getRelatedCheckStatsV2"},
	{route: "GET /api/v2/search-coverage", class: noVersion, handler: "(*server).searchCoverage"},
	// Calls readSearchRecordItems -> refs.TargetNodes -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v2/search-records", class: versionMetadata, handler: "(*server).listSearchRecords"},
	// Returns the present texts (searchPresentTexts); refuses as_of because Read.AsOf is asOfNoHistory (declaredRead -> v2AsOf).
	{route: "GET /api/v2/search-results", class: returnsVersionText, handler: "(*server).searchResultsV2"},
})

var _ = AddTourSteps("misc-search", miscSearchTourSteps)

// miscSearchTourSteps are the route tour's steps of the search routes: each route, a search
// narrowed to two kinds and one over several projects within a window beside the plain one, and
// the newest page of the search records below a position.
func miscSearchTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	window := func() (string, string) {
		return time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/search-results", Status: http.StatusOK,
			Setup: asAlice(url.Values{"q": {"toured issue"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Name: "narrowed to two kinds", Status: http.StatusOK,
			Setup: asAlice(url.Values{"q": {"toured issue"}, "kind": {"issue", "document"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Name: "several projects within a window", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				from, to := window()
				return tourRequest{Query: url.Values{
					"q": {"toured issue"}, "project": {tour.project(t), tour.project(t)}, "from": {from}, "to": {to},
				}, As: alice}
			},
		},
		{
			// Alice's opened hit of her own search, the first hit it answered at rank 1, once the
			// search's record is stored.
			Method: http.MethodPost, Pattern: "/search-records/{id}/opened-hits", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				search, hit := tour.searchRecord(t)
				return tourRequest{
					Path: map[string]string{"id": search},
					Body: map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1},
					As:   alice,
				}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.SearchRecordNotFound}},
		},
		{
			// The records of the last hour, alice's search of the toured issues among them, its first
			// hit at rank 1 and its address, owner and title: she may see it.
			Method: http.MethodGet, Pattern: "/search-records", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.searchRecord(t)
				from, to := window()
				return tourRequest{Query: url.Values{"from": {from}, "to": {to}, "real_callers": {"true"}, "limit": {"10"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/search-records", Name: "the newest page below a position", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.searchRecord(t)
				before := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano) + "," + uuid.NewString()
				from, to := window()
				return tourRequest{Query: url.Values{"from": {from}, "to": {to}, "before": {before}, "source": {"/api/v2/search-results"}, "limit": {"2"}}, As: alice}
			},
		},
		{
			// The coverage route answers 503 SEARCH_COVERAGE_NOT_FILLED until a fill of its counts
			// has ended, and no test server runs the counts loop: the step fills them once for the
			// tour's database (fillCoverageCounts), as the read-class drive does, and the triggers
			// of the writes after it keep them.
			Method: http.MethodGet, Pattern: "/search-coverage", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				if _, err := embedqueue.Coverage(t.Context(), tour.database, ""); errors.Is(err, embedqueue.ErrCoverageNotFilled) {
					fillCoverageCounts(t, tour.database)
				}
				return tourRequest{As: alice}
			},
		},
	}
}

var _ = AddTourSteps("projects-search", projectsSearchTourSteps)

// projectsSearchTourSteps are the route tour's steps of the related searches: each route, and the
// related search with the other projects' questions.
func projectsSearchTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.project(t)}, Query: query, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/related-searches", Status: http.StatusOK,
			Setup:   onProject(nil, map[string]any{"title": "Astrolabe calibration", "text": "The tour searches for its words."}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/related-searches", Name: "with the other projects' questions",
			Status:  http.StatusOK,
			Setup:   onProject(url.Values{"include": {"other_projects"}}, map[string]any{"title": "Astrolabe calibration", "keywords_only": true}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/related-check-stats", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Query: url.Values{
					"project": {tour.project(t), tour.project(t)}, "source_kind": {"issue"},
					"from": {"2026-01-01T00:00:00Z"}, "to": {"2099-01-01T00:00:00Z"},
				}, As: alice}
			},
		},
	}
}

var _ = AddDelegationComputationRows(map[string]bool{
	"POST /api/v2/projects/{key}/related-searches": true,
})
