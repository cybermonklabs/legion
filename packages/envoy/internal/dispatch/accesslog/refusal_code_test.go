package accesslog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
)

// A refusal's line names the code it noted as one optional field, after the four timings and with
// the other optional fields: it is never between status, elapsed_ms and bytes and the timings,
// which accesslogtest's pattern reads as one run, and a line of a request that noted no refusal has
// none. The last note wins, a context with no recorder and one Detached masks note nothing, and
// the name is cut to 256 bytes. The line stays one line and the answer is the handler's own.
func TestARefusalLineNamesItsCode(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through capture).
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
			NoteRefusal(r.Context(), "NOT_FOUND")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("missing"))
		})).ServeHTTP(response, request)
		got := line(t, logged)
		if read := accesslogtest.Timings(t, got); read != [4]int64{} {
			t.Fatalf("accesslogtest.Timings(%q) = %v, want all 0", got, read)
		}
		carries(t, got, ` status=404 elapsed_ms=`, ` bytes=7 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0 github_calls=0 credential=shared-token search_key=0123456789abcdef search_shape=keyword search_fallback=keyword cut=as_of web_build=build-1 code=NOT_FOUND`)
		if !strings.HasSuffix(got, ` code=NOT_FOUND`) {
			t.Errorf("access-log line %q does not end with its code", got)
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
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		got := line(t, logged)
		if strings.Contains(got, " code=") {
			t.Fatalf("access-log line %q carries a code field on a success", got)
		}
		carries(t, got, ` status=200 `, ` roster_wait_ms=0`)
	})

	t.Run("the last note wins", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			NoteRefusal(r.Context(), "INVALID_JSON")
			NoteRefusal(r.Context(), "REQUEST_TOO_LARGE")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/r", nil))
		got := line(t, logged)
		carries(t, got, ` code=REQUEST_TOO_LARGE`)
		if strings.Contains(got, "INVALID_JSON") || strings.Count(got, " code=") != 1 {
			t.Fatalf("access-log line %q does not hold the one code of the last note", got)
		}
	})

	t.Run("a context with no recorder, and one Detached masks, note nothing", func(t *testing.T) {
		logged := capture(t)
		NoteRefusal(context.Background(), "NOT_FOUND")
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			NoteRefusal(Detached(r.Context()), "HIDDEN")
			NoteRefusal(context.Background(), "NOT_FOUND")
			w.WriteHeader(http.StatusBadRequest)
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		if got := line(t, logged); strings.Contains(got, " code=") || strings.Contains(got, "HIDDEN") {
			t.Fatalf("access-log line %q carries a code a masked context noted", got)
		}
	})

	t.Run("the name is cut to 256 bytes", func(t *testing.T) {
		logged := capture(t)
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			NoteRefusal(r.Context(), strings.Repeat("N", 4*fieldBytes))
			w.WriteHeader(http.StatusBadGateway)
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		got := line(t, logged)
		carries(t, got, ` code=`+strings.Repeat("N", fieldBytes))
		if strings.Contains(got, strings.Repeat("N", fieldBytes+1)) {
			t.Fatalf("access-log line %q holds a code past %d bytes", got, fieldBytes)
		}
	})

	t.Run("a request its client closed keeps its code beside the 499", func(t *testing.T) {
		logged := capture(t)
		closed, closeClient := context.WithCancel(context.Background())
		closeClient()
		response := httptest.NewRecorder()
		Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !MarkClosedByClient(w) {
				t.Error("MarkClosedByClient = false for a request its client closed")
			}
			NoteRefusal(r.Context(), "INTERNAL")
			w.WriteHeader(http.StatusInternalServerError)
		})).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/r", nil).WithContext(closed))
		carries(t, line(t, logged), ` status=499 `, ` code=INTERNAL`)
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
			Handler("/r", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				NoteRefusal(r.Context(), "STORE_FAILED")
				panic(http.ErrAbortHandler)
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
		}()
		got := line(t, logged)
		carries(t, got, ` status=500 `, ` code=STORE_FAILED aborted=true`)
	})
}
