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

func TestTokenTransportDropsOnlyCompleteInactiveTokenRefusals(t *testing.T) {
	t.Parallel()
	const notActive = `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		cutBody   bool
		usePlain  bool
		tokenFile bool
		wantDrop  bool
	}{
		{name: "broker coded 401", status: http.StatusUnauthorized, body: notActive, wantDrop: true},
		{name: "broker plain 401", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`},
		{name: "broker 403", status: http.StatusForbidden, body: `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"forbidden"}`},
		{name: "broker 200", status: http.StatusOK, body: `{"ok":true}`},
		{name: "broker truncated 401", status: http.StatusUnauthorized, body: notActive, cutBody: true},
		{name: "oversized complete JSON prefix", status: http.StatusUnauthorized, body: notActive + strings.Repeat(" ", refusalReadLimit)},
		{name: "plain transport coded 401", status: http.StatusUnauthorized, body: notActive, usePlain: true},
		{name: "token-file coded 401", status: http.StatusUnauthorized, body: notActive, tokenFile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
				return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 3600}
			})
			var mu sync.Mutex
			var presented []string
			server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				presented = append(presented, r.Header.Get("Authorization"))
				first := len(presented) == 1
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if !first {
					_, _ = io.WriteString(w, `{"ok":true}`)
					return
				}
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
			caller := &http.Client{Transport: rt}
			for range 2 {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server+"/v1/messages/publish", nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := caller.Do(req)
				if err != nil {
					t.Fatalf("request failed: %v", err)
				}
				_, _ = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			mu.Lock()
			defer mu.Unlock()
			if len(presented) != 2 {
				t.Fatalf("server received %d requests, want two caller-owned attempts", len(presented))
			}
			if changed := presented[0] != presented[1]; changed != tc.wantDrop {
				t.Fatalf("token presentation changed = %t, want %t", changed, tc.wantDrop)
			}
			wantTrades := 1
			if tc.wantDrop {
				wantTrades = 2
			}
			if tc.usePlain || tc.tokenFile {
				wantTrades = 0
			}
			if got := len(broker.Requests()); got != wantTrades {
				t.Fatalf("broker trades = %d, want %d", got, wantTrades)
			}
		})
	}
}

func TestARefusalWithAnotherCodeKeepsTheToken(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "token-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 3600}
	})
	const refusal = `{"code":"FORBIDDEN","error":"this caller may not read that"}`
	var mu sync.Mutex
	var presented []string
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		presented = append(presented, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, refusal)
	})
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatal(err)
	}
	caller := &http.Client{Transport: NewTokenTransport(client, ownTransport(t))}

	for range 2 {
		if status, body := presentTo(t, caller, server+"/api/v1/whoami"); status != http.StatusUnauthorized || body != refusal {
			t.Fatalf("the request was answered %d %q, want the server's 401 %q as it wrote it", status, body, refusal)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(presented) != 2 || presented[0] != "DPoP token-0" || presented[1] != "DPoP token-0" {
		t.Fatalf("the server was presented %q, want DPoP token-0 both times: a 401 with another code is not a sign the token ended", presented)
	}
	if trades := len(broker.Requests()); trades != 1 {
		t.Fatalf("the client traded %d times, want 1", trades)
	}
}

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

func TestATokenTransportPresentsTheLiveTokenWhileARenewalHangs(t *testing.T) {
	t.Parallel()
	hanging, release := make(chan struct{}), make(chan struct{})
	var hang sync.Once
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		if n == 0 {
			return 200, map[string]any{"access_token": "token-0", "token_type": "DPoP", "expires_in": 120}
		}
		hang.Do(func() { close(hanging) })
		<-release
		return 503, map[string]any{"error": "unavailable"}
	})
	t.Cleanup(func() { close(release) })
	var mu sync.Mutex
	var presented []string
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		presented = append(presented, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"kind":"agent"}`)
	})
	now := time.Now()
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), Now: func() time.Time { return now }, HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Token(t.Context()); err != nil {
		t.Fatalf("Token: %v", err)
	}
	go func() { _ = client.Run(t.Context(), func(context.Context, *Token) error { return nil }) }()
	testwait.Receive(t, "the renewal loop's trade to reach the broker", hanging)

	caller := &http.Client{Transport: NewTokenTransport(client, ownTransport(t))}
	ctx := testwait.Context(t)
	const requests = 3
	for range requests {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/api/v1/whoami", nil)
		if err != nil {
			t.Fatal(err)
		}
		answered := make(chan error, 1)
		go func() {
			response, err := caller.Do(req)
			if err == nil {
				response.Body.Close()
			}
			answered <- err
		}()
		if err := testwait.Receive(t, "the request to finish while the renewal remains held", answered); err != nil {
			t.Fatalf("the request answered %v, want the server's answer", err)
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

func TestATokenTransportWithNoBaseSendsOnTheDefaultTransport(t *testing.T) {
	t.Parallel()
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
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatal(err)
	}
	caller := &http.Client{Transport: NewTokenTransport(client, nil)}

	target := server + "/api/v1/whoami"
	if status, body := presentTo(t, caller, target); status != http.StatusOK || body != `{"kind":"agent"}` {
		t.Fatalf("the request was answered %d %q, want the server's 200", status, body)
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
