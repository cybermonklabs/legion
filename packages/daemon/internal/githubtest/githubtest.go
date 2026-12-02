// Package githubtest is the scaffold of a GitHub fake a test writes for itself: an httptest server
// answering the handful of REST paths the code under test asks for, closed when the test ends. What
// every such fake does the same way — the server itself, the record it keeps of each request, the
// bearer gate, the JSON content type and the close — is Server's; what the test proves stays in the
// test's own handler: its switch, its default arm, and the state it keeps and reads. Unexpected is
// the default arm of a fake for which any request it did not plan for is a failure. GitRepository
// is a fake repository whose refs and commits are a real bare git repository's, for a test that
// reads with git what the code under test made on GitHub: its Handler is the arm of the test's
// switch that answers the REST reads and writes of that repository's branches, merges included,
// and the compare of two commits.
//
// A test uses githubtest where it scripts GitHub's REST answers to the paths its code reads, a
// refusal or a malformed answer among them. A test whose code runs a real git against GitHub's git
// endpoints, or reads GitHub's REST and GraphQL state about repositories, tokens, Apps and pull
// requests the test seeds, uses internal/fakegithub, which serves git's smart HTTP from real bare
// repositories beside those APIs.
package githubtest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Spec is what a fake GitHub server is made of beyond its own handler.
type Spec struct {
	// Token, when set, is the bearer every request must carry; one that does not gets 401.
	Token string
	// Record, when set, is called with each request before the handler, from the server's own
	// goroutine, so a recorder a test reads keeps a lock of its own.
	Record func(*http.Request)
	// Handle is the caller's own switch, its default arm included.
	Handle http.HandlerFunc
}

// Server starts a fake GitHub server and returns its URL; it is closed when the test or benchmark
// ends.
func Server(t testing.TB, spec Spec) string {
	t.Helper()
	return Serve(t, spec).URL
}

// Serve is Server for a fake that needs the server itself rather than its URL — its client, its
// handler, or a close of its own beside the one Serve registers.
func Serve(t testing.TB, spec Spec) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if spec.Record != nil {
			spec.Record(r)
		}
		if spec.Token != "" && r.Header.Get("Authorization") != "Bearer "+spec.Token {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		spec.Handle(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

// Unexpected answers a request the fake did not expect: it fails the test naming the method and
// path, and answers 404.
func Unexpected(t testing.TB, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
}
