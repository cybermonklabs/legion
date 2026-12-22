// private_project_document_reads_trace_test.go holds the handler of a route that names a private
// project's document by its id to reading nothing of the document for a caller who does not read
// the project: each statement the server sends on the context of a request the document check
// marked is traced, and none names the document; and a hidden document whose id the mark cannot
// read never reaches the handler at all. It holds a read of such a document's comment by the
// comment's own id to the same: nothing of the document but its project, and nothing of the
// thread's side tables, is sent before its refusal. The rig, the callers and the route helpers are
// private_project_documents_test.go's.
package api

import (
	"context"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// hiddenDocumentStatements is the statements a server sends on the context of a request the
// document check marked with a document its caller does not read (hidesID), or that a test marked
// with one (heardDocumentKey), installed on every connection of the server
// (testServerOptions.tracer): each statement sent on such a context, and those of them whose text
// or any argument names the marked document, by its id in any spelling or by its address (ref_key).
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

// heardDocumentKey is the request-context key of the document a test hears a request's statements
// for where the route's path names no document, so no document check marks the request: the
// check's own mark is one the handler reads (hidesID), and would change what it does.
type heardDocumentKey struct{}

// heard records sql and its arguments where ctx carries the document check's mark or a test's: as
// naming a marked document where its text or an argument names any id ctx marks.
func (trace *hiddenDocumentStatements) heard(ctx context.Context, sql string, args []any) {
	marked := markedIDs(ctx)
	if document, ok := ctx.Value(heardDocumentKey{}).(string); ok {
		marked = slices.Concat(marked, []string{document})
	}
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
		handler, reached, marked := route.Handler, false, []string(nil)
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			reached = true
			marked = markedIDs(r.Context())
			handler(w, r)
		}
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
		if ran == 0 {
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
// reaches it, and on each route at least one request does; and no statement sent on that request's
// context names the document, by its id in any spelling or by its address
// (hiddenDocumentStatements): every read of the document the handler makes goes through the read by
// id that answers the marked id as missing (loadArtifactRowByID). The removal and the restore send
// no statement at all on it: no lock, no write, no event and no read. The controls: a chain that
// hands no request to the handler fails every route for it; a handler that reads the document's row
// by its id past that read is heard naming it on the same chain, and the same read for the owner,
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
		unreached := 0
		for _, fault := range refused {
			if strings.HasSuffix(fault, ": no request of the private project's document reached its handler, so the walk heard nothing of it") {
				unreached++
			}
		}
		if refusedRoutes != routes || unreached != routes {
			t.Fatalf("the walk of a chain that reaches no handler took %d routes and faulted %d as reached by no request, want all %d", refusedRoutes, unreached, routes)
		}
	})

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

// TestAHiddenDocumentsCommentIsRefusedBeforeItsDocumentOrItsThreadsSideTablesAreRead: GET
// /api/v1/comments/{id} of an anchored comment on the private project's document, with a reply,
// sent by every credential that does not read the project (deniedCallers, credentialCallers) in
// three forms - plain, with Dispatch-Trees: 1, and at a cut (as_of) with that header - answers as
// the same form answers a comment id no row holds (answerDifferences), and before that answer
// sends no statement naming the document, by its id in any spelling or by its address, but the read
// of its project the refusal is made of (artifactProject); none of the statements that read the
// thread's side tables (queueCommentSideTables: its comments' mentions and delivery attempts, and
// the blocks its replies answer); none of those the owner's read with the header sends and its
// plain read does not (the display trees' reads); and none of those the owner's read at the cut
// sends and its plain read does not (the cut's reads). Each statement is held in its text at the
// present and as the cut binds it (asof.Bind). Only the comment's row and its replies, read by the
// comment's id, come before the refusal (commentThreadOptions.hold); the side tables, the cut, the
// anchor's block and the display trees come after it. Each read with the header starts with the
// process holding no display tree (pmdoc.ForgetDisplayTreesForTest), so it reads the stored trees.
// The route names no document, so each request is marked with it (heardDocumentKey) for the trace
// to hear. The controls: the owner's read of the same comment, marked the same way, is heard
// reading the side tables, at the present and at the cut; its read with the header is heard
// reading text_trees; and its read at the cut is heard sending a statement its plain read does not.
//
//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), which every test of the process reads.
func TestAHiddenDocumentsCommentIsRefusedBeforeItsDocumentOrItsThreadsSideTablesAreRead(t *testing.T) {
	trace := &hiddenDocumentStatements{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: trace})
	var address string
	if err := rig.database.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1`, rig.private.document).Scan(&address); err != nil {
		t.Fatalf("read the private document's address: %v", err)
	}
	trace.mu.Lock()
	trace.address = address
	trace.mu.Unlock()
	comments := "/api/v1/artifacts/" + rig.private.document + "/comments"
	written := dispatchRequest(t, rig.handler, http.MethodPost, comments, map[string]any{
		"body":   "A note on the handbook.",
		"anchor": map[string]string{"artifact": rig.private.documentSlug, "quote": "The handbook of " + rig.private.project},
	}, brokerTestPerson)
	requireTaken(t, "comment on the private project's handbook", written, http.StatusCreated)
	comment := decodeBody[model.Comment](t, written)
	replied := dispatchRequest(t, rig.handler, http.MethodPost, comments, map[string]any{"body": "Noted.", "reply_to": comment.ID}, brokerTestPerson)
	requireTaken(t, "reply to the comment", replied, http.StatusCreated)

	var sides pgx.Batch
	if _, err := queueCommentSideTables(&sides, model.Actor{}, []model.Comment{comment, decodeBody[model.Comment](t, replied)}); err != nil {
		t.Fatalf("queue the thread's side tables: %v", err)
	}
	sideTables := map[string]bool{}
	for _, queued := range sides.QueuedQueries {
		sideTables[queued.SQL] = true
	}
	if len(sideTables) == 0 {
		t.Fatal("the thread's side tables queued no statement")
	}
	heardContext := context.WithValue(context.Background(), heardDocumentKey{}, rig.private.document)
	trace.take()
	if _, _, err := artifactProject(heardContext, rig.database.Pool, rig.private.document); err != nil {
		t.Fatalf("read the private document's project: %v", err)
	}
	_, projectRead := trace.take()
	if len(projectRead) == 0 {
		t.Fatal("the read of the private document's project was heard naming nothing of it")
	}
	settleServed(t, rig.served)
	cut := databaseCut(t, rig.database)
	// Each read at the cut runs in a read-only transaction the pool opens of its own (store.Pool):
	// its begin and its rollback, which this read sends too, read nothing of the comment's.
	trace.take()
	if err := rig.database.Pool.QueryRow(asof.WithCut(heardContext, cut), `select 1`).Scan(new(int)); err != nil {
		t.Fatalf("read at the cut: %v", err)
	}
	cutTransaction, _ := trace.take()

	// tableRoute's handlers are bound to an empty server; this one must read the rig's.
	var route apiRoute
	for _, served := range rig.served.routes() {
		if served.Method+" "+served.Pattern == "GET /api/v1/comments/{id}" {
			route = served
		}
	}
	if route.Handler == nil {
		t.Fatal("the rig's server mounts no GET /api/v1/comments/{id}")
	}
	handler := route.Handler
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(context.WithValue(r.Context(), heardDocumentKey{}, rig.private.document)))
	}
	mux := http.NewServeMux()
	mux.Handle(route.Method+" "+route.Pattern, rig.served.routeHandler(route))
	type readForm struct {
		name         string
		trees, atCut bool
	}
	plain := readForm{name: "plain"}
	withTrees := readForm{name: "with " + displayTreesHeader + ": 1", trees: true}
	atCut := readForm{name: "at the cut", atCut: true}
	read := func(caller documentCaller, form readForm, id string) (answer *httptest.ResponseRecorder, sent, naming []string) {
		target := "/api/v1/comments/" + id
		if form.atCut {
			target = withAsOf(t, target, cut)
		}
		if form.trees {
			present := caller.present
			caller.present = func(r *http.Request) {
				present(r)
				r.Header.Set(displayTreesHeader, "1")
			}
			pmdoc.ForgetDisplayTreesForTest()
		}
		trace.take()
		answer = rig.answerOn(mux, caller, http.MethodGet, target, "", "")
		// A read stores the display trees it built once it has answered, on its own context
		// (storeTreesDetached), so the store is the read's statement too.
		awaitBackgroundWrites(t, rig.served)
		sent, naming = trace.take()
		return answer, sent, naming
	}
	owner := documentCaller{name: "the owner at a browser", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}
	ownerRead := func(form readForm) []string {
		answer, sent, _ := read(owner, form, comment.ID)
		if answer.Code != http.StatusOK {
			t.Fatalf("the owner's read of the comment %s: status=%d body=%s", form.name, answer.Code, answer.Body.String())
		}
		return sent
	}
	ownerPlain, ownerTrees, ownerAtCut := ownerRead(plain), ownerRead(withTrees), ownerRead(atCut)

	compact := func(statement string) string { return strings.Join(strings.Fields(statement), " ") }
	// boundToTheCut is statement as a read at the cut sends it (asof.Bind), and "" for one the cut
	// does not bind, which no read at the cut sends.
	boundToTheCut := func(statement string) string {
		bound, err := asof.Bind(statement, cut)
		if err != nil {
			return ""
		}
		return bound
	}
	// beyond is each statement of sent that none of others holds.
	beyond := func(sent []string, others ...[]string) []string {
		held := map[string]bool{}
		for _, statement := range slices.Concat(others...) {
			held[statement] = true
		}
		left := map[string]bool{}
		for _, statement := range sent {
			if !held[statement] {
				left[statement] = true
			}
		}
		return slices.Sorted(maps.Keys(left))
	}
	treeReads := beyond(ownerTrees, ownerPlain)
	textTrees := slices.IndexFunc(treeReads, func(statement string) bool { return strings.Contains(statement, "text_trees") })
	if textTrees < 0 {
		t.Fatalf("the owner's read of the comment %s sent %d statements its plain read does not, none of them a read of text_trees", withTrees.name, len(treeReads))
	}
	plainAtCut := make([]string, 0, len(ownerPlain))
	for _, statement := range ownerPlain {
		plainAtCut = append(plainAtCut, boundToTheCut(statement))
	}
	cutReads := beyond(ownerAtCut, ownerPlain, plainAtCut, cutTransaction)
	if len(cutReads) == 0 {
		t.Fatalf("the owner's read of the comment %s sent no statement its plain read does not", atCut.name)
	}
	t.Logf("the owner's read %s sent %d statements its plain read does not, among them %s; its read %s sent %d",
		withTrees.name, len(treeReads), compact(treeReads[textTrees]), atCut.name, len(cutReads))
	// late names each statement that comes after the hold, in its text at the present and as the
	// cut binds it, as a failure names it.
	late := map[string]string{}
	boundSideTables := map[string]bool{}
	for _, statement := range slices.Concat(slices.Collect(maps.Keys(sideTables)), treeReads) {
		late[statement] = compact(statement)
		if bound := boundToTheCut(statement); bound != "" && bound != statement {
			late[bound] = compact(statement) + " (bound to the cut)"
		}
		if sideTables[statement] {
			boundSideTables[boundToTheCut(statement)] = true
		}
	}
	for _, statement := range cutReads {
		late[statement] = compact(statement)
	}

	heard := 0
	forms := []readForm{plain, withTrees, {name: atCut.name + " " + withTrees.name, trees: true, atCut: true}}
	for _, caller := range append(rig.deniedCallers(t), rig.credentialCallers(t)...) {
		for _, form := range forms {
			hidden, sent, naming := read(caller, form, comment.ID)
			missing, _, _ := read(caller, form, missingComment)
			heard += len(sent)
			request := "GET /api/v1/comments/{id} of the private project's document's comment " + form.name + ", " + caller.name
			for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(comment.ID)) {
				t.Errorf("%s: %s", request, difference)
			}
			var early []string
			for _, statement := range naming {
				if !slices.Contains(projectRead, statement) {
					early = append(early, statement)
				}
			}
			for _, statement := range sent {
				if name, after := late[statement]; after {
					early = append(early, name)
				}
			}
			if len(early) > 0 {
				t.Errorf("%s (%d): before its refusal it sent statements naming the document or reading the thread's side tables, its display trees or the cut: %s",
					request, hidden.Code, strings.Join(early, "; "))
			}
		}
	}
	if heard == 0 {
		t.Fatal("no request of the private project's document's comment was heard sending a statement, so the walk heard nothing of its handler")
	}

	t.Run("control: the owner's read of the comment, at the present and at the cut, is heard reading the thread's side tables", func(t *testing.T) {
		for _, owners := range []struct {
			form  readForm
			sent  []string
			sides map[string]bool
		}{{plain, ownerPlain, sideTables}, {atCut, ownerAtCut, boundSideTables}} {
			if !slices.ContainsFunc(owners.sent, func(statement string) bool { return owners.sides[statement] }) {
				t.Errorf("the owner's read of the comment %s sent %d statements, none of them a read of the thread's side tables", owners.form.name, len(owners.sent))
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
