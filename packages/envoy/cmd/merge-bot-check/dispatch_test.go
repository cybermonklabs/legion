package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestDispatchGetNamesTheReadByItsPath holds the errors writer, goal and private-names report for
// a merge-bot read Dispatch does not answer: each names the read by its path below /api/v2/.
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

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
