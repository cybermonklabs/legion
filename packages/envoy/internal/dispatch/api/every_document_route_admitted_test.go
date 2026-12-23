package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var documentProbes atomic.Int64

func (place documentPlace) targetOf(route apiRoute) string {
	switch {
	case targetWildcard(route) == "id":
		return place.document
	case strings.Contains(route.Pattern, "/issues/{key}"):
		return place.issue
	default:
		return place.project
	}
}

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
// The walk takes the table's routes by namesADocument, and fails for a route whose path names a
// document by a shape that predicate misses, so a route added later is walked or fails the test;
// it also fails where it walks no route the design names.
func TestEveryDocumentRouteIsAdmitted(t *testing.T) {
	t.Parallel()
	rig := newAdmittedDocumentRig(t)
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)

	table := (&server{}).routes()
	var routes []apiRoute
	walked := map[string]bool{}
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		switch {
		case namesADocument(route):
			routes = append(routes, route)
			walked[name] = true
		case documentPathShape.MatchString(route.Pattern) && !strings.HasPrefix(route.Pattern, "/api/v1/agents/{session_id}/"):
			t.Errorf("%s names a document and has no case: namesADocument does not take it", name)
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

	compared := 0
	for index, route := range routes {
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

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	for _, fault := range rig.socketAdmissionFaults(t, server.URL, callers) {
		t.Error(fault)
	}
	t.Logf("walked %d routes that name a document and the document socket; allowed requests reached the handler %v times; compared %d denied answers",
		len(routes), reached, compared)
}

// documentPathShape is a path that names a document by an id, by a slug among a document's
// issue's or project's documents, or as the target of a mark: what namesADocument must take. A file
// of an agent's conversation (/api/v1/agents/{session_id}/artifacts) belongs to no project, so the
// conversation's own rule holds it and the walk leaves it out.
var documentPathShape = regexp.MustCompile(`/(artifacts|documents)/\{|/marks/\{kind\}/\{id\}`)

// designDocumentRoutes are the routes the design lists as naming a document, as the route table
// held them before the document admission was added.
var designDocumentRoutes = func() []string {
	var routes []string
	add := func(method, base string, subs ...string) {
		for _, sub := range subs {
			routes = append(routes, method+" "+base+sub)
		}
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		add(http.MethodGet, version+"/artifacts/{id}", "", "/blocks/{block_id}", "/changes", "/events", "/references", "/subscribers",
			"/versions/{number}", "/comments", "/asks", "/reviews")
		add(http.MethodPatch, version+"/artifacts/{id}", "")
		add(http.MethodDelete, version+"/artifacts/{id}", "", "/subscribers/{session_id}")
		add(http.MethodPost, version+"/artifacts/{id}", "/comments", "/asks", "/reviews", "/edits", "/approval-requests", "/plan-reviews")
		add(http.MethodGet, version+"/issues/{key}/artifacts", "")
		add(http.MethodPost, version+"/issues/{key}/artifacts", "")
		add(http.MethodGet, version+"/projects/{key}/artifacts", "")
		add(http.MethodPost, version+"/projects/{key}/artifacts", "")
	}
	add(http.MethodGet, "/api/v1/artifacts/{id}", "/text", "/blocks", "/spec-form")
	add(http.MethodPost, "/api/v1/artifacts/{id}", "/blocks/{block_id}/keep", "/rebuild", "/versions", "/versions/{number}/reviews")
	add(http.MethodGet, "/api/v2/artifacts/{id}", "/versions")
	add(http.MethodPost, "/api/v2/artifacts/{id}", "/versions", "/rebuilds", "/restores")
	add(http.MethodGet, "/api/v1/issues/{key}/artifacts", "/{slug}", "/{slug}/text", "/{slug}/blocks", "/{slug}/versions/{number}")
	add(http.MethodPost, "/api/v1/issues/{key}/artifacts", "/{slug}/edits", "/{slug}/versions", "/{slug}/premortem-convert")
	add(http.MethodGet, "/api/v1/projects/{key}/artifacts", "/{slug}", "/{slug}/text", "/{slug}/blocks", "/{slug}/summary", "/{slug}/versions/{number}")
	add(http.MethodPost, "/api/v1/projects/{key}/artifacts", "/{slug}/edits", "/{slug}/versions")
	add(http.MethodGet, "/api/v2/me/marks/{kind}/{id}", "")
	add(http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", "")
	return routes
}()

// admittedDocumentRig is the private-document rig on a server whose people sign in with a session
// cookie, which the admission's rows present, while the rig's own setup names its person in
// X-Dispatch-User (sessionOrHeader).
type admittedDocumentRig struct {
	*privateDocumentRig
	sessions *peoplestore.PgSessionStore
}

func newAdmittedDocumentRig(t *testing.T) *admittedDocumentRig {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	signIn := sessionOrHeader{
		cookie: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		header: headerIdentity(database),
	}
	return &admittedDocumentRig{
		privateDocumentRig: newPrivateDocumentRig(t, testServerOptions{store: database, identity: signIn, documentSocket: true}),
		sessions:           sessions,
	}
}

// sessionOrHeader resolves a request that carries a session cookie by that cookie, as production
// does, and any other by its X-Dispatch-User header.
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

// sessionCookie signs login in, as the sign-in callback does, and answers the session cookie.
func (rig *admittedDocumentRig) sessionCookie(t *testing.T, login string) *http.Cookie {
	t.Helper()
	generation, err := rig.sessions.EnsureSession(context.Background(), login)
	if err != nil {
		t.Fatalf("establish %s's session: %v", login, err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse %s's session cookie: %v", login, err)
	}
	return cookie
}

// admissionCaller is one of the four credentials each route is sent, the document place its
// requests name, and whether the API admits it there.
type admissionCaller struct {
	name    string
	allowed bool
	place   documentPlace
	// header is the credential as a request carries it.
	header http.Header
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
		return http.Header{"Authorization": {"Bearer " + mintPersonalToken(t, rig.handler, login, login+"'s page", nil).Token}}
	}
	return []admissionCaller{
		{name: "an allowed cookie", allowed: true, place: rig.private, header: cookie(brokerTestPerson)},
		{name: "a denied cookie", place: rig.private, header: cookie(unlistedPerson)},
		{name: "an allowed bearer", allowed: true, place: rig.public, header: bearer(brokerTestPerson)},
		{name: "a denied bearer", place: rig.private, header: bearer(unlistedPerson)},
	}
}

// chainOutcome is what one request did in a route's chain with its handler replaced: whether it
// reached the handler, the value of the path's target wildcard there, what the handler's read of the
// document by that id found, and the chain's answer where it did not reach the handler.
type chainOutcome struct {
	ran        int
	seen, read string
	status     int
	refusal    string
}

// admissionFaults sends each caller's request of route through route's own chain (routeHandler),
// its handler replaced by a counter, for the caller's place and for missingPlace, and names each
// way an answer breaks the admission. reached counts, by caller, the routes whose handler the
// caller's request reached.
func (rig *admittedDocumentRig) admissionFaults(t *testing.T, route apiRoute, callers []admissionCaller, reached map[string]int) []string {
	t.Helper()
	name := route.Method + " " + route.Pattern
	wildcard := targetWildcard(route)
	byID := readsDocumentByID(route, documentPathOf(route))
	var outcome chainOutcome
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		outcome.ran++
		outcome.seen = r.PathValue(wildcard)
		if wildcard == "id" {
			switch _, err := loadArtifactRowByID(r.Context(), rig.database.Pool, outcome.seen); {
			case err == nil:
				outcome.read = "the document"
			case isArtifactNotFound(err):
				outcome.read = "no document"
			default:
				outcome.read = err.Error()
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	mux.Handle(name, rig.served.routeHandler(route))
	send := func(caller admissionCaller, place documentPlace) chainOutcome {
		outcome = chainOutcome{}
		var body any
		if route.Method != http.MethodGet {
			body = json.RawMessage(cmp.Or(validBodies[name], routeProbeBody(route)))
		}
		request := newDispatchRequest(t, route.Method, place.path(route.Pattern), body, "")
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("admission-probe-%d", documentProbes.Add(1)))
		caller.present(request)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		outcome.status, outcome.refusal = response.Code, strings.TrimSpace(response.Body.String())
		return outcome
	}
	var faults []string
	for _, caller := range callers {
		answered := send(caller, caller.place)
		missing := send(caller, missingPlace)
		refusedAlike := answered.ran == 0 && missing.ran == 0 && answered.status == missing.status &&
			answered.refusal == caller.place.missingAs("").Replace(missing.refusal)
		switch {
		case caller.allowed && answered.ran == 1 && answered.seen == caller.place.targetOf(route) && (wildcard != "id" || answered.read == "the document"):
			reached[caller.name]++
		case caller.allowed && refusedAlike:
		case caller.allowed:
			faults = append(faults, fmt.Sprintf("%s, %s: ran the handler %d times with %q, whose read by id found %q, and was answered %d %s; a document that does not exist ran it %d times and was answered %d %s: want the handler run once with its own %q, or both refused alike",
				name, caller.name, answered.ran, answered.seen, answered.read, answered.status, answered.refusal,
				missing.ran, missing.status, missing.refusal, caller.place.targetOf(route)))
		case byID && answered.ran == 1 && answered.seen == caller.place.document && answered.read == "no document":
		case byID && refusedAlike:
		case !byID && answered.ran == 0:
		default:
			faults = append(faults, fmt.Sprintf("%s, %s: the request for the private project's document ran the handler %d times with %q, whose read by id found %q, and was answered %d %s: want it answered as a document that does not exist",
				name, caller.name, answered.ran, answered.seen, answered.read, answered.status, answered.refusal))
		}
	}
	return faults
}

// deniedAnswerFault sends caller's request of route through the whole server for the private
// project's document and for a document that does not exist, under keys of their own, and names
// how the first answer differs from the second (hiddenAnswerFault, with the route's refusal of a
// missing target read under allowed) or what it wrote (documentWrites); "" for neither.
func (rig *admittedDocumentRig) deniedAnswerFault(t *testing.T, route apiRoute, caller, allowed admissionCaller, index int) string {
	t.Helper()
	name := route.Method + " " + route.Pattern
	body := ""
	if route.Method != http.MethodGet {
		body = cmp.Or(validBodies[name], string(routeProbeBody(route)))
	}
	keyed := func(kind string) string {
		if route.Method == http.MethodGet {
			return ""
		}
		return fmt.Sprintf("admission-%s-%d-%s", kind, index, strings.ReplaceAll(caller.name, " ", "-"))
	}
	hiddenKey, missingKey, notFoundKey := keyed("hidden"), keyed("missing"), keyed("not-found")
	as := documentCaller{name: caller.name, present: caller.present}
	allowedAs := documentCaller{name: allowed.name, present: allowed.present}
	before := rig.documentWrites(t)
	hidden := rig.answer(as, route.Method, rig.private.path(route.Pattern), body, hiddenKey)
	if after := rig.documentWrites(t); after != before {
		return fmt.Sprintf("the request for the private project's document, answered %d %s, wrote: before %s; after %s",
			hidden.Code, strings.TrimSpace(hidden.Body.String()), before, after)
	}
	missing := rig.answer(as, route.Method, missingPlace.path(route.Pattern), body, missingKey)
	notFound := rig.answer(allowedAs, route.Method, missingPlace.path(route.Pattern), body, notFoundKey)
	pairs := ""
	if hiddenKey != "" {
		pairs = missingKey + "=" + hiddenKey
	}
	notFoundPairs := ""
	if hiddenKey != "" {
		notFoundPairs = notFoundKey + "=" + hiddenKey
	}
	fault, _ := hiddenAnswerFault(hidden, missing, notFound, missingPlace.as(rig.private, rig.private, pairs),
		missingPlace.as(rig.private, rig.private, notFoundPairs), targetWildcard(route) == "id")
	if fault != "" {
		return "the private project's document " + fault
	}
	return ""
}

// documentWrites is what a write to the private project's document, its issue or its project
// leaves: each row that names the document in a table with an artifact_id column, every document
// of the project, and the count and last id of the events of the document, its issue and its
// project. An event's delivery columns change after it is written, so events are counted rather
// than read whole.
func (rig *admittedDocumentRig) documentWrites(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	rows, err := rig.database.Pool.Query(ctx, `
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
	args := []any{rig.private.document, rig.private.project}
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
	if err := rig.database.Pool.QueryRow(ctx, `select `+strings.Join(parts, ` || '; ' || `), args...).Scan(&written); err != nil {
		t.Fatalf("read what the private project's document holds: %v", err)
	}
	return written
}

// socketAdmissionFaults opens the document socket at serverURL with each caller's credential, for
// the caller's place and for a room no document has, and names each way an answer breaks the
// admission: an allowed credential's socket opens, and a denied one is answered as the room no
// document has, status, process header, content type and body, writing nothing.
func (rig *admittedDocumentRig) socketAdmissionFaults(t *testing.T, serverURL string, callers []admissionCaller) []string {
	t.Helper()
	socket := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/"
	query := "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	open := func(room string, header http.Header) (int, string) {
		connection, response, err := dialLive(t, gws.DefaultDialer, socket+room+query, header.Clone())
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
		status, body := open(caller.place.document, caller.header)
		switch {
		case caller.allowed && status != http.StatusSwitchingProtocols:
			faults = append(faults, fmt.Sprintf("GET /ws/doc/{room}, %s: the socket of its document answered %d %s, want it opened (101)", caller.name, status, body))
		case !caller.allowed:
			missingStatus, missingBody := open(missingDocument, caller.header)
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
