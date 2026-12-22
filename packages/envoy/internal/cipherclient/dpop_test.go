// packages/envoy/internal/cipherclient/dpop_test.go

package cipherclient

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// TestAProofNamesItsTargetURIWithNoUserInfo: a request whose URL carries a user name and a
// password is signed for its target URI, which carries no userinfo (RFC 9110 Section 4.2.4), with
// no query and no fragment (RFC 9449 Section 4.2), so the password never goes out in a proof.
func TestAProofNamesItsTargetURIWithNoUserInfo(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var proofs []string
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		proofs = append(proofs, r.Header.Get("DPoP"))
		mu.Unlock()
		_, _ = io.WriteString(w, "{}")
	})
	const password = "hunter2"
	target, err := url.Parse(server + "/api/v1/whoami?limit=5")
	if err != nil {
		t.Fatal(err)
	}
	target.User = url.UserPassword("reader", password)
	caller := &http.Client{Transport: NewDPoPTransport(testKey(t), ownTransport(t))}
	response, err := caller.Get(target.String())
	if err != nil {
		t.Fatalf("GET %s: %v", target.Redacted(), err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(proofs) != 1 {
		t.Fatalf("the server received %d requests, want 1", len(proofs))
	}
	_, claims, err := decodeProof(proofs[0])
	if err != nil {
		t.Fatalf("the request carried the DPoP header %q, want a proof: %v", proofs[0], err)
	}
	htu, _ := claims["htu"].(string)
	if want := server + "/api/v1/whoami"; htu != want {
		t.Errorf("the proof names the URL %q, want the target URI %s with no user info", htu, want)
	}
}

func TestAKeyedPostDoesNotReplayBelowProofSigning(t *testing.T) {
	t.Parallel()
	type attempt struct{ connection, key, proof string }
	const key = "one-write"
	var mu sync.Mutex
	var warmed string
	var attempts []attempt
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			warmed = r.RemoteAddr
			w.WriteHeader(http.StatusNoContent)
			return
		}
		attempts = append(attempts, attempt{r.RemoteAddr, r.Header.Get("Idempotency-Key"), r.Header.Get("DPoP")})
		if len(attempts) == 1 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	client := &http.Client{Transport: NewDPoPTransport(testKey(t), ownTransport(t))}
	warm, err := client.Get(server)
	if err != nil {
		t.Fatal(err)
	}
	warm.Body.Close()
	write := func() error {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server, strings.NewReader(`{"work":"same"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Idempotency-Key", key)
		answer, err := client.Do(r)
		if answer != nil {
			answer.Body.Close()
		}
		return err
	}
	if err := write(); err == nil {
		t.Fatal("the HTTP transport hid a lost answer by replaying the signed request")
	}
	if err := write(); err != nil {
		t.Fatalf("retry with a fresh proof: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != 2 {
		t.Fatalf("the server received %d POSTs, want one per caller attempt", len(attempts))
	}
	if attempts[0].connection != warmed {
		t.Fatal("the lost answer did not use the warmed connection")
	}
	if attempts[0].key != key || attempts[1].key != key {
		t.Fatal("the caller's retry did not reuse the same idempotency key")
	}
	if attempts[0].proof == "" || attempts[1].proof == "" || attempts[0].proof == attempts[1].proof {
		t.Fatal("the caller's two attempts did not carry distinct proofs")
	}
}

// net/http resends a request with a body when the server never received it (a write that
// failed before any byte went, an HTTP/2 GOAWAY or REFUSED_STREAM) only through GetBody, and that
// resend's proof is unspent. So the signed request keeps GetBody unless it names an idempotency key.
func TestOnlyAKeyedSignedRequestGivesUpItsBodyForAResend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		header  string
		rewinds bool
	}{{"", true}, {"Idempotency-Key", false}, {"X-Idempotency-Key", false}} {
		var got *http.Request
		base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			got = r
			return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: r}, nil
		})
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://dispatch.example/api/v2/issues", strings.NewReader(`{"work":"same"}`))
		if err != nil {
			t.Fatal(err)
		}
		if row.header != "" {
			r.Header.Set(row.header, "one-write")
		}
		answer, err := NewDPoPTransport(testKey(t), base).RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		answer.Body.Close()
		if rewinds := got.GetBody != nil; rewinds != row.rewinds {
			t.Errorf("a POST with header %q reached the transport with GetBody set %v, want %v", row.header, rewinds, row.rewinds)
		}
		if r.GetBody == nil {
			t.Errorf("a POST with header %q lost the caller's own GetBody, which the nonce retry needs", row.header)
		}
	}
}
