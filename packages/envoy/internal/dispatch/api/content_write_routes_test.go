package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type contentWriteRecorder struct {
	*docs.Service
}

type contentWrite struct{ route, document, entry string }

const seedEntry = "SeedText"

var recordedContentWrites = struct {
	sync.Mutex
	calls map[contentWrite]int
	seen  int
}{calls: map[contentWrite]int{}}

func noteContentWrite(ctx context.Context, document, entry string) {
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	recordedContentWrites.seen++
	route := routeName(ctx)
	if route == "" {
		return
	}
	recordedContentWrites.calls[contentWrite{route: route, document: document, entry: entry}]++
}

func (recorder contentWriteRecorder) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (docs.Stored, error) {
	noteContentWrite(ctx, artifactID, seedEntry)
	return recorder.Service.SeedText(ctx, artifactID, markdown, actor)
}

func (recorder contentWriteRecorder) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (docs.Stored, error) {
	noteContentWrite(ctx, artifactID, "ReplaceText")
	return recorder.Service.ReplaceText(ctx, artifactID, markdown, actor, precondition)
}

func (recorder contentWriteRecorder) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	noteContentWrite(ctx, artifactID, "ApplyOps")
	return recorder.Service.ApplyOps(ctx, artifactID, ops, actor, precondition)
}

func (recorder contentWriteRecorder) RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor, precondition *model.EditPrecondition) (docs.RebuildReport, docs.VersionResult, error) {
	noteContentWrite(ctx, artifactID, "RebuildDocument")
	return recorder.Service.RebuildDocument(ctx, artifactID, markdown, actor, precondition)
}

func (recorder contentWriteRecorder) SetAskBlockText(ctx context.Context, artifactID, blockID string, edit docs.AskBlockEdit, actor model.Actor, precondition *model.EditPrecondition) (docs.AskBlockText, error) {
	noteContentWrite(ctx, artifactID, "SetAskBlockText")
	return recorder.Service.SetAskBlockText(ctx, artifactID, blockID, edit, actor, precondition)
}

func contentWritesUnder(route, document string) int {
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	total := 0
	for call, count := range recordedContentWrites.calls {
		if call.route == route && call.document == document && call.entry != seedEntry {
			total += count
		}
	}
	return total
}

func declaredContentWriteRoutes() map[string]bool {
	declared := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.WritesContent {
			declared[route.Method+" "+route.Pattern] = true
		}
	}
	return declared
}

func undeclaredContentWrites() []string {
	declared := declaredContentWriteRoutes()
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	entries := map[string]map[string]bool{}
	for call := range recordedContentWrites.calls {
		if declared[call.route] || call.entry == seedEntry {
			continue
		}
		if entries[call.route] == nil {
			entries[call.route] = map[string]bool{}
		}
		entries[call.route][call.entry] = true
	}
	var undeclared []string
	for _, route := range slices.Sorted(maps.Keys(entries)) {
		undeclared = append(undeclared, fmt.Sprintf("%s reached %s", route, strings.Join(slices.Sorted(maps.Keys(entries[route])), ", ")))
	}
	return undeclared
}

type contentWriteCensus struct {
	requested, answered, recorded, writing, declared, seen, routed int
}

func takeContentWriteCensus() contentWriteCensus {
	routes := declaredContentWriteRoutes()
	census := contentWriteCensus{declared: len(routes)}
	for route := range routes {
		census.requested += requestsTo(route)
		census.answered += answeredTo(route)
	}
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	census.seen = recordedContentWrites.seen
	wrote := map[string]bool{}
	for call, count := range recordedContentWrites.calls {
		census.routed += count
		if routes[call.route] && call.entry != seedEntry {
			census.recorded += count
			wrote[call.route] = true
		}
	}
	census.writing = len(wrote)
	return census
}

func routedDocuments(t testing.TB, served *server) *docs.Service {
	t.Helper()
	return documentServiceIn(t, served.deps.Docs)
}

func documentServiceIn(t testing.TB, documents docs.API) *docs.Service {
	t.Helper()
	service, ok := documentServiceOf(documents)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", documents)
	}
	return service
}

func documentServiceOf(documents docs.API) (*docs.Service, bool) {
	switch documents := documents.(type) {
	case *docs.Service:
		return documents, true
	case contentWriteRecorder:
		return documents.Service, true
	}
	return nil, false
}

type contentWriteOperation struct {
	RequestBody struct {
		Content map[string]struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
}

type contentWriteDocument struct {
	Paths      map[string]map[string]contentWriteOperation `json:"paths"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

func (document contentWriteDocument) requestProperties(t *testing.T, schema json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var object struct {
		Ref        string                     `json:"$ref"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &object); err != nil {
		t.Fatalf("read a request schema %s: %v", schema, err)
	}
	if name, named := strings.CutPrefix(object.Ref, "#/components/schemas/"); named {
		component, held := document.Components.Schemas[name]
		if !held {
			t.Fatalf("a request schema names the component %s, which the document does not hold", name)
		}
		return document.requestProperties(t, component)
	}
	return object.Properties
}

// Every route the table declares WritesContent takes delete_count, the count of deletes its
// caller made the content at, in each body it takes, as the committed documents a generated
// client is written from describe it: the component schema of a JSON body and the form of a
// multipart one. No other route's body names it, so a route that stores no caller's content in a
// document, an agent's upload among them, offers no count it would never read. A content write
// added later without the field fails here, and one added without the declaration fails
// TestOnlyDeclaredRoutesWriteContent.
func TestEveryContentWriteRouteTakesTheDeleteCount(t *testing.T) {
	t.Parallel()
	documents := map[apiVersion]contentWriteDocument{}
	for _, version := range openAPIVersions {
		var document contentWriteDocument
		if err := json.Unmarshal(committedOpenAPIOf(t, version), &document); err != nil {
			t.Fatalf("read the committed /api/v%d document: %v", version, err)
		}
		documents[version] = document
	}
	served := &server{deps: Deps{TestHooksEnabled: true}}
	declared, bodies := 0, 0
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		operation, held := documents[route.Version].Paths[route.Pattern][strings.ToLower(route.Method)]
		if !route.WritesContent {
			for media, body := range operation.RequestBody.Content {
				bodies++
				if _, named := documents[route.Version].requestProperties(t, body.Schema)["delete_count"]; named {
					t.Errorf("%s is not declared WritesContent and its %s body names delete_count", name, media)
				}
			}
			continue
		}
		declared++
		if !held || len(operation.RequestBody.Content) == 0 {
			t.Errorf("%s writes content and its committed operation takes no request body", name)
			continue
		}
		for media, body := range operation.RequestBody.Content {
			field, named := documents[route.Version].requestProperties(t, body.Schema)["delete_count"]
			if !named {
				t.Errorf("%s writes content and its %s body names no delete_count", name, media)
				continue
			}
			var schema struct {
				Type    any    `json:"type"`
				Minimum *int64 `json:"minimum"`
			}
			if err := json.Unmarshal(field, &schema); err != nil {
				t.Fatalf("read %s's %s delete_count %s: %v", name, media, field, err)
			}
			if !strings.Contains(string(field), `"integer"`) || schema.Minimum == nil || *schema.Minimum != 0 {
				t.Errorf("%s's %s delete_count is %s, want an integer of 0 or more", name, media, field)
			}
		}
	}
	if declared == 0 || bodies == 0 {
		t.Fatalf("UNKNOWN: %d routes declared WritesContent and %d bodies of the others were read, so the field was not held to both", declared, bodies)
	}
	t.Logf("%d routes declared WritesContent, each read in the committed documents, and %d request bodies of the other routes", declared, bodies)
}

type routeRequests struct {
	sync.Mutex
	requests map[string]int
	answered map[string]int
}

func newRouteRequests() *routeRequests {
	return &routeRequests{requests: map[string]int{}, answered: map[string]int{}}
}

var reachedRoutes = newRouteRequests()

func (counts *routeRequests) requestsTo(route string) int {
	counts.Lock()
	defer counts.Unlock()
	return counts.requests[route]
}

func requestsTo(route string) int {
	return reachedRoutes.requestsTo(route)
}

func answeredTo(route string) int {
	reachedRoutes.Lock()
	defer reachedRoutes.Unlock()
	return reachedRoutes.answered[route]
}

type routeCounting struct {
	*http.ServeMux
	own *routeRequests
}

func (mux routeCounting) Handle(pattern string, handler http.Handler) {
	mux.ServeMux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reachedRoutes.Lock()
		reachedRoutes.requests[pattern]++
		reachedRoutes.Unlock()
		if mux.own != nil {
			mux.own.Lock()
			mux.own.requests[pattern]++
			mux.own.Unlock()
		}
		status := &statusSeen{ResponseWriter: w}
		handler.ServeHTTP(status, r)
		if status.code >= 200 && status.code < 300 {
			reachedRoutes.Lock()
			reachedRoutes.answered[pattern]++
			reachedRoutes.Unlock()
		}
	}))
}

func (mux routeCounting) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}

type statusSeen struct {
	http.ResponseWriter
	code int
}

func (s *statusSeen) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusSeen) Write(body []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(body)
}

func (s *statusSeen) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusSeen) Flush() { _ = s.FlushError() }

func (s *statusSeen) FlushError() error { return http.NewResponseController(s.ResponseWriter).Flush() }

func (s *statusSeen) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}

func unreachedUndeclaredWrites() (unreached []string, undeclared, reached int) {
	reachedRoutes.Lock()
	defer reachedRoutes.Unlock()
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet || route.WritesContent {
			continue
		}
		undeclared++
		if name := route.Method + " " + route.Pattern; reachedRoutes.requests[name] == 0 {
			unreached = append(unreached, name)
		}
	}
	slices.Sort(unreached)
	return unreached, undeclared, len(reachedRoutes.requests)
}
