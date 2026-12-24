package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
<<<<<<< ours
	"log/slog"
	"maps"
||||||| base
	"log/slog"
=======
>>>>>>> theirs
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

<<<<<<< ours
// TestServedOpenAPIDocument reads GET /api/v2/openapi of a server with no hook turned on and of a
// server with every route its build declares (everyRouteDeps): in the testhooks build that one
// mounts the test hooks too. Each serves the public document, which lists no hook
// (servedOpenAPIRoutes), so each answers the bytes the emitter and the committed v2 entries give.
//
//nolint:paralleltest // rendered-once captures the default logger with logtest.SetDefault.
||||||| base
//nolint:paralleltest // rendered-once captures the default logger with logtest.SetDefault.
=======
>>>>>>> theirs
func TestServedOpenAPIDocument(t *testing.T) {
	t.Parallel()
	mounts := []struct {
		name string
		deps Deps
		mux  *http.ServeMux
		rows []apiRoute
	}{{name: "no-hooks"}, {name: "every-route", deps: everyRouteDeps()}}
	for i := range mounts {
		mounted := &mounts[i]
		mounted.mux = http.NewServeMux()
		server := register(mounted.mux, t.Context(), mounted.deps)
		mounted.rows = servedOpenAPIRoutes(servedAt(apiV2, server.routes()))
	}
	everyRoute := mounts[1].mux

	t.Run("bytes", func(t *testing.T) {
		for _, mounted := range mounts {
			t.Run(mounted.name, func(t *testing.T) {
				response := readServedOpenAPI(t, mounted.mux, "", "")
				want, err := renderV2OpenAPIDocument(mounted.rows)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(response.Body.Bytes(), want) {
					t.Fatal("served bytes differ from the render of the mounted routes")
				}
<<<<<<< ours
				if !bytes.Equal(response.Body.Bytes(), renderOpenAPI(t, apiV2)) || !bytes.Equal(response.Body.Bytes(), committedOpenAPIOf(t, apiV2)) {
					t.Fatal("served bytes differ from the emitter or the committed v2 document")
				}
||||||| base
				var wantHooks []string
				if mounted.hooks {
					if !bytes.Equal(response.Body.Bytes(), renderOpenAPI(t, apiV2)) || !bytes.Equal(response.Body.Bytes(), committedOpenAPIOf(t, apiV2)) {
						t.Fatal("served bytes with hooks differ from the emitter or the committed v2 document")
					}
					wantHooks = testHookNamesAt(apiV2)
				}
				marked := map[string]bool{}
=======
				marked := map[string]bool{}
>>>>>>> theirs
				for path, item := range servedOpenAPIOperations(t, response.Body.Bytes()) {
					for method, operation := range item {
						if operation.TestHook != nil || strings.Contains(path, "/_test") {
							t.Errorf("the served document lists %s %s, a test hook: it is the public document, which lists none",
								strings.ToUpper(method), path)
						}
					}
				}
<<<<<<< ours
			})
		}
	})

	t.Run("operations", func(t *testing.T) {
		for _, mounted := range mounts {
			t.Run(mounted.name, func(t *testing.T) {
				answer := dispatchRequest(t, mounted.mux, http.MethodGet, "/api/v2", nil, "")
				var index routeIndexV2
				if err := json.Unmarshal(answer.Body.Bytes(), &index); answer.Code != http.StatusOK || err != nil {
					t.Fatalf("GET /api/v2 answered %d (decode: %v)", answer.Code, err)
				}
				if len(index.Items) != index.Total {
					t.Fatalf("GET /api/v2 returned %d of %d routes", len(index.Items), index.Total)
				}
				var names []string
				for _, entry := range index.Items {
					if !strings.Contains(entry.Path, "/_test") {
						names = append(names, entry.Method+" "+entry.Path)
					}
				}
				response := readServedOpenAPI(t, mounted.mux, "", "")
				operations := servedOpenAPIOperations(t, response.Body.Bytes())
				if _, ok := operations["/api/v2/openapi"]["get"]; !ok {
					t.Error("the document does not list its own operation")
				}
				found := map[string]bool{}
				for path, item := range operations {
					for method := range item {
						found[strings.ToUpper(method)+" "+path] = true
					}
				}
				listed := slices.Sorted(maps.Keys(found))
				if slices.Sort(names); !slices.Equal(listed, names) {
					t.Errorf("the served document lists the operations %v, want the index's routes less its hooks %v", listed, names)
				}
				for _, row := range mounted.rows {
					operation, ok := operations[row.Pattern][strings.ToLower(row.Method)]
					if !ok {
						t.Errorf("the mounted route %s %s has no operation", row.Method, row.Pattern)
						continue
					}
					got := make([]string, 0, len(operation.Parameters))
					for _, param := range operation.Parameters {
						got = append(got, param.In+":"+param.Name)
					}
					want := declaredOpenAPIParameters(t, row)
					if slices.Sort(got); !slices.Equal(got, want) {
						t.Errorf("%s %s lists parameters %v, want %v", row.Method, row.Pattern, got, want)
					}
||||||| base
				requireRouteNames(t, "the operations carrying x-test-hook", marked, wantHooks)
			})
		}
	})

	t.Run("operations", func(t *testing.T) {
		for _, mounted := range mounts {
			t.Run(mounted.name, func(t *testing.T) {
				answer := dispatchRequest(t, mounted.mux, http.MethodGet, "/api/v2", nil, "")
				var index routeIndexV2
				if err := json.Unmarshal(answer.Body.Bytes(), &index); answer.Code != http.StatusOK || err != nil {
					t.Fatalf("GET /api/v2 answered %d (decode: %v)", answer.Code, err)
				}
				if len(index.Items) != index.Total {
					t.Fatalf("GET /api/v2 returned %d of %d routes", len(index.Items), index.Total)
				}
				names := make([]string, 0, len(index.Items))
				for _, entry := range index.Items {
					names = append(names, entry.Method+" "+entry.Path)
				}
				response := readServedOpenAPI(t, mounted.mux, "", "")
				operations := servedOpenAPIOperations(t, response.Body.Bytes())
				if _, ok := operations["/api/v2/openapi"]["get"]; !ok {
					t.Error("the document does not list its own operation")
				}
				found := map[string]bool{}
				for path, item := range operations {
					for method := range item {
						found[strings.ToUpper(method)+" "+path] = true
					}
				}
				requireRouteNames(t, "the operations in the served document", found, names)
				for _, row := range mounted.rows {
					operation, ok := operations[row.Pattern][strings.ToLower(row.Method)]
					if !ok {
						t.Errorf("the mounted route %s %s has no operation", row.Method, row.Pattern)
						continue
					}
					got := make([]string, 0, len(operation.Parameters))
					for _, param := range operation.Parameters {
						got = append(got, param.In+":"+param.Name)
					}
					want := declaredOpenAPIParameters(t, row)
					if slices.Sort(got); !slices.Equal(got, want) {
						t.Errorf("%s %s lists parameters %v, want %v", row.Method, row.Pattern, got, want)
					}
=======
				if !mounted.hooks {
					requireRouteNames(t, "the operations carrying x-test-hook", marked, nil)
>>>>>>> theirs
				}
			})
		}
	})

	t.Run("query", func(t *testing.T) {
		plain := readServedOpenAPI(t, everyRoute, "", "")
		session := readServedOpenAPI(t, everyRoute, "?session=one", "")
		if !bytes.Equal(session.Body.Bytes(), plain.Body.Bytes()) {
			t.Error("session=one changed the document bytes")
		}
		for _, query := range []string{"?as_of=2026-01-01T00:00:00Z", "?zz_undeclared=1"} {
			for _, tags := range [][]string{nil, {plain.Header().Get("ETag")}} {
				response := requestServedOpenAPI(t, everyRoute, query, "", tags)
				if refusal := gateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" {
					t.Errorf("GET %s%s with If-None-Match %q answered %d %s, want 400 QUERY_KEY_UNKNOWN", OpenAPIV2Path, query, tags, response.Code, refusal.Code)
				}
			}
		}
	})

	t.Run("plain", func(t *testing.T) {
		response := readServedOpenAPI(t, everyRoute, "", "")
		requireServedOpenAPIHeaders(t, response, "")
	})

	t.Run("gzip", func(t *testing.T) {
		plain := readServedOpenAPI(t, everyRoute, "", "")
		for _, encoding := range []string{"gzip", "*"} {
			t.Run(encoding, func(t *testing.T) {
				response := readServedOpenAPI(t, everyRoute, "", encoding)
				requireServedOpenAPIHeaders(t, response, "gzip")
				if response.Header().Get("ETag") == plain.Header().Get("ETag") {
					t.Error("gzip and plain bytes have the same ETag")
				}
				zipped, err := gzip.NewReader(bytes.NewReader(response.Body.Bytes()))
				if err != nil {
					t.Fatal(err)
				}
				defer zipped.Close()
				if zipped.Name != "" || zipped.Comment != "" || len(zipped.Extra) != 0 || !zipped.ModTime.IsZero() {
					t.Errorf("gzip has a nonempty header: %+v", zipped.Header)
				}
				body, err := io.ReadAll(zipped)
				if err != nil || !bytes.Equal(body, plain.Body.Bytes()) {
					t.Errorf("decompressing once does not give the plain bytes (read: %v)", err)
				}
			})
		}
		refusedGzip := readServedOpenAPI(t, everyRoute, "", "gzip;q=0")
		requireServedOpenAPIHeaders(t, refusedGzip, "")
		if !bytes.Equal(refusedGzip.Body.Bytes(), plain.Body.Bytes()) {
			t.Error("gzip;q=0 did not return the plain bytes")
		}
	})

	t.Run("two-servers", func(t *testing.T) {
		second := http.NewServeMux()
		Register(second, t.Context(), everyRouteDeps())
		for _, encoding := range []string{"", "gzip"} {
			first := readServedOpenAPI(t, everyRoute, "", encoding)
			other := readServedOpenAPI(t, second, "", encoding)
			if !bytes.Equal(first.Body.Bytes(), other.Body.Bytes()) || first.Header().Get("ETag") != other.Header().Get("ETag") {
				t.Errorf("servers with equal mounts served different bytes or tags for Accept-Encoding %q", encoding)
			}
		}
	})

<<<<<<< ours
	t.Run("rendered-once", func(t *testing.T) {
		var logs logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
		const message = "dispatch: rendered the /api/v2 OpenAPI document"
		mux := http.NewServeMux()
		background := Register(mux, t.Context(), everyRouteDeps())
		if lines := logs.Lines(message); lines != "" {
			t.Fatalf("Register rendered the document: %s", lines)
		}
		if err := background.PrepareOpenAPI(); err != nil {
			t.Fatal(err)
		}
		if lines := logs.Lines(message); strings.Count(lines, message) != 1 {
			t.Fatalf("PrepareOpenAPI did not render exactly once: %q", lines)
		}
		for _, encoding := range []string{"", "gzip"} {
			ok := readServedOpenAPI(t, mux, "", encoding)
			cached := requestServedOpenAPI(t, mux, "", encoding, []string{ok.Header().Get("ETag")})
			if cached.Code != http.StatusNotModified {
				t.Errorf("conditional GET with Accept-Encoding %q answered %d, want 304", encoding, cached.Code)
			}
		}
		if err := background.PrepareOpenAPI(); err != nil {
			t.Fatal(err)
		}
		lines := logs.Lines(message)
		if strings.Count(lines, message) != 1 {
			t.Fatalf("reads and the second PrepareOpenAPI rendered again: %q", lines)
		}
		t.Log(strings.TrimSpace(lines))
	})

||||||| base
	t.Run("rendered-once", func(t *testing.T) {
		var logs logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
		const message = "dispatch: rendered the /api/v2 OpenAPI document"
		mux := http.NewServeMux()
		background := Register(mux, t.Context(), Deps{TestHooksEnabled: true})
		if lines := logs.Lines(message); lines != "" {
			t.Fatalf("Register rendered the document: %s", lines)
		}
		if err := background.PrepareOpenAPI(); err != nil {
			t.Fatal(err)
		}
		if lines := logs.Lines(message); strings.Count(lines, message) != 1 {
			t.Fatalf("PrepareOpenAPI did not render exactly once: %q", lines)
		}
		for _, encoding := range []string{"", "gzip"} {
			ok := readServedOpenAPI(t, mux, "", encoding)
			cached := requestServedOpenAPI(t, mux, "", encoding, []string{ok.Header().Get("ETag")})
			if cached.Code != http.StatusNotModified {
				t.Errorf("conditional GET with Accept-Encoding %q answered %d, want 304", encoding, cached.Code)
			}
		}
		if err := background.PrepareOpenAPI(); err != nil {
			t.Fatal(err)
		}
		lines := logs.Lines(message)
		if strings.Count(lines, message) != 1 {
			t.Fatalf("reads and the second PrepareOpenAPI rendered again: %q", lines)
		}
		t.Log(strings.TrimSpace(lines))
	})

=======
>>>>>>> theirs
	t.Run("if-none-match", func(t *testing.T) {
		encodings := [2]string{"", "gzip"}
		answers := [2]*httptest.ResponseRecorder{
			readServedOpenAPI(t, everyRoute, "", encodings[0]),
			readServedOpenAPI(t, everyRoute, "", encodings[1]),
		}
		for i, name := range [2]string{"plain", "gzip"} {
			ok := answers[i]
			tag, otherTag := ok.Header().Get("ETag"), answers[1-i].Header().Get("ETag")
			for _, row := range openAPIConditionalReads(tag, otherTag) {
				t.Run(name+"/"+row.name, func(t *testing.T) {
					response := requestServedOpenAPI(t, everyRoute, "", encodings[i], row.lines)
					wantStatus, wantBody := http.StatusOK, ok.Body.Bytes()
					if row.match {
						wantStatus, wantBody = http.StatusNotModified, nil
						if response.Header().Get("Content-Type") != "" || response.Header().Get("Content-Encoding") != "" {
							t.Errorf("304 gives a media type or coding: %v", response.Header())
						}
					}
					if response.Code != wantStatus || !bytes.Equal(response.Body.Bytes(), wantBody) {
						t.Errorf("If-None-Match %q got status %d and %d bytes, want status %d and %d identical bytes", row.lines, response.Code, response.Body.Len(), wantStatus, len(wantBody))
					}
					if response.Header().Get("ETag") != tag || response.Header().Get("Cache-Control") != ok.Header().Get("Cache-Control") || !slices.Equal(response.Header().Values("Vary"), ok.Header().Values("Vary")) {
						t.Errorf("conditional answer changed ETag, Cache-Control or Vary: %v, originally %v", response.Header(), ok.Header())
					}
				})
			}
		}
	})
}

type openAPIConditionalRead struct {
	name  string
	lines []string
	match bool
}

func openAPIConditionalReads(tag, otherTag string) []openAPIConditionalRead {
	changedCase := tag
	if letter := strings.IndexAny(tag, "abcdef"); letter >= 0 {
		changedCase = tag[:letter] + strings.ToUpper(tag[letter:letter+1]) + tag[letter+1:]
	}
	return []openAPIConditionalRead{
		{"strong", []string{tag}, true},
		{"weak", []string{"W/" + tag}, true},
		{"list", []string{`"other", ` + tag}, true},
		{"comma-in-tag", []string{`"a,b", ` + tag}, true},
		{"empty-elements", []string{" ,\t, " + tag + " , ,"}, true},
		{"second-line", []string{`"other"`, tag}, true},
		{"wildcard", []string{"*"}, true},
		{"other-representation", []string{otherTag}, false},
		{"lowercase-weak", []string{"w/" + tag}, false},
		{"changed-case", []string{changedCase}, false},
		{"wildcard-in-list", []string{`"other", *`}, false},
		{"wildcard-on-second-line", []string{`"other"`, "*"}, false},
		{"unquoted", []string{"word"}, false},
		{"empty", []string{""}, false},
	}
}

func requestServedOpenAPI(t *testing.T, handler http.Handler, query, encoding string, tags []string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, OpenAPIV2Path+query, nil, "")
	if encoding != "" {
		request.Header.Set("Accept-Encoding", encoding)
	}
	for _, tag := range tags {
		request.Header.Add("If-None-Match", tag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func readServedOpenAPI(t *testing.T, handler http.Handler, query, encoding string) *httptest.ResponseRecorder {
	t.Helper()
	response := requestServedOpenAPI(t, handler, query, encoding, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s%s with Accept-Encoding %q answered %d, want 200", OpenAPIV2Path, query, encoding, response.Code)
	}
	return response
}

func requireServedOpenAPIHeaders(t *testing.T, response *httptest.ResponseRecorder, coding string) {
	t.Helper()
	header := response.Header()
	wantTag := fmt.Sprintf(`"%x"`, sha256.Sum256(response.Body.Bytes()))
	if header.Get("Content-Type") != "application/json" || header.Get("Content-Encoding") != coding || header.Get("Cache-Control") != "max-age=300" || header.Get("ETag") != wantTag {
		t.Errorf("document headers = %v, want JSON, coding %q, max-age=300 and ETag %s", header, coding, wantTag)
	}
	vary := map[string]int{}
	for _, line := range header.Values("Vary") {
		for field := range strings.SplitSeq(line, ",") {
			vary[strings.ToLower(strings.TrimSpace(field))]++
		}
	}
	if vary["accept-encoding"] != 1 || vary["dispatch-trees"] == 0 {
		t.Errorf("Vary = %q, want Accept-Encoding once and Dispatch-Trees", header.Values("Vary"))
	}
}

type servedOpenAPIOperation struct {
	TestHook *bool `json:"x-test-hook"`
}

func servedOpenAPIOperations(t *testing.T, body []byte) map[string]map[string]servedOpenAPIOperation {
	t.Helper()
	var document struct {
		Paths map[string]map[string]servedOpenAPIOperation `json:"paths"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	return document.Paths
}
