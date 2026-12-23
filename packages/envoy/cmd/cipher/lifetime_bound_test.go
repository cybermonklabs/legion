// lifetime_bound_test.go drives a GRANT_REQUIRES_LIFETIME refusal, with and without the bound a
// broker names in max_lifetime_seconds, to this client's error.
package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

// If this test fails because it is brittle, delete it.
// TestALifetimeRefusalNamesItsBoundAndReadsAsBefore: the refusal of a broker that names the bound
// carries it to errors.As as a *cipherclient.LifetimeBoundError, and reads, code, words and all,
// exactly as the same refusal of a broker from before the member, which carries no bound. Beside
// an address that is not clean the refusal still prints its status alone, and the bound, a
// number, is read all the same.
func TestALifetimeRefusalNamesItsBoundAndReadsAsBefore(t *testing.T) {
	t.Parallel()
	const words = "a requested secret requires a shorter grant lifetime: HOUR_KEY allows at most 1h; ask with agent-secrets --ttl 1h"
	const before = `{"code":"GRANT_REQUIRES_LIFETIME","error":"` + words + `","answer_id":"answer-1"}`
	const named = `{"code":"GRANT_REQUIRES_LIFETIME","error":"` + words + `","max_lifetime_seconds":3600,"answer_id":"answer-1"}`
	refusalOf := func(t *testing.T, body string, credential bool) *apiError {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		base := srv.URL
		if credential {
			base = strings.Replace(base, "http://", "http://user:demopass9z-not-a-secret@", 1)
		}
		_, err := newClient(cipheraddr.New(base)).do(context.Background(), http.MethodPost, srv.URL+"/v1/requests", []byte(`{}`), nil)
		var refusal *apiError
		if !errors.As(err, &refusal) {
			t.Fatalf("the refusal read as %v, want an *apiError", err)
		}
		return refusal
	}
	for _, credential := range []bool{false, true} {
		old, current := refusalOf(t, before, credential), refusalOf(t, named, credential)
		if old.Error() != current.Error() || old.Code != current.Code || old.Status != current.Status {
			t.Errorf("credential %v: the refusal naming its bound reads %q (%s %d), want %q (%s %d) as before", credential, current.Error(), current.Code, current.Status, old.Error(), old.Code, old.Status)
		}
		if !credential && current.Error() != words+" (GRANT_REQUIRES_LIFETIME) (answer answer-1)" {
			t.Errorf("the refusal reads %q, want the broker's words, code and answer id", current.Error())
		}
		var bound *cipherclient.LifetimeBoundError
		if !errors.As(current, &bound) || bound.MaxLifetimeSeconds != 3600 {
			t.Errorf("credential %v: errors.As read the bound %v from %q, want 3600 seconds", credential, bound, current.Error())
		}
		if errors.As(old, &bound) {
			t.Errorf("credential %v: the refusal of a broker from before the member read the bound %d, want none", credential, bound.MaxLifetimeSeconds)
		}
	}
}
