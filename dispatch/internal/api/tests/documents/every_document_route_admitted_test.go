//go:build testhooks

package documents_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store/peoplestore"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

var documentProbes atomic.Int64

// TestEveryDocumentRouteIsAdmitted: every route of the table whose path names a document, test
// hooks out, and the document socket admit a sign-in cookie and a personal token as the API admits
// each, project check included. Each route is sent four requests: an allowed cookie (the private
// project's owner, for its document), a denied cookie and a denied bearer (the person the private
// project's list does not name, for that document), and an allowed bearer (the owner's personal
// token, which lists no project and so reads the public project's document alone).
//
// Through each route's own chain, with its handler replaced by a counter (routeHandler), an allowed
// request reaches the handler with its document, which the handler's read by id finds; one an
// outer layer refuses before any project check is refused exactly as the same request for a
// document that does not exist. A denied request reaches the handler of a route that reads the
// document by id with a read that finds no document, and no other route's handler at all. Through
// the whole server each denied request is answered as the route answers a document that does not
// exist, and writes nothing. The document socket opens for each allowed credential and answers each
// denied one as it answers a room no document has.
//
// The walk takes the table's routes by testserver.NamesADocument, and fails for a route whose path names a
// document by a shape that predicate misses, so a route added later is walked or fails the test;
// it also fails where it walks no route the design names.
func TestEveryDocumentRouteIsAdmitted(t *testing.T) {
	t.Parallel()
	rig := newAdmittedDocumentRig(t)
	testserver.AwaitSettled(t, rig.Database, rig.Private.Document, rig.Public.Document)

	onlyACase := testserver.OnlyACaseOf(t, rig.Served, http.MethodGet, "/artifacts/{id}")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, onlyACase)
	rig.table = slices.Concat(apptest.Table(false), requestkit.MountRowForTest(onlyACase))
	var routes []core.ApiRouteForTest
	walked := map[string]bool{}
	for _, route := range core.RoutesAndEntries(rig.table) {
		name := route.Method + " " + route.Pattern
		switch {
		case testserver.NamesADocument(route):
			routes = append(routes, route)
			walked[name] = true
		case documentPathShape.MatchString(route.Pattern) && !strings.HasPrefix(route.Pattern, "/api/v1/agents/{session_id}/"):
			t.Errorf("%s names a document and has no case: testserver.NamesADocument does not take it", name)
		}
	}
	for _, named := range designDocumentRoutes {
		if !walked[named] {
			t.Errorf("the walk did not take %s, which the design's list of document routes names", named)
		}
	}
	if len(routes) == 0 {
		t.Fatal("the table holds no route that names a document")
	}
	if !walked["GET /api/v2/_test/artifacts/{id}"] {
		t.Error("the walk did not take the read of a document that only a case serves")
	}

	callers := rig.admissionCallers(t)
	reached := map[string]int{}
	for _, route := range routes {
		for _, fault := range rig.admissionFaults(t, route, callers, reached) {
			t.Error(fault)
		}
	}
	for _, caller := range callers {
		if caller.allowed && reached[caller.name] == 0 {
			t.Errorf("%s's request reached the handler of no route, so no route showed it admitted", caller.name)
		}
	}

	visits := apptest.VisitsOfEntries(t, false, testserver.NamesADocument)
	compared := 0
	for index, route := range routes {
		if !testserver.MadeUp(route) {
			visits.Add(route)
		}
		for _, caller := range callers {
			if caller.allowed {
				continue
			}
			compared++
			if fault := rig.deniedAnswerFault(t, route, caller, callers[0], index); fault != "" {
				t.Errorf("%s %s, %s: %s", route.Method, route.Pattern, caller.name, fault)
			}
		}
	}

	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	for _, fault := range rig.socketAdmissionFaults(t, server.URL, callers) {
		t.Error(fault)
	}
	t.Logf("walked %d routes that name a document and the document socket; allowed requests reached the handler %v times; compared %d denied answers",
		len(routes), reached, compared)
}

var documentPathShape = regexp.MustCompile(`/(artifacts|documents)/\{|/marks/\{kind\}/\{id\}`)

var designDocumentRoutes = func() []string {
	var routes []string
	add := func(method, base string, subs ...string) {
		for _, sub := range subs {
			routes = append(routes, method+" "+base+sub)
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		add(http.MethodGet, version+"/artifacts/{id}", "", "/blocks/{block_id}", "/changes", "/events", "/references", "/subscribers",
			"/versions/{number}", "/comments", "/asks", "/reviews", "/spec-form")
		add(http.MethodPatch, version+"/artifacts/{id}", "")
		add(http.MethodDelete, version+"/artifacts/{id}", "")
		add(http.MethodPost, version+"/artifacts/{id}", "/comments", "/asks", "/reviews", "/edits", "/approval-requests", "/plan-reviews")
		add(http.MethodGet, version+"/issues/{key}/artifacts", "")
		add(http.MethodPost, version+"/issues/{key}/artifacts", "")
		add(http.MethodGet, version+"/projects/{key}/artifacts", "")
		add(http.MethodPost, version+"/projects/{key}/artifacts", "")
	}
	add(http.MethodGet, "/api/v1/artifacts/{id}", "/text", "/blocks")
	add(http.MethodPost, "/api/v1/artifacts/{id}", "/blocks/{block_id}/keep", "/rebuild", "/versions", "/versions/{number}/reviews")
	add(http.MethodGet, "/api/v2/artifacts/{id}", "/versions")
	add(http.MethodPost, "/api/v2/artifacts/{id}", "/versions", "/rebuilds", "/restores")
	add(http.MethodDelete, "/api/v2/artifacts/{id}", "/subscribers/{session_id}")
	add(http.MethodGet, "/api/v1/issues/{key}/artifacts", "/{slug}", "/{slug}/text", "/{slug}/blocks", "/{slug}/versions/{number}")
	add(http.MethodPost, "/api/v1/issues/{key}/artifacts", "/{slug}/edits", "/{slug}/versions", "/{slug}/premortem-convert")
	add(http.MethodGet, "/api/v1/projects/{key}/artifacts", "/{slug}", "/{slug}/text", "/{slug}/blocks", "/{slug}/summary", "/{slug}/versions/{number}")
	add(http.MethodPost, "/api/v1/projects/{key}/artifacts", "/{slug}/edits", "/{slug}/versions")
	add(http.MethodGet, "/api/v2/me/marks/{kind}/{id}", "")
	add(http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "")
	return routes
}()

type admittedDocumentRig struct {
	*testserver.PrivateDocumentRig
	sessions *peoplestore.PgSessionStore
	table    []core.ApiRouteForTest
}

func newAdmittedDocumentRig(t *testing.T) *admittedDocumentRig {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	signIn := sessionOrHeader{
		cookie: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions},
		header: apitest.HeaderIdentity(database),
	}
	return &admittedDocumentRig{
		PrivateDocumentRig: testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Store: database, Identity: signIn, DocumentSocket: true, Register: apptest.RegisterModules}),
		sessions:           sessions,
	}
}

type sessionOrHeader struct {
	cookie identity.CookieIdentity
	header identity.HeaderIdentity
}

func (signIn sessionOrHeader) Login(r *http.Request) (string, error) {
	if _, ok := auth.SessionFromRequest(r, signIn.cookie.SigningKey); ok {
		return signIn.cookie.Login(r)
	}
	return signIn.header.Login(r)
}

func (rig *admittedDocumentRig) sessionCookie(t *testing.T, login string) *http.Cookie {
	t.Helper()
	generation, err := rig.sessions.EnsureSession(context.Background(), login)
	if err != nil {
		t.Fatalf("establish %s's session: %v", login, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse %s's session cookie: %v", login, err)
	}
	return cookie
}

type admissionCaller struct {
	name    string
	allowed bool
	place   testserver.DocumentPlace
	header  http.Header
}

func (caller admissionCaller) present(r *http.Request) {
	for name, values := range caller.header {
		r.Header[name] = values
	}
}

func (rig *admittedDocumentRig) admissionCallers(t *testing.T) []admissionCaller {
	t.Helper()
	cookie := func(login string) http.Header {
		session := rig.sessionCookie(t, login)
		return http.Header{"Cookie": {(&http.Cookie{Name: session.Name, Value: session.Value}).String()}}
	}
	bearer := func(login string) http.Header {
		return http.Header{"Authorization": {"Bearer " + apitest.MintPersonalToken(t, rig.Handler, login, login+"'s page", nil).Token}}
	}
	return []admissionCaller{
		{name: "an allowed cookie", allowed: true, place: rig.Private, header: cookie(apitest.BrokerTestPerson)},
		{name: "a denied cookie", place: rig.Private, header: cookie(apitest.UnlistedPerson)},
		{name: "an allowed bearer", allowed: true, place: rig.Public, header: bearer(apitest.BrokerTestPerson)},
		{name: "a denied bearer", place: rig.Private, header: bearer(apitest.UnlistedPerson)},
	}
}

type chainOutcome struct {
	ran        int
	seen, read string
	status     int
	refusal    string
}

func (rig *admittedDocumentRig) admissionFaults(t *testing.T, route core.ApiRouteForTest, callers []admissionCaller, reached map[string]int) []string {
	t.Helper()
	name := route.Method + " " + route.Pattern
	wildcard := testserver.TargetWildcard(route)
	// A route of WithinSeenTarget hides its document there, and hands its handler the same hidden read.
	byID := requestkit.ReadsDocumentByIDForTest(route, testserver.DocumentPathOf(route)) || api.ServerHeldByTheHiddenTargetCheckForTest(rig.Served, route)
	var outcome chainOutcome
	chain := testserver.ChainOf(t, rig.Served, rig.table, route, func(w http.ResponseWriter, r *http.Request) {
		outcome.ran++
		outcome.seen = r.PathValue(wildcard)
		if wildcard == "id" {
			switch _, err := core.LoadArtifactRowByIDForTest(r.Context(), rig.Database.Pool, outcome.seen); {
			case err == nil:
				outcome.read = "the document"
			case documentkit.IsArtifactNotFoundForTest(err):
				outcome.read = "no document"
			default:
				outcome.read = err.Error()
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	send := func(caller admissionCaller, place testserver.DocumentPlace) chainOutcome {
		outcome = chainOutcome{}
		var body any
		if route.Method != http.MethodGet {
			body = json.RawMessage(cmp.Or(apitest.ValidBodies[name], testserver.RouteProbeBody(route)))
		}
		asked := testserver.AtPublicAddress(t, rig.table, route, place.Path(route.Pattern), body)
		request := apitest.NewDispatchRequest(t, asked.Method, asked.Target, asked.Body, "")
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("admission-probe-%d", documentProbes.Add(1)))
		caller.present(request)
		response := httptest.NewRecorder()
		chain.ServeHTTP(response, request)
		outcome.status, outcome.refusal = response.Code, strings.TrimSpace(response.Body.String())
		return outcome
	}
	var faults []string
	for _, caller := range callers {
		answered := send(caller, caller.place)
		missing := send(caller, testserver.MissingPlace)
		refusedAlike := answered.ran == 0 && missing.ran == 0 && answered.status == missing.status &&
			answered.refusal == caller.place.MissingAs("").Replace(missing.refusal)
		switch {
		case caller.allowed && answered.ran == 1 && answered.seen == caller.place.TargetOf(route) && (wildcard != "id" || answered.read == "the document"):
			reached[caller.name]++
		case caller.allowed && refusedAlike:
		case caller.allowed:
			faults = append(faults, fmt.Sprintf("%s, %s: ran the handler %d times with %q, whose read by id found %q, and was answered %d %s; a document that does not exist ran it %d times and was answered %d %s: want the handler run once with its own %q, or both refused alike",
				name, caller.name, answered.ran, answered.seen, answered.read, answered.status, answered.refusal,
				missing.ran, missing.status, missing.refusal, caller.place.TargetOf(route)))
		case byID && answered.ran == 1 && answered.seen == caller.place.Document && answered.read == "no document":
		case byID && refusedAlike:
		case !byID && answered.ran == 0:
		default:
			faults = append(faults, fmt.Sprintf("%s, %s: the request for the private project's document ran the handler %d times with %q, whose read by id found %q, and was answered %d %s: want it answered as a document that does not exist",
				name, caller.name, answered.ran, answered.seen, answered.read, answered.status, answered.refusal))
		}
	}
	return faults
}

func (rig *admittedDocumentRig) deniedAnswerFault(t *testing.T, route core.ApiRouteForTest, caller, allowed admissionCaller, index int) string {
	t.Helper()
	name := route.Method + " " + route.Pattern
	body := ""
	if route.Method != http.MethodGet {
		body = cmp.Or(apitest.ValidBodies[name], string(testserver.RouteProbeBody(route)))
	}
	keyed := func(kind string) string {
		if route.Method == http.MethodGet {
			return ""
		}
		return fmt.Sprintf("admission-%s-%d-%s", kind, index, strings.ReplaceAll(caller.name, " ", "-"))
	}
	answer := func(as apitest.DocumentCaller, place testserver.DocumentPlace, key string) *httptest.ResponseRecorder {
		asked := testserver.AtPublicAddress(t, rig.table, route, place.Path(route.Pattern), json.RawMessage(body))
		sent := body
		if route.Ref.Entry && route.Method != http.MethodGet {
			encoded, err := json.Marshal(asked.Body)
			if err != nil {
				t.Fatalf("encode the body of a request to %s: %v", asked.Target, err)
			}
			sent = string(encoded)
		}
		return rig.Answer(as, asked.Method, asked.Target, sent, key)
	}
	hiddenKey, missingKey, notFoundKey := keyed("hidden"), keyed("missing"), keyed("not-found")
	as := apitest.DocumentCaller{Name: caller.name, Present: caller.present}
	allowedAs := apitest.DocumentCaller{Name: allowed.name, Present: allowed.present}
	before := rig.documentWrites(t)
	hidden := answer(as, rig.Private, hiddenKey)
	if after := rig.documentWrites(t); after != before {
		return fmt.Sprintf("the request for the private project's document, answered %d %s, wrote: before %s; after %s",
			hidden.Code, strings.TrimSpace(hidden.Body.String()), before, after)
	}
	missing := answer(as, testserver.MissingPlace, missingKey)
	notFound := answer(allowedAs, testserver.MissingPlace, notFoundKey)
	pairs := ""
	if hiddenKey != "" {
		pairs = missingKey + "=" + hiddenKey
	}
	notFoundPairs := ""
	if hiddenKey != "" {
		notFoundPairs = notFoundKey + "=" + hiddenKey
	}
	fault, _ := apitest.HiddenAnswerFault(hidden, missing, notFound, testserver.MissingPlace.As(rig.Private, rig.Private, pairs),
		testserver.MissingPlace.As(rig.Private, rig.Private, notFoundPairs), testserver.TargetWildcard(route) == "id")
	if fault != "" {
		return "the private project's document " + fault
	}
	return ""
}

func (rig *admittedDocumentRig) documentWrites(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	rows, err := rig.Database.Pool.Query(ctx, `
		select table_name from information_schema.columns
		where table_schema = 'public' and column_name = 'artifact_id' and table_name <> 'events'
		  and table_name in (select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE')
		order by table_name`)
	if err != nil {
		t.Fatalf("list the tables that name a document: %v", err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatalf("read a table that names a document: %v", err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the tables that name a document: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("no table names a document by artifact_id, so the writes check reads nothing")
	}
	var parts []string
	args := []any{rig.Private.Document, rig.Private.Project}
	for _, table := range tables {
		parts = append(parts, fmt.Sprintf(`$%d::text || ' ' || (select md5(coalesce(string_agg(x::text, '|' order by x::text), '')) from %s x where artifact_id::text = $1::text)`,
			len(args)+1, pgx.Identifier{"public", table}.Sanitize()))
		args = append(args, table)
	}
	parts = append(parts,
		`'artifacts ' || (select md5(coalesce(string_agg(a::text, '|' order by a.id), '')) from public.artifacts a where a.project_key = $2)`,
		`'events ' || (select count(*) || ' ' || coalesce(max(id), 0) from public.events e
			where e.artifact_id::text = $1::text or e.project_key = $2::text or e.issue_key in (select key from public.issues where project_key = $2::text))`)
	var written string
	if err := rig.Database.Pool.QueryRow(ctx, `select `+strings.Join(parts, ` || '; ' || `), args...).Scan(&written); err != nil {
		t.Fatalf("read what the private project's document holds: %v", err)
	}
	return written
}

func (rig *admittedDocumentRig) socketAdmissionFaults(t *testing.T, serverURL string, callers []admissionCaller) []string {
	t.Helper()
	socket := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/"
	query := "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	open := func(room string, header http.Header) (int, string) {
		connection, response, err := apitest.DialLive(t, gws.DefaultDialer, socket+room+query, header.Clone())
		if connection != nil {
			_ = connection.Close()
			return response.StatusCode, ""
		}
		if response == nil {
			t.Fatalf("open the socket of %s: %v", room, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response.StatusCode, fmt.Sprintf("%s=%q Content-Type=%q %q", docs.ProcessHeader,
			response.Header.Get(docs.ProcessHeader), response.Header.Get("Content-Type"), body)
	}
	var faults []string
	for _, caller := range callers {
		before := rig.documentWrites(t)
		status, body := open(caller.place.Document, caller.header)
		switch {
		case caller.allowed && status != http.StatusSwitchingProtocols:
			faults = append(faults, fmt.Sprintf("GET /ws/doc/{room}, %s: the socket of its document answered %d %s, want it opened (101)", caller.name, status, body))
		case !caller.allowed:
			missingStatus, missingBody := open(apitest.MissingDocument, caller.header)
			if status != http.StatusNotFound || status != missingStatus || body != missingBody {
				faults = append(faults, fmt.Sprintf("GET /ws/doc/{room}, %s: the socket of the private project's document answered %d %s, and a room no document has %d %s, want one 404",
					caller.name, status, body, missingStatus, missingBody))
			}
			if after := rig.documentWrites(t); after != before {
				faults = append(faults, fmt.Sprintf("GET /ws/doc/{room}, %s: the refused socket wrote: before %s; after %s", caller.name, before, after))
			}
		}
	}
	return faults
}
