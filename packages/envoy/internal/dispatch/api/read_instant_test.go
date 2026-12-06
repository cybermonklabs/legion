// read_instant_test.go holds the check c-read-instant: each /api/v2 list route that answers as_of
// names, on an answer at the present, the instant that its read stood at in Dispatch-As-Of, in the
// form the route takes as as_of, so that a read at that cut answers the rows the read at the
// present answered. An answer at a cut names its cut there, and a route that answers no cut names
// no instant.
//
// A list route is a route of kind answers (readEntry.AsOf) whose query pages: it declares offset,
// as the committed dispatch-openapi-v2.json declares both offset and as_of on it. The routes are
// walked from the server's route table, and each is read through the row that
// asOfEqualityRows holds for it, so a route that joins the kind has no instant named until it has
// such a row, and fails here until it does.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// readGap is how long readSlower holds a request after each statement of its read that follows the
// one that took the instant. An answer is written at least this long after the instant its read
// stood at, so a header that names the time of the answer in place of the time of the read names
// an instant later than the database's present at the read's end by up to readGap, and no
// longer inside the bounds below.
const readGap = 20 * time.Millisecond

// slowedRead marks the context of a request whose statements readSlower holds back. Its value is
// the request's *slowedReadState.
type slowedRead struct{}

// slowedStatement marks the context of a statement readSlower holds back once it ends.
type slowedStatement struct{}

// slowedReadState is what readSlower knows of one request: whether a statement that takes the
// database's statement_timestamp() has run yet. The statements that follow it are the read's own.
type slowedReadState struct{ armed atomic.Bool }

// readSlower is a pgx tracer that makes the read of a marked request (slowedRead) take time: after
// a statement ends, and after the statement that took the instant has run, it holds the request
// for readGap. The statements before that one (the caller's lookup, the proof's replay row) are
// not held, and no unmarked request is.
type readSlower struct{}

func (readSlower) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return heldAfterInstant(ctx, data.SQL)
}

func (readSlower) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(slowedStatement{}) != nil {
		time.Sleep(readGap)
	}
}

func (readSlower) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return heldAfterInstant(ctx, "")
}

func (readSlower) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (readSlower) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if ctx.Value(slowedStatement{}) != nil {
		time.Sleep(readGap)
	}
}

// heldAfterInstant is ctx marked held where its request has taken the instant already, and arms
// the request where this statement takes it.
func heldAfterInstant(ctx context.Context, sql string) context.Context {
	state, marked := ctx.Value(slowedRead{}).(*slowedReadState)
	switch {
	case !marked:
		return ctx
	case strings.Contains(sql, "statement_timestamp()"):
		state.armed.Store(true)
		return ctx
	case state.armed.Load():
		return context.WithValue(ctx, slowedStatement{}, true)
	}
	return ctx
}

// databaseStatementTime is the database's statement_timestamp() of a statement of its own, as the
// cut an answer at the present names: the instant that statement began.
func databaseStatementTime(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select statement_timestamp()`).Scan(&at); err != nil {
		t.Fatalf("read the database's statement time: %v", err)
	}
	return at
}

// readHeld reads target as caller with no as_of, holding the request after each statement of its
// read (readSlower). A conditional read sends etag as If-None-Match.
func (r *asOfRig) readHeld(t *testing.T, caller asOfReader, target, etag string) asOfAnswer {
	t.Helper()
	request := r.key.presenting(t, http.MethodGet, target, caller.token, nil)
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	request = request.WithContext(context.WithValue(request.Context(), slowedRead{}, &slowedReadState{}))
	response := r.serve(request)
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: response.Body.Bytes()}
}

// v2ListRoutes is the name of each /api/v2 GET route of kind answers whose query declares offset,
// from the server's route table, sorted. It is the set of the committed dispatch-openapi-v2.json's
// GET operations that declare both offset and as_of, and the test stops where the two differ.
func v2ListRoutes(t *testing.T) []string {
	t.Helper()
	var names []string
	for name, route := range mountedReads() {
		if route.Version != apiV2 || route.Read.AsOf != asOfAnswers {
			continue
		}
		schema, err := compileV2Query(route.Query)
		if err != nil {
			t.Fatalf("%s: the row's query does not compile: %v", name, err)
		}
		if _, pages := schema.field("offset"); pages {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var document struct {
		Paths map[string]struct {
			Get *struct {
				Parameters []struct {
					Name string `json:"name"`
				} `json:"parameters"`
			} `json:"get"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &document); err != nil {
		t.Fatalf("decode the committed /api/v2 document: %v", err)
	}
	var declared []string
	for path, operations := range document.Paths {
		if operations.Get == nil {
			continue
		}
		var offset, asOf bool
		for _, parameter := range operations.Get.Parameters {
			offset = offset || parameter.Name == "offset"
			asOf = asOf || parameter.Name == asOfParameter
		}
		if offset && asOf {
			declared = append(declared, http.MethodGet+" "+path)
		}
	}
	slices.Sort(declared)
	if !slices.Equal(names, declared) {
		t.Fatalf("the route table has %d /api/v2 list routes that answer as_of, and the committed document %d that declare offset and as_of:\ntable:    %v\ndocument: %v",
			len(names), len(declared), names, declared)
	}
	return names
}

// instantAnswered is one read of a list route at the present, and the instant its answer named.
type instantAnswered struct {
	route, target string
	read          asOfRead
	present       asOfAnswer
	instant       asof.Cut
}

// TestEveryV2ListRouteThatAnswersAsOfNamesTheInstantOfItsRead is the check c-read-instant. Each
// /api/v2 list route that answers as_of is read at the present through the row that holds it
// (asOfEqualityRows), as a caller that holds person reads it, on a world that has settled. The
// answer must name Dispatch-As-Of, in the form the route takes as as_of (asof.Cut.String), at an
// instant no earlier than the database's statement_timestamp() before the request and no later
// than the one after it. The harness holds the request for readGap after each statement of the
// read that follows the instant's own (readSlower), so an instant that is the time of the answer
// and not of the read is later than the end of the read by the gaps, and the answer fails to
// stand readGap before the statement that follows it. A conditional read of an answer that
// carries an ETag is answered 304, which names the instant of its own read too.
//
// Then a read of each answer's route and query with as_of the instant it named, no write having
// run between the two reads, answers the same rows: asOfComparison holds the two bodies to each
// other, and the answer at the cut names its cut, which a /api/v2 answer at a cut did before this
// change, whatever offset and spelling the as_of is sent in. A read-only token that carries a cut
// is answered at its cut, and names it.
func TestEveryV2ListRouteThatAnswersAsOfNamesTheInstantOfItsRead(t *testing.T) {
	t.Parallel()
	rig := newAsOfRigOn(t, storetest.TracedStore(t, storetest.Open(t), readSlower{}))
	world := seedAsOfWorld(t, rig.handler, rig.database)
	callers := rig.callers(t)
	author := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.person && caller.login == brokerTestPerson })
	if author < 0 {
		t.Fatalf("the callers name no read-only token that holds person for %s", brokerTestPerson)
	}
	caller := callers[author]
	rig.settle(t)

	rows := map[string]asOfRow{}
	for _, row := range asOfEqualityRows {
		rows[row.route] = row
	}
	routes := v2ListRoutes(t)
	if len(routes) == 0 {
		t.Fatal("the route table holds no /api/v2 list route that answers as_of, so nothing is held")
	}

	var answered []instantAnswered
	revalidations := 0
	for _, route := range routes {
		row, held := rows[route]
		if !held {
			t.Errorf("%s: a /api/v2 list route that answers as_of, and the harness holds no row (asOfEqualityRows) to read it by", route)
			continue
		}
		for _, read := range row.reads(world) {
			target := read.target
			before := databaseStatementTime(t, rig.database)
			present := rig.readHeld(t, caller, target, "")
			after := databaseStatementTime(t, rig.database)
			if present.status != http.StatusOK {
				t.Errorf("%s as %s, %s: status=%d body=%s, want 200", route, caller.name, target, present.status, abbreviateAnswer(present.body))
				continue
			}
			named := present.header.Get(contracts.DispatchAsOfHeader)
			if named == "" {
				t.Errorf("%s, %s: the answer at the present names no %s: it must name the instant its read stood at", route, target, contracts.DispatchAsOfHeader)
				continue
			}
			instant, err := asof.ParseCut(named)
			if err != nil || instant.String() != named {
				t.Errorf("%s, %s: %s is %q, want the form as_of takes back, %s (asof.Cut.String)", route, target, contracts.DispatchAsOfHeader, named, instant)
				continue
			}
			switch {
			case instant.Time().Before(before.Truncate(time.Microsecond)):
				t.Errorf("%s, %s: %s is %s, before the database's statement time %s that preceded the request", route, target, contracts.DispatchAsOfHeader, named, before.UTC().Format(time.RFC3339Nano))
			case instant.Time().After(after):
				t.Errorf("%s, %s: %s is %s, after the database's statement time %s that followed the answer", route, target, contracts.DispatchAsOfHeader, named, after.UTC().Format(time.RFC3339Nano))
			case after.Sub(instant.Time()) < readGap:
				t.Errorf("%s, %s: %s is %s, %s before the statement that followed the answer, and the request was held %s after each statement of its read: the instant is the time of the answer, not of the read",
					route, target, contracts.DispatchAsOfHeader, named, after.Sub(instant.Time()), readGap)
			}
			if member := stringMember(present.body, "as_of"); member != "" && !namesInstant(member, instant.Time()) {
				t.Errorf("%s, %s: the answer's as_of member is %s, and its %s header %s: both name the instant of the one read", route, target, member, contracts.DispatchAsOfHeader, named)
			}
			answered = append(answered, instantAnswered{route: route, target: target, read: read, present: present, instant: instant})

			if etag := present.header.Get("ETag"); etag != "" {
				revalidations++
				beforeRevalidation := databaseStatementTime(t, rig.database)
				revalidated := rig.readHeld(t, caller, target, etag)
				afterRevalidation := databaseStatementTime(t, rig.database)
				again, err := asof.ParseCut(revalidated.header.Get(contracts.DispatchAsOfHeader))
				switch {
				case revalidated.status != http.StatusNotModified:
					t.Errorf("%s, %s: a read with If-None-Match %s answers %d, want 304", route, target, etag, revalidated.status)
				case err != nil || again.Time().Before(beforeRevalidation.Truncate(time.Microsecond)) || again.Time().After(afterRevalidation):
					t.Errorf("%s, %s: the 304 names %s %q, want an instant of its own read, between %s and %s", route, target, contracts.DispatchAsOfHeader,
						revalidated.header.Get(contracts.DispatchAsOfHeader), beforeRevalidation.UTC().Format(time.RFC3339Nano), afterRevalidation.UTC().Format(time.RFC3339Nano))
				}
			}
		}
	}
	if revalidations == 0 {
		t.Error("no list answered an ETag, so no 304 was held to name the instant of its read")
	}
	if len(answered) == 0 {
		t.Fatal("no list route was read at the present, so nothing was held")
	}

	// The keyword table's fill reaches the newest instant before any search is read at it.
	newest := slices.MaxFunc(answered, func(left, right instantAnswered) int { return left.instant.Time().Compare(right.instant.Time()) }).instant
	fillTextVersionsPast(t, rig.database, newest)
	tokenCut := answered[0].instant
	tokenCaller := rig.cutCaller(t, tokenCut)
	plusTwo := time.FixedZone("plus two", 2*60*60)
	for _, read := range answered {
		comparison := asOfComparison{route: read.route, cut: read.instant, world: &asOfWorld{}, window: rows[read.route].window}
		atTheInstant := rig.read(t, caller, withAsOf(t, read.target, read.instant), false)
		if problems := comparison.problems(read.present, atTheInstant); len(problems) > 0 {
			t.Errorf("%s as %s, %s as of its own instant %s answers other than the present read did:\n  %s",
				read.route, caller.name, read.target, read.instant, strings.Join(problems, "\n  "))
		}
		spelled := withAsOfValue(t, read.target, read.instant.Time().In(plusTwo).Format("2006-01-02T15:04:05.000000000-07:00"))
		if again := rig.read(t, caller, spelled, false); again.status != http.StatusOK || again.header.Get(contracts.DispatchAsOfHeader) != read.instant.String() {
			t.Errorf("%s, %s: as_of spelled %s answers %d naming %s %q, want 200 naming the cut %s",
				read.route, read.target, spelled, again.status, contracts.DispatchAsOfHeader, again.header.Get(contracts.DispatchAsOfHeader), read.instant)
		}
		if token := rig.read(t, tokenCaller, read.target, false); token.status != http.StatusOK || token.header.Get(contracts.DispatchAsOfHeader) != tokenCut.String() {
			t.Errorf("%s, %s: a token cut at %s is answered %d naming %s %q, want 200 naming its cut", read.route, read.target, tokenCut,
				token.status, contracts.DispatchAsOfHeader, token.header.Get(contracts.DispatchAsOfHeader))
		}
	}
	t.Logf("%d list routes, %d reads at the present (%d of them revalidated with If-None-Match), each read again as of the instant it named",
		len(routes), len(answered), revalidations)
}

// TestAV2ListRouteSendsNoInstantStatementForACallerThatDoesNotResolve: the layer of a list route
// (nameReadInstant) takes the instant of a read at the present with a statement of its own
// (readInstantStatement), and the handler refuses a caller that does not resolve before it reads
// anything. A request whose caller does not resolve is refused by that handler, so it pays no
// statement the database has to answer first, and it is answered the handler's own 401 where the
// database does not answer at all. Each /api/v2 list route that answers as_of is read at the
// present through the row that holds it (asOfEqualityRows), with no credential and with an
// Authorization header that carries no bearer. Each answer is the 401 of its caller's refusal and
// names no Dispatch-As-Of, and readSlower, which marks the statement that takes the database's
// statement_timestamp() on a marked request (heldAfterInstant), saw none. The same reads as a
// person are the control: each is answered 200 and the hook saw its statement, so a clean answer
// above is one the hook could have refused.
func TestAV2ListRouteSendsNoInstantStatementForACallerThatDoesNotResolve(t *testing.T) {
	t.Parallel()
	rig := newAsOfRigOn(t, storetest.TracedStore(t, storetest.Open(t), readSlower{}))
	world := seedAsOfWorld(t, rig.handler, rig.database)
	callers := rig.callers(t)
	author := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.person && caller.login == brokerTestPerson })
	if author < 0 {
		t.Fatalf("the callers name no read-only token that holds person for %s", brokerTestPerson)
	}
	person := callers[author]
	rig.settle(t)

	rows := map[string]asOfRow{}
	for _, row := range asOfEqualityRows {
		rows[row.route] = row
	}
	unresolved := []struct{ name, authorization, code string }{
		{"no credential", "", apicode.NoIdentity.Name()},
		{"an Authorization header that carries no bearer", "Basic bm9ib2R5Og==", apicode.Unauthorized.Name()},
	}
	marked := func(request *http.Request) (*http.Request, *slowedReadState) {
		state := &slowedReadState{}
		return request.WithContext(context.WithValue(request.Context(), slowedRead{}, state)), state
	}
	routes := v2ListRoutes(t)
	if len(routes) == 0 {
		t.Fatal("the route table holds no /api/v2 list route that answers as_of, so nothing is held")
	}
	refused := 0
	for _, route := range routes {
		row, held := rows[route]
		if !held {
			t.Errorf("%s: a /api/v2 list route that answers as_of, and the harness holds no row (asOfEqualityRows) to read it by", route)
			continue
		}
		for _, read := range row.reads(world) {
			request, state := marked(rig.key.presenting(t, http.MethodGet, read.target, person.token, nil))
			if response := rig.serve(request); response.Code != http.StatusOK || !state.armed.Load() {
				t.Errorf("%s as %s, %s: status=%d body=%s, and the hook saw the statement that takes the database's statement time: %t; want 200 and true",
					route, person.name, read.target, response.Code, abbreviateAnswer(response.Body.Bytes()), state.armed.Load())
			}
			for _, caller := range unresolved {
				request, state := marked(brokerRequest(t, http.MethodGet, read.target, nil, caller.authorization, ""))
				response := rig.serve(request)
				refused++
				code, _ := refusalOf(t, response)
				switch {
				case response.Code != http.StatusUnauthorized || code != caller.code:
					t.Errorf("%s with %s, %s: status=%d body=%s, want 401 %s", route, caller.name, read.target, response.Code, abbreviateAnswer(response.Body.Bytes()), caller.code)
				case state.armed.Load():
					t.Errorf("%s with %s, %s: the request sent the statement that takes the database's statement time, for a caller the handler refuses", route, caller.name, read.target)
				case response.Header().Get(contracts.DispatchAsOfHeader) != "":
					t.Errorf("%s with %s, %s: the refusal names %s %q, want none", route, caller.name, read.target, contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader))
				}
			}
		}
	}
	if refused == 0 {
		t.Fatal("no request was sent with a caller that does not resolve, so nothing was held")
	}
	t.Logf("%d list routes, %d requests whose caller does not resolve, each refused 401 with no statement for the instant", len(routes), refused)
}

// stringMember is the string member name of body's one JSON object, and "" where body is no object
// or holds no such member.
func stringMember(body []byte, name string) string {
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		return ""
	}
	value, _ := object[name].(string)
	return value
}

// TestAV2RouteThatAnswersNoCutNamesNoInstant walks every /api/v2 GET route of the table that does
// not answer as_of (its read class's kind is not asOfAnswers): each is read as alice at a path
// that holds the world's keys where it has wildcards, and no answer, whatever its status, names
// Dispatch-As-Of: a route that answers no cut names no instant. The /api/v2 rows that answer a cut
// but are no list (the reads of one issue, one ask, one comment, one message, one document and
// one version) are not asked to name an instant: R6 is for the lists.
func TestAV2RouteThatAnswersNoCutNamesNoInstant(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: newAsOfListener(t)})
	issue := createInteractionIssue(t, handler, "NOCUT", "An issue no cut is named for", "A spec")
	candidates := map[string][]string{
		"key":        {issue.Key, "NOCUT"},
		"id":         {issue.PrimaryArtifactID, "0198f2a0-0000-7000-8000-000000000000"},
		"session_id": {asOfListenerSession},
	}
	var walked, answeredOK int
	for name, route := range mountedReads() {
		if route.Version != apiV2 || route.Read.AsOf == asOfAnswers || strings.HasSuffix(route.Pattern, "/stream") {
			continue
		}
		for attempt := range 2 {
			target := pathParameter.ReplaceAllStringFunc(route.Pattern, func(match string) string {
				values := candidates[match[1:len(match)-1]]
				if len(values) == 0 {
					return "x"
				}
				return values[min(attempt, len(values)-1)]
			})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, target, nil, "alice"))
			walked++
			if response.Code == http.StatusOK {
				answeredOK++
			}
			if named := response.Header().Get(contracts.DispatchAsOfHeader); named != "" {
				t.Errorf("%s answered %d at %s naming %s %q: a route that answers no cut names no instant", name, response.Code, target, contracts.DispatchAsOfHeader, named)
			}
		}
	}
	if walked == 0 || answeredOK == 0 {
		t.Fatalf("the walk sent %d requests and %d were answered 200, so no route that answers no cut was held", walked, answeredOK)
	}
	t.Logf("%d requests to the /api/v2 routes that answer no cut, %d answered 200", walked, answeredOK)
}
