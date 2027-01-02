package dispatchclient

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

func TestIndexRefreshesAStoredMiss(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/openapi" {
			t.Errorf("index read %s", r.URL.Path)
		}
		switch read := reads.Add(1); read {
		case 1:
			w.Header().Set("ETag", `"original"`)
			fmt.Fprint(w, `{"openapi":"3.1.0","paths":{"/api/v2/old":{"get":{}}}}`)
		case 2:
			if r.Header.Get("If-None-Match") != `"original"` {
				t.Errorf("validator = %q, want stored original", r.Header.Get("If-None-Match"))
			}
			w.Header().Set("ETag", `"deployed"`)
			fmt.Fprint(w, issueDocument(false))
		case 3:
			if r.Header.Get("If-None-Match") != `"deployed"` {
				t.Errorf("validator = %q, want stored deployed", r.Header.Get("If-None-Match"))
			}
			w.WriteHeader(http.StatusNotModified)
		default:
			t.Errorf("unexpected document read %d", read)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	opts := Options{BaseURL: server.URL, Doer: server.Client(), Cache: t.TempDir()}
	old := tools.Route{Method: "GET", Path: "/api/v2/old", Document: tools.Public}
	if err := NewIndex(opts).Check(t.Context(), old, nil, nil); err != nil {
		t.Fatal(err)
	}
	index := NewIndex(opts)
	if err := index.Check(t.Context(), old, nil, nil); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != 1 {
		t.Errorf("warm hit fetched the document, reads %d", reads.Load())
	}
	if err := index.Check(t.Context(), issueRequest().Route, []string{"target"}, []string{"text"}); err != nil {
		t.Fatal(err)
	}
	err := index.Check(t.Context(), issueRequest().Route, []string{"new-flag"}, nil)
	requireClientError(t, err, "SERVER_REFUSED_FLAG", NotApplied, false)
	if reads.Load() != 3 {
		t.Errorf("document reads %d, want three", reads.Load())
	}
}

func TestIndexRefusesFreshMissBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, path, query, field, code string
		internal                       bool
	}{
		{name: "operation absent", path: "/api/v2/other", code: "SERVER_LACKS_OPERATION"},
		{name: "query not declared", query: "other", code: "SERVER_REFUSED_FLAG"},
		{name: "encoded member not declared", field: "private", code: "SERVER_REFUSED_FLAG"},
		{name: "internal route absent", path: "/api/internal/missing", code: "SERVER_LACKS_OPERATION", internal: true},
		{name: "internal route has no query parameters", path: "/api/internal/example", query: "reported", code: "SERVER_REFUSED_FLAG", internal: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var publicReads, internalReads, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/openapi":
					publicReads.Add(1)
					fmt.Fprint(w, issueDocument(false))
				case "/api/internal/openapi":
					internalReads.Add(1)
					fmt.Fprint(w, `{"openapi":"3.1.0","paths":{"/api/internal/example":{"patch":{}}}}`)
				default:
					writes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer server.Close()
			request := issueRequest()
			request.Body = nil
			if test.path != "" {
				request.Route.Path = test.path
			}
			if test.internal {
				request.Route.Document = tools.Internal
			}
			if test.query != "" {
				request.Query = url.Values{test.query: {""}}
			}
			if test.field != "" {
				request.Body = map[string]any{test.field: false}
			}
			client := New(Options{BaseURL: server.URL, Doer: server.Client()})
			_, err := client.Send(t.Context(), request, nil)
			requireClientError(t, err, test.code, NotApplied, false)
			if writes.Load() != 0 || (!test.internal && (publicReads.Load() != 1 || internalReads.Load() != 0)) || (test.internal && (publicReads.Load() != 0 || internalReads.Load() != 1)) {
				t.Errorf("public reads %d, internal reads %d, writes %d", publicReads.Load(), internalReads.Load(), writes.Load())
			}
		})
	}
}

func TestIndexAllowsUnservedDocument(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		doc  tools.Document
		path string
	}{{tools.Public, "/api/v2/legacy"}, {tools.Internal, "/api/internal/legacy"}} {
		t.Run(test.path, func(t *testing.T) {
			t.Parallel()
			var reads, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case string(test.doc):
					reads.Add(1)
					w.WriteHeader(http.StatusNotFound)
				case test.path:
					writes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			client := New(Options{BaseURL: server.URL, Doer: server.Client()})
			answer, err := client.Send(t.Context(), Request{Route: tools.Route{Method: "POST", Path: test.path, Document: test.doc}}, nil)
			if err != nil || answer.Status != 204 || reads.Load() != 1 || writes.Load() != 1 {
				t.Errorf("status %d, error %v, document reads %d, writes %d", answer.Status, err, reads.Load(), writes.Load())
			}
		})
	}
}

func TestUnlistedRouteReadsNoDocument(t *testing.T) {
	t.Parallel()
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/legacy" {
			t.Errorf("unlisted route caused an unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	opts := Options{BaseURL: server.URL, Doer: server.Client()}
	route := tools.Route{Document: tools.Unlisted, Method: "POST", Path: "/api/v1/legacy"}
	if err := NewIndex(opts).Check(t.Context(), route, []string{"new"}, []string{"any"}); err != nil {
		t.Fatal(err)
	}
	answer, err := New(opts).Send(t.Context(), Request{Route: route}, nil)
	if err != nil || answer.Status != 204 || writes.Load() != 1 {
		t.Errorf("unlisted send %d, error %v, writes %d", answer.Status, err, writes.Load())
	}
}

func TestParseDocumentResolvesOperationMembers(t *testing.T) {
	t.Parallel()
	doc, err := ParseDocument([]byte(`{
		"openapi":"3.1.0",
		"paths":{"/api/v2/action":{"parameters":[{"name":"shared","in":"query"},{"name":"id","in":"path"}],"post":{
			"parameters":[{"$ref":"#/components/parameters/extra"}],
			"requestBody":{"content":{"application/json":{"schema":{"oneOf":[{"$ref":"#/components/schemas/first"},{"properties":{"second":{},"shared":{}}}]}}}}
		}}},
		"components":{"parameters":{"extra":{"name":"extra","in":"query"}},"schemas":{"first":{"properties":{"first":{"properties":{"nested":{}}},"shared":{}}}}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	op, ok := doc.Operation("POST", "/api/v2/action")
	if !ok || !slices.Equal(op.QueryKeys, []string{"extra", "shared"}) || !slices.Equal(op.BodyMembers, []string{"first", "second", "shared"}) {
		t.Errorf("operation %+v, found %t", op, ok)
	}
	if _, ok := doc.Operation("GET", "/api/v2/action"); ok {
		t.Error("POST-only path also appeared as GET")
	}
}
