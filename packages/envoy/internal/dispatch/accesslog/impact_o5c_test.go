package accesslog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestImpactO5cRequestCounters(t *testing.T) {
	// Not parallel: capture replaces the process's default logger.
	logged := capture(t)
	Handler("/search", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		NoteImpactO5c(r.Context(), ImpactO5cWork{Changes: "count,driver,walk", PostingsRead: 11,
			Lookups: 12, RowsChecked: 13, Rounds: 14, Statements: 15, TiedGroup: 16, CountRowsChecked: 17})
		NoteImpactO5c(r.Context(), ImpactO5cWork{Changes: "count,driver,walk", Lookups: 3})
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/search", nil))
	got := line(t, logged)
	carries(t, got, "o5c_changes=count,driver,walk", "o5c_postings_read=11", "o5c_lookups=15",
		"o5c_rows_checked=13", "o5c_rounds=14", "o5c_statements=15", "o5c_tied_group=16",
		"o5c_count_rows_checked=17", "o5c_count_fallback=false",
		"status=200 elapsed_ms=", " bytes=0 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0")
}

func TestImpactO5cZeroAndFailedRequestCounters(t *testing.T) {
	// Not parallel: capture replaces the process's default logger.
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			logged := capture(t)
			Handler("/search", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer NoteImpactO5c(r.Context(), ImpactO5cWork{Changes: "count", CountFallback: status != http.StatusOK})
				if status != http.StatusOK {
					NoteImpactO5c(r.Context(), ImpactO5cWork{Changes: "count", CountRowsChecked: 21})
				}
				w.WriteHeader(status)
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/search", nil))
			got := line(t, logged)
			carries(t, got, "o5c_changes=count", "o5c_postings_read=0", "o5c_lookups=0", "o5c_rows_checked=0",
				"o5c_rounds=0", "o5c_statements=0", "o5c_tied_group=0")
			if status == http.StatusOK {
				carries(t, got, "o5c_count_rows_checked=0", "o5c_count_fallback=false")
			} else {
				carries(t, got, "o5c_count_rows_checked=21", "o5c_count_fallback=true")
			}
		})
	}
}

func TestImpactO5cUnrelatedAndDetachedRequests(t *testing.T) {
	// Not parallel: capture replaces the process's default logger.
	NoteImpactO5c(context.Background(), ImpactO5cWork{Changes: "walk", RowsChecked: 999})
	for _, scorer := range []string{"ordinary", "O5", "O5b"} {
		t.Run(scorer, func(t *testing.T) {
			logged := capture(t)
			Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				NoteImpactO5c(Detached(r.Context()), ImpactO5cWork{Changes: "walk", RowsChecked: 999})
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			if got := line(t, logged); strings.Contains(got, "o5c_") {
				t.Fatalf("unnoted request carries O5c fields: %s", got)
			}
		})
	}
}

func TestImpactO5cConcurrentRequestCounters(t *testing.T) {
	// Not parallel: capture replaces the process's default logger.
	logged := capture(t)
	Handler("/search", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var writers sync.WaitGroup
		for range 20 {
			writers.Add(1)
			go func() {
				defer writers.Done()
				for range 100 {
					NoteImpactO5c(r.Context(), ImpactO5cWork{Changes: "walk", PostingsRead: 1, Lookups: 2,
						RowsChecked: 3, Rounds: 4, Statements: 5, TiedGroup: 6, CountRowsChecked: 7, CountFallback: true})
					NoteSearch(r.Context(), "key", "keyword")
					_, _ = Caller(r.Context())
				}
			}()
		}
		writers.Wait()
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/search", nil))
	carries(t, line(t, logged), "o5c_postings_read=2000", "o5c_lookups=4000", "o5c_rows_checked=6000",
		"o5c_rounds=8000", "o5c_statements=10000", "o5c_tied_group=12000",
		"o5c_count_rows_checked=14000", "o5c_count_fallback=true")
}
