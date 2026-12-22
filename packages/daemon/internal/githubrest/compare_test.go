package githubrest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComparedCommitReadsPastTheFirstPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, lastPage string
		match, fails   bool
	}{
		{"a match on the next page", `{"total_commits":101,"commits":[{"sha":"later","commit":{"message":"authored"}}]}`, true, false},
		{"an ordinary commit on the next page", `{"total_commits":101,"commits":[{"sha":"later","commit":{"message":"other"}}]}`, false, false},
		{"a truncated comparison", `{"total_commits":100,"commits":[]}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/compare/base...head" {
					http.NotFound(w, r)
					return
				}
				switch r.URL.Query().Get("page") {
				case "1":
					messages := strings.Repeat(`{"sha":"early","commit":{"message":"other"}},`, 99) + `{"sha":"early","commit":{"message":"other"}}`
					_, _ = io.WriteString(w, `{"total_commits":101,"commits":[`+messages+`]}`)
				case "2":
					_, _ = io.WriteString(w, tc.lastPage)
				default:
					http.Error(w, "unexpected page", http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			matched, err := (Client{API: server.URL}).AnyComparedCommit(t.Context(), "base", "head", func(_ string, msg string) (bool, error) {
				return msg == "authored", nil
			})
			if matched != tc.match || (err != nil) != tc.fails {
				t.Fatalf("comparison = match %t, error %v; want match %t, error %t", matched, err, tc.match, tc.fails)
			}
		})
	}
}
