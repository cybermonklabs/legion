// private_project_documents_test.go holds the documents of a private project to the one rule of
// who reads a project (access.Resolve): every route whose path names a document, by its id, by its
// issue's or its project's slug, as one of an issue's or a project's documents, or as the target of
// a mark, answers a caller that does not read the project as it answers a target that does not
// exist. Every route under /artifacts/{id}, GET and PUT /api/v1/me/documents/{id}/read and the
// marks of a document at /api/v2/me/marks/document/{id} do so by construction: the request reaches
// its handler, whose read of the document by that id answers it as an id no document has, so every
// refusal the handler makes before that read is the missing id's too. A path that names documents
// by an issue's or a project's key is refused before its handler runs, where a missing key reaches
// the handler, so it may still tell a hidden key from a missing one by a refusal the handler makes
// before its read, of the body or the input; row security closes that, as it closes every read of
// a private project's issue by its key. The reads of the reference graph whose query names a
// document and a Define of a document answer such a document as a missing one too. The project's
// owner and a person its access list names read it, a public project's document answers as before,
// and an agent credential reads what its person sees and its list covers: a broker token that lists
// the private project reads it, one that lists another project does not, and a personal token,
// which lists none, reads no private project. The document socket's tests, on the rig this file
// builds, are in private_project_document_socket_test.go.
package api

import (
	"cmp"
	"context"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	// listedPerson is a full member the private project's access list names.
	listedPerson = "carol@example.com"
	// unlistedPerson is a full member the private project's access list does not name.
	unlistedPerson = "bob"
	// missingDocument is a document id that no artifact holds.
	missingDocument = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	// missingComment is a comment id that no comment holds.
	missingComment = "3c1b2a90-8f7e-4d6c-9b5a-4e3f2d1c0b9a"
	// handbookQuestion is the id of the question block each project's handbook declares.
	handbookQuestion = "handbookq"
)

// documentPlace is one project's documents: the project, an issue of it and its spec's slug, and a
// document of the project itself, by its id and its slug. number is the version a {number} names,
// 1 where it is empty.
type documentPlace struct {
	project, issue, issueSlug, document, documentSlug, number string
}

// missingPlace names an issue, a project and a document that no row holds.
var missingPlace = documentPlace{project: missingProject, issue: missingIssue, issueSlug: "spec", document: missingDocument, documentSlug: "handbook-md"}

// path is pattern with each wildcard filled from place: an {id} is the project's document, a {key}
// under /issues is the issue and under /projects the project, and a {slug} the issue's spec or the
// project's document, as the {key} it stands under names one or the other.
func (place documentPlace) path(pattern string) string {
	key, slug := place.project, place.documentSlug
	if strings.Contains(pattern, "/issues/{key}") {
		key, slug = place.issue, place.issueSlug
	}
	number := cmp.Or(place.number, "1")
	return strings.NewReplacer("{id}", place.document, "{key}", key, "{slug}", slug, "{block_id}", "b1",
		"{number}", number, "{session_id}", "s1", "{point}", "x", "{kind}", "document").Replace(pattern)
}

// as reads an answer about place, a spelling of missingPlace, as the same answer about private, the
// same spelling of base's document: the document as spelled and in canonical form, the issue, the
// project, and the pair extra names as "<from>=<to>" where it is not empty.
func (place documentPlace) as(private, base documentPlace, extra string) *strings.Replacer {
	pairs := []string{place.document, private.document, missingDocument, base.document, strings.ToUpper(missingDocument), strings.ToUpper(base.document),
		missingIssue, private.issue, missingProject, private.project}
	if from, to, ok := strings.Cut(extra, "="); ok {
		pairs = append([]string{from, to}, pairs...)
	}
	return strings.NewReplacer(pairs...)
}

// address is the dispatch:// address of the project's own document (documentPlace.document).
func (place documentPlace) address() string {
	return "dispatch://" + place.project + "/artifact/" + place.documentSlug
}

// missingAs reads an answer about missingPlace as the same answer about place: each id and key of
// missingPlace, and missingComment, written as place's, comment its document's comment.
func (place documentPlace) missingAs(comment string) *strings.Replacer {
	return strings.NewReplacer(missingDocument, place.document, missingComment, comment, missingIssue, place.issue,
		missingProject, place.project)
}

// privateDocumentRig is the private-project rig with a documentPlace in each of its projects,
// brokerTestPerson owning the private one, listedPerson on its access list and unlistedPerson
// off it.
type privateDocumentRig struct {
	*privateProjectRig
	private, public documentPlace
}

func newPrivateDocumentRig(t *testing.T, serving testServerOptions) *privateDocumentRig {
	t.Helper()
	rig := &privateDocumentRig{privateProjectRig: newPrivateProjectRig(t, serving)}
	rig.public = rig.place(t, brokerTestProject)
	rig.private = rig.place(t, privateTestProject)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	rig.makePrivate(t)
	return rig
}

// place files an issue with a spec in project and writes a document of the project itself, which
// declares a question block (handbookQuestion).
func (rig *privateDocumentRig) place(t *testing.T, project string) documentPlace {
	t.Helper()
	key := rig.issue(t, project, "The documents of "+project, map[string]any{"spec": "# Spec\n\nThe spec of " + project + ".\n"})
	issue := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+key, nil, brokerTestPerson)
	requireTaken(t, "read "+key, issue, http.StatusOK)
	spec := dispatchRequest(t, rig.handler, http.MethodGet,
		"/api/v1/artifacts/"+decodeBody[struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, issue).PrimaryArtifactID, nil, brokerTestPerson)
	requireTaken(t, "read "+key+"'s spec", spec, http.StatusOK)
	document := createProjectDocument(t, rig.handler, project, "handbook.md", "# Handbook\n\nThe handbook of "+project+".\n\n:::ask{#"+
		handbookQuestion+" urgency=\"med\" multiple=\"false\"}\nIs the handbook of "+project+" current?\n\n- Yes: It is.\n- No: It is not.\n:::\n")
	return documentPlace{project: project, issue: key, issueSlug: decodeBody[struct {
		Slug string `json:"slug"`
	}](t, spec).Slug, document: document.ID, documentSlug: document.Slug}
}

// namesADocument reports whether route's path names documents: an {id} the prefix layer reads as
// an artifact, anything under /artifacts/{id}, the documents of an issue or of a project, or the
// target of a mark, which is a document where the path's {kind} is one.
func namesADocument(route apiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "artifact" || strings.Contains(route.Pattern, "/artifacts/{id}") ||
		strings.Contains(route.Pattern, "/issues/{key}/artifacts") || strings.Contains(route.Pattern, "/projects/{key}/artifacts") ||
		strings.Contains(route.Pattern, "/marks/{kind}/{id}")
}

// targetWildcard is the wildcard of route's path that names the target the document check holds
// it to (documentPathOf): the {key} of an issue's or a project's documents, else the {id}.
func targetWildcard(route apiRoute) string {
	if of := documentPathOf(route); of == projectPathIssue || of == projectPathProject {
		return "key"
	}
	return "id"
}

// targetOf is the value place puts in route's target wildcard (targetWildcard): the document's id,
// the issue's key under /issues, else the project's key.
func (place documentPlace) targetOf(route apiRoute) string {
	switch {
	case targetWildcard(route) == "id":
		return place.document
	case strings.Contains(route.Pattern, "/issues/{key}"):
		return place.issue
	}
	return place.project
}

// rawDispatchRequest is newDispatchRequest with body sent as written, malformed JSON included, and
// no body where it is empty.
func rawDispatchRequest(method, target, body, login string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	return request
}

// probeAs is route's request at path from login's browser: the probe body of a write
// (routeProbeBody) and a well-formed Idempotency-Key no other probe sends, so a row that reaches its
// keyed layer claims it rather than refuse it as a key another probe used.
func probeAs(t *testing.T, route apiRoute, path, login string) *http.Request {
	t.Helper()
	var body any
	if route.Method != http.MethodGet {
		body = json.RawMessage(routeProbeBody(route))
	}
	request := newDispatchRequest(t, route.Method, path, body, login)
	request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("document-probe-%d", documentProbes.Add(1)))
	return request
}

// documentProbes numbers the probes probeAs sends.
var documentProbes atomic.Int64

// documentCheckFaults walks every route of routes that names a document (namesADocument) through
// the chain serve builds for it, the route's handler replaced by a counter that records the value
// its path names the target by (targetWildcard) and, where that value is a document's id, what the
// handler's own read of the document by that id (loadArtifactRowByID) finds, and names each way the
// chain lets a document of a project its caller does not read through. A route that names a
// document and is not classified (documentPathOf) is a fault, since no check holds it. The owner's
// request is sent first: where it reaches the handler, the owner's, the listed person's and the
// unlisted person's request for the public project's document must each reach it once with its own
// value, and each read of a document by its id must find it. The unlisted person's request for the
// private project's document must reach the handler once with the document's id, and the
// handler's read of it must answer as for an id no document has (isArtifactNotFound), where the
// handler reads the document by that id (readsDocumentByID); on every other route - a path that
// names the document by its issue's or its project's key, and a test hook's live room - the
// request must not reach the handler at all. A route whose probe no request carries to the handler
// (an outer layer refuses it alike for every caller) is left to the answer comparisons. It answers
// the routes it walked, each as "<method> <pattern>".
func (rig *privateDocumentRig) documentCheckFaults(t *testing.T, routes []apiRoute, serve func(apiRoute) http.Handler) (faults, walked []string) {
	t.Helper()
	for _, route := range routes {
		if !namesADocument(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		walked = append(walked, name)
		if documentPathOf(route) == projectPathNone {
			faults = append(faults, name+": names a document and is held to no project (documentPathOf)")
		}
		wildcard := targetWildcard(route)
		ran, seen, read := 0, "", ""
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			ran++
			seen = r.PathValue(wildcard)
			if wildcard == "id" {
				switch _, err := loadArtifactRowByID(r.Context(), rig.database.Pool, seen); {
				case err == nil:
					read = "the document"
				case isArtifactNotFound(err):
					read = "no document"
				default:
					read = err.Error()
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle(name, serve(route))
		send := func(place documentPlace, login string) {
			ran, seen, read = 0, "", ""
			mux.ServeHTTP(httptest.NewRecorder(), probeAs(t, route, place.path(route.Pattern), login))
		}
		if send(rig.private, brokerTestPerson); ran == 0 {
			continue
		}
		readers := []struct {
			who   string
			place documentPlace
			login string
		}{
			{"the private project's owner", rig.private, brokerTestPerson},
			{"the person its access list names", rig.private, listedPerson},
			{"the unlisted person, for the public project's document,", rig.public, unlistedPerson},
		}
		for _, reader := range readers {
			if send(reader.place, reader.login); ran != 1 || seen != reader.place.targetOf(route) || (wildcard == "id" && read != "the document") {
				faults = append(faults, fmt.Sprintf("%s: %s's request ran the handler %d times with %q, whose read by id found %q, want once with its own %q",
					name, reader.who, ran, seen, read, reader.place.targetOf(route)))
			}
		}
		send(rig.private, unlistedPerson)
		switch byID := readsDocumentByID(route, documentPathOf(route)); {
		case byID && (ran != 1 || seen != rig.private.document || read != "no document"):
			faults = append(faults, fmt.Sprintf("%s: the unlisted person's request for the private project's document ran the handler %d times with %q, whose read by id found %q, want once, finding no document",
				name, ran, seen, read))
		case !byID && ran != 0:
			faults = append(faults, fmt.Sprintf("%s: the unlisted person's request for the private project's document ran the handler %d times with %q, want none",
				name, ran, seen))
		}
	}
	return faults, walked
}

// TestEveryRouteThatNamesADocumentHoldsItToItsProject walks every route of the table, test hooks
// in, whose path names a document (namesADocument), through the chain register builds for it
// (routeHandler) with its handler replaced by a counter (documentCheckFaults). A route added under
// /artifacts/{id}, with an artifact {id}, or among an issue's or a project's documents is in the
// walk without any list naming it. The control walks the same routes with the handler mounted bare,
// which hands every request the private document's own value, whose read by id finds the document,
// and must fault on each route.
func TestEveryRouteThatNamesADocumentHoldsItToItsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{testHooks: true})
	table := readOnlyTable()
	faults, walked := rig.documentCheckFaults(t, table, func(route apiRoute) http.Handler { return rig.served.routeHandler(route) })
	for _, fault := range faults {
		t.Error(fault)
	}
	for _, named := range []string{
		"GET /api/v1/artifacts/{id}", "GET /api/v1/artifacts/{id}/text", "GET /api/v2/artifacts/{id}/versions",
		"GET /api/v1/artifacts/{id}/versions/{number}", "GET /api/v1/artifacts/{id}/changes", "GET /api/v1/artifacts/{id}/comments",
		"POST /api/v1/artifacts/{id}/comments", "POST /api/v1/artifacts/{id}/edits", "POST /api/v1/artifacts/{id}/versions",
		"DELETE /api/v1/artifacts/{id}", "POST /api/v2/artifacts/{id}/restores", "GET /api/v1/me/documents/{id}/read",
		"GET /api/v1/issues/{key}/artifacts/{slug}/text", "POST /api/v1/projects/{key}/artifacts", "GET /api/v2/issues/{key}/artifacts",
		"GET /api/v2/me/marks/{kind}/{id}", "PATCH /api/v2/me/marks/{kind}/{id}",
	} {
		if !slices.Contains(walked, named) {
			t.Errorf("the walk did not take %s, which names a document", named)
		}
	}
	t.Logf("walked %d routes that name a document: %s", len(walked), strings.Join(walked, ", "))

	t.Run("control: a chain without the check hands the handler the private document on every route", func(t *testing.T) {
		bare, bareWalked := rig.documentCheckFaults(t, table, func(route apiRoute) http.Handler { return route.Handler })
		hidden := 0
		for _, fault := range bare {
			if strings.Contains(fault, "the unlisted person's request for the private project's document ran the handler 1 times with") {
				hidden++
			}
		}
		if len(bareWalked) != len(walked) || hidden != len(walked) {
			t.Fatalf("the bare walk took %d routes and faulted the unlisted person's request on %d, want all %d", len(bareWalked), hidden, len(walked))
		}
	})
}

// hiddenDocumentStatements is the statements a server sends on the context of a request the
// document check marked with a document its caller does not read (hidesDocument), installed on
// every connection of the server (testServerOptions.tracer): each statement sent on such a context,
// and those of them whose text or any argument names the marked document, by its id in any
// spelling or by its address (ref_key).
type hiddenDocumentStatements struct {
	mu      sync.Mutex
	address string
	sent    []string
	naming  []string
}

// heard records sql and its arguments where ctx carries the document check's mark.
func (trace *hiddenDocumentStatements) heard(ctx context.Context, sql string, args []any) {
	marked, ok := ctx.Value(hiddenDocumentKey{}).(string)
	if !ok {
		return
	}
	id := strings.ReplaceAll(marked, "-", "")
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.sent = append(trace.sent, sql)
	for _, text := range append([]string{sql}, statementArgumentTexts(args)...) {
		if strings.Contains(strings.ReplaceAll(strings.ToLower(text), "-", ""), id) || (trace.address != "" && strings.Contains(text, trace.address)) {
			trace.naming = append(trace.naming, fmt.Sprintf("%s with %v", strings.Join(strings.Fields(sql), " "), args))
			return
		}
	}
}

// take answers the statements heard since the last take, and those of them that name the marked
// document, and forgets them.
func (trace *hiddenDocumentStatements) take() (sent, naming []string) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	sent, naming = trace.sent, trace.naming
	trace.sent, trace.naming = nil, nil
	return sent, naming
}

func (trace *hiddenDocumentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.heard(ctx, data.SQL, data.Args)
	return ctx
}

func (*hiddenDocumentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*hiddenDocumentStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (trace *hiddenDocumentStatements) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace.heard(ctx, data.SQL, data.Args)
}

func (*hiddenDocumentStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// statementArgumentTexts is each of a statement's arguments as text: a value a driver encodes
// (driver.Valuer) as the value it encodes, a 16-byte array as its hex, and anything else as fmt
// prints the value it points to.
func statementArgumentTexts(args []any) []string {
	texts := make([]string, 0, len(args))
	for _, arg := range args {
		if valuer, ok := arg.(driver.Valuer); ok {
			if value, err := valuer.Value(); err == nil {
				arg = value
			}
		}
		value := reflect.ValueOf(arg)
		for value.IsValid() && value.Kind() == reflect.Pointer && !value.IsNil() {
			value = value.Elem()
		}
		if !value.IsValid() {
			texts = append(texts, "")
			continue
		}
		if bytes, ok := value.Interface().([16]byte); ok {
			texts = append(texts, hex.EncodeToString(bytes[:]))
			continue
		}
		texts = append(texts, fmt.Sprint(value.Interface()))
	}
	return texts
}

// TestAHiddenDocumentsHandlerReadsNothingOfIt: each route whose path names a document by its id
// (targetWildcard), test hooks out, sent the private project's document by every credential that
// does not read the project (deniedCallers, credentialCallers), with the credential's own body (no
// body for most), the route's probe body, a malformed one and the body it takes (validBodies),
// reaches its handler marked (markDocumentHidden), and no statement sent on that request's context
// names the document, by its id in any spelling or by its address (hiddenDocumentStatements): every
// read of the document the handler makes goes through the read by id that answers the marked id as
// missing (loadArtifactRowByID). The removal and the restore send no statement at all on it: no
// lock, no write, no event and no read. The controls: a handler that reads the document's row by
// its id past that read is heard naming it on the same chain, and the same read for the owner,
// whose request carries no mark, is not heard.
func TestAHiddenDocumentsHandlerReadsNothingOfIt(t *testing.T) {
	t.Parallel()
	trace := &hiddenDocumentStatements{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: trace})
	var address string
	if err := rig.database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1`, rig.private.document).Scan(&address); err != nil {
		t.Fatalf("read the private document's address: %v", err)
	}
	trace.mu.Lock()
	trace.address = address
	trace.mu.Unlock()
	silent := map[string]bool{
		"DELETE /api/v1/artifacts/{id}": true, "DELETE /api/v2/artifacts/{id}": true,
		"POST /api/v1/artifacts/{id}/restores": true, "POST /api/v2/artifacts/{id}/restores": true,
	}
	callers := append(rig.deniedCallers(t), rig.credentialCallers(t)...)
	routes, requests, heard := 0, 0, 0
	for _, route := range (&server{}).routes() {
		if !namesADocument(route) || targetWildcard(route) != "id" {
			continue
		}
		routes++
		name := route.Method + " " + route.Pattern
		for index, caller := range callers {
			bodies := []string{""}
			if route.Method != http.MethodGet {
				bodies = append(bodies, string(routeProbeBody(route)), "{")
				if taken, ok := validBodies[name]; ok {
					bodies = append(bodies, taken)
				}
			}
			for written, body := range bodies {
				key := ""
				if !caller.anonymous && keyedMethod(route) {
					key = fmt.Sprintf("hidden-statements-%d-%d-%d", routes, index, written)
				}
				trace.take()
				answer := rig.answer(caller, route.Method, rig.private.path(route.Pattern), body, key)
				sent, naming := trace.take()
				requests++
				heard += len(sent)
				if len(naming) > 0 {
					t.Errorf("%s with %q, %s (%d): the request of the private project's document sent statements naming it: %s",
						name, body, caller.name, answer.Code, strings.Join(naming, "; "))
				}
				if silent[name] && len(sent) > 0 {
					t.Errorf("%s with %q, %s (%d): the request of the private project's document sent %s; want no statement",
						name, body, caller.name, answer.Code, strings.Join(sent, "; "))
				}
			}
		}
	}
	if routes == 0 || requests == 0 {
		t.Fatalf("walked %d routes and sent %d requests, want every route whose path names a document by its id", routes, requests)
	}
	t.Logf("sent %d requests of %d routes that name a document by its id; %d statements went out on their marked contexts, none naming the document", requests, routes, heard)

	t.Run("control: a read of the document past the read by id is heard", func(t *testing.T) {
		route := tableRoute(t, "POST /api/v2/artifacts/{id}/restores")
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			var address string
			if err := rig.database.Pool.QueryRow(r.Context(), `select ref_key from artifacts where id = $1`, r.PathValue("id")).Scan(&address); err != nil {
				t.Errorf("the control's read of the document: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle(route.Method+" "+route.Pattern, rig.served.routeHandler(route))
		for _, sender := range []struct {
			login string
			heard bool
		}{{unlistedPerson, true}, {brokerTestPerson, false}} {
			trace.take()
			mux.ServeHTTP(httptest.NewRecorder(), probeAs(t, route, rig.private.path(route.Pattern), sender.login))
			if _, naming := trace.take(); (len(naming) > 0) != sender.heard {
				t.Errorf("%s's read of the document's row: heard %d statements naming it, want heard %v", sender.login, len(naming), sender.heard)
			}
		}
	})
}

// documentCaller is one of the credentials a request for a document carries: a person's sign-in at
// a browser, that person's personal token, an agent's credential, or none at all.
type documentCaller struct {
	name string
	// present names the caller on a request, as that credential is presented.
	present func(*http.Request)
	// anonymous is the caller that presents no credential, whom every target, hidden, public or
	// missing, must answer alike.
	anonymous bool
	// body is the body a write of this credential carries where the request names none of its
	// own: the writer it names, or nothing.
	body string
	// session is the session the request's session parameter names, where it is not empty.
	session string
	// refuses is the refusal each route it names ("<method> <pattern>") answers this credential
	// before the route reads any document, whatever document its path names.
	refuses map[string]apicode.Code
}

// deniedCallers are the credentials of the person the private project's access list does not name
// - their browser and their personal token, which lists no project at all - and a request that
// carries no credential.
func (rig *privateDocumentRig) deniedCallers(t *testing.T) []documentCaller {
	t.Helper()
	token := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	return []documentCaller{
		{name: "at a browser", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", unlistedPerson) }},
		{name: "by a personal token", present: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }},
		{name: "with no credential", present: func(*http.Request) {}, anonymous: true},
	}
}

// credentialCallers are the agent credentials that do not read the private project, each as its
// write is sent: an agent's broker token that names another project; the deployment's shared
// session token, its body naming a session as the writer and naming no writer at all; and the
// unlisted person's person-scoped broker token, its session parameter naming a session other than
// the one it proved, and its body's actor naming one. Each but the first reaches the removal's or
// the restore's handler and is refused there before the handler reads a document (refuses): a
// credential without the person scope by the removal's scope gate, 403 OAUTH_SCOPE_REQUIRED; the
// shared token naming no writer by the restore's read of its writer (correctionActor), 400
// ACTOR_KIND; and the person-scoped token by the removal's read of its person (actingPerson) and
// the restore's read of its writer, 403 ACTOR_SESSION_MISMATCH.
func (rig *privateDocumentRig) credentialCallers(t *testing.T) []documentCaller {
	t.Helper()
	const personScoped = "the unlisted person's person-scoped token"
	held := personScopedTokenAnswer(rig.caller.jkt)
	held.Person = unlistedPerson
	rig.broker.Says(personScoped, held)
	broker := func(token string) func(*http.Request) {
		return func(r *http.Request) {
			signed := rig.caller.caller.Signed(t, r.Method, testServerURL+r.URL.RequestURI(), token)
			r.RemoteAddr = brokerTestAddress
			r.Header.Set("Authorization", signed.Header.Get("Authorization"))
			r.Header.Set("DPoP", signed.Header.Get("DPoP"))
		}
	}
	shared := func(r *http.Request) { r.Header.Set("Authorization", "Bearer agent-token") }
	refusing := func(code apicode.Code, routes ...string) map[string]apicode.Code {
		refuses := map[string]apicode.Code{}
		for _, route := range routes {
			refuses[route] = code
		}
		return refuses
	}
	removals := []string{"DELETE /api/v1/artifacts/{id}", "DELETE /api/v2/artifacts/{id}"}
	restores := []string{"POST /api/v1/artifacts/{id}/restores", "POST /api/v2/artifacts/{id}/restores"}
	namingNoWriter := refusing(apicode.ActorKind, restores...)
	maps.Copy(namingNoWriter, refusing(apicode.OAuthScopeRequired, removals...))
	const anotherSession = "a-session-the-token-did-not-prove"
	return []documentCaller{
		{name: "by an agent's broker token that names another project", present: broker(scopedToken), refuses: refusing(apicode.OAuthScopeRequired, removals...)},
		{name: "by the deployment's shared session token naming its session", present: shared,
			body: `{"actor":{"kind":"session","id":"abcdef0123456789"}}`, refuses: refusing(apicode.OAuthScopeRequired, removals...)},
		{name: "by the deployment's shared session token naming no writer", present: shared, refuses: namingNoWriter},
		{name: "by the person-scoped broker token, its session parameter naming another session", present: broker(personScoped),
			session: anotherSession, refuses: refusing(apicode.ActorSessionMismatch, removals...)},
		{name: "by the person-scoped broker token, its actor naming another session", present: broker(personScoped),
			body: `{"actor":{"kind":"session","id":"` + anotherSession + `"}}`, refuses: refusing(apicode.ActorSessionMismatch, restores...)},
	}
}

// answer is caller's request of method at target with body, or with the body the caller's write
// carries where body is empty, its session parameter added where the caller names one, sent
// through the whole server, under key as its Idempotency-Key where key is not empty.
func (rig *privateDocumentRig) answer(caller documentCaller, method, target, body, key string) *httptest.ResponseRecorder {
	if body == "" && method != http.MethodGet {
		body = caller.body
	}
	if caller.session != "" {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		target += separator + "session=" + url.QueryEscape(caller.session)
	}
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	caller.present(request)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// hiddenAnswerFault compares hidden, the answer for a document of a private project, with missing,
// the answer for one that does not exist under the same input, and with notFound, the route's
// refusal of a target that does not exist, read from a request the route takes. It names the fault
// where hidden is neither, and answers which of the two it was. hidden must be missing in status,
// body and every header (answerDifferences, asMissing reading missing's targets as hidden's). A
// path that names the document by its id (byID) holds no residual: its handler reads the hidden
// document as a missing one, so every refusal it makes before that read is the missing one's too.
// A path that names it by its issue's or its project's key keeps the existence-only residual, which
// row security closes: where missing is itself a refusal of the input - its status or its body is
// not notFound's - the route refuses a missing target for its input before it reads the target and
// refuses the hidden
// one for its project. hidden may then carry notFound's status and body (asNotFound reading
// notFound's targets as hidden's), and must still carry every header missing carries: those
// headers are the same request's, at the same path, under the same Idempotency-Key once asMissing
// reads it, so a header a route names before it reads anything - a Vary - is held there too.
func hiddenAnswerFault(hidden, missing, notFound *httptest.ResponseRecorder, asMissing, asNotFound *strings.Replacer, byID bool) (fault string, residual bool) {
	toMissing := answerDifferences(hidden, missing, asMissing)
	if len(toMissing) == 0 {
		return "", false
	}
	if byID {
		return strings.Join(toMissing, "; "), false
	}
	strip := func(answer *httptest.ResponseRecorder) string {
		return readTimeField.ReplaceAllString(answer.Body.String(), "")
	}
	if missing.Code == notFound.Code && asMissing.Replace(strip(missing)) == asNotFound.Replace(strip(notFound)) {
		return strings.Join(toMissing, "; "), false
	}
	var toNotFound []string
	if hidden.Code != notFound.Code || strip(hidden) != asNotFound.Replace(strip(notFound)) {
		toNotFound = append(toNotFound, fmt.Sprintf("answers %d %s, and a missing one %d %s for a request the route takes",
			hidden.Code, strings.TrimSpace(hidden.Body.String()), notFound.Code, strings.TrimSpace(notFound.Body.String())))
	}
	toNotFound = append(toNotFound, headerDifferences(hidden, missing, asMissing)...)
	if len(toNotFound) == 0 {
		return "", true
	}
	return fmt.Sprintf("%s; and as a missing target refused for its input: %s", strings.Join(toMissing, "; "), strings.Join(toNotFound, "; ")), false
}

// publicAnswerFault names how public, the answer a caller with no credential gets for the public
// project's target, differs from missing, its answer for a target that does not exist, once as
// reads missing's targets as public's: a request with no credential tells nothing of a target.
func publicAnswerFault(public, missing *httptest.ResponseRecorder, as *strings.Replacer) string {
	return strings.Join(answerDifferences(public, missing, as), "; ")
}

// TestAPrivateProjectsDocumentAnswersAsAMissingOne: each GET of the table that names a document,
// test hooks out, answers the unlisted person - at a browser and by their personal token -, a
// request with no credential and each agent credential that does not read the private project
// (credentialCallers) a read of the private project's document as it answers a read of a document,
// an issue or a project that does not exist: the status, every header and the body, once the
// missing target is read as the private one in them (answerDifferences). Each is read plainly and
// with a query value the route refuses or ignores (include_deleted=x), and a route that names a
// version by number with version 0 too. A route whose path names the document by its id answers
// every input exactly as for a missing id, whatever it refuses before it reads the document; one
// that names it by its issue's or its project's key may answer an input a missing target is refused
// for before it is read with that route's refusal of a missing target instead (hiddenAnswerFault),
// a residual row security closes. A request with no credential is answered for the public
// project's document as for a missing one too. A route whose path names the document by its id is
// read with the id in each spelling
// Postgres reads as that id (documentIDSpellings), so no spelling tells a private document from a
// missing one.
func TestAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	callers := append(rig.deniedCallers(t), rig.credentialCallers(t)...)
	compared, residuals := 0, 0
	for _, caller := range callers {
		for _, route := range (&server{}).routes() {
			if route.Method != http.MethodGet || !namesADocument(route) {
				continue
			}
			spellings := documentIDSpellings
			if !strings.Contains(route.Pattern, "{id}") {
				spellings = documentIDSpellings[:1]
			}
			inputs := []struct{ name, number, query string }{{"plainly", "1", ""}, {"with include_deleted=x", "1", "?include_deleted=x"}}
			if strings.Contains(route.Pattern, "{number}") {
				inputs = append(inputs, struct{ name, number, query string }{"at version 0", "0", ""})
			}
			notFound := rig.answer(callers[0], route.Method, missingPlace.path(route.Pattern), "", "")
			for _, spelling := range spellings {
				for _, input := range inputs {
					compared++
					name := route.Method + " " + route.Pattern + " " + input.name + ", the id in " + spelling.name + ", " + caller.name
					private, public, missing := rig.private, rig.public, missingPlace
					private.document, public.document, missing.document = spelling.spell(rig.private.document), spelling.spell(rig.public.document), spelling.spell(missingDocument)
					private.number, public.number, missing.number = input.number, input.number, input.number
					hidden := rig.answer(caller, route.Method, private.path(route.Pattern)+input.query, "", "")
					answer := rig.answer(caller, route.Method, missing.path(route.Pattern)+input.query, "", "")
					fault, residual := hiddenAnswerFault(hidden, answer, notFound, missing.as(private, rig.private, ""), missingPlace.as(private, rig.private, ""),
						targetWildcard(route) == "id")
					if residual {
						residuals++
					}
					if fault != "" {
						t.Errorf("%s: the private project's document %s", name, fault)
					}
					if !caller.anonymous {
						continue
					}
					shown := rig.answer(caller, route.Method, public.path(route.Pattern)+input.query, "", "")
					if fault := publicAnswerFault(shown, answer, missing.as(public, rig.public, "")); fault != "" {
						t.Errorf("%s: the public project's document %s", name, fault)
					}
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no GET route that names a document")
	}
	t.Logf("compared %d GET reads of routes that name a document, %d of them answered as a missing target refused for its input", compared, residuals)
}

// documentIDSpellings are the spellings of one document id a path may carry, each of which Postgres
// reads as that id: the canonical one first, then upper case and a hyphen after every four digits
// (hyphenatedEveryFour), which Go's uuid parser does not read.
var documentIDSpellings = []struct {
	name  string
	spell func(string) string
}{
	{"its canonical spelling", func(id string) string { return id }},
	{"upper case", strings.ToUpper},
	{"a hyphen after every four digits", hyphenatedEveryFour},
}

// TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOne: each write of the table that names a
// document, test hooks out, answers the unlisted person - at a browser and by their personal token
// -, a request with no credential and each agent credential that does not read the private project
// (credentialCallers) a write to the private project's document as the same write to a document, an
// issue or a project that does not exist (answerDifferences), with each of its bodies: the write's
// probe body, a malformed one its handler or its decoder refuses, where the probe body is one the
// handler refuses first a body it takes (validBodies), and the body the credential's own write
// carries where it carries one (documentCaller.body). A route whose path names the
// document by its id answers each body exactly as for a missing id, whatever it refuses before it
// reads the document; one that names it by its issue's or its project's key may answer a body a
// missing target is refused for before it is read with that route's refusal of a missing target
// instead (hiddenAnswerFault), a residual row security closes. A request with no credential is
// answered for the public project's document as for a missing one too; it is sent with no
// Idempotency-Key, which the keyed layer would refuse before anything else for want of a caller.
// Every other write is sent with an
// Idempotency-Key, and the hidden write is sent again under its key: the keyed layer stores the
// refusal, so the replay is the same answer. A route whose path names the document by its id is
// written with the id in each of documentIDSpellings.
func TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	callers := append(rig.deniedCallers(t), rig.credentialCallers(t)...)
	compared, residuals := 0, 0
	for sent, caller := range callers {
		for index, route := range (&server{}).routes() {
			if route.Method == http.MethodGet || !namesADocument(route) {
				continue
			}
			name := route.Method + " " + route.Pattern
			bodies := []string{string(routeProbeBody(route)), "{"}
			taken, hasTaken := validBodies[name]
			if hasTaken {
				bodies = append(bodies, taken)
			}
			if caller.body != "" {
				bodies = append(bodies, caller.body)
			}
			spellings := documentIDSpellings
			if !strings.Contains(route.Pattern, "{id}") {
				spellings = documentIDSpellings[:1]
			}
			// The route's refusal of a target that does not exist is read at the browser, whose
			// request reaches the handler's read of the target on every route; a personal token
			// is refused ACTOR_KIND first on the /api/v1 writes that name an actor.
			notFoundKey := fmt.Sprintf("not-found-%d-%d", sent, index)
			notFound := rig.answer(callers[0], route.Method, missingPlace.path(route.Pattern), cmp.Or(taken, string(routeProbeBody(route))), notFoundKey)
			for written, body := range bodies {
				for spelled, spelling := range spellings {
					compared++
					private, public, missing := rig.private, rig.public, missingPlace
					private.document, public.document, missing.document = spelling.spell(rig.private.document), spelling.spell(rig.public.document), spelling.spell(missingDocument)
					hiddenKey, missingKey := "", ""
					if !caller.anonymous {
						hiddenKey = fmt.Sprintf("hidden-write-%d-%d-%d-%d", sent, index, written, spelled)
						missingKey = fmt.Sprintf("missing-write-%d-%d-%d-%d", sent, index, written, spelled)
					}
					hidden := rig.answer(caller, route.Method, private.path(route.Pattern), body, hiddenKey)
					answer := rig.answer(caller, route.Method, missing.path(route.Pattern), body, missingKey)
					keys := ""
					if !caller.anonymous {
						keys = missingKey + "=" + hiddenKey
					}
					fault, residual := hiddenAnswerFault(hidden, answer, notFound, missing.as(private, rig.private, keys),
						missingPlace.as(private, rig.private, notFoundKey+"="+hiddenKey), targetWildcard(route) == "id")
					if residual {
						residuals++
					}
					if fault != "" {
						t.Errorf("%s with %s, the id in %s, %s: the private project's document %s", name, body, spelling.name, caller.name, fault)
					}
					if caller.anonymous {
						shown := rig.answer(caller, route.Method, public.path(route.Pattern), body, "")
						if fault := publicAnswerFault(shown, answer, missing.as(public, rig.public, "")); fault != "" {
							t.Errorf("%s with %s, the id in %s, %s: the public project's document %s", name, body, spelling.name, caller.name, fault)
						}
						continue
					}
					if replay := rig.answer(caller, route.Method, private.path(route.Pattern), body, hiddenKey); replay.Code != hidden.Code ||
						replay.Body.String() != hidden.Body.String() {
						t.Errorf("%s with %s, the id in %s, %s: the hidden write's replay under its key answers %d %s, want its first answer %d %s",
							name, body, spelling.name, caller.name, replay.Code, strings.TrimSpace(replay.Body.String()), hidden.Code,
							strings.TrimSpace(hidden.Body.String()))
					}
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no write that names a document")
	}
	t.Logf("compared %d writes that name a document, %d of them answered as a missing target refused for its body", compared, residuals)
}

// validBodies is a body each of these writes takes, where its probe body (routeProbeBody) is one
// its handler refuses before it reads the document, so a test that sends it reaches the handler's
// read of the document.
var validBodies = map[string]string{
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":           `{"text_sha256":"0000"}`,
	"POST /api/v1/artifacts/{id}/versions":                         `{"summary":"A named version"}`,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": `{"prevented_by":[],"dry_run":true}`,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":          `{"summary":"A named version"}`,
	"PUT /api/v1/me/documents/{id}/read":                           `{"version":1}`,
	"POST /api/v1/projects/{key}/artifacts":                        `{"name":"notes.md","content":"# Notes\n"}`,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":        `{"summary":"A named version"}`,
}

// answerDifferences names each way hidden, the answer for a document of a private project, differs
// from missing, the answer for one that does not exist, once private reads the missing targets as
// the private ones: the status, the body and every header (headerDifferences). The time a read was
// made at (as_of) differs between any two reads, so the body is compared without it. None is one
// answer.
func answerDifferences(hidden, missing *httptest.ResponseRecorder, private *strings.Replacer) []string {
	var differences []string
	hiddenBody, missingBody := readTimeField.ReplaceAllString(hidden.Body.String(), ""), readTimeField.ReplaceAllString(missing.Body.String(), "")
	if hidden.Code != missing.Code || hiddenBody != private.Replace(missingBody) {
		differences = append(differences, fmt.Sprintf("answers %d %s, and a missing one %d %s, want one answer",
			hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String())))
	}
	return append(differences, headerDifferences(hidden, missing, private)...)
}

// headerDifferences names each header whose values differ between hidden and missing, once private
// reads missing's targets as hidden's. The ETag is compared where the two bodies are the same bytes,
// since it is a hash of the body.
func headerDifferences(hidden, missing *httptest.ResponseRecorder, private *strings.Replacer) []string {
	var differences []string
	sameBody := hidden.Body.String() == missing.Body.String()
	keys := map[string]bool{}
	for key := range hidden.Header() {
		keys[key] = true
	}
	for key := range missing.Header() {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if key == "Etag" && !sameBody {
			continue
		}
		got, want := strings.Join(hidden.Header().Values(key), ", "), private.Replace(strings.Join(missing.Header().Values(key), ", "))
		if got != want {
			differences = append(differences, fmt.Sprintf("answers the header %s %q, and a missing one %q, want one answer", key, got, want))
		}
	}
	return differences
}

// readTimeField is the time a read was made at, as a list of asks answers it.
var readTimeField = regexp.MustCompile(`"as_of":"[^"]*"`)

// graphDocumentReads are the reads of the reference graph whose query names a document: by its
// address ({document}), a block of it ({block}), the address of an issue's spec ({spec}), its id
// ({id}), or a comment on it ({comment}), whose text belongs to it.
var graphDocumentReads = []string{
	"/api/v1/references?to={document}",
	"/api/v1/references?from={document}",
	"/api/v1/references?to={block}",
	"/api/v1/references?from={spec}",
	"/api/v2/references?to={document}",
	"/api/v2/references?from={block}",
	"/api/v1/reference-targets?ref={document}&ref={block}&ref={spec}",
	"/api/v2/reference-targets?ref={document}&ref={block}",
	"/api/v1/block-links?from={document}&to={spec}",
	"/api/v2/block-links?from={spec}&to={document}",
	"/api/v1/references/questions?kind=artifact&id={id}",
	"/api/v1/references/questions?kind=comment&id={comment}",
	"/api/v2/asks?source=artifact:{id}",
	"/api/v2/asks?source=comment:{comment}",
}

// TestAGraphReadOfAPrivateProjectsDocumentAnswersAsAMissingOne: each read of the reference graph
// whose query names a document (graphDocumentReads) answers the unlisted person, at a browser and
// by a personal token, a private project's document exactly as it answers a document that does not
// exist (answerDifferences). The owner and the listed person read the private project's document,
// and the unlisted person reads the public project's, each with an answer that is not a missing
// document's.
func TestAGraphReadOfAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	commentOn := func(place documentPlace) string {
		t.Helper()
		written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+place.document+"/comments",
			map[string]any{"body": "A note on the handbook of " + place.project + "."}, brokerTestPerson)
		requireTaken(t, "comment on "+place.project+"'s handbook", written, http.StatusCreated)
		return decodeBody[model.Comment](t, written).ID
	}
	comments := map[string]string{rig.private.project: commentOn(rig.private), rig.public.project: commentOn(rig.public),
		missingPlace.project: missingComment}
	target := func(place documentPlace, pattern string) string {
		return strings.NewReplacer(
			"{document}", url.QueryEscape(place.address()),
			"{block}", url.QueryEscape(place.address()+"#b-"+handbookQuestion),
			"{spec}", url.QueryEscape("dispatch://"+place.issue+"/spec"),
			"{id}", place.document,
			"{comment}", comments[place.project],
		).Replace(pattern)
	}
	for _, pattern := range graphDocumentReads {
		for _, caller := range rig.deniedCallers(t) {
			hidden := rig.answer(caller, http.MethodGet, target(rig.private, pattern), "", "")
			missing := rig.answer(caller, http.MethodGet, target(missingPlace, pattern), "", "")
			for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(comments[rig.private.project])) {
				t.Errorf("GET %s, %s: the private project's document %s", pattern, caller.name, difference)
			}
		}
		missing := dispatchRequest(t, rig.handler, http.MethodGet, target(missingPlace, pattern), nil, unlistedPerson)
		missingBody := readTimeField.ReplaceAllString(missing.Body.String(), "")
		for _, reader := range []struct {
			who   string
			place documentPlace
			login string
		}{
			{"the private project's owner", rig.private, brokerTestPerson},
			{"the person its access list names", rig.private, listedPerson},
			{"the unlisted person, for the public project's document,", rig.public, unlistedPerson},
		} {
			read := dispatchRequest(t, rig.handler, http.MethodGet, target(reader.place, pattern), nil, reader.login)
			if read.Code == missing.Code && readTimeField.ReplaceAllString(read.Body.String(), "") ==
				reader.place.missingAs(comments[reader.place.project]).Replace(missingBody) {
				t.Errorf("GET %s: %s is answered as for a missing document: %d %s", pattern, reader.who, read.Code, strings.TrimSpace(read.Body.String()))
			}
		}
	}
}

// TestAQuestionMapTagAnswersAsAMissingDocumentOnceItsReaderLeavesTheProject: a reader's sealed ETag
// of a document's question map answers 304 while they read the document's project, and once they no
// longer do the same If-None-Match is answered exactly as the read of a document that does not exist
// (answerDifferences), with no 304. The listed person is taken off the private project's list,
// which also moves the project's revision every tag of its documents seals; the unlisted person,
// a full member who reads the public project, is made a restricted member, which moves no revision,
// so the owner's tag of the public project's document still answers 304 after it and the refusal
// is the check of the project's rule alone.
func TestAQuestionMapTagAnswersAsAMissingDocumentOnceItsReaderLeavesTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	questions := func(document, login, tag string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+document, nil, login)
		if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	tagOf := func(place documentPlace, login string) string {
		t.Helper()
		read := questions(place.document, login, "")
		tag := read.Header().Get("ETag")
		if read.Code != http.StatusOK || tag == "" {
			t.Fatalf("%s reads %s's document's question map %d with ETag %q, want 200 and a tag", login, place.project, read.Code, tag)
		}
		if again := questions(place.document, login, tag); again.Code != http.StatusNotModified {
			t.Fatalf("%s's tag of %s's document answers %d, want 304", login, place.project, again.Code)
		}
		return tag
	}
	listedTag, unlistedTag, ownerTag := tagOf(rig.private, listedPerson), tagOf(rig.public, unlistedPerson), tagOf(rig.public, brokerTestPerson)
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "restricted", "")
	if owned := questions(rig.public.document, brokerTestPerson, ownerTag); owned.Code != http.StatusNotModified {
		t.Fatalf("the owner's tag of the public project's document answers %d after the unlisted person is made restricted, want 304", owned.Code)
	}
	for _, reader := range []struct {
		who, login, tag string
		place           documentPlace
	}{
		{"the person taken off the private project's list", listedPerson, listedTag, rig.private},
		{"the person made a restricted member", unlistedPerson, unlistedTag, rig.public},
	} {
		hidden, missing := questions(reader.place.document, reader.login, reader.tag), questions(missingDocument, reader.login, reader.tag)
		for _, difference := range answerDifferences(hidden, missing, reader.place.missingAs(missingComment)) {
			t.Errorf("%s's tag of %s's document's question map: %s", reader.who, reader.place.project, difference)
		}
	}
}

// TestAMarkOfAPrivateProjectsDocumentAnswersAsAMissingDocument: PATCH /api/v2/me/marks, whose body
// names each mark's target, answers the unlisted person's mark of a private project's document,
// alone or after a mark it may write, exactly as the mark of a document that does not exist, and
// writes no mark of it; the owner and the listed person mark it.
func TestAMarkOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	marks := func(documents ...string) map[string]any {
		items := []map[string]any{}
		for _, document := range documents {
			items = append(items, map[string]any{"kind": "document", "id": document, "read_version": 1})
		}
		return map[string]any{"items": items}
	}
	for _, order := range []struct {
		name            string
		hidden, missing map[string]any
	}{
		{"alone", marks(rig.private.document), marks(missingDocument)},
		{"after the public project's document", marks(rig.public.document, rig.private.document), marks(rig.public.document, missingDocument)},
		{"in upper case", marks(strings.ToUpper(rig.private.document)), marks(strings.ToUpper(missingDocument))},
		{"with a hyphen after every four digits", marks(hyphenatedEveryFour(rig.private.document)), marks(hyphenatedEveryFour(missingDocument))},
	} {
		hidden := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", order.hidden, unlistedPerson)
		missing := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", order.missing, unlistedPerson)
		for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(missingComment)) {
			t.Errorf("PATCH /api/v2/me/marks naming the private project's document %s: %s", order.name, difference)
		}
	}
	if written := countRows(t, rig.database, `select count(*) from user_document_reads where artifact_id = $1::uuid`, rig.private.document); written != 0 {
		t.Errorf("the refused marks wrote %d read marks of the private project's document, want none", written)
	}
	for _, login := range []string{brokerTestPerson, listedPerson} {
		marked := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", marks(rig.private.document), login)
		requireTaken(t, login+" marks the private project's document", marked, http.StatusOK)
	}
}

// TestADefineOfAPrivateProjectsDocumentAnswersAsAMissingDocument: a Define of words in a document,
// named by its id, answers the unlisted person a private project's document exactly as a document
// that does not exist, before any model call, at both versions; the owner's Define of it is not
// refused as one.
func TestADefineOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t)
	rig := newPrivateDocumentRig(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	define := func(path, document, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"document": document, "words": []string{"handbook"}}, login)
	}
	for _, path := range []string{"/api/v1/definitions", "/api/v2/definitions"} {
		before := len(stand.Requests())
		hidden, missing := define(path, rig.private.document, unlistedPerson), define(path, missingDocument, unlistedPerson)
		for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(missingComment)) {
			t.Errorf("POST %s of the private project's document: %s", path, difference)
		}
		if asked := len(stand.Requests()) - before; asked != 0 {
			t.Errorf("POST %s of the private project's document asked the model %d times, want none", path, asked)
		}
		if owned := define(path, rig.private.document, brokerTestPerson); owned.Code == missing.Code && owned.Body.String() == rig.private.missingAs(missingComment).Replace(missing.Body.String()) {
			t.Errorf("POST %s: the owner's Define of the private project's document is answered as for a missing one: %d %s", path, owned.Code, owned.Body.String())
		}
	}
}

// TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument: a block written as the
// prefix of a block id (8 hex digits and more, which the prefix layer looks up among the document's
// blocks) on a private project's document answers the unlisted person exactly as the same block
// prefix on a document that does not exist (answerDifferences), at each block read and at the
// block's keep, sent with no body and with one, and with the document's id in each spelling
// Postgres reads as that id, so the prefix layer's lookup of the document's blocks tells that
// person nothing of the document. A body the keep refuses before it reads the document, no body at
// all, is refused for the hidden document exactly as for the missing one: the keep's handler reads
// the hidden document as a missing one.
func TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	const blockPrefix = "0123abcd"
	for _, spelling := range documentIDSpellings {
		private, missing := rig.private, missingPlace
		private.document, missing.document = spelling.spell(rig.private.document), spelling.spell(missingDocument)
		as := strings.NewReplacer(missing.document, private.document, missingDocument, rig.private.document)
		for _, request := range []struct {
			method, pattern string
			body            any
		}{
			{http.MethodGet, "/api/v1/artifacts/{id}/blocks/" + blockPrefix, nil},
			{http.MethodGet, "/api/v2/artifacts/{id}/blocks/" + blockPrefix, nil},
			{http.MethodPost, "/api/v1/artifacts/{id}/blocks/" + blockPrefix + "/keep", nil},
			{http.MethodPost, "/api/v1/artifacts/{id}/blocks/" + blockPrefix + "/keep", map[string]string{"text_sha256": "0000"}},
		} {
			hidden := dispatchRequest(t, rig.handler, request.method, private.path(request.pattern), request.body, unlistedPerson)
			answer := dispatchRequest(t, rig.handler, request.method, missing.path(request.pattern), request.body, unlistedPerson)
			if differences := answerDifferences(hidden, answer, as); len(differences) > 0 {
				t.Errorf("%s %s with %v, the id in %s: the private project's document %s", request.method, request.pattern, request.body, spelling.name,
					strings.Join(differences, "; "))
			}
		}
	}
}

// TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt: a document read by id,
// its text and the v2 read with its text, and the read of the project's documents, answer each
// credential as access.Resolve decides for its project. A broker token of the owner that lists the
// private project reads it, one that lists only another project is answered 404 as for a document
// that does not exist, and a personal token, of the owner or of the listed person, lists no project
// and so reads no private project's document: a token is held to what its own credential reads,
// never to what the person holding it reads at a browser. Every one of them reads the public
// project's document, as the person it acts for does.
func TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	listedToken := mintPersonalToken(t, rig.handler, listedPerson, "listed", nil).Token
	type credential struct {
		name string
		send func(path string) *httptest.ResponseRecorder
		// readsPrivate is whether access.Resolve lets it read the private project.
		readsPrivate bool
	}
	credentials := []credential{
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodGet, path, nil)
		}, true},
		{"a broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, ownerToken)
		}, false},
		{"the listed person's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, listedToken)
		}, false},
	}
	for _, pattern := range []string{"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/text", "/api/v2/artifacts/{id}?include=text",
		"/api/v1/projects/{key}/artifacts/{slug}/text", "/api/v2/projects/{key}/artifacts"} {
		for _, credential := range credentials {
			if public := credential.send(rig.public.path(pattern)); public.Code != http.StatusOK {
				t.Errorf("%s: %s reads the public project's document %d %s, want 200", pattern, credential.name, public.Code, public.Body.String())
			}
			private := credential.send(rig.private.path(pattern))
			switch {
			case credential.readsPrivate && private.Code != http.StatusOK:
				t.Errorf("%s: %s reads the private project's document %d %s, want 200", pattern, credential.name, private.Code, private.Body.String())
			case !credential.readsPrivate:
				missing := credential.send(missingPlace.path(pattern))
				want := strings.NewReplacer(missingDocument, rig.private.document, missingProject, rig.private.project).Replace(missing.Body.String())
				if private.Code != http.StatusNotFound || private.Code != missing.Code || private.Body.String() != want {
					t.Errorf("%s: %s reads the private project's document %d %s, and a missing one %d %s, want one 404",
						pattern, credential.name, private.Code, private.Body.String(), missing.Code, missing.Body.String())
				}
			}
		}
	}
}
