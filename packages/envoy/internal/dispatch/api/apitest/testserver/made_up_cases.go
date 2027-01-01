//go:build testhooks

package testserver

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// The names of the entries of MadeUpCases. The first is also the name of its own route. The third is
// also the name of a route that still serves the entry's old address, and answers less than the entry.
// No address serves the others.
const (
	MadeUpReadingOfMine    = "GET /api/v2/_test/made-up-readings"
	MadeUpReadingOfAnIssue = "GET /api/v2/_test/issues/{key}/made-up-readings"
	MadeUpReadingOfATitle  = "GET /api/v2/_test/issues/{key}/made-up-titles"
	MadeUpWritingOfMine    = "POST /api/v2/_test/me/made-up-writings"
	MadeUpWritingOfAnIssue = "POST /api/v2/_test/issues/{key}/made-up-writings"
)

const madeUpPrefix = "/api/v2/_test/"

// MadeUp reports whether route is one of MadeUpCases or an entry of one. The test hooks of package
// api stand under the same prefix, and no row with columns is one of them.
func MadeUp(route core.ApiRouteForTest) bool {
	return core.ApiRouteColumnsForTest(&route) && strings.HasPrefix(route.Pattern, madeUpPrefix)
}

// MadeUpCases are two routes with cases that only a test's server serves: a read whose query
// chooses the case, one case of which answers a past time, and a write whose body chooses it. Their
// cases differ in the caller's rule, the sight and the scope, and one has the address of its route.
// Beside them stands the old route of a third case of the read, which answers in another form there.
// So a walk over the tests' table that asks a route for what only its entries state fails also while
// the product serves no such route, and so does one that keeps two of these rows under one name.
func MadeUpCases() []func(*core.Server) core.RouteRow {
	return []func(*core.Server) core.RouteRow{madeUpReadings, madeUpWritings, madeUpTitles}
}

// MadeUpRows are the rows of MadeUpCases as served builds them.
func MadeUpRows(served *api.ServerForTest) []core.RouteRowForTest {
	return madeUpRows(served.Server)
}

func madeUpRows(s *core.Server) []core.RouteRowForTest {
	var rows []core.RouteRowForTest
	for _, build := range MadeUpCases() {
		rows = append(rows, build(s))
	}
	return rows
}

// MadeUpRoutes is MadeUpCases as a server with no state mounts them.
func MadeUpRoutes() []core.ApiRouteForTest {
	var routes []core.ApiRouteForTest
	for _, row := range madeUpRows(&core.Server{}) {
		routes = append(routes, requestkit.MountRowForTest(row)...)
	}
	return routes
}

// MadeUpDrives is the drive of each read of MadeUpCases, as ReadRowDrives is of the other reads.
var MadeUpDrives = map[string]apitest.RowDrive{
	MadeUpReadingOfMine: {Target: "/api/v2/_test/made-up-readings", FromMemory: "the made-up reading of the caller is a constant"},
	MadeUpReadingOfAnIssue: {Target: "/api/v2/_test/issues/$issue/made-up-readings",
		Statement: apitest.StatementOf(`\bselect\s+title\s+from\s+issues\s+where\s+key\b`)},
	MadeUpReadingOfATitle: {Target: "/api/v2/_test/issues/$issue/made-up-titles",
		Statement: apitest.StatementOf(`\bselect\s+title\s+from\s+issues\s+where\s+key\b`)},
}

type madeUpReadingsQuery struct {
	Issue  *string `query:"issue"`
	Titled *string `query:"titled"`
	AsOf   string  `query:"as_of"`
}

type madeUpReading struct {
	Reading string `json:"reading"`
}

type madeUpTitledReading struct {
	Reading string `json:"reading"`
	Heading string `json:"heading"`
}

func madeUpTitles(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/_test/issues/{key}/made-up-titles", Versions: core.OnlyV2ForAPI,
		Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Sight: core.SightPathForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Read:        core.ReadNoHistory,
		Description: "Read the made-up reading of an issue that names its title.",
		Resource:    "made-up-readings", Kind: core.KindReportForAPI,
		Shape: core.RouteShape{Status: http.StatusOK, Response: madeUpReading{}}, RefusalForm: core.RefusalProblem,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
		Handler:  madeUpTitleHandler(s, func(string) any { return madeUpReading{Reading: "titled"} }),
	}
}

func madeUpTitleHandler(s *core.Server, answer func(title string) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		title, key := "", r.PathValue("key")
		if err := s.Deps.Store.Pool.QueryRow(r.Context(), `select title from issues where key = $1`, key).Scan(&title); err != nil {
			s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
			return
		}
		core.WriteJSON(w, http.StatusOK, answer(title))
	}
}

func madeUpReadings(s *core.Server) core.RouteRow {
	answer := core.RouteShape{Status: http.StatusOK, Response: madeUpReading{}}
	titled := madeUpTitles(s)
	titled.Shape.Response = madeUpTitledReading{}
	titled.Handler = madeUpTitleHandler(s, func(title string) any { return madeUpTitledReading{Reading: "titled", Heading: title} })
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/_test/made-up-readings", Versions: core.OnlyV2ForAPI,
		Description: "Read a made-up reading of the caller's own, or one of the issue that the query names.",
		Resource:    "made-up-readings", Kind: core.KindReportForAPI,
		Query: madeUpReadingsQuery{}, Shape: answer, RefusalForm: core.RefusalProblem,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
		By:       core.CaseChoice{Sent: []string{"issue", "titled"}, None: "mine"},
		Cases: core.Cases{
			"mine": {Entry: core.RouteRow{
				Method: http.MethodGet, Pattern: "/_test/made-up-readings", Versions: core.OnlyV2ForAPI,
				Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Sight: core.SightOwnForAPI,
				Read:        core.ReadNoHistory,
				Description: "Read the caller's own made-up reading.",
				Resource:    "made-up-readings", Kind: core.KindReportForAPI,
				Shape: answer, RefusalForm: core.RefusalProblem,
				Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
				Handler: func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, madeUpReading{Reading: "mine"})
				},
			}},
			"issue": {Path: map[string]string{"key": "issue"}, Entry: core.RouteRow{
				Method: http.MethodGet, Pattern: "/_test/issues/{key}/made-up-readings", Versions: core.OnlyV2ForAPI,
				Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Sight: core.SightPathForAPI, ProjectOf: core.ProjectPathIssueForAPI,
				Read: core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI,
					AtACut: "At a cut the read answers the title that the issue had then."},
				AbsentFields: []asof.AbsentField{},
				Description:  "Read the made-up reading of an issue, which is its title.",
				Resource:     "made-up-readings", Kind: core.KindReportForAPI,
				Query: core.AsOfQuery{}, Shape: answer, RefusalForm: core.RefusalProblem,
				Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
				Handler:  madeUpTitleHandler(s, func(title string) any { return madeUpReading{Reading: title} }),
			}},
			"titled": {Path: map[string]string{"key": "titled"}, Entry: titled},
		},
	}
}

type madeUpWritingsInput struct {
	core.ActorInput
	Kind  string  `json:"kind" required:"true" enum:"note,own"`
	Issue *string `json:"issue,omitempty" nullable:"false"`
}

type madeUpWriting struct {
	Writing string `json:"writing"`
}

func madeUpWritings(*core.Server) core.RouteRow {
	answer := core.RouteShape{Status: http.StatusOK, Response: madeUpWriting{}}
	writes := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, madeUpWriting{Writing: name})
		}
	}
	const noCommand = "program-only:test"
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/_test/made-up-writings", Versions: core.OnlyV2ForAPI,
		Description: "Write a made-up writing of the kind that the body names.",
		Resource:    "made-up-writings", Kind: core.KindCollectionForAPI, NoCommand: noCommand,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: madeUpWritingsInput{}},
		Shape: answer, RefusalForm: core.RefusalProblem,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
		By:       core.CaseChoice{Value: "kind"},
		Cases: core.Cases{
			"note": {Path: map[string]string{"key": "issue"}, Entry: core.RouteRow{
				Method: http.MethodPost, Pattern: "/_test/issues/{key}/made-up-writings", Versions: core.OnlyV2ForAPI,
				Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Sight: core.SightPathForAPI, ProjectOf: core.ProjectPathIssueForAPI,
				Scope:       core.ScopeProjectForAPI,
				Description: "Write a made-up note on an issue.",
				Resource:    "made-up-writings", Kind: core.KindCollectionForAPI, NoCommand: noCommand,
				Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}},
				Shape: answer, RefusalForm: core.RefusalProblem,
				Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
				Handler:  writes("note"),
			}},
			"own": {Entry: core.RouteRow{
				Method: http.MethodPost, Pattern: "/_test/me/made-up-writings", Versions: core.OnlyV2ForAPI,
				Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Sight: core.SightOwnForAPI,
				Scope:       core.ScopeDeploymentForAPI,
				Description: "Write a made-up writing of the caller's own.",
				Resource:    "made-up-writings", Kind: core.KindCollectionForAPI, NoCommand: noCommand,
				Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}},
				Shape: answer, RefusalForm: core.RefusalProblem,
				Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal},
				Handler:  writes("own"),
			}},
		},
	}
}
