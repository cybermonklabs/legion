// private_project_document_reads_trace_test.go holds a hidden document whose id the document
// check's mark cannot read to never reaching the handler at all.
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

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type hiddenDocumentStatements struct {
	mu      sync.Mutex
	address string
	sent    []string
	naming  []string
}

func markedIDs(ctx context.Context) []string {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return held.ids
}

type heardDocumentKey struct{}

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

func TestAHiddenDocumentsCommentIsRefusedBeforeItsDocumentOrItsThreadsSideTablesAreRead(t *testing.T) {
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
	comments := "/api/v1/artifacts/" + rig.private.document + "/comments"
	written := dispatchRequest(t, rig.handler, http.MethodPost, comments, map[string]any{
		"body":   "A note on the handbook.",
		"anchor": map[string]string{"artifact": rig.private.documentSlug, "quote": "The handbook of " + rig.private.project},
	}, brokerTestPerson)
	requireTaken(t, "comment on the private project's handbook", written, http.StatusCreated)
	comment := decodeBody[model.Comment](t, written)
	replied := dispatchRequest(t, rig.handler, http.MethodPost, comments, map[string]any{"body": "Noted.", "reply_to": comment.ID}, brokerTestPerson)
	requireTaken(t, "reply to the comment", replied, http.StatusCreated)

	heardContext := context.WithValue(context.Background(), heardDocumentKey{}, rig.private.document)
	trace.take()
	if _, err := rig.served.hydrateCommentSideTables(heardContext, rig.database.Pool, model.Actor{}, []model.Comment{comment, decodeBody[model.Comment](t, replied)}); err != nil {
		t.Fatalf("read the thread's side tables: %v", err)
	}
	sideTableStatements, _ := trace.take()
	sideTables := map[string]bool{}
	for _, statement := range sideTableStatements {
		sideTables[statement] = true
	}
	if len(sideTables) == 0 {
		t.Fatal("the read of the thread's side tables was heard sending nothing")
	}

	var route apiRoute
	for _, served := range rig.served.routes() {
		if served.Method+" "+served.Pattern == "GET /api/v1/comments/{id}" {
			route = served
		}
	}
	if route.Handler == nil {
		t.Fatal("the rig's server mounts no GET /api/v1/comments/{id}")
	}
	marked := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heardDocumentKey{}, rig.private.document)))
		})
	}
	gated := http.NewServeMux()
	gated.Handle(route.Method+" "+route.Pattern, marked(rig.served.routeHandler(route)))
	readOn := func(mux *http.ServeMux, caller documentCaller, id string) (answer *httptest.ResponseRecorder, sent, naming []string) {
		trace.take()
		answer = rig.answerOn(mux, caller, http.MethodGet, "/api/v1/comments/"+id, "", "")
		sent, naming = trace.take()
		return answer, sent, naming
	}
	read := func(caller documentCaller, id string) (*httptest.ResponseRecorder, []string, []string) {
		return readOn(gated, caller, id)
	}
	callers := append(rig.deniedCallers(t), rig.credentialCallers(t)...)
	heard := 0
	for _, caller := range callers {
		hidden, sent, naming := read(caller, comment.ID)
		missing, _, _ := read(caller, missingComment)
		heard += len(sent)
		for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(comment.ID)) {
			t.Errorf("GET /api/v1/comments/{id} of the private project's document's comment, %s: %s", caller.name, difference)
		}
		early := naming
		for _, statement := range sent {
			if sideTables[statement] {
				early = append(early, strings.Join(strings.Fields(statement), " "))
			}
		}
		if len(early) > 0 {
			t.Errorf("GET /api/v1/comments/{id} of the private project's document's comment, %s (%d): before its refusal it sent statements naming the document or reading the thread's side tables: %s",
				caller.name, hidden.Code, strings.Join(early, "; "))
		}
	}
	if heard == 0 {
		t.Fatal("no request of the private project's document's comment was heard sending a statement, so the walk heard nothing of its refusal")
	}

	t.Run("control: the route mounted without the gate answers the hidden comment", func(t *testing.T) {
		ungated := route
		ungated.Sight = sightUnset
		mux := http.NewServeMux()
		mux.Handle(route.Method+" "+route.Pattern, marked(rig.served.routeHandler(ungated)))
		hidden, _, _ := readOn(mux, callers[0], comment.ID)
		missing, _, _ := readOn(mux, callers[0], missingComment)
		if len(answerDifferences(hidden, missing, rig.private.missingAs(comment.ID))) == 0 {
			t.Errorf("without the gate, %s's read of the hidden comment (%d) answered as a missing one", callers[0].name, hidden.Code)
		}
	})

	t.Run("control: the owner's read of the comment is heard reading the thread's side tables", func(t *testing.T) {
		owner := documentCaller{name: "the owner at a browser", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}
		answer, sent, _ := read(owner, comment.ID)
		if answer.Code != http.StatusOK {
			t.Fatalf("the owner's read of the comment: status=%d body=%s", answer.Code, answer.Body.String())
		}
		if !slices.ContainsFunc(sent, func(statement string) bool { return sideTables[statement] }) {
			t.Errorf("the owner's read of the comment sent %d statements, none of them a read of the thread's side tables", len(sent))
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
// If this test fails because it is brittle, delete it.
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
