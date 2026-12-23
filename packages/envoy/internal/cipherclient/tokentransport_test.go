// packages/envoy/internal/cipherclient/tokentransport_test.go

package cipherclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnInactiveTokenIsDroppedAndTradedAgain: a server that answers one 401
// BROKER_TOKEN_NOT_ACTIVE, as Dispatch answers a token the broker ended before it lapsed, makes the
// next request carry a token traded afresh rather than the one it refused, which the client would
// otherwise present until its renewal came due. The refusal reaches the caller as the server
// wrote it, body and all.
func TestAnInactiveTokenIsDroppedAndTradedAgain(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 3600}
	})
	const refusal = `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"the secrets broker does not hold this access token as live"}`
	var mu sync.Mutex
	var presented []string
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		presented = append(presented, r.Header.Get("Authorization"))
		first := len(presented) == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, refusal)
			return
		}
		_, _ = io.WriteString(w, `{"kind":"agent"}`)
	})
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatal(err)
	}
	caller := &http.Client{Transport: NewTokenTransport(client, ownTransport(t))}

	if status, body := presentTo(t, caller, server+"/api/v1/whoami"); status != http.StatusUnauthorized || body != refusal {
		t.Fatalf("the first request was answered %d %q, want the server's 401 %q as it wrote it", status, body, refusal)
	}
	if status, body := presentTo(t, caller, server+"/api/v1/whoami"); status != http.StatusOK || body != `{"kind":"agent"}` {
		t.Fatalf("the second request was answered %d %q, want 200", status, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(presented) != 2 || presented[0] != "DPoP token-0" || presented[1] != "DPoP token-1" {
		t.Fatalf("the server was presented %q, want DPoP token-0 and then the token traded after its refusal, DPoP token-1", presented)
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Fatalf("the client traded %d times, want 2: once for each token", trades)
	}
}

// TestTokenTransportMarksOnlyCompleteInactiveTokenRefusals verifies that TokenInvalidated is true
// only when tokenTransport dropped its exact presented token on a complete coded 401
// BROKER_TOKEN_NOT_ACTIVE, never on 200, plain 401, 403, truncated 401, a non-token transport, or
// a token-file client's coded 401, whose next request reads the same file again.
func TestTokenTransportMarksOnlyCompleteInactiveTokenRefusals(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 3600}
	})
	const notActive = `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		cutBody    bool
		usePlain   bool
		tokenFile  bool
		wantMarked bool
	}{
		{name: "broker coded 401", status: http.StatusUnauthorized, body: notActive, wantMarked: true},
		{name: "broker plain 401", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, wantMarked: false},
		{name: "broker 403", status: http.StatusForbidden, body: `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"forbidden"}`, wantMarked: false},
		{name: "broker 200", status: http.StatusOK, body: `{"ok":true}`, wantMarked: false},
		{name: "broker truncated 401", status: http.StatusUnauthorized, body: notActive, cutBody: true, wantMarked: false},
		{name: "oversized complete JSON prefix", status: http.StatusUnauthorized, body: notActive + strings.Repeat(" ", refusalReadLimit), wantMarked: false},
		{name: "plain transport coded 401", status: http.StatusUnauthorized, body: notActive, usePlain: true, wantMarked: false},
		{name: "token-file coded 401", status: http.StatusUnauthorized, body: notActive, tokenFile: true, wantMarked: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tc.cutBody {
					w.Header().Set("Content-Length", "200")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
						}
					}
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			var rt http.RoundTripper = ownTransport(t)
			switch {
			case tc.tokenFile:
				env := tokenFileEnv(t)
				replaceTokenFile(t, env["CIPHER_TOKEN_FILE"], "file-token", env[SessionVar], time.Now().Add(time.Hour))
				rt = NewTokenTransport(tokenFileClient(t, env, false, ""), ownTransport(t))
			case !tc.usePlain:
				client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
				if err != nil {
					t.Fatal(err)
				}
				rt = NewTokenTransport(client, ownTransport(t))
			}
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server+"/v1/messages/publish", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := (&http.Client{Transport: rt}).Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()
			_, _ = io.ReadAll(resp.Body)
			if got := TokenInvalidated(resp); got != tc.wantMarked {
				t.Fatalf("TokenInvalidated(resp) = %t, want %t", got, tc.wantMarked)
			}
		})
	}
}

// TestAFailedTradeSendsNothing: a request whose token the broker will not trade for answers the
// broker's refusal and never reaches the server, so no request goes out without a token.
func TestAFailedTradeSendsNothing(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 400, map[string]any{"error": "invalid_grant", "error_description": "no entry lists this account"}
	})
	var sent atomic.Int64
	server := newRawServer(t, func(http.ResponseWriter, *http.Request) { sent.Add(1) })
	caller := &http.Client{Transport: NewTokenTransport(refusalClient(t, broker), ownTransport(t))}

	response, err := caller.Get(server + "/api/v1/whoami")
	if err == nil {
		response.Body.Close()
	}
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Description != "no entry lists this account" {
		t.Fatalf("the request answered %v, want the broker's refusal", err)
	}
	if n := sent.Load(); n != 0 {
		t.Fatalf("the server received %d requests, want none: the trade failed", n)
	}
}

// TestATokenTransportPresentsTheLiveTokenWhileARenewalHangs: a client whose renewal loop is stuck
// on a trade the broker never answers still sends each request at once, presenting the token in
// hand, which is good for minutes yet, rather than queue behind a renewal the request does not
// need.
func TestATokenTransportPresentsTheLiveTokenWhileARenewalHangs(t *testing.T) {
	t.Parallel()
	hanging, release := make(chan struct{}), make(chan struct{})
	var hang sync.Once
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		if n == 0 {
			// Two minutes: live through every request below, whatever the hung renewal does.
			return 200, map[string]any{"access_token": "token-0", "token_type": "DPoP", "expires_in": 120}
		}
		hang.Do(func() { close(hanging) })
		<-release
		return 503, map[string]any{"error": "unavailable"}
	})
	// The stub's server waits for its handlers when it closes, so the hung trade is released first:
	// this cleanup, registered after the stub's own, runs before it.
	t.Cleanup(func() { close(release) })
	var mu sync.Mutex
	var presented []string
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		presented = append(presented, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"kind":"agent"}`)
	})
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Token(t.Context()); err != nil {
		t.Fatalf("Token: %v", err)
	}
	// The renewal loop trades at once, as it does on its first pass whatever the token in hand,
	// and hangs there.
	go func() { _ = client.Run(t.Context(), func(context.Context, *Token) error { return nil }) }()
	testwait.Receive(t, "the renewal loop's trade to reach the broker", hanging)

	caller := &http.Client{Transport: NewTokenTransport(client, ownTransport(t))}
	const requests = 3
	for range requests {
		answered := make(chan error, 1)
		go func() {
			response, err := caller.Get(server + "/api/v1/whoami")
			if err == nil {
				response.Body.Close()
			}
			answered <- err
		}()
		select {
		case err := <-answered:
			if err != nil {
				t.Fatalf("the request answered %v, want the server's answer", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the request waited on the hung renewal, though the token in hand is live for minutes yet")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(presented) != requests {
		t.Fatalf("the server received %d requests, want %d", len(presented), requests)
	}
	for _, authorization := range presented {
		if authorization != "DPoP token-0" {
			t.Fatalf("the server was presented %q, want each request to carry the token in hand, DPoP token-0", presented)
		}
	}
	if trades := len(broker.Requests()); trades != 2 {
		t.Fatalf("the broker saw %d trades, want 2: the first, and the renewal that hangs", trades)
	}
}

// TestATokenTransportWithNoBaseSendsOnTheDefaultTransport: NewTokenTransport given no base sends
// its request on http.DefaultTransport, the default its nil base stands for, and the request
// reaches the server carrying the token the broker minted as `Authorization: DPoP <token>` beside
// a DPoP proof of the request's own URL, rather than failing for want of a transport.
//
//nolint:paralleltest // it writes http.DefaultTransport, the default NewTokenTransport's nil base stands for
func TestATokenTransportWithNoBaseSendsOnTheDefaultTransport(t *testing.T) {
	const minted = "token-for-the-default-transport"
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": minted, "token_type": "DPoP", "expires_in": 3600}
	})
	var mu sync.Mutex
	var authorizations, proofs []string
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		proofs = append(proofs, r.Header.Get("DPoP"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"kind":"agent"}`)
	})
	// NewTokenTransport reads http.DefaultTransport as it is built, so the count goes in before it,
	// and after the servers, so that the restore runs before they close (t.Cleanup runs last first).
	saved := http.DefaultTransport
	var carried atomic.Int64
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		carried.Add(1)
		return saved.RoundTrip(r)
	})
	t.Cleanup(func() { http.DefaultTransport = saved })
	// Only the presented request takes the nil base: the client trades on a transport of the
	// test's own.
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatal(err)
	}
	caller := &http.Client{Transport: NewTokenTransport(client, nil)}

	target := server + "/api/v1/whoami"
	if status, body := presentTo(t, caller, target); status != http.StatusOK || body != `{"kind":"agent"}` {
		t.Fatalf("the request was answered %d %q, want the server's 200", status, body)
	}
	if n := carried.Load(); n != 1 {
		t.Fatalf("http.DefaultTransport carried %d requests, want 1: the presented request", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(authorizations) != 1 {
		t.Fatalf("the server received %d requests, want 1", len(authorizations))
	}
	if want := "DPoP " + minted; authorizations[0] != want {
		t.Errorf("the server was presented %q, want the token the broker minted, %q", authorizations[0], want)
	}
	if _, claims, err := decodeProof(proofs[0]); err != nil {
		t.Errorf("the request carried the DPoP header %q, want a proof: %v", proofs[0], err)
	} else if claims["htu"] != target {
		t.Errorf("the request's proof names the URL %v, want the request's own, %s", claims["htu"], target)
	}
}

// presentTo sends GET target through caller, answering the status and the body.
func presentTo(t *testing.T, caller *http.Client, target string) (int, string) {
	t.Helper()
	response, err := caller.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of GET %s: %v", target, err)
	}
	return response.StatusCode, string(body)
}
