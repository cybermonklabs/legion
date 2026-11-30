package api

// handoff_bodies_v2_test.go holds GET /api/v2/issues/{key}/handoffs/bodies to the read it succeeds,
// GET /api/v1/issues/{key}/handoffs/bodies (R13 of dispatch://INFRA-6278/spec): one answer for the
// same ids, and each refusal of the /api/v1 read answered at its status with a code the /api/v2
// document declares on the operation.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// v1HandoffBodiesPattern is the /api/v1 read GET /api/v2/issues/{key}/handoffs/bodies succeeds.
const v1HandoffBodiesPattern = "/api/v1/issues/{key}/handoffs/bodies"

// mountedV1Route is the /api/v1 route the tour's server mounts at method and pattern, so a test
// sends it a tourRequest as it sends the /api/v2 route one (routeTour.send).
func mountedV1Route(t *testing.T, tour *routeTour, method, pattern string) apiRoute {
	t.Helper()
	for _, route := range tour.served.routes() {
		if route.Version == apiV1 && route.Method == method && route.Pattern == pattern {
			return route
		}
	}
	t.Fatalf("the server mounts no %s %s", method, pattern)
	return apiRoute{}
}

// TestTheV2HandoffBodiesReadAnswersAsTheV1Read is c-handoff-bodies (dispatch://INFRA-6278's
// verification document) for the answer: on one issue with three handoffs, ids naming two of them
// and an id no handoff has is answered on /api/v2 as /api/v1 answers it - the two bodies as stored
// and the unknown id null, in the order asked, and left - without Dispatch-Trees and with it, where
// each entry's field_trees are those /api/v1 answers too. Each /api/v2 answer holds to the committed
// /api/v2 document.
func TestTheV2HandoffBodiesReadAnswersAsTheV1Read(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	contract := newTourContract(t)
	route := tour.requireMounted(t, http.MethodGet, "/issues/{key}/handoffs/bodies")
	issue := tour.issue(t)
	const plannedBody, implementedBody = `{"step":"plan"}`, `{"summary":"Shipped the **parser**.","proof":["` + "`go test ./...`" + ` passes."]}`
	planned := recordedHandoff(t, tour.handler, issue.Key, "plan", plannedBody)
	implemented := recordedHandoff(t, tour.handler, issue.Key, "implement", implementedBody)
	recordedHandoff(t, tour.handler, issue.Key, "review", `{"verdict":"approve"}`)
	unknown := uuid.NewString()
	ids := strings.Join([]string{implemented.ID, unknown, planned.ID}, ",")
	stored := func(id, body string) wireHandoffBody { return wireHandoffBody{ID: id, Body: &body} }
	want := []wireHandoffBody{stored(implemented.ID, implementedBody), {ID: unknown}, stored(planned.ID, plannedBody)}

	for _, trees := range []bool{false, true} {
		name := "without Dispatch-Trees"
		if trees {
			name = "with Dispatch-Trees: 1"
		}
		t.Run(name, func(t *testing.T) {
			v1 := decodeHandoffBodies(t, treesRequest(t, tour.handler, "/api/v1/issues/"+issue.Key+"/handoffs/bodies?ids="+ids, trees))
			requireBodies(t, v1, want, []string{})
			if carried := len(v1.Bodies[0].FieldTrees) > 0; carried != trees {
				t.Fatalf("GET %s answers %s's field_trees %v, want them only with the header", v1HandoffBodiesPattern, implemented.ID, v1.Bodies[0].FieldTrees)
			}
			sending := tour.request(t, route, tourRequest{
				Path: map[string]string{"key": issue.Key}, Query: url.Values{"ids": {ids}}, As: tourPerson("alice"),
			}, "")
			if trees {
				sending.Header.Set(displayTreesHeader, "1")
			}
			response := tour.serve(sending)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s, want 200", route.Pattern, response.Code, response.Body.String())
			}
			contract.hold(t, route, response)
			if v2 := decodeHandoffBodies(t, response); !reflect.DeepEqual(v2, v1) {
				t.Errorf("GET %s answers\n\t%+v\nwant what GET %s answers for the same ids\n\t%+v", route.Pattern, v2, v1HandoffBodiesPattern, v1)
			}
		})
	}
}

// TestTheV2HandoffBodiesReadRefusesAsTheV1ReadRefuses is c-handoff-bodies for the refusals: each
// request GET /api/v1/issues/{key}/handoffs/bodies refuses is refused by GET
// /api/v2/issues/{key}/handoffs/bodies at the same status - the ids held to their rules (400
// INVALID_QUERY, and 400 HANDOFF_ID_INPUT for an id that is no uuid), no credential (401
// NO_IDENTITY) and a results token (403 RESULTS_ONLY_TOKEN) with the same code, and a key no issue
// has with /api/v2's 404 ISSUE_NOT_FOUND where /api/v1 answers 404 NOT_FOUND. Each /api/v2 refusal
// is listed in the operation's x-refusal-codes at its status (holdRefusal).
func TestTheV2HandoffBodiesReadRefusesAsTheV1ReadRefuses(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	contract := newTourContract(t)
	route := tour.requireMounted(t, http.MethodGet, "/issues/{key}/handoffs/bodies")
	v1Route := mountedV1Route(t, tour, http.MethodGet, v1HandoffBodiesPattern)
	issue := tour.issue(t)
	planned := recordedHandoff(t, tour.handler, issue.Key, "plan", `{"step":"plan"}`)
	reviewed := recordedHandoff(t, tour.handler, issue.Key, "review", `{"verdict":"approve"}`)
	tooMany := make([]string, contracts.HandoffBodiesMaxIDs+1)
	for index := range tooMany {
		tooMany[index] = uuid.NewString()
	}
	results := newBrokerCaller(t)
	const resultsToken = "a-results-token-reading-handoff-bodies"
	tour.brokerTokens.Says(resultsToken, resultsOnlyToken(results.jkt, "TEST"))
	alice := tourPerson("alice")
	asking := func(ids ...string) url.Values { return url.Values{"ids": {strings.Join(ids, ",")}} }

	for _, test := range []struct {
		name   string
		key    string
		query  url.Values
		as     tourCaller
		v1, v2 apicode.Code
	}{
		{name: "no ids", as: alice, v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "an empty ids", query: url.Values{"ids": {""}}, as: alice, v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "ids given twice", query: url.Values{"ids": {planned.ID, reviewed.ID}}, as: alice, v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "an empty id", query: asking(planned.ID, "", reviewed.ID), as: alice, v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "21 ids", query: asking(tooMany...), as: alice, v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "an id asked twice", query: asking(planned.ID, reviewed.ID, planned.ID), as: alice, v1: apicode.InvalidQuery, v2: apicode.InvalidQuery},
		{name: "an id that is no uuid", query: asking(planned.ID, "not-a-uuid"), as: alice, v1: apicode.HandoffIDInput, v2: apicode.HandoffIDInput},
		{name: "no credential", query: asking(planned.ID), v1: apicode.NoIdentity, v2: apicode.NoIdentity},
		{name: "a results token", query: asking(planned.ID), as: tourCaller{Token: resultsToken, Broker: results},
			v1: apicode.ResultsOnlyToken, v2: apicode.ResultsOnlyToken},
		{name: "a key no issue has", key: "NOPE-404", query: asking(planned.ID), as: alice, v1: apicode.NotFound, v2: apicode.IssueNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := tourRequest{Path: map[string]string{"key": issue.Key}, Query: test.query, As: test.as}
			if test.key != "" {
				request.Path["key"] = test.key
			}
			refused := func(response *httptest.ResponseRecorder, at apiRoute, status int, code string) {
				t.Helper()
				if got, _ := refusalOf(t, response); response.Code != status || got != code {
					t.Errorf("GET %s with %s answered %d %s, want %d %s", at.Pattern, test.name, response.Code, response.Body.String(), status, code)
				}
			}
			refused(tour.send(t, v1Route, request, ""), v1Route, test.v1.V1Status(), test.v1.V1Name())
			if test.v2.Status() != test.v1.V1Status() {
				t.Fatalf("the case wants %s on /api/v2 and %s on /api/v1, two statuses", test.v2, test.v1)
			}
			refused(tour.send(t, route, request, ""), route, test.v2.Status(), test.v2.Name())
			contract.holdRefusal(t, route, tour, request, test.v2)
		})
	}
}
