// Package dispatchreadtest serves Dispatch's own answers to the broker's clients of Dispatch, from a
// sample that a test of Dispatch holds equal to what Dispatch answers.
package dispatchreadtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// callers names the reader that presents a credential of each scheme: the judge trades for a
// proof-bound token, and the broker's project reads present the broker's own account token.
var callers = map[string]string{"DPoP": "judge", "Bearer": "project-access"}

// Recorded serves the answers in testdata/file of the calling test's package, and gives the
// server's URL. It fails the test for a request that the sample does not hold, and for one that it
// holds and nobody made, which would leave an answer of Dispatch's unread.
func Recorded(t testing.TB, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatalf("read Dispatch's answers: %v", err)
	}
	var exchanges []struct {
		Caller  string          `json:"caller"`
		Request string          `json:"request"`
		Status  int             `json:"status"`
		Body    json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &exchanges); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}

	var mu sync.Mutex
	made := make([]bool, len(exchanges))
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for i, exchange := range exchanges {
			if !made[i] {
				t.Errorf("%s holds %s as %s, which the broker did not ask", file, exchange.Request, exchange.Caller)
			}
		}
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, _, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		caller, request := callers[scheme], r.Method+" "+r.RequestURI
		for i, exchange := range exchanges {
			if exchange.Caller != caller || exchange.Request != request {
				continue
			}
			mu.Lock()
			made[i] = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(exchange.Status)
			_, _ = w.Write(exchange.Body)
			return
		}
		t.Errorf("the broker asked Dispatch for %s as %q, which %s does not hold", request, caller, file)
		w.WriteHeader(http.StatusNotImplemented)
	}))
	t.Cleanup(server.Close)
	return server.URL
}
