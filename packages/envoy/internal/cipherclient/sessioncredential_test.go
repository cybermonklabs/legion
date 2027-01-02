package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/jws"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/roundtrip"
)

func credentialFixture(t *testing.T, cfg SessionCredentialConfig) *SessionCredential {
	t.Helper()
	c, err := NewSessionCredential(cfg)
	if err != nil {
		t.Fatal("construct session credential")
	}
	c.newClient = func(_ context.Context, getenv func(string) string, own string, read *ReadTrade, opts SessionClientOptions) (*SessionClient, error) {
		session := own
		if session == "" {
			session = getenv("AGENT_SECRETS_SESSION")
		}
		config := Config{BrokerURL: cipheraddr.New(getenv("AGENT_SECRETS_URL")), Key: testKey(t), Subject: projectedStub(), Session: session, HTTP: ownHTTPClient(t), UserAgent: opts.UserAgent, Log: opts.Log}
		if read != nil {
			config.Scope = "read"
			config.AsOf = read.AsOf
		}
		client, err := New(config)
		return &SessionClient{Client: client, Session: session, cachePrincipal: sessionDigest(getenv("TEST_PRINCIPAL"))}, err
	}
	return c
}

func credentialAnswer(n int, form url.Values) (int, map[string]any) {
	return http.StatusOK, map[string]any{
		"access_token": "fixture-" + strconv.Itoa(n), "token_type": "DPoP", "expires_in": 3600,
		"credential_id": "example", "credential_expires_at": "2050-01-01T00:00:00Z", "scope": form.Get("scope"),
		"authority": map[string]any{"fixture": "present"}, "envoy_path_place": 3,
	}
}

func assertCredentialProof(t *testing.T, authorization, compact, method, target string, key *ecdsa.PrivateKey) {
	t.Helper()
	token, ok := strings.CutPrefix(authorization, "DPoP ")
	if !ok || token == "" {
		t.Error("request lacked DPoP authorization")
		return
	}
	var claims struct {
		JTI string `json:"jti"`
		HTM string `json:"htm"`
		HTU string `json:"htu"`
		ATH string `json:"ath"`
	}
	pub, err := jws.Verify(compact, "dpop+jwt", &claims, &claims.JTI)
	if err != nil {
		t.Error("request lacked a valid signed DPoP proof")
		return
	}
	if claims.HTM != method || claims.HTU != target || claims.ATH != dpopproof.TokenHash(token) {
		t.Error("proof failed to bind the request method, target, and token")
	}
	if key != nil && !key.PublicKey.Equal(pub.Key) {
		t.Error("proof was signed by a different key")
	}
}

func TestSessionCredentialValidatesConfigWithoutReads(t *testing.T) {
	noRead := func(string) string {
		t.Fatal("the constructor read the environment")
		return ""
	}
	var refused string
	for _, origin := range []string{"", "file://local", "https:example.test", "https://example.test/", "https://example.test/a", "https://example.test?", "https://example.test#", "https://user@example.test", "https://:443"} {
		_, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Getenv: noRead})
		switch {
		case err == nil:
			t.Errorf("the invalid origin %q was not refused", origin)
		case refused == "":
			refused = err.Error()
		case err.Error() != refused:
			t.Errorf("the invalid origin %q was refused as %q, and the one before as %q; want one refusal for every origin that is not scheme://host[:port]", origin, err, refused)
		}
	}
	_, err := NewSessionCredential(SessionCredentialConfig{Origin: "https://example.test", AsOf: "1999-12-31T23:59:59Z", Getenv: noRead})
	if err == nil || !strings.Contains(err.Error(), "AsOf") || err.Error() == refused {
		t.Errorf("the cut was not refused without a read trade, apart from an origin's refusal %q: %v", refused, err)
	}
	if _, err := NewSessionCredential(SessionCredentialConfig{Origin: "https://example.test:8443", Getenv: noRead}); err != nil {
		t.Fatal("a valid origin was refused")
	}
}

//nolint:paralleltest // t.Setenv of the settings that a missing getenv would read
func TestAMissingGetenvIsRefusedBeforeAnyRead(t *testing.T) {
	t.Run("NewSessionCredential", func(t *testing.T) {
		broker := newStubBroker(t, credentialAnswer)
		dir := t.TempDir()
		t.Setenv(BrokerURLVar, broker.URL())
		t.Setenv(IdentityVar, IdentityKubernetes)
		t.Setenv(MachineTokenFileVar, filepath.Join(dir, "token"))
		t.Setenv("XDG_RUNTIME_DIR", dir)
		c, err := NewSessionCredential(SessionCredentialConfig{Origin: "https://example.test"})
		if c != nil || err == nil || !strings.Contains(err.Error(), "Getenv") || strings.ContainsAny(err.Error(), "\r\n") {
			t.Fatalf("NewSessionCredential with no Getenv returned a credential %t and the error %v; want no credential and a one-line refusal that names Getenv", c != nil, err)
		}
		if got := len(broker.Requests()); got != 0 {
			t.Errorf("the broker that the process environment names received %d requests, want none", got)
		}
	})
	t.Run("DispatchTokenFiles", func(t *testing.T) {
		dir := t.TempDir()
		for _, setting := range os.Environ() {
			name, _, _ := strings.Cut(setting, "=")
			if strings.HasPrefix(name, "DISPATCH_") || strings.HasPrefix(name, "AGENT_SECRETS_") {
				t.Setenv(name, "")
			}
		}
		t.Setenv("DISPATCH_BROKER_TOKEN_FILE", filepath.Join(dir, "token"))
		t.Setenv("DISPATCH_BROKER_DPOP_KEY_FILE", filepath.Join(dir, "key.pem"))
		t.Setenv("DISPATCH_URL", "https://dispatch.example")
		if _, set, err := DispatchTokenFiles(os.Getenv); !set || err != nil {
			t.Fatalf("control: DispatchTokenFiles(os.Getenv) = %t, %v; want the process's file pair chosen", set, err)
		}
		files, set, err := DispatchTokenFiles(nil)
		if files != (TokenFiles{}) || set || err == nil || !strings.Contains(err.Error(), "os.Getenv") || strings.ContainsAny(err.Error(), "\r\n") {
			t.Fatalf("DispatchTokenFiles(nil) = (%+v, %t, %v); want no files, false and a one-line refusal that names os.Getenv", files, set, err)
		}
	})
}

func TestSessionCredentialRefusesForeignOriginBeforeTradeOrSend(t *testing.T) {
	c := credentialFixture(t, SessionCredentialConfig{Origin: "https://example.test", Getenv: getenvOf(nil)})
	c.newClient = func(context.Context, func(string) string, string, *ReadTrade, SessionClientOptions) (*SessionClient, error) {
		t.Error("client constructed for a foreign origin")
		return nil, nil
	}
	base := roundtrip.Func(func(*http.Request) (*http.Response, error) {
		t.Error("request was sent to a foreign origin")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	request, err := http.NewRequestWithContext(t.Context(), "POST", "https://example.test:8443/action", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := c.Transport(base).RoundTrip(request); err == nil || resp != nil {
		t.Fatal("foreign origin was not refused")
	}
}

func TestSessionCredentialSharesColdTradeAmongGoroutines(t *testing.T) {
	broker := newStubBroker(t, credentialAnswer)
	const target = "https://example.test"
	c := credentialFixture(t, SessionCredentialConfig{Origin: target, Getenv: func(name string) string {
		if name == "AGENT_SECRETS_URL" {
			return broker.URL()
		}
		return ""
	}})
	var sent atomic.Int64
	rt := c.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		sent.Add(1)
		assertCredentialProof(t, r.Header.Get("Authorization"), r.Header.Get("DPoP"), "GET", target+"/resource", nil)
		if r.Header.Get("Authorization") != "DPoP fixture-0" {
			t.Error("request did not present the first trade's token")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}))
	var workers sync.WaitGroup
	start := make(chan struct{})
	for range 10 {
		workers.Go(func() {
			<-start
			if status, err := credentialCall(t.Context(), rt, target+"/resource?x=1"); err != nil || status != 200 {
				t.Error("request failed")
			}
		})
	}
	close(start)
	workers.Wait()
	if len(broker.Requests()) != 1 || sent.Load() != 10 {
		t.Errorf("got %d trades and %d requests, want 1 and 10", len(broker.Requests()), sent.Load())
	}
}

func TestSessionCredentialRetriesWithServerNonce(t *testing.T) {
	broker := newStubBroker(t, credentialAnswer)
	const target = "https://example.test"
	c := credentialFixture(t, SessionCredentialConfig{Origin: target, Getenv: func(name string) string {
		if name == "AGENT_SECRETS_URL" {
			return broker.URL()
		}
		return ""
	}})
	calls := 0
	rt := c.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		calls++
		_, claims, err := decodeProof(r.Header.Get("DPoP"))
		if err != nil {
			t.Error("request lacked a DPoP proof")
		}
		if calls == 1 {
			return &http.Response{StatusCode: 400, Header: http.Header{"Dpop-Nonce": {"test-challenge"}}, Body: io.NopCloser(strings.NewReader(`{"error":"use_dpop_nonce"}`))}, nil
		}
		if claims["nonce"] != "test-challenge" {
			t.Error("retry did not sign the nonce")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}))
	if status, err := credentialCall(t.Context(), rt, target+"/resource"); err != nil || status != 200 || calls != 2 || len(broker.Requests()) != 1 {
		t.Error("server's nonce challenge did not get one signed resend of the same credential")
	}
}

func TestRuntimeTokenFileCarriesOriginNonceAcrossRequests(t *testing.T) {
	t.Parallel()
	const target, nonce = "https://example.test", "fixture-origin-nonce"
	env := tokenFileEnv(t)
	key, err := readRoleKey(env[KeyDirVar])
	if err != nil {
		t.Fatal(err)
	}
	replaceTokenFile(t, env[TokenFileVar], "fixture-token", env[SessionVar], time.Now().Add(time.Hour))
	c, err := NewSessionCredential(SessionCredentialConfig{Origin: target, Getenv: getenvOf(env)})
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	want := []string{"", nonce, ""}
	transport := c.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		assertCredentialProof(t, r.Header.Get("Authorization"), r.Header.Get("DPoP"), http.MethodPost, target, key)
		_, claims, err := decodeProof(r.Header.Get("DPoP"))
		if err != nil || sent >= len(want) {
			t.Error("origin received an invalid or unexpected proof")
		} else if got, _ := claims["nonce"].(string); got != want[sent] {
			t.Errorf("request %d carried the expected nonce: false", sent+1)
		}
		sent++
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{"Dpop-Nonce": {nonce}}}, nil
	}))
	for n := range want {
		if n == 2 {
			key = testKey(t)
			writeRoleKey(t, env[KeyDirVar], key)
		}
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, io.NopCloser(strings.NewReader("one-shot body")))
		if err != nil || r.GetBody != nil {
			t.Fatal("could not construct a request without GetBody")
		}
		resp, err := transport.RoundTrip(r)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d failed", n+1)
		}
		resp.Body.Close()
	}
	if sent != len(want) {
		t.Errorf("origin received %d requests, want %d", sent, len(want))
	}
}

func TestSessionCredentialReplaysOnlyAnInactiveTokenAndReplayableBody(t *testing.T) {
	const refusal = `{"code":"BROKER_TOKEN_NOT_ACTIVE"}`
	for _, tc := range []struct {
		name                     string
		rewind, refuseAgain      bool
		wantStatus, wantRequests int
	}{
		{"fresh trade and replay", true, false, 200, 2},
		{"second refusal", true, true, 401, 2},
		{"streaming body", false, false, 401, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newStubBroker(t, credentialAnswer)
			runtime := privateRuntimeFixture(t)
			env := map[string]string{"AGENT_SECRETS_URL": broker.URL(), "XDG_RUNTIME_DIR": runtime}
			requireSessionCacheOS(t)
			const target = "https://example.test"
			cfg := SessionCredentialConfig{Origin: target, Getenv: func(name string) string { return env[name] }}
			warm := credentialFixture(t, cfg).Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			}))
			if _, err := credentialCall(t.Context(), warm, target); err != nil {
				t.Error("could not warm the credential")
			}
			var seen []string
			base := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				seen = append(seen, r.Header.Get("Authorization"))
				body, err := io.ReadAll(r.Body)
				r.Body.Close()
				if err != nil || string(body) != "example write" {
					t.Error("the transport did not present the complete request body")
				}
				if len(seen) == 1 || tc.refuseAgain {
					return &http.Response{StatusCode: 401, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(refusal))}, nil
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})
			credential := credentialFixture(t, cfg).Transport(base)
			r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("example write"))
			if err != nil {
				t.Fatal(err)
			}
			if !tc.rewind {
				r.GetBody = nil
			}
			resp, err := credential.RoundTrip(r)
			if err != nil {
				t.Fatal("credential request failed")
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.wantStatus || len(seen) != tc.wantRequests {
				t.Errorf("status %d and %d sends, want %d and %d", resp.StatusCode, len(seen), tc.wantStatus, tc.wantRequests)
			}
			if len(seen) == 0 || seen[0] != "DPoP fixture-0" || len(seen) == 2 && seen[1] != "DPoP fixture-1" {
				t.Error("the request failed to present the expected credential for its attempt")
			}
			if trades := len(broker.Requests()); trades != tc.wantRequests {
				t.Errorf("%d trades, want %d", trades, tc.wantRequests)
			}
			if resp.StatusCode == 401 {
				var answer map[string]string
				if json.NewDecoder(resp.Body).Decode(&answer) != nil || answer["code"] != "BROKER_TOKEN_NOT_ACTIVE" {
					t.Error("the final refusal body was not preserved")
				}
			}
			wantNext := tc.wantRequests
			if tc.wantStatus == 200 {
				wantNext--
			}
			if _, err := credentialCall(t.Context(), credentialFixture(t, cfg).Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "DPoP fixture-"+strconv.Itoa(wantNext) {
					t.Error("a later process would load a refused token or miss the fresh one")
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})), target); err != nil {
				t.Error("could not use the credential after refusal")
			}
		})
	}
}

func TestSessionCacheAuditInactiveAnswerClassification(t *testing.T) {
	t.Parallel()
	const inactive = `{"code":"BROKER_TOKEN_NOT_ACTIVE"}`
	for _, tc := range []struct {
		name, mediaType, answer string
		want                    bool
	}{
		{"json", "application/json; charset=utf-8", inactive, true},
		{"text", "text/plain", inactive, false},
		{"missing media type", "", inactive, false},
		{"duplicate code", "application/json", `{"code":"NO_IDENTITY","code":"BROKER_TOKEN_NOT_ACTIVE"}`, false},
		{"duplicate nested member", "application/json", `{"code":"BROKER_TOKEN_NOT_ACTIVE","details":{"x":1,"x":2}}`, false},
		{"wrong member case", "application/json", `{"Code":"BROKER_TOKEN_NOT_ACTIVE"}`, false},
	} {
		resp := &http.Response{
			StatusCode: 401, Header: http.Header{"Content-Type": {tc.mediaType}},
			Body: io.NopCloser(strings.NewReader(tc.answer)),
		}
		if got := refusedAsNotActive(resp); got != tc.want {
			t.Errorf("%s recognized as inactive = %t, want %t", tc.name, got, tc.want)
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(data) != tc.answer {
			t.Errorf("%s response body was not preserved", tc.name)
		}
	}
}

func TestSessionCredentialKeepsTheBrokerOutageWait(t *testing.T) {
	t.Parallel()
	const budget = 100 * time.Millisecond
	const retryAfter = time.Second
	var asked atomic.Int32
	broker := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != TokenPath || r.ParseForm() != nil {
			http.NotFound(w, r)
			return
		}
		n := asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter/time.Second)))
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"temporarily_unavailable"}`)
			return
		}
		_, answer := credentialAnswer(int(n), r.PostForm)
		_ = json.NewEncoder(w).Encode(answer)
	})
	const target = "https://example.test"
	c := credentialFixture(t, SessionCredentialConfig{Origin: target, Getenv: getenvOf(map[string]string{"AGENT_SECRETS_URL": broker, tradeAttemptVar: "100"})})
	started := time.Now()
	status, err := credentialCall(watchdogContext(t, 10*time.Second, "the request through a broker outage"), c.Transport(acceptingService()), target+"/resource")
	elapsed := time.Since(started)
	if err != nil || status != http.StatusOK || elapsed < retryAfter || asked.Load() != 2 {
		t.Errorf("through a broker outage of %s, the request returned status %d with error %t after %s and %d broker calls on a %s attempt budget; want 200 from the second call once the outage ended",
			retryAfter, status, err != nil, elapsed, asked.Load(), budget)
	}
}

func TestAShortTradeBudgetDoesNotTakeOverAHeartbeatingDeviceLoginLock(t *testing.T) {
	t.Parallel()
	const budget = 2 * time.Second
	broker, trades := cacheAuditBroker(t, nil)
	login := filepath.Join(t.TempDir(), "device-login.json")
	now := time.Now()
	writeDeviceLoginSpendFile(t, login, testKey(t), deviceLoginCorpusFields{
		CredentialID: "fixture-login", RefreshToken: "fixture-refresh", Broker: broker,
		ExpiresAt: now.Add(time.Hour), AccessToken: "fixture-access", AccessExpiresAt: now.Add(time.Hour),
	})
	holder := startDeviceLoginLockChild(t, login, 15*time.Second)
	const origin = "https://example.test"
	waiting := mustSessionCredential(t, SessionCredentialConfig{Origin: origin, Session: sessionTradeName,
		Getenv: getenvOf(map[string]string{IdentityVar: IdentityDeviceLogin, BrokerURLVar: broker, DeviceLoginFileVar: login, tradeAttemptVar: "2000"})})
	started := time.Now()
	status, err := credentialCall(watchdogContext(t, 3*budget, "the request behind another process's device-login lock"), waiting.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
		t.Error("the service saw a request while another process held the device-login lock")
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})), origin+"/service")
	elapsed := time.Since(started)
	if status != 0 || !errors.Is(err, context.DeadlineExceeded) || len(trades) != 0 {
		t.Errorf("with a %s trade budget behind a holder that beats every 5s, the request returned status %d after %s, deadline exceeded %t, %d trades; want it to wait out its budget and leave the lock to its holder",
			budget, status, elapsed, errors.Is(err, context.DeadlineExceeded), len(trades))
	}
	holder.release(t, true)
}

// Not parallel: it times the request against a 100 ms budget with 400 ms of slack, which a
// parallel run's load can stretch.
func TestSessionCredentialEndsTheEnrollmentWaitWithinTheAttemptBudget(t *testing.T) {
	const budget = 100 * time.Millisecond
	const slack = 400 * time.Millisecond
	broker, trades := cacheAuditBroker(t, nil)
	dir := t.TempDir()
	writeTradeFixture(t, filepath.Join(dir, "enrollment.pending"), []byte("pending\n"))
	const origin = "https://example.test"
	waiting := mustSessionCredential(t, SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(map[string]string{
		BrokerURLVar: broker, IdentityVar: IdentityMetadata, MachineAudienceVar: "https://fixture-audience.example",
		KeyDirVar: dir, EnrollWaitVar: "1h", SignInDirVar: t.TempDir(), tradeAttemptVar: "100",
	})})
	started := time.Now()
	status, err := credentialCall(watchdogContext(t, 3*time.Second, "the request behind a pending enrollment"), waiting.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
		t.Error("the service saw a request while the launcher's enrollment was pending")
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})), origin+"/service")
	elapsed := time.Since(started)
	if status != 0 || !errors.Is(err, context.DeadlineExceeded) || elapsed < budget || elapsed > budget+slack || len(trades) != 0 {
		t.Fatalf("behind a pending enrollment with an enrollment wait of 1h, the request returned status %d after %s on a %s attempt budget, deadline exceeded %t, %d trades; want the deadline within %s of the budget and no trade",
			status, elapsed, budget, errors.Is(err, context.DeadlineExceeded), len(trades), slack)
	}
}

// Not parallel: sets the process-wide metadata host.
func TestHeldTokenIsNotServedAfterARouteSettingChanges(t *testing.T) {
	type route struct {
		env            map[string]string
		first, changed *metadataFixture
		newBroker      string
		newTrades      chan cacheAuditTrade
	}
	for _, arm := range []struct {
		name   string
		change func(*testing.T, *route)
	}{
		{"no route setting", nil},
		{"the broker URL", func(t *testing.T, r *route) {
			r.newBroker, r.newTrades = cacheAuditBroker(t, nil)
			r.env[BrokerURLVar] = r.newBroker
		}},
		{"the session name", func(_ *testing.T, r *route) { r.env[SessionVar] = "second-session" }},
		{"the metadata host", func(t *testing.T, r *route) {
			r.changed = newMetadataFixture(t)
			r.changed.mode.Store(metadataFails)
			r.env[googleidentity.MetadataHostVar] = r.changed.host
		}},
		{"the machine audience", func(_ *testing.T, r *route) { r.env[MachineAudienceVar] = "https://second-audience.example" }},
	} {
		t.Run(arm.name, func(t *testing.T) {
			r := &route{first: newMetadataFixture(t)}
			broker, trades := cacheAuditBroker(t, nil)
			r.env = metadataSessionEnv(t, broker, r.first)
			r.env[SessionVar] = "first-session"
			r.changed, r.newTrades = r.first, trades
			const origin = "https://example.test"
			credential := mustSessionCredential(t, SessionCredentialConfig{Origin: origin, Getenv: getenvOf(r.env)})
			var sent []string
			transport := credential.Transport(roundtrip.Func(func(req *http.Request) (*http.Response, error) {
				sent = append(sent, req.Header.Get("Authorization"))
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}))
			request := func() (int, error) {
				return credentialCall(watchdogContext(t, 10*time.Second, "the request"), transport, origin+"/service")
			}
			if status, err := request(); err != nil || status != http.StatusOK || len(trades) != 1 {
				t.Fatalf("setup request returned status %d with error %t after %d trades, want 200 from one trade", status, err != nil, len(trades))
			}
			held := sent[0]
			credential.held.token.renewsAt = time.Time{}
			r.first.mode.Store(metadataFails)
			if arm.change != nil {
				arm.change(t, r)
			}
			reads, newTrades := r.changed.calls.Load(), len(r.newTrades)
			status, err := request()
			read := r.changed.calls.Load() > reads
			if arm.change == nil {
				if err != nil || status != http.StatusOK || len(sent) != 2 || sent[1] != held || len(trades) != 1 || !read {
					t.Fatalf("at refill with no route setting changed, status %d with error %t, %d sends (the held token %t), %d trades, identity read %t; want 200 with the held token after one failed identity read",
						status, err != nil, len(sent)-1, len(sent) == 2 && sent[1] == held, len(trades), read)
				}
				return
			}
			if err == nil || len(sent) != 1 || len(trades) != 1 || len(r.newTrades) != newTrades || !read {
				t.Fatalf("at refill after changing %s, status %d with error %t, %d sends (the held token %t), %d trades at the first broker and %d more on the changed route, identity read %t; want a refusal after one failed identity read, with no send and no trade",
					arm.name, status, err != nil, len(sent)-1, len(sent) == 2 && sent[1] == held, len(trades), len(r.newTrades)-newTrades, read)
			}

			r.changed.mode.Store(metadataUp)
			before := len(r.newTrades)
			if status, err := request(); err != nil || status != http.StatusOK || len(sent) != 2 || sent[1] == held || len(r.newTrades) != before+1 {
				t.Errorf("once the changed route's identity could be read, status %d with error %t, %d new trades at its broker, a new token %t; want 200 with a token from one trade on the changed route",
					status, err != nil, len(r.newTrades)-before, len(sent) == 2 && sent[1] != held)
			}
		})
	}
}

func watchdogContext(t *testing.T, limit time.Duration, what string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	timer := time.AfterFunc(limit, func() {
		t.Errorf("watchdog: %s did not return within %s", what, limit)
		cancel()
	})
	t.Cleanup(func() {
		timer.Stop()
		cancel()
	})
	return ctx
}

func acceptingService() http.RoundTripper {
	return roundtrip.Func(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
}

func credentialCall(ctx context.Context, transport http.RoundTripper, target string) (int, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	resp, err := transport.RoundTrip(r)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, err
}
