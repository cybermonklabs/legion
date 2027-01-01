package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDispatchGetNamesTheReadByItsPath(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if query := r.URL.Query(); r.URL.Path != "/api/v2/merge-bot/journal" || query.Get("repo") != "acme/widgets" || query.Get("day") != "2026-12-07" {
			t.Errorf("unexpected request %s", r.URL)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer refused":
			http.Error(w, "forbidden", http.StatusForbidden)
		case "Bearer garbled":
			_, _ = w.Write([]byte("{"))
		case "Bearer good":
			_, _ = w.Write([]byte(`{"entries":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	for _, tc := range []struct{ name, url, token, want string }{
		{"no URL", "", "", "DISPATCH_URL is unset for merge-bot/journal"},
		{"absent", server.URL, "", "Dispatch merge-bot/journal: HTTP 404"},
		{"refused", server.URL, "refused", "Dispatch merge-bot/journal: HTTP 403"},
		{"not JSON", server.URL, "garbled", "Dispatch merge-bot/journal: invalid JSON"},
		{"answered", server.URL, "good", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &apiClient{http: server.Client(), dispatch: tc.url, dispatchToken: tc.token}
			var journal struct {
				Entries []writerJournalRow `json:"entries"`
			}
			err := c.dispatchGet(t.Context(), "journal", "acme/widgets", "2026-12-07", &journal)
			if got := errorText(err); got != tc.want {
				t.Errorf("error %q, want %q", got, tc.want)
			}
		})
	}
}

// The target reports are read at Dispatch's internal address. A Dispatch that does not serve it
// answers 404, which stays an error: the check never reads an older server as a commit with no batch.
func TestDispatchTargetReportsAskTheInternalAddress(t *testing.T) {
	t.Parallel()
	const commit = "2222222222222222222222222222222222222222"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if query := r.URL.Query(); r.URL.Path != "/api/internal/merges" || len(query) != 3 ||
			query.Get("kind") != "target_reports" || query.Get("repo") != "acme/widgets" || query.Get("commit") != commit {
			t.Errorf("unexpected request %s", r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer good" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"items":[],"total":0,"next":null}`))
	}))
	t.Cleanup(server.Close)
	for _, tc := range []struct{ name, token, want string }{
		{"an older Dispatch", "", "Dispatch /api/internal/merges: HTTP 404"},
		{"answered", "good", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &apiClient{http: server.Client(), dispatch: server.URL, dispatchToken: tc.token}
			raw, err := c.dispatchTargetReportsRaw(t.Context(), "acme/widgets", commit)
			if got := errorText(err); got != tc.want {
				t.Fatalf("error %q, want %q", got, tc.want)
			}
			if tc.want == "" {
				if batches, g := readTargetReports("the target-report route", raw); len(batches) != 0 || len(g) != 0 {
					t.Errorf("read %d batches and gaps %v from an empty page, want none", len(batches), g)
				}
			}
		})
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
