package accesslog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
)

// A refusal's line names the code it noted as one optional field, after the four timings and with
// the other optional fields: it is never between status, elapsed_ms and bytes and the timings,
// which accesslogtest's pattern reads as one run, and a line of a request that noted no refusal has
// none. The last note wins and the name is cut to 256 bytes. A note reaches the line through each
// layer that unwraps to the request's writer, and a note on a writer whose answer is not the
// request's - a part of it, a buffer - names nothing; a holder of the answer is handed the name.
// The line stays one line and the answer is the handler's own.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capture).
func TestARefusalLineNamesItsCode(t *testing.T) {
	t.Run("the field follows the timings and the optional fields before it", func(t *testing.T) {
		logged := capture(t)
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/NOPE-1", nil)
		request.Header.Set(contracts.DispatchWebBuildHeader, "build-1")
		response := httptest.NewRecorder()
		Handler("/api/v1/issues/{key}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Note(r.Context(), KindSharedToken, "")
			Note(r.Context(), KindSession, "session-0123456789abcdef")
			NoteSearch(r.Context(), "0123456789abcdef", "keyword")
			NoteSearchFallback(r.Context(), "keyword")
			NoteCut(r.Context(), CutFromAsOf)
			NoteRefusal(w, "NOT_FOUND")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("missing"))
		}), nil).ServeHTTP(response, request)
		got := line(t, logged)
		if read := accesslogtest.Timings(t, got); read != [4]int64{} {
			t.Fatalf("accesslogtest.Timings(%q) = %v, want all 0", got, read)
		}
		carries(t, got, `status=404`, `bytes=7`, `credential=shared-token`, `search_shape=keyword`,
			`search_fallback=keyword`, `cut=as_of`, `web_build=build-1`, `code=NOT_FOUND`)
		want := []string{"status", "elapsed_ms", "bytes", "db_ms", "db_calls", "db_wait_ms", "roster_wait_ms",
			"horizon_wait_ms", "github_calls", "commit", "credential", "search_key", "search_shape", "search_fallback", "cut", "web_build", "started_at", "code"}
		if keys := memberOrder(t, got); len(keys) < len(want) || !slices.Equal(keys[len(keys)-len(want):], want) {
			t.Errorf("access-log line %q does not end with %v", got, want)
		}
		if response.Code != http.StatusNotFound || response.Body.String() != "missing" {
			t.Errorf("the client was sent %d %q, want the handler's own 404 and body", response.Code, response.Body.String())
		}
	})

	t.Run("a request that noted no refusal carries no code field", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Note(r.Context(), KindUser, "alice")
			_, _ = w.Write([]byte("hello"))
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		got := line(t, logged)
		if codes := codesOf(got); len(codes) != 0 {
			t.Fatalf("access-log line %q carries a code field on a success", got)
		}
		carries(t, got, `status=200`, `roster_wait_ms=0`)
	})

	t.Run("the last note wins", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			NoteRefusal(w, "INVALID_JSON")
			NoteRefusal(w, "REQUEST_TOO_LARGE")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/r", nil))
		got := line(t, logged)
		carries(t, got, `code=REQUEST_TOO_LARGE`)
		if strings.Contains(got, "INVALID_JSON") || len(codesOf(got)) != 1 {
			t.Fatalf("access-log line %q does not hold the one code of the last note", got)
		}
	})

	t.Run("a layer that unwraps to the request's writer notes on its line", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			NoteRefusal(unwrapping{w}, "NOT_FOUND")
			w.WriteHeader(http.StatusNotFound)
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		carries(t, line(t, logged), `status=404`, `code=NOT_FOUND`)
	})

	t.Run("a part of the answer, a layer that hides it and a buffer note nothing", func(t *testing.T) {
		logged := capture(t)
		NoteRefusal(httptest.NewRecorder(), "NOT_FOUND")
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			NoteRefusal(&answerPart{ResponseWriter: httptest.NewRecorder(), request: w}, "MEMBER_REFUSED")
			NoteRefusal(hiding{w}, "HIDDEN")
			NoteRefusal(httptest.NewRecorder(), "BUFFERED")
			w.WriteHeader(http.StatusOK)
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		if got := line(t, logged); len(codesOf(got)) != 0 {
			t.Fatalf("access-log line %q carries a code a part, a hiding layer or a buffer noted", got)
		}
	})

	t.Run("a holder of the answer is handed the name and the line names none", func(t *testing.T) {
		logged := capture(t)
		var held string
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			holder := &answerHolder{ResponseWriter: w}
			NoteRefusal(holder, "KEPT_REFUSAL")
			held = holder.held
			w.WriteHeader(http.StatusOK)
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		if held != "KEPT_REFUSAL" {
			t.Errorf("the holder was handed %q, want KEPT_REFUSAL", held)
		}
		if got := line(t, logged); len(codesOf(got)) != 0 {
			t.Fatalf("access-log line %q carries a code its holder did not note", got)
		}
	})

	t.Run("the name is cut to 256 bytes", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			NoteRefusal(w, strings.Repeat("N", 4*fieldBytes))
			w.WriteHeader(http.StatusBadGateway)
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		got := line(t, logged)
		carries(t, got, `code=`+strings.Repeat("N", fieldBytes))
		if strings.Contains(got, strings.Repeat("N", fieldBytes+1)) {
			t.Fatalf("access-log line %q holds a code past %d bytes", got, fieldBytes)
		}
	})

	t.Run("a request its client closed keeps its code beside the 499", func(t *testing.T) {
		logged := capture(t)
		closed, closeClient := context.WithCancel(context.Background())
		closeClient()
		response := httptest.NewRecorder()
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if !MarkClosedByClient(w) {
				t.Error("MarkClosedByClient = false for a request its client closed")
			}
			NoteRefusal(w, "INTERNAL")
			w.WriteHeader(http.StatusInternalServerError)
		}), nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(closed))
		carries(t, line(t, logged), `status=499`, `code=INTERNAL`)
		if response.Code != http.StatusInternalServerError {
			t.Errorf("the client was sent %d, want the 500 the handler wrote", response.Code)
		}
	})

	t.Run("an aborted line keeps its code", func(t *testing.T) {
		logged := capture(t)
		func() {
			defer func() {
				if recovered := recover(); recovered != http.ErrAbortHandler {
					t.Fatalf("the panic reaching net/http = %v, want http.ErrAbortHandler", recovered)
				}
			}()
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				NoteRefusal(w, "STORE_FAILED")
				panic(http.ErrAbortHandler)
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		}()
		got := line(t, logged)
		carries(t, got, `status=500`, `code=STORE_FAILED`, `aborted=true`)
		if keys := memberOrder(t, got); slices.Index(keys, "aborted") != slices.Index(keys, "code")+1 {
			t.Errorf("access-log line %q does not write aborted right after its code", got)
		}
	})
}

type answerPart struct {
	http.ResponseWriter
	request http.ResponseWriter
}

func (p *answerPart) PartOf() http.ResponseWriter { return p.request }
func (p *answerPart) Unwrap() http.ResponseWriter { return p.request }

type answerHolder struct {
	http.ResponseWriter
	held string
}

func (h *answerHolder) HoldRefusal(name string)     { h.held = name }
func (h *answerHolder) Unwrap() http.ResponseWriter { return h.ResponseWriter }

func codesOf(line string) []string {
	var codes []string
	for _, member := range accesslogtest.Members(line) {
		if member[0] == fieldCode {
			codes = append(codes, member[1])
		}
	}
	return codes
}
