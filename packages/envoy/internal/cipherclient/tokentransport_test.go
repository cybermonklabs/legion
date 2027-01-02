package cipherclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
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
		return 400, map[string]any{"error": "invalid_request", "error_description": refusalBody}
	})
	var sent atomic.Int64
	server := newRawServer(t, func(http.ResponseWriter, *http.Request) { sent.Add(1) })
	caller := &http.Client{Transport: NewTokenTransport(refusalClient(t, broker), ownTransport(t))}

	response, err := caller.Get(server + "/api/v1/whoami")
	if err == nil {
		response.Body.Close()
	}
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.Description != refusalBody {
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

func TestAnArmedTokenTransportStopsWaitingToDropWhenItsRequestEnds(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	trading, release := make(chan context.Context, 1), make(chan struct{})
	var trades atomic.Int64
	exchange := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		n := trades.Add(1) - 1
		if n == 1 {
			trading <- r.Context()
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: r,
			Body: io.NopCloser(strings.NewReader(`{"access_token":"token-` + strconv.FormatInt(n, 10) + `","token_type":"DPoP","expires_in":3600}`))}, nil
	})
	client, err := NewWithTimeouts(Config{BrokerURL: cipheraddr.New("https://broker.example"), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: exchange}}, fake)
	if err != nil {
		t.Fatal(err)
	}
	if token, err := client.Token(t.Context()); err != nil || token.AccessToken != "token-0" {
		t.Fatalf("the first Token = %+v, %v; want token-0", token, err)
	}
	loop, stopLoop := context.WithCancel(testwait.Context(t))
	renewed, loopReturned := make(chan *Token, 1), make(chan struct{})
	releaseRenewal := sync.OnceFunc(func() { close(release) })
	var loopErr error
	t.Cleanup(func() {
		stopLoop()
		releaseRenewal()
		testwait.ReceiveInCleanup(t, "the renewal loop to stop after its trade is released", loopReturned)
	})
	go func() {
		defer close(loopReturned)
		loopErr = client.Run(loop, func(_ context.Context, token *Token) error {
			renewed <- token
			stopLoop()
			return nil
		})
	}()
	trade := testwait.Receive(t, "the renewal to hold its trade at the broker", trading)

	const refusal = `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"the secrets broker does not hold this access token as live"}`
	presented := make(chan string, 2)
	reader := NewTokenTransport(client, roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		presented <- r.Header.Get("Authorization")
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(refusal))}, nil
	}))
	type answer struct {
		response *http.Response
		err      error
	}
	read := func(ctx context.Context) <-chan answer {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://dispatch.example/api/v1/whoami", nil)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan answer, 1)
		go func() {
			response, err := reader.RoundTrip(req)
			result <- answer{response, err}
		}()
		return result
	}
	checkRefusal := func(got answer) {
		t.Helper()
		if got.err != nil {
			t.Fatalf("RoundTrip = %v; want the server's inactive-token refusal", got.err)
		}
		defer got.response.Body.Close()
		body, err := io.ReadAll(got.response.Body)
		if err != nil || got.response.StatusCode != http.StatusUnauthorized || string(body) != refusal {
			t.Fatalf("the reader answered %d %q, %v; want the server's unchanged 401 %q", got.response.StatusCode, body, err, refusal)
		}
	}
	parent, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	result := read(parent)
	if authorization := testwait.Receive(t, "the reader to present its live token while renewal is held", presented); authorization != "DPoP token-0" {
		t.Fatalf("the reader presented %q; want DPoP token-0", authorization)
	}
	cancel()
	checkRefusal(testwait.Receive(t, "the reader's inactive-token refusal before its renewal is released", result))
	if token := client.live(); token != nil {
		t.Fatalf("the canceled invalidation left %+v; want the refused token dropped while renewal holds the gate", token)
	}
	if trade.Err() != nil || trades.Load() != 2 {
		t.Fatalf("the renewal's context is %v after %d trades; want the held renewal still live and no other trade", trade.Err(), trades.Load())
	}

	releaseRenewal()
	if token := testwait.Receive(t, "the renewal's fresh token after its trade is released", renewed); token.AccessToken != "token-1" {
		t.Fatalf("the renewal handed its caller %+v; want token-1", token)
	}
	testwait.Receive(t, "the renewal loop to return on cancellation", loopReturned)
	if loopErr != nil {
		t.Fatalf("Run = %v; want nil on cancellation", loopErr)
	}
	if token := client.live(); token == nil || token.AccessToken != "token-1" {
		t.Fatalf("the completed renewal left %+v; want its replacement token", token)
	}
	client.Drop(&Token{AccessToken: "token-0"})
	if token := client.live(); token == nil || token.AccessToken != "token-1" {
		t.Fatalf("dropping the earlier refused token left %+v; want the replacement token preserved", token)
	}
	client.armedMu.Lock()
	canceled, cancelDrop := context.WithCancel(t.Context())
	cancelDrop()
	client.drop(canceled, &Token{AccessToken: "token-0"})
	client.armedMu.Unlock()
	if token := client.live(); token == nil || token.AccessToken != "token-1" {
		t.Fatalf("the canceled earlier-token drop left %+v; want the replacement token preserved", token)
	}
	result = read(testwait.Context(t))
	checkRefusal(testwait.Receive(t, "a live reader to drop the renewed token after the gate is released", result))
	if authorization := testwait.Receive(t, "the later reader's presented token", presented); authorization != "DPoP token-1" {
		t.Fatalf("the later reader presented %q; want DPoP token-1", authorization)
	}
	if token := client.live(); token != nil {
		t.Fatalf("the live reader kept %+v after its inactive-token refusal; want it dropped", token)
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("the completed trades left sender timers armed at %v", armed)
	}
}

func TestACanceledInvalidationSurvivesARetryableHeldTradeFailure(t *testing.T) {
	t.Parallel()
	fake := clocktest.Held()
	var now atomic.Int64
	now.Store(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	trading, release := make(chan context.Context, 1), make(chan struct{})
	var trades atomic.Int64
	exchange := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close()
		n := trades.Add(1) - 1
		if n == 1 {
			trading <- r.Context()
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Request: r,
				Body: io.NopCloser(strings.NewReader(`{"error":"temporarily_unavailable"}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: r,
			Body: io.NopCloser(strings.NewReader(`{"access_token":"token-` + strconv.FormatInt(n, 10) + `","token_type":"DPoP","expires_in":3600}`))}, nil
	})
	client, err := NewWithTimeouts(Config{
		BrokerURL: cipheraddr.New("https://broker.example"), Key: testKey(t), Subject: projectedStub(),
		HTTP: &http.Client{Transport: exchange}, Now: func() time.Time { return time.Unix(0, now.Load()) },
	}, fake)
	if err != nil {
		t.Fatal(err)
	}
	first, err := client.Token(t.Context())
	if err != nil || first == nil || first.AccessToken != "token-0" {
		t.Fatalf("the first Token = %+v, %v; want token-0", first, err)
	}
	const refusal = `{"code":"BROKER_TOKEN_NOT_ACTIVE"}`
	presented, refuse := make(chan string, 1), make(chan struct{})
	releaseRefusal := sync.OnceFunc(func() { close(refuse) })
	reader := NewTokenTransport(client, roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		presented <- r.Header.Get("Authorization")
		<-refuse
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
			Body: io.NopCloser(strings.NewReader(refusal))}, nil
	}))
	parent, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	request, err := http.NewRequestWithContext(parent, http.MethodGet, "https://dispatch.example/api/v1/whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		token *Token
		err   error
	}
	readReturned, holderReturned := make(chan struct{}), make(chan struct{})
	var response *http.Response
	var readErr error
	var holder answer
	releaseTrade := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		releaseRefusal()
		releaseTrade()
		testwait.ReceiveInCleanup(t, "the refused reader to return", readReturned)
	})
	go func() {
		defer close(readReturned)
		response, readErr = reader.RoundTrip(request)
	}()
	if got := testwait.Receive(t, "the reader to present the first token", presented); got != "DPoP token-0" {
		t.Errorf("the reader presented %q; want DPoP token-0", got)
	}
	now.Store(first.Expiry.Add(-5 * time.Second).UnixNano())
	go func() {
		defer close(holderReturned)
		holder.token, holder.err = client.Token(testwait.Context(t))
	}()
	t.Cleanup(func() {
		releaseTrade()
		testwait.ReceiveInCleanup(t, "the held trade to return", holderReturned)
	})
	trade := testwait.Receive(t, "the concurrent refresh in the token's last five seconds", trading)
	cancel()
	releaseRefusal()
	testwait.Receive(t, "the canceled reader's refusal before releasing the trade", readReturned)
	if readErr != nil {
		t.Fatal(readErr)
	}
	body, bodyErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if bodyErr != nil || response.StatusCode != http.StatusUnauthorized || string(body) != refusal {
		t.Errorf("the reader answered %d %q, %v; want the unchanged 401 %q", response.StatusCode, body, bodyErr, refusal)
	}
	if trade.Err() != nil || trades.Load() != 2 {
		t.Errorf("the holder's context = %v after %d trades; want its single refresh still live", trade.Err(), trades.Load())
	}
	releaseTrade()
	testwait.Receive(t, "the retryably failed refresh to return", holderReturned)
	var unavailable *UnavailableError
	if holder.token != nil || !errors.As(holder.err, &unavailable) {
		t.Errorf("the failed refresh returned %+v, %v; want no refused token and the retryable failure", holder.token, holder.err)
	}
	later, err := client.Token(t.Context())
	if err != nil || later == nil || later.AccessToken != "token-2" || trades.Load() != 3 {
		t.Errorf("the next Token = %+v, %v after %d trades; want a fresh token-2", later, err, trades.Load())
	}
	if armed := fake.Armed(); len(armed) != 0 {
		t.Errorf("the completed trades left sender timers armed at %v", armed)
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

// Not parallel: the session credential uses the shared HTTP client transport.
func TestBothTransportsAgreeWhetherATokenIsNotActive(t *testing.T) {
	const notActive = `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"the secrets broker does not hold this access token as live"}`
	const target = "https://example.test"
	for _, row := range []struct {
		name, mediaType string
		status          int
		dropped         bool
	}{
		{"401 JSON", "application/json; charset=utf-8", http.StatusUnauthorized, true},
		{"401 problem JSON", "application/problem+json", http.StatusUnauthorized, true},
		{"401 text with the same words", "text/plain; charset=utf-8", http.StatusUnauthorized, false},
		{"403 JSON", "application/json", http.StatusForbidden, false},
		{"200 JSON", "application/json", http.StatusOK, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers := func() http.RoundTripper {
				sent := 0
				return roundtrip.Func(func(*http.Request) (*http.Response, error) {
					if sent++; sent > 1 {
						return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
					}
					return &http.Response{StatusCode: row.status, Header: http.Header{"Content-Type": {row.mediaType}}, Body: io.NopCloser(strings.NewReader(notActive))}, nil
				})
			}
			tokenBroker := newStubBroker(t, credentialAnswer)
			client, err := New(Config{BrokerURL: tokenBroker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
			if err != nil {
				t.Fatal(err)
			}
			brokerTransport := NewTokenTransport(client, answers())
			for range 2 {
				if _, err := credentialCall(t.Context(), brokerTransport, target+"/service"); err != nil {
					t.Fatal("broker token transport request failed")
				}
			}
			sessionBroker := newStubBroker(t, credentialAnswer)
			session := credentialFixture(t, SessionCredentialConfig{Origin: target, Getenv: getenvOf(map[string]string{"AGENT_SECRETS_URL": sessionBroker.URL()})})
			if _, err := credentialCall(t.Context(), session.Transport(answers()), target+"/service"); err != nil {
				t.Fatal("session credential request failed")
			}
			brokerDropped, sessionDropped := len(tokenBroker.Requests()) == 2, len(sessionBroker.Requests()) == 2
			if brokerDropped != row.dropped || sessionDropped != row.dropped {
				t.Errorf("the broker token transport dropped the token %t and the session credential dropped it %t, want both %t", brokerDropped, sessionDropped, row.dropped)
			}
		})
	}
}

func TestBrokerSideCallsRefuseRedirectsByOneRule(t *testing.T) {
	t.Parallel()
	for _, site := range []struct {
		name string
		call func(ctx context.Context, client *http.Client, target string) (int, error)
	}{
		{"the pool's Google call", func(ctx context.Context, client *http.Client, target string) (int, error) {
			err := postGoogle(ctx, client, target, "", []byte("{}"), &struct{}{})
			var answered *googleidentity.StatusError
			if errors.As(err, &answered) {
				return answered.Status, nil
			}
			return 0, err
		}},
		{"the shared redirect rule", func(ctx context.Context, client *http.Client, target string) (int, error) {
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader("{}"))
			if err != nil {
				return 0, err
			}
			response, err := redirects.Refused(client).Do(request)
			if err != nil {
				return 0, err
			}
			_ = response.Body.Close()
			return response.StatusCode, nil
		}},
	} {
		for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			t.Run(site.name+" "+strconv.Itoa(status), func(t *testing.T) {
				t.Parallel()
				var followed atomic.Int32
				elsewhere := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
					followed.Add(1)
					_, _ = io.WriteString(w, "{}")
				})
				origin := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, elsewhere+"/next", status)
				})
				got, err := site.call(t.Context(), &http.Client{Transport: ownTransport(t)}, origin+"/call")
				if err != nil || got != status || followed.Load() != 0 {
					t.Errorf("%s answered %d with error %t after %d requests reached the redirect's target; want the %d itself and no request there", site.name, got, err != nil, followed.Load(), status)
				}
			})
		}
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

func TestTheTokenFilesTransportRefusesItsSettingsAtConstruction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	token, key := filepath.Join(dir, "token.txt"), filepath.Join(dir, "key.pem")
	credentialFileWrite(t, token, []byte("example-one\n"))
	credentialFileWrite(t, key, credentialPEM(t, testKey(t)))
	resolved := func(env map[string]string) TokenFiles {
		t.Helper()
		env["DISPATCH_BROKER_TOKEN_FILE"], env["DISPATCH_BROKER_DPOP_KEY_FILE"] = token, key
		files, set, err := DispatchTokenFiles(func(name string) string { return env[name] })
		if !set || err != nil {
			t.Fatal("the resolver refused the fixture settings")
		}
		return files
	}
	const public, service = "https://dispatch.example", "http://dispatch.namespace.svc.cluster.local"
	for _, row := range []struct {
		name   string
		files  TokenFiles
		target string
		accept bool
	}{
		{"the resolver's public URL", resolved(map[string]string{"DISPATCH_URL": public + "/api"}), public + "/api/issues", true},
		{"the resolver's Service URL", resolved(map[string]string{"DISPATCH_URL": service + "/api", "DISPATCH_PUBLIC_URL": public}), service + "/api/issues", true},
		{"no token file", TokenFiles{KeyFile: key, URL: public}, public + "/issues", false},
		{"no key file", TokenFiles{TokenFile: token, URL: public}, public + "/issues", false},
		{"no URL", TokenFiles{TokenFile: token, KeyFile: key}, public + "/issues", false},
		{"a URL that is not http or https", TokenFiles{TokenFile: token, KeyFile: key, URL: "file:///dispatch"}, public + "/issues", false},
		{"a proof origin with a path", TokenFiles{TokenFile: token, KeyFile: key, URL: service, ProofOrigin: public + "/api"}, service + "/issues", false},
		{"a proof origin that is not http or https", TokenFiles{TokenFile: token, KeyFile: key, URL: service, ProofOrigin: "ftp://dispatch.example"}, service + "/issues", false},
		{"a proof origin on port zero", TokenFiles{TokenFile: token, KeyFile: key, URL: service, ProofOrigin: public + ":0"}, service + "/issues", false},
		{"a proof origin beside a URL off a Service name", TokenFiles{TokenFile: token, KeyFile: key, URL: "https://elsewhere.example", ProofOrigin: public}, "https://elsewhere.example/issues", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var sent atomic.Int64
			transport, err := NewTokenFilesTransport(row.files, roundtrip.Func(func(*http.Request) (*http.Response, error) {
				sent.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}))
			if row.accept {
				if err != nil || transport == nil {
					t.Fatalf("construction refused settings the resolver returned: error %t, transport %t", err != nil, transport != nil)
				}
				if status, err := credentialCall(t.Context(), transport, row.target); err != nil || status != http.StatusOK || sent.Load() != 1 {
					t.Errorf("a request with the resolver's settings gave status %d, error %t and %d requests; want 200, no error and 1", status, err != nil, sent.Load())
				}
				return
			}
			if err == nil || transport != nil {
				requests := int64(-1)
				if transport != nil {
					_, _ = credentialCall(t.Context(), transport, row.target)
					requests = sent.Load()
				}
				t.Errorf("construction returned error %t and transport %t, and a request through that transport made %d requests; want a refusal at construction", err != nil, transport != nil, requests)
			}
		})
	}
}
