// private_project_document_reads_trace_test.go holds the handler of a route that names a private
// project's document by its id to reading nothing of the document for a caller who does not read
// the project: each statement the server sends on the context of a request the document check
// marked is traced, and none names the document. The rig, the callers and the route helpers are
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
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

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
