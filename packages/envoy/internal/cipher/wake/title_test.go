package wake

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestTitleReadsTheSessionsRegistryEntry: Title asks GET /v1/registry/<session> with the broker's
// own account token as its bearer, the session id escaped into one path segment, and answers the
// entry's title.
func TestTitleReadsTheSessionsRegistryEntry(t *testing.T) {
	t.Parallel()
	var path, bearer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, bearer = r.URL.EscapedPath(), r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(listenerwire.SessionInfo{SessionID: "ses/a", Title: "the owner proxy"})
	}))
	defer srv.Close()

	e := Envoy{URL: srv.URL, Account: staticAccount("tok"), HTTP: srv.Client()}
	if got := e.Title(context.Background(), "ses/a"); got != "the owner proxy" {
		t.Fatalf("Title = %q, want the entry's title", got)
	}
	if path != "/v1/registry/ses%2Fa" || bearer != "Bearer tok" {
		t.Fatalf("Title asked %s with Authorization %q, want /v1/registry/ses%%2Fa with the account token", path, bearer)
	}
}

// TestTitleAnswersNothingOnAFailure: a session Envoy does not hold (404) answers "" and logs
// nothing; a 500, a body it cannot read, an unreachable listener and an account token it cannot
// read each answer "" and log a warning.
func TestTitleAnswersNothingOnAFailure(t *testing.T) {
	answering := func(t *testing.T, status int, body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, c := range []struct {
		name    string
		url     func(t *testing.T) string
		account *accountTokens
		warns   bool
	}{
		{"a session Envoy does not hold", func(t *testing.T) string { return answering(t, http.StatusNotFound, `{"error":"no such session"}`) }, staticAccount("tok"), false},
		{"a listener that fails", func(t *testing.T) string { return answering(t, http.StatusInternalServerError, "") }, staticAccount("tok"), true},
		{"a body it cannot read", func(t *testing.T) string { return answering(t, http.StatusOK, "not json") }, staticAccount("tok"), true},
		{"an unreachable listener", func(t *testing.T) string { return "http://" + testport.Refused(t) }, staticAccount("tok"), true},
		{"an account token it cannot read", func(t *testing.T) string { return answering(t, http.StatusOK, `{"title":"x"}`) }, &accountTokens{err: errors.New("the token file is missing")}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var records []slog.Record
			logtest.SetDefault(t, capturingHandler{records: &records})
			e := Envoy{URL: c.url(t), Account: c.account, HTTP: &http.Client{}}
			if got := e.Title(context.Background(), "ses-a"); got != "" {
				t.Fatalf("Title = %q, want none", got)
			}
			if warned := len(records) > 0 && records[0].Level == slog.LevelWarn; warned != c.warns {
				t.Fatalf("Title logged %d records (warned %v), want a warning %v", len(records), warned, c.warns)
			}
		})
	}
}
