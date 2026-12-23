// private_project_document_reads_trace_test.go holds the handler of a route that names a private
// project's document by its id to reading nothing of the document for a caller who does not read
// the project: each statement the server sends on the context of a request the document check
// marked is traced, and none names the document; and a hidden document whose id the mark cannot
// read never reaches the handler at all. The rig, the callers and the route helpers are
// private_project_documents_test.go's.
package api

import (
	"context"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

// hiddenDocumentStatements is the statements a server sends on the context of a request the
// document check marked with a document its caller does not read (hidesID), installed on every
// connection of the server (testServerOptions.tracer): each statement sent on such a context, and
// those of them whose text or any argument names the marked document, by its id in any spelling or
// by its address (ref_key).
type hiddenDocumentStatements struct {
	mu      sync.Mutex
	address string
	sent    []string
	naming  []string
}

// markedIDs is every id ctx carries the hidden mark of (markHidden), none where it carries none.
func markedIDs(ctx context.Context) []string {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return held.ids
}

// heard records sql and its arguments where ctx carries the document check's mark: as naming a
// marked document where its text or an argument names any id ctx marks.
func (trace *hiddenDocumentStatements) heard(ctx context.Context, sql string, args []any) {
	marked := markedIDs(ctx)
	if len(marked) == 0 {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.sent = append(trace.sent, sql)
	for _, text := range append([]string{sql}, statementArgumentTexts(args)...) {
		flat := strings.ReplaceAll(strings.ToLower(text), "-", "")
		names := slices.ContainsFunc(marked, func(id string) bool { return strings.Contains(flat, strings.ReplaceAll(id, "-", "")) })
		if names || (trace.address != "" && strings.Contains(text, trace.address)) {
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

// hiddenStatementFaults walks each route whose path names a document by its id (targetWildcard),
// test hooks out, through the chain serve builds for it, the route's own handler inside it with
// each request it is handed recorded. Each of callers sends the private project's document, its id
// in each of documentIDSpellings, with the caller's own body (no body for most), the route's probe
// body, a malformed one and the body it takes (validBodies), and sends the same request again for a
// document that does not exist. It names each fault: a statement sent on the request's context that
// names the document (hiddenDocumentStatements), or any statement at all on a route silent names; a
// request that reached the handler without the mark of the document alone (markPathIDHidden); a request
// that reached the handler where the same request for the missing document did not, or that did not
// where that one did; and a route no request reached at all, whose walk hears nothing of its
// handler. Each Idempotency-Key starts with walk, so two walks claim none of each other's keys. It
// answers the routes walked, the requests sent and the statements heard on their marked contexts.
func (rig *privateDocumentRig) hiddenStatementFaults(t *testing.T, trace *hiddenDocumentStatements, walk string, callers []documentCaller,
	silent map[string]bool, serve func(apiRoute) http.Handler,
) (faults []string, routes, requests, heard int) {
	t.Helper()
	for _, route := range rig.served.routes() {
		if !namesADocument(route) || targetWildcard(route) != "id" {
			continue
		}
		routes++
		name := route.Method + " " + route.Pattern
		handler, reached, marked := route.handler(), false, []string(nil)
		route.replaceHandler(func(w http.ResponseWriter, r *http.Request) {
			reached = true
			marked = markedIDs(r.Context())
			handler(w, r)
		})
		mux := http.NewServeMux()
		mux.Handle(name, serve(route))
		send := func(caller documentCaller, place documentPlace, body, key string) (*httptest.ResponseRecorder, bool, []string) {
			reached, marked = false, nil
			return rig.answerOn(mux, caller, route.Method, place.path(route.Pattern), body, key), reached, marked
		}
		ran := 0
		for index, caller := range callers {
			bodies := []string{""}
			if route.Method != http.MethodGet {
				bodies = append(bodies, string(routeProbeBody(route)), "{")
				if taken, ok := validBodies[name]; ok {
					bodies = append(bodies, taken)
				}
			}
			for spelled, spelling := range documentIDSpellings {
				private, missing := rig.private, missingPlace
				private.document, missing.document = spelling.spell(rig.private.document), spelling.spell(missingDocument)
				for written, body := range bodies {
					hiddenKey, missingKey := "", ""
					if !caller.anonymous && keyedMethod(route) {
						hiddenKey = fmt.Sprintf("%s-hidden-%d-%d-%d-%d", walk, routes, index, spelled, written)
						missingKey = fmt.Sprintf("%s-missing-%d-%d-%d-%d", walk, routes, index, spelled, written)
					}
					trace.take()
					answer, hiddenReached, hiddenMark := send(caller, private, body, hiddenKey)
					sent, naming := trace.take()
					_, missingReached, _ := send(caller, missing, body, missingKey)
					requests++
					heard += len(sent)
					request := fmt.Sprintf("%s with %q, the id in %s, %s (%d)", name, body, spelling.name, caller.name, answer.Code)
					if len(naming) > 0 {
						faults = append(faults, request+": the request of the private project's document sent statements naming it: "+strings.Join(naming, "; "))
					}
					if silent[name] && len(sent) > 0 {
						faults = append(faults, request+": the request of the private project's document sent "+strings.Join(sent, "; ")+"; want no statement")
					}
					if hiddenReached && !slices.Equal(hiddenMark, []string{rig.private.document}) {
						faults = append(faults, fmt.Sprintf("%s: the request of the private project's document reached its handler marked %q, want marked with the document alone",
							request, hiddenMark))
					}
					if hiddenReached != missingReached {
						faults = append(faults, fmt.Sprintf("%s: the request of the private project's document reached its handler %v, and the same request of a missing document %v, want alike",
							request, hiddenReached, missingReached))
					}
					if hiddenReached {
						ran++
					}
				}
			}
		}
		if ran == 0 && route.Sight != sightPath {
			// A route the sight gate holds on the document's row answers the private document as
			// it answers a missing one before any handler (holdToSight), which hiddenReached !=
			// missingReached above holds; on every other route a request must reach it.
			faults = append(faults, name+": no request of the private project's document reached its handler, so the walk heard nothing of it")
		}
	}
	return faults, routes, requests, heard
}

// TestAHiddenDocumentsHandlerReadsNothingOfIt: each route whose path names a document by its id
// (targetWildcard), test hooks out, sent the private project's document by every credential that
// does not read the project (deniedCallers, credentialCallers), its id in each spelling Postgres
// reads as that id, with each of the walk's bodies (hiddenStatementFaults), reaches its handler,
// marked (markPathIDHidden), exactly where the same request of a document that does not exist
// reaches it, and on each route the sight gate does not hold on the document's row at least one
// request does; and no statement sent on that request's context names the document, by its id in
// any spelling or by its address (hiddenDocumentStatements): every read of the document the handler
// makes goes through the read by id that answers the marked id as missing (loadArtifactRowByID).
// The removal and the restore send no statement at all on it: no lock, no write, no event and no
// read. The controls: a chain that hands no request to the handler fails every route for it; a
// handler that reads the document's row by its id past that read is heard naming it on the same
// chain, and the same read for the owner, whose request carries no mark, is not heard.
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
	faults, routes, requests, heard := rig.hiddenStatementFaults(t, trace, "served", callers, silent, func(route apiRoute) http.Handler {
		return rig.served.routeHandler(route)
	})
	for _, fault := range faults {
		t.Error(fault)
	}
	if routes == 0 || requests == 0 {
		t.Fatalf("walked %d routes and sent %d requests, want every route whose path names a document by its id", routes, requests)
	}
	t.Logf("sent %d requests of %d routes that name a document by its id, each again for a missing document; %d statements went out on their marked contexts, none naming the document",
		requests, routes, heard)

	t.Run("control: a chain that hands no request to the handler fails every route", func(t *testing.T) {
		refused, refusedRoutes, _, _ := rig.hiddenStatementFaults(t, trace, "refused", callers[:1], silent, func(apiRoute) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
		})
		// The fault is written for every route the sight gate does not hold on the document's row
		// (hiddenStatementFaults); the gate answers the others before any handler.
		unreached, gateless := 0, 0
		for _, fault := range refused {
			if strings.HasSuffix(fault, ": no request of the private project's document reached its handler, so the walk heard nothing of it") {
				unreached++
			}
		}
		for _, route := range rig.served.routes() {
			if namesADocument(route) && targetWildcard(route) == "id" && route.Sight != sightPath {
				gateless++
			}
		}
		if refusedRoutes != routes || gateless == 0 || unreached != gateless {
			t.Fatalf("the walk of a chain that reaches no handler took %d routes and faulted %d as reached by no request, want all %d the gate does not hold",
				refusedRoutes, unreached, gateless)
		}
	})

	t.Run("control: a read of the document past the read by id is heard", func(t *testing.T) {
		// A route the sight gate admits every full member to, so the document check behind it
		// hands the unlisted person's request to the handler marked (withinSeenDocument).
		route := tableRoute(t, "GET /api/v1/me/documents/{id}/read")
		route.replaceHandler(func(w http.ResponseWriter, r *http.Request) {
			var address string
			if err := rig.database.Pool.QueryRow(r.Context(), `select ref_key from artifacts where id = $1`, r.PathValue("id")).Scan(&address); err != nil {
				t.Errorf("the control's read of the document: %v", err)
			}
			w.WriteHeader(http.StatusNoContent)
		})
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

// TestAHiddenDocumentWhoseIDPostgresDoesNotReadAnswersAsAMissingOne: on each route whose handler
// reads the document its path names by its id (readsDocumentByID), a request the document check
// hands to the hidden document's answer (hiddenDocumentAnswer) with an {id} Postgres reads as no
// uuid (postgresUUID) does not reach the handler and is answered 404, as that route answers a
// missing document (missingDocumentAnswer). The check fails closed rather than hand the handler a
// mark that names no id (markedByID), whose read by id would then find the document. The
// by-id text read answers 404 ARTIFACT_TEXT_NOT_FOUND in a removed document's words, never the
// ARTIFACT_NOT_FOUND on which a page of the release before deletes its saved edits, and GET
// /api/v1/artifacts/{id} keeps its own ARTIFACT_NOT_FOUND.
func TestAHiddenDocumentWhoseIDPostgresDoesNotReadAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	s := &server{}
	answered := map[string]string{}
	for _, route := range s.routes() {
		of := documentPathOf(route)
		if !readsDocumentByID(route, of) {
			continue
		}
		ran := 0
		hidden := withMountedRoute(route, loneCRWarner{}, s.hiddenDocumentAnswer(route, of, func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}))
		request := httptest.NewRequest(route.Method, "/", nil)
		request.SetPathValue("id", "no-document-id")
		response := httptest.NewRecorder()
		hidden(response, request)
		answered[route.Method+" "+route.Pattern] = strings.TrimSpace(response.Body.String())
		if body := response.Body.String(); ran != 0 || response.Code != http.StatusNotFound {
			t.Errorf("%s %s: an {id} Postgres reads as no uuid ran the handler %d times and answered %d %s, want no run and a 404",
				route.Method, route.Pattern, ran, response.Code, strings.TrimSpace(body))
		}
	}
	for route, want := range map[string]string{
		"GET /api/v1/artifacts/{id}/text": `{"code":"ARTIFACT_TEXT_NOT_FOUND","error":"` + textNotFoundMessage + `"}`,
		"GET /api/v1/artifacts/{id}":      `{"code":"ARTIFACT_NOT_FOUND","error":"artifact not found"}`,
	} {
		if got := answered[route]; got != want {
			t.Errorf("%s: an {id} Postgres reads as no uuid answered %s, want %s", route, got, want)
		}
	}
	if len(answered) == 0 {
		t.Fatal("walked no route whose handler reads a document by its id")
	}
	t.Logf("sent %d routes whose handler reads a document by its id an {id} Postgres reads as no uuid", len(answered))
}
