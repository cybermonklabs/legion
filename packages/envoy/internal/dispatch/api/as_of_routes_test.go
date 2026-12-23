// as_of_routes_test.go holds the table to its as_of kinds (readEntry.AsOf). Every GET row names
// a kind, and register refuses a table with a GET row that names none. The rows that answer
// as_of are the rows of the plan's table "Routes and their kinds" (INFRA-4620), and whoami and its
// /api/v2 successor GET /api/v2/me alone describe the caller now. Every other row, every method,
// refuses a request that sends as_of before its handler runs: 400 AS_OF_NOT_SERVED (asOfGate), or
// on a row whose query the decoder reads, which declares no as_of since /api/v2 stands at main's
// freeze (dispatch://INFRA-4071/spec R2), 400 QUERY_KEY_UNKNOWN. An answers row refuses an as_of
// that is not a time, one given twice and one later than the database's now() 400 INVALID_AS_OF,
// and otherwise runs its handler under the cut, rounded down to the microsecond.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// thePlansAnswersRows is every row of kind asOfAnswers, written out from the plan's table
// "Routes and their kinds" (INFRA-4620) and not read from the routes' declarations, so a row that
// joins the kind or leaves it is a decision made here on purpose.
var thePlansAnswersRows = []string{
	"GET /api/v1/issues/{key}",
	"GET /api/v1/issues",
	"GET /api/v1/issues/resolve",
	"GET /api/v1/issues/{key}/events",
	"GET /api/v1/artifacts/{id}/events",
	"GET /api/v1/events/log",
	"GET /api/v1/issues/{key}/comments",
	"GET /api/v1/artifacts/{id}/comments",
	"GET /api/v1/comments/{id}",
	"GET /api/v1/issues/{key}/messages",
	"GET /api/v1/comments/{id}/history",
	"GET /api/v1/messages/{id}/history",
	"GET /api/v1/issues/{key}/messages/{id}",
	"GET /api/v1/messages/{id}",
	"GET /api/v1/issues/{key}/asks",
	"GET /api/v1/artifacts/{id}/asks",
	"GET /api/v1/asks/{id}",
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/issues/{key}/artifacts/{slug}",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts/{slug}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}",
	"GET /api/v1/artifacts/{id}",
	"GET /api/v1/artifacts/{id}/text",
	"GET /api/v1/artifacts/{id}/versions/{number}",
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks",
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks",
	"GET /api/v1/issues/{key}/results",
	"GET /api/v1/search",
	"GET /api/v1/search/results",
	"GET /api/v1/agents/{session_id}/answers",
	"GET /api/v1/asks/open",
	"GET /api/v1/inbox",
	"GET /api/v2/me/inbox",
}

// asOfKindName is kind as a failure names it.
func asOfKindName(kind asOfKind) string {
	switch kind {
	case asOfUnset:
		return "asOfUnset"
	case asOfAnswers:
		return "asOfAnswers"
	case asOfNoHistory:
		return "asOfNoHistory"
	case asOfCaller:
		return "asOfCaller"
	case asOfMemberReads:
		return "asOfMemberReads"
	}
	return fmt.Sprintf("asOfKind(%d), which is no kind", int(kind))
}

// declaredReads is the read class of every GET route the package declares, test hooks included,
// by "<method> <pattern>": each route's own declaration (routeDecl.Read), read off the registry
// and not off a mounted row, and each /api/v2 row of kind answers as its row file builds it
// (v2AnswersRows), named at its /api/v2 pattern.
func declaredReads() map[string]readEntry {
	reads := map[string]readEntry{}
	for _, route := range routeRegistry {
		if route.Method == http.MethodGet {
			reads[route.Method+" "+route.Pattern] = route.Read
		}
	}
	for name, route := range v2AnswersRows() {
		reads[name] = route.Read
	}
	return reads
}

// declared is the declaration of one route file's route by "<method> <pattern>", or of one
// /api/v2 row of kind answers (v2AnswersRows), the zero value for a name neither declares.
func declared(name string) routeDecl {
	if route, found := declaredRoute(name); found {
		return route
	}
	return v2AnswersRows()[name]
}

// v2AnswersRows is each routeRow that answers as_of and is mounted at /api/v2 alone (decision 18
// of INFRA-1152's plan: GET /api/v2/me/inbox), as a declaration the harnesses read: its method,
// its /api/v2 pattern, its scopes and its read class, by "<method> <pattern>".
func v2AnswersRows() map[string]routeDecl {
	rows := map[string]routeDecl{}
	for _, row := range (&server{}).routeRows() {
		if row.Method == http.MethodGet && row.Versions == onlyV2 && row.Read.AsOf == asOfAnswers {
			pattern := versionPrefix(apiV2) + row.Pattern
			rows[row.Method+" "+pattern] = routeDecl{Method: row.Method, Pattern: pattern, Caller: row.Caller, Read: row.Read}
		}
	}
	return rows
}

// rowAnswersAsOf reports whether the row named name answers as_of. It reads the declarations
// (declaredClass) and not the mounted route, as readOnlyAnswer does, so a table routes() or
// mountRow built wrong fails the walk rather than agreeing with the gate. A row that is not a GET
// row answers no as_of.
func rowAnswersAsOf(route apiRoute) bool {
	return route.Method == http.MethodGet && declaredClass(route).AsOf == asOfAnswers
}

// asOfNotServedMessage is the message of the 400 AS_OF_NOT_SERVED a row that holds no history
// answers, written out here and not read from the server, so a refusal that drifted from it
// fails.
func asOfNotServedMessage(name string) string {
	return "as_of: " + name + " holds no history; it answers the present only"
}

// asOfProbe is the request the walks below send route: the probe path (readOnlyProbePath) with
// query, the probe body (routeProbeBody), a valid Idempotency-Key and a caller the row's own
// caller rule admits: the person alice by the test identity's header, whose credential holds
// every scope a row asks for, or the shared agent token on a row whose rule refuses a person
// (asTheRuleAdmits), or reader, a listed reader's service-account token, on the project
// repositories' row, coveredRepositoriesReader on the covered repositories' rows, or
// exclusionRosterReader on the exclusion roster's row, so the probe reaches the as_of gate behind
// the caller gate.
func asOfProbe(route apiRoute, query, reader string) *http.Request {
	target := readOnlyProbePath(route.Pattern)
	if query != "" {
		target += "?" + query
	}
	request := httptest.NewRequest(route.Method, target, strings.NewReader(routeProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	switch route.Caller.Kind {
	case callerProjectRepositoryReader:
		request.Header.Set("Authorization", "Bearer "+reader)
	case callerServiceAlone:
		request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, coveredRepositoriesReader))
	case callerExclusionRosterReader:
		request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, exclusionRosterReader))
	default:
		request.Header.Set(asTheRuleAdmits(route))
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, readOnlyProbeKey)
	return request
}

// coveredRepositoriesReader is a caller the covered repositories' rule admits
// (callerServiceAlone): a verified service-account token, carried on a walk's request as a caller
// already decided. A walk's server that lists a project repositories' reader resolves such a token
// on that route alone (servesServiceToken), and no other credential a walk presents is one the
// rule admits.
var coveredRepositoriesReader = resolvedCaller{actor: model.Actor{Service: new("system:serviceaccount:intake:intake"), Credential: serviceAccountCredential}}

// exclusionRosterService is the read-only broker service a walk's server lists as the reader of
// the exclusion roster of x, the project every probe path names (readOnlyProbePath), and
// exclusionRosterReader that service's own read-only broker token, carried on a walk's request as
// a caller already decided (callerExclusionRosterReader).
const exclusionRosterService = "roster-reader"

var exclusionRosterReader = resolvedCaller{actor: model.Actor{Service: new(exclusionRosterService), Credential: &model.Credential{
	ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone, Session: exclusionRosterService,
}}}

// cutRecorder is a row's handler replaced: it counts its runs and keeps the cut each run's
// context carried, empty for a run with none.
type cutRecorder struct {
	runs []string
}

func (c *cutRecorder) handler(w http.ResponseWriter, r *http.Request) {
	cut, carried := asof.CutFrom(r.Context())
	seen := ""
	if carried {
		seen = cut.String()
	}
	c.runs = append(c.runs, seen)
	w.WriteHeader(http.StatusNoContent)
}

// TestEveryGETRowNamesItsAsOfKind walks every GET row of the table with its test hooks in
// (readOnlyTable), read off the table and not listed, so a GET row added later fails here until
// its declaration's read class names its as_of kind: a route file's, or a routeRow's own Read
// (declaredClass). It fails once, naming each GET row whose class leaves AsOf unset
// or holds no kind. Then it takes the as_of kind away from one route's declaration and holds
// register to refuse the table, naming that route, as it refuses a GET route stating no class.
// Register also refuses asOfCaller outside the two caller rows and asOfMemberReads outside the
// two mounts of the read of several records, which would otherwise answer a token's cut with the
// present; it refuses a route of kind answers whose class says nothing of what it answers at a
// cut (AtACut), and a route of another kind whose class says it, naming the route each time.
// The refusals replace the package's declarations for their length
// (withRouteRegistry).
//
//nolint:paralleltest // it writes the package variable routeRegistry, the declarations every server of the package reads at Register (plantedRefusal, withRouteRegistry).
func TestEveryGETRowNamesItsAsOfKind(t *testing.T) {
	gets := 0
	kinds := map[asOfKind]int{}
	var problems []string
	for _, route := range readOnlyTable() {
		if route.Method != http.MethodGet {
			continue
		}
		gets++
		name := route.Method + " " + route.Pattern
		kind := declaredClass(route).AsOf
		kinds[kind]++
		switch kind {
		case asOfAnswers, asOfNoHistory, asOfCaller, asOfMemberReads:
		default:
			problems = append(problems, name+": its read class's AsOf is "+asOfKindName(kind)+", want asOfAnswers, asOfNoHistory, asOfCaller or asOfMemberReads")
		}
	}
	if gets == 0 {
		t.Fatal("the table with its test hooks in holds no GET row, so the walk read nothing")
	}
	t.Logf("walked %d GET rows of the table (test hooks in): %d answer as_of, %d hold no history, %d describe the caller now, %d run members' single reads",
		gets, kinds[asOfAnswers], kinds[asOfNoHistory], kinds[asOfCaller], kinds[asOfMemberReads])
	if len(problems) > 0 {
		t.Errorf("the as_of kinds (each route's Read) have %d problems:\n%s", len(problems), strings.Join(problems, "\n"))
	}

	t.Run("register refuses a GET row whose AsOf is unset, naming the row", func(t *testing.T) {
		if refusal := registerRefusal(t); refusal != "" {
			t.Fatalf("api.Register refused the read class as it stands: %s", refusal)
		}
		for _, row := range []string{"GET /api/v1/issues/{key}", "GET /api/v1/limits"} {
			t.Run(row, func(t *testing.T) {
				refusal := plantedRefusal(t, routeChange{row, func(route *routeDecl) {
					route.Read.AsOf = asOfUnset
					route.Read.AtACut = ""
				}})
				if !strings.Contains(refusal, "read class") || !strings.Contains(refusal, row+": ") || !strings.Contains(refusal, "AsOf") {
					t.Errorf("with %s's AsOf unset, api.Register refused %q, want a refusal of the read class naming the row and its AsOf", row, refusal)
				}
			})
		}
	})

	t.Run("register refuses a restricted kind on another row, and an AtACut on a row of the wrong kind", func(t *testing.T) {
		for _, row := range []struct {
			name   string
			row    string
			change func(*readEntry)
			want   string
		}{
			{name: "asOfCaller on a row but whoami", row: "GET /api/v1/limits", change: func(entry *readEntry) { entry.AsOf = asOfCaller }, want: "asOfCaller"},
			{name: "asOfMemberReads on a row but reference-reads", row: "GET /api/v1/limits", change: func(entry *readEntry) { entry.AsOf = asOfMemberReads }, want: "asOfMemberReads"},
			{name: "an answers row with no AtACut", row: "GET /api/v1/issues/{key}", change: func(entry *readEntry) { entry.AtACut = "" }, want: "AtACut"},
			{name: "a no-history row with an AtACut", row: "GET /api/v1/limits", change: func(entry *readEntry) { entry.AtACut = "At a cut the route answers the present." }, want: "AtACut"},
			{name: "the caller row with an AtACut", row: asOfCallerRow, change: func(entry *readEntry) { entry.AtACut = "At a cut the route answers the present." }, want: "AtACut"},
		} {
			t.Run(row.name, func(t *testing.T) {
				refusal := plantedRefusal(t, routeChange{row.row, func(route *routeDecl) { row.change(&route.Read) }})
				if !strings.Contains(refusal, "read class") || !strings.Contains(refusal, row.row+": ") || !strings.Contains(refusal, row.want) {
					t.Errorf("with %s (%s), api.Register refused %q, want a refusal of the read class naming the row and %s", row.name, row.row, refusal, row.want)
				}
			})
		}
	})
}

// TestTheAsOfKindsAreThePlansTable holds the rows of kind asOfAnswers to the plan's table
// (thePlansAnswersRows), both ways: a row the plan lists that the table does not mount or that
// is not of kind answers fails by name, and so does a row of kind answers that the plan does not
// list. GET /api/v1/whoami and its /api/v2 successor GET /api/v2/me are the rows of kind
// asOfCaller, and the two reference-reads mounts alone run their members' single reads
// (asOfMemberReads). No /api/v2 row answers as_of.
func TestTheAsOfKindsAreThePlansTable(t *testing.T) {
	t.Parallel()
	listed := map[string]bool{}
	for _, name := range thePlansAnswersRows {
		if listed[name] {
			t.Fatalf("thePlansAnswersRows lists %s twice", name)
		}
		listed[name] = true
	}
	mounted := map[string]bool{}
	answers := map[string]bool{}
	var callers, memberReads []string
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		mounted[name] = true
		if route.Method != http.MethodGet {
			continue
		}
		switch declaredClass(route).AsOf {
		case asOfAnswers:
			answers[name] = true
		case asOfCaller:
			callers = append(callers, name)
		case asOfMemberReads:
			memberReads = append(memberReads, name)
		}
	}
	var problems []string
	for _, name := range thePlansAnswersRows {
		switch {
		case !mounted[name]:
			problems = append(problems, name+": the plan's table says it answers as_of, and the table mounts no such row")
		case !answers[name]:
			problems = append(problems, name+": the plan's table says it answers as_of, and its read class's AsOf is "+asOfKindName(declared(name).Read.AsOf))
		}
	}
	for name := range answers {
		if !listed[name] {
			problems = append(problems, name+": its read class says it answers as_of, and the plan's table does not list it")
		}
	}
	slices.Sort(callers)
	if want := []string{asOfCallerRow, asOfCallerV2Row}; !slices.Equal(callers, want) {
		problems = append(problems, fmt.Sprintf("the rows of kind asOfCaller are %v, want %v alone", callers, want))
	}
	slices.Sort(memberReads)
	if want := []string{"GET /api/v1/reference-reads", "GET /api/v2/reference-reads"}; !slices.Equal(memberReads, want) {
		problems = append(problems, fmt.Sprintf("the rows of kind asOfMemberReads are %v, want %v alone", memberReads, want))
	}
	slices.Sort(problems)
	t.Logf("the table holds %d rows of kind asOfAnswers; the plan's table lists %d", len(answers), len(thePlansAnswersRows))
	if len(problems) > 0 {
		t.Errorf("the as_of kinds differ from the plan's table in %d ways:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// A read of several records keeps its kind in /api/v2, so only each member's own route decides
// whether it answers a read-only token's cut.
func TestV2AsOfPreservesMemberReads(t *testing.T) {
	t.Parallel()
	entry := readEntry{Writes: readWritesNothing, AsOf: asOfMemberReads, WriteNote: "Each member runs its own route."}
	if got := v2AsOf(entry); got != entry {
		t.Errorf("v2AsOf(%+v) = %+v, want the member-reads class unchanged", entry, got)
	}
	for _, name := range []string{asOfMemberReadsRow, asOfMemberReadsV2Row} {
		route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: strings.TrimPrefix(name, "GET "), Read: entry}}
		if refusals := readClassRefusals([]apiRoute{route}); len(refusals) != 0 {
			t.Fatalf("%s without an AtACut was refused: %v", name, refusals)
		}
		route.Read.AtACut = "At a cut the route answers the present."
		refusals := readClassRefusals([]apiRoute{route})
		if len(refusals) != 1 || !strings.Contains(refusals[0], name+": ") || !strings.Contains(refusals[0], "AtACut") {
			t.Errorf("%s with an AtACut was refused %v, want one refusal naming the row and AtACut", name, refusals)
		}
	}
}

// TestEveryRowThatDoesNotAnswerAsOfRefusesIt builds every row's own chain as register does
// (routeHandler), test hooks in, with the row's handler replaced by a recorder, and sends each a
// request with as_of, its probe body and a valid Idempotency-Key from a caller the row's own caller
// rule admits (asOfProbe). Every row that does not answer as_of, every method, answers 400
// AS_OF_NOT_SERVED naming the row, and its handler never runs. So does each request whose as_of
// pair does not decode (a % that escapes nothing, an escape that is no hex, a semicolon), which
// url.ParseQuery drops: such a row refuses every as_of, whatever its value. A row whose query the
// decoder reads (apiRoute.decoded) declares no as_of, since /api/v2 stands at main's freeze
// (dispatch://INFRA-4071/spec R2), but the one that answers it (GET /api/v2/me/inbox, decision 18 of
// dispatch://INFRA-1152/artifact/plan-md): it answers as_of 400 QUERY_KEY_UNKNOWN, as it answers
// every key it does not declare, and a query that does not decode 400 INVALID_QUERY, and its
// handler never runs. Every row of kind answers runs its handler once, with the cut on its context, rounded down
// to the microsecond; sent again with no as_of, it runs its handler with no cut. The test identity
// records the person it resolves, a write, and the store refuses every write under a cut, so a row
// whose caller rule implies a scope (GET /api/v1/inbox) runs its handler only when the caller gate
// resolved the caller before the as_of gate put the cut on the context. Each row is counted once
// its assertions have run, and the count is held to the rows the registered server mounts at both
// versions, so a walk that skipped a row fails.
func TestEveryRowThatDoesNotAnswerAsOfRefusesIt(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, oidc: issuer.verifier(t), projectRepositoryReaders: []ServiceSubject{{Subject: projectRepositoryReader}},
		exclusionRosterReaders: map[string]string{"x": exclusionRosterService},
	})
	reader := issuer.mintAs(t, projectRepositoryReader)
	mounted := len(served.routeIndex) + len(served.routeIndexV2)
	const (
		asOf    = "2026-01-02T03:04:05.123456789Z"
		wantCut = "2026-01-02T03:04:05.123456Z"
	)
	query := url.Values{asOfParameter: {asOf}}.Encode()
	// Each query is sent as it is: url.Values.Encode would escape what makes it malformed.
	malformed := []string{asOfParameter + "=" + asOf + "%", asOfParameter + "=%zz", asOfParameter + "=" + asOf + ";x"}

	walked, refused, undeclared, answered := 0, 0, 0, 0
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		recorder := &cutRecorder{}
		route.Handler = recorder.handler
		chain := served.routeHandler(route)

		response := httptest.NewRecorder()
		chain.ServeHTTP(response, asOfProbe(route, query, reader))
		if route.decoded() && !rowAnswersAsOf(route) {
			unknownKey, _ := renderCode(route.Version, apicode.QueryKeyUnknown, 0)
			invalidQuery, _ := renderCode(route.Version, apicode.InvalidQuery, 0)
			if refusal := gateRefusalOf(response); len(recorder.runs) != 0 || response.Code != http.StatusBadRequest || refusal.Code != unknownKey {
				t.Errorf("%s declares no as_of, and a request with as_of answered %d %s with %d handler runs, want 400 %s and none",
					name, response.Code, strings.TrimSpace(response.Body.String()), len(recorder.runs), unknownKey)
			}
			for _, raw := range malformed {
				refusedRaw := httptest.NewRecorder()
				chain.ServeHTTP(refusedRaw, asOfProbe(route, raw, reader))
				if refusal := gateRefusalOf(refusedRaw); len(recorder.runs) != 0 || refusedRaw.Code != http.StatusBadRequest || refusal.Code != invalidQuery {
					t.Errorf("%s declares no as_of, and the query %q answered %d %s with %d handler runs, want 400 %s and none",
						name, raw, refusedRaw.Code, strings.TrimSpace(refusedRaw.Body.String()), len(recorder.runs), invalidQuery)
				}
			}
			undeclared++
			walked++
			continue
		}
		if !rowAnswersAsOf(route) {
			refusal := gateRefusalOf(response)
			if len(recorder.runs) != 0 {
				t.Errorf("%s holds no history, and its handler ran %d times for a request with as_of, want none", name, len(recorder.runs))
			}
			if response.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || refusal.Error != asOfNotServedMessage(name) {
				t.Errorf("%s answered a request with as_of %d %s, want 400 %s %q",
					name, response.Code, strings.TrimSpace(response.Body.String()), contracts.DispatchAsOfNotServed, asOfNotServedMessage(name))
			}
			for _, raw := range malformed {
				refusedRaw := httptest.NewRecorder()
				chain.ServeHTTP(refusedRaw, asOfProbe(route, raw, reader))
				refusal := gateRefusalOf(refusedRaw)
				if len(recorder.runs) != 0 || refusedRaw.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || refusal.Error != asOfNotServedMessage(name) {
					t.Errorf("%s holds no history, and the query %q answered %d %s with %d handler runs, want 400 %s %q and none",
						name, raw, refusedRaw.Code, strings.TrimSpace(refusedRaw.Body.String()), len(recorder.runs), contracts.DispatchAsOfNotServed, asOfNotServedMessage(name))
				}
			}
			refused++
			walked++
			continue
		}
		if response.Code != http.StatusNoContent || !slices.Equal(recorder.runs, []string{wantCut}) {
			t.Errorf("%s answers as_of, and a request with as_of=%s answered %d %s with its handler's runs seeing the cuts %q, want one run under the cut %s",
				name, asOf, response.Code, strings.TrimSpace(response.Body.String()), recorder.runs, wantCut)
		}
		recorder.runs = nil
		present := httptest.NewRecorder()
		chain.ServeHTTP(present, asOfProbe(route, "", reader))
		if present.Code != http.StatusNoContent || !slices.Equal(recorder.runs, []string{""}) {
			t.Errorf("%s answers as_of, and a request with none answered %d %s with its handler's runs seeing the cuts %q, want one run with no cut",
				name, present.Code, strings.TrimSpace(present.Body.String()), recorder.runs)
		}
		answered++
		walked++
	}
	if walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts", walked, mounted)
	}
	t.Logf("walked the table's %d rows (test hooks in): %d refused as_of %s, %d refused it as a key they do not declare, %d ran their handler under the cut",
		walked, refused, contracts.DispatchAsOfNotServed, undeclared, answered)
}

// TestAnAnswersRowRefusesAMalformedOrFutureAsOf sends an answers row's own chain (routeHandler),
// its handler replaced by a recorder, each as_of below. A value that is not a time, a date alone,
// a comma before the fraction of a second, a time before the year 1 in UTC, an as_of given twice
// (the same time both times) and a time one second after the database's now() each answer 400
// INVALID_AS_OF naming as_of, and the handler never runs. So does a query whose as_of pair does
// not decode, which url.ParseQuery drops: a % that escapes nothing, an escape that is no hex and
// a semicolon. A time with nine fractional digits is taken rounded down to the microsecond, never
// up into the next second, and the handler runs under that cut.
func TestAnAnswersRowRefusesAMalformedOrFutureAsOf(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const name = "GET /api/v1/issues/{key}"
	var route apiRoute
	for _, row := range readOnlyTable() {
		if row.Method+" "+row.Pattern == name {
			route = row
		}
	}
	if route.Handler == nil {
		t.Fatalf("the table mounts no row %s", name)
	}
	past := databaseNow(t, database.Pool).Add(-time.Hour).UTC().Truncate(time.Second)
	pastText := past.Format(time.RFC3339)
	// send sends query through the row's chain, a fresh recorder its handler.
	send := func(query string) (*httptest.ResponseRecorder, *cutRecorder) {
		recorder := &cutRecorder{}
		route.Handler = recorder.handler
		response := httptest.NewRecorder()
		served.routeHandler(route).ServeHTTP(response, asOfProbe(route, query, ""))
		return response, recorder
	}
	// requireRefused holds the answer to query to 400 INVALID_AS_OF naming as_of, with no run of
	// the handler.
	requireRefused := func(t *testing.T, query string, response *httptest.ResponseRecorder, recorder *cutRecorder) {
		t.Helper()
		refusal := gateRefusalOf(response)
		if len(recorder.runs) != 0 {
			t.Errorf("the query %q ran the handler %d times, want none", query, len(recorder.runs))
		}
		if response.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchInvalidAsOf || !strings.Contains(refusal.Error, asOfParameter) {
			t.Errorf("the query %q answered %d %s, want 400 %s naming as_of",
				query, response.Code, strings.TrimSpace(response.Body.String()), contracts.DispatchInvalidAsOf)
		}
	}
	for _, row := range []struct {
		name   string
		values []string
		// query, when it is set, is the request's query as it is sent, in place of values:
		// url.Values.Encode would escape what makes it malformed.
		query   string
		wantCut string
	}{
		{name: "not a time", values: []string{"yesterday"}},
		{name: "a date alone", values: []string{past.Format(time.DateOnly)}},
		{name: "two values", values: []string{pastText, pastText}},
		{name: "a comma before the fraction of a second", values: []string{past.Format("2006-01-02T15:04:05") + ",5Z"}},
		{name: "the year 0", values: []string{"0000-06-01T00:00:00Z"}},
		{name: "an offset that puts the time in the year 0 in UTC", values: []string{"0001-01-01T00:00:00+01:00"}},
		{name: "a percent sign that escapes nothing", query: asOfParameter + "=" + pastText + "%"},
		{name: "an escape that is no hex", query: asOfParameter + "=%zz"},
		{name: "a semicolon", query: asOfParameter + "=" + pastText + ";x"},
		{
			name:    "nine fractional digits, taken rounded down",
			values:  []string{past.Format("2006-01-02T15:04:05") + ".999999999Z"},
			wantCut: past.Format("2006-01-02T15:04:05") + ".999999Z",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			query := row.query
			if query == "" {
				query = url.Values{asOfParameter: row.values}.Encode()
			}
			response, recorder := send(query)
			if row.wantCut != "" {
				if response.Code != http.StatusNoContent || !slices.Equal(recorder.runs, []string{row.wantCut}) {
					t.Fatalf("the query %q answered %d %s with its handler's runs seeing the cuts %q, want one run under the cut %s",
						query, response.Code, strings.TrimSpace(response.Body.String()), recorder.runs, row.wantCut)
				}
				return
			}
			requireRefused(t, query, response, recorder)
		})
	}
	// This subtest sends as_of one second after the database's now(), read just before each
	// attempt. The gate compares as_of with a now it reads itself, later, so an attempt it let
	// through only once the database's clock had reached the as_of sent proves nothing, and is sent
	// again with a new as_of.
	t.Run("one second after the database's now", func(t *testing.T) {
		testwait.Until(t, "the gate to read an as_of one second after the database's now() while it is still later "+
			"than its own now() (the last attempt)", func() (string, bool) {
			sent := databaseNow(t, database.Pool).Add(time.Second)
			query := url.Values{asOfParameter: {sent.UTC().Format(time.RFC3339Nano)}}.Encode()
			response, recorder := send(query)
			if len(recorder.runs) != 0 {
				if now := databaseNow(t, database.Pool); !now.Before(sent) {
					late := fmt.Sprintf("the query %q ran the handler, and the database's now() read after it, %s, is at or past the as_of sent",
						query, now.UTC().Format(time.RFC3339Nano))
					t.Logf("%s: the attempt proves nothing; sending again", late)
					return late, false
				}
			}
			requireRefused(t, query, response, recorder)
			return query, true
		})
	})
}
