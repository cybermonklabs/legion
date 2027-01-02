package cipherclient

import (
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/roundtrip"
)

// Not parallel: sets the process-wide metadata host.
func TestHeldTokenServesOnlyWhenTheIdentityReadMayRecover(t *testing.T) {
	for _, arm := range []struct {
		name   string
		mode   string
		change func(*testing.T, map[string]string, *SessionCredential)
		serves bool
	}{
		{"HTTP 5xx", metadataFails, nil, true},
		{"network error", metadataHangsUp, nil, true},
		{"timeout", metadataStalls, nil, true},
		{"final refusal", metadataRefuses, nil, false},
		{"settings error", metadataFails, func(_ *testing.T, env map[string]string, _ *SessionCredential) {
			env[personTradeVar] = "sometimes"
		}, false},
		{"another selection", metadataFails, func(t *testing.T, env map[string]string, _ *SessionCredential) {
			writeRoleKey(t, env[KeyDirVar], testKey(t))
		}, false},
		{"expired held token", metadataFails, func(_ *testing.T, _ map[string]string, c *SessionCredential) {
			c.held.token.Expiry = time.Now().Add(-time.Second)
		}, false},
	} {
		t.Run(arm.name, func(t *testing.T) {
			m := newMetadataFixture(t)
			broker, trades := cacheAuditBroker(t, nil)
			env := metadataSessionEnv(t, broker, m)
			const origin = "https://example.test"
			credential := mustSessionCredential(t, SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
			var sent []string
			transport := credential.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				sent = append(sent, r.Header.Get("Authorization"))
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
			before := m.calls.Load()
			m.mode.Store(arm.mode)
			if arm.change != nil {
				arm.change(t, env, credential)
			}
			status, err := request()
			read := m.calls.Load() > before
			if arm.serves && (err != nil || status != http.StatusOK || len(sent) != 2 || sent[1] != held || len(trades) != 1 || !read) {
				t.Fatalf("at refill, status %d with error %t, %d sends (the held token %t), %d trades, identity read %t; want 200 with the held token after one failed identity read and no trade",
					status, err != nil, len(sent)-1, len(sent) == 2 && sent[1] == held, len(trades), read)
			}
			if !arm.serves {
				if err == nil || len(sent) != 1 || len(trades) != 1 {
					t.Errorf("at refill, status %d with error %t, %d sends, %d trades; want a refusal with no send and no trade", status, err != nil, len(sent)-1, len(trades))
				}
				return
			}

			m.mode.Store(metadataUp)
			if status, err := request(); err != nil || status != http.StatusOK || len(sent) != 3 || sent[2] == held || len(trades) != 2 {
				t.Errorf("once the identity could be read again, status %d with error %t, %d trades, new token %t; want 200 with a token from one more trade", status, err != nil, len(trades), len(sent) == 3 && sent[2] != held)
			}
			if status, err := request(); err != nil || status != http.StatusOK || len(sent) != 4 || sent[3] != sent[2] || len(trades) != 2 {
				t.Errorf("after the refill, status %d with error %t, %d trades; want 200 with the refilled token and no further trade", status, err != nil, len(trades))
			}
		})
	}
}

// Not parallel: sets the process-wide metadata host.
func TestARefusedHeldTokenIsNotServedAgain(t *testing.T) {
	const notActive = `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"the secrets broker does not hold this access token as live"}`
	for _, arm := range []struct {
		name      string
		readFails bool
	}{
		{"identity read fails", true},
		{"identity read works", false},
	} {
		t.Run(arm.name, func(t *testing.T) {
			m := newMetadataFixture(t)
			broker, trades := cacheAuditBroker(t, nil)
			cfg := cacheAuditConfig(t, metadataSessionEnv(t, broker, m))
			var refused string
			var sent []string
			service := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				presented := r.Header.Get("Authorization")
				sent = append(sent, presented)
				if presented == refused {
					return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(notActive))}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})
			request := func(c *SessionCredential) (int, error) {
				return credentialCall(watchdogContext(t, 10*time.Second, "the request"), c.Transport(service), cfg.Origin+"/service")
			}
			credential := mustSessionCredential(t, cfg)
			if status, err := request(credential); err != nil || status != http.StatusOK || len(trades) != 1 {
				t.Fatalf("setup request returned status %d with error %t after %d trades, want 200 from one trade", status, err != nil, len(trades))
			}
			refused = sent[0]
			entry := onlySessionEntry(t, cfg.Getenv("XDG_RUNTIME_DIR"))
			if arm.readFails {
				credential.held.token.renewsAt = time.Time{}
				m.mode.Store(metadataFails)
			}
			status, err := request(credential)
			if arm.readFails {
				if err == nil || len(sent) != 2 || sent[1] != refused || len(trades) != 1 {
					t.Errorf("after the origin refused the held token, status %d with error %t, %d sends, %d trades; want one send of the held token, then a refusal with no resend and no trade", status, err != nil, len(sent)-1, len(trades))
				}
				if _, err := os.Lstat(entry); !errors.Is(err, os.ErrNotExist) {
					t.Error("the refused token stayed in the cache entry")
				}
			} else if err != nil || status != http.StatusOK || len(sent) != 3 || sent[1] != refused || sent[2] == refused || len(trades) != 2 {
				t.Errorf("after the origin refused the held token, status %d with error %t, %d sends, %d trades; want 200 from exactly one refill and one resend", status, err != nil, len(sent)-1, len(trades))
			}

			sends := len(sent)
			status, err = request(mustSessionCredential(t, cfg))
			if arm.readFails && (err == nil || len(sent) != sends || len(trades) != 1) {
				t.Errorf("a new process returned status %d with error %t after %d sends and %d trades; want a refusal with no send and no trade", status, err != nil, len(sent)-sends, len(trades))
			}
			if !arm.readFails && (err != nil || status != http.StatusOK || len(sent) != sends+1 || sent[sends] != sent[2] || len(trades) != 2) {
				t.Errorf("a new process returned status %d with error %t after %d trades; want 200 with the refilled token from the cache and no trade", status, err != nil, len(trades))
			}
		})
	}
}

func TestHeldTokenIsNotServedForAMissingOrEndedDeviceLogin(t *testing.T) {
	for _, arm := range []string{"absent", "replaced", "ended"} {
		t.Run(arm, func(t *testing.T) {
			var exchanges atomic.Int32
			broker := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != TokenPath || r.ParseForm() != nil {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.PostForm.Get("grant_type") == "refresh_token" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
					return
				}
				_, answer := credentialAnswer(int(exchanges.Add(1)), r.PostForm)
				_ = json.NewEncoder(w).Encode(answer)
			})
			path := filepath.Join(t.TempDir(), "device-login.json")
			key := testKey(t)
			write := func(key *ecdsa.PrivateKey, accessExpires time.Time) {
				writeDeviceLoginSpendFile(t, path, key, deviceLoginCorpusFields{
					CredentialID: "fixture-login", RefreshToken: "fixture-refresh", Broker: broker,
					ExpiresAt: time.Now().Add(time.Hour), AccessToken: "fixture-access", AccessExpiresAt: accessExpires,
				})
			}
			write(key, time.Now().Add(time.Hour))
			const origin = "https://example.test"
			env := map[string]string{IdentityVar: IdentityDeviceLogin, BrokerURLVar: broker, DeviceLoginFileVar: path}
			credential := mustSessionCredential(t, SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
			sent := 0
			transport := credential.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
				sent++
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}))
			request := func() (int, error) {
				return credentialCall(watchdogContext(t, 10*time.Second, "the request"), transport, origin+"/service")
			}
			if status, err := request(); err != nil || status != http.StatusOK || exchanges.Load() != 1 {
				t.Fatalf("setup request returned status %d with error %t after %d exchanges, want 200 from one exchange", status, err != nil, exchanges.Load())
			}
			credential.held.token.renewsAt = time.Time{}
			switch arm {
			case "absent":
				if err := os.Remove(path); err != nil {
					t.Fatal("remove the device-login file")
				}
			case "replaced":
				write(testKey(t), time.Now().Add(time.Hour))
			case "ended":
				write(key, time.Now().Add(-time.Minute))
			}
			if status, err := request(); err == nil || sent != 1 || exchanges.Load() != 1 {
				t.Errorf("at refill with the device login %s, status %d with error %t, %d sends, %d exchanges; want a refusal with no send and no exchange", arm, status, err != nil, sent-1, exchanges.Load())
			}
		})
	}
}

const (
	metadataUp      = ""
	metadataFails   = "HTTP 500"
	metadataRefuses = "HTTP 404"
	metadataHangsUp = "closed connection"
	metadataStalls  = "no answer"
)

type metadataFixture struct {
	host  string
	mode  atomic.Value
	calls atomic.Int32
}

func newMetadataFixture(t *testing.T) *metadataFixture {
	t.Helper()
	m := &metadataFixture{}
	m.mode.Store(metadataUp)
	const account = "fixture@example.iam.gserviceaccount.com"
	server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		m.calls.Add(1)
		w.Header().Set("Metadata-Flavor", "Google")
		switch m.mode.Load() {
		case metadataFails:
			http.Error(w, "metadata unavailable", http.StatusInternalServerError)
			return
		case metadataRefuses:
			http.NotFound(w, r)
			return
		case metadataHangsUp:
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		case metadataStalls:
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			_, _ = io.WriteString(w, account)
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			claims, _ := json.Marshal(map[string]string{"email": account})
			_, _ = io.WriteString(w, "e30."+base64.RawURLEncoding.EncodeToString(claims)+".c2ln")
		default:
			http.NotFound(w, r)
		}
	})
	m.host = strings.TrimPrefix(server, "http://")
	t.Setenv(googleidentity.MetadataHostVar, m.host)
	return m
}

func metadataSessionEnv(t *testing.T, broker string, m *metadataFixture) map[string]string {
	t.Helper()
	dir := t.TempDir()
	writeRoleKey(t, dir, testKey(t))
	writeTradeFixture(t, filepath.Join(dir, boxEnrollmentFile), []byte("fixture-enrollment\n"))
	return map[string]string{
		BrokerURLVar: broker, IdentityVar: IdentityMetadata, MachineAudienceVar: "https://fixture-audience.example",
		googleidentity.MetadataHostVar: m.host, KeyDirVar: dir, SignInDirVar: t.TempDir(), "HOME": t.TempDir(),
	}
}

// Not parallel: the credential uses the shared HTTP client transport.
func TestHeldTokenSkipsEnrollmentChecksUntilRefill(t *testing.T) {
	rig := newSignInRig(t, nil)
	record := rig.signIn(t, sessionTradePerson)
	record.EnrollmentID = "first-fixture-enrollment"
	if err := rig.store.Write(record); err != nil {
		t.Fatal("write the enrolled sign-in fixture")
	}
	var checks atomic.Int32
	var unavailable atomic.Bool
	broker, trades := cacheAuditBroker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/enrollments/self" {
			http.NotFound(w, r)
			return
		}
		checks.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"ENROLLMENT_NOT_LIVE","error":"enrollment is not live"}`)
	}))
	env := sessionPodEnv(t, broker)
	env[SignInDirVar], env["HOME"] = rig.store.Dir, t.TempDir()
	env[SignInIssuerVar] = rig.flow.Issuer
	env[KeyDirVar] = t.TempDir()
	writeRoleKey(t, env[KeyDirVar], testKey(t))
	const origin = "https://example.test"
	credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
	if err != nil {
		t.Fatal("construct session credential")
	}
	var sent []string
	transport := credential.Transport(roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	request := func() (int, error) { return credentialCall(t.Context(), transport, origin+"/service") }
	for range 2 {
		if status, err := request(); err != nil || status != http.StatusOK {
			t.Fatalf("request with an ended enrollment returned status %d with error %t", status, err != nil)
		}
	}
	if got := checks.Load(); got != 1 {
		t.Errorf("broker received %d enrollment checks after two requests, want one", got)
	}
	unavailable.Store(true)
	if status, err := request(); err != nil || status != http.StatusOK {
		t.Errorf("request during broker outage returned status %d with error %t, want a signed 200", status, err != nil)
	}
	if len(sent) != 3 || sent[0] == "" || sent[1] != sent[0] || sent[2] != sent[0] || len(trades) != 1 {
		t.Errorf("the origin received %d requests and the broker received %d trades, want three requests with the same token from one trade", len(sent), len(trades))
	}

	for _, change := range []struct {
		name string
		edit func(*SignInRecord)
	}{
		{"enrollment ID", func(r *SignInRecord) { r.EnrollmentID = "second-fixture-enrollment" }},
		{"box key", func(r *SignInRecord) { r.BoxKey = signedIn(t, r.Person).BoxKey }},
	} {
		change.edit(&record)
		if err := rig.store.Write(record); err != nil {
			t.Fatalf("write the changed %s fixture", change.name)
		}
		beforeChecks, beforeSends := checks.Load(), len(sent)
		if status, err := request(); err != nil || status != http.StatusOK || checks.Load() != beforeChecks || len(sent) != beforeSends+1 {
			t.Errorf("fresh token after changing the %s made %d checks and %d sends, status %d with error %t, want no check and one successful send", change.name, checks.Load()-beforeChecks, len(sent)-beforeSends, status, err != nil)
		}
		credential.held.token.renewsAt = time.Time{}
		beforeChecks, beforeSends = checks.Load(), len(sent)
		if _, err := request(); err == nil || checks.Load() != beforeChecks+1 || len(sent) != beforeSends {
			t.Errorf("refill after changing the %s during an outage made %d checks and %d sends with error %t, want one check and a refusal", change.name, checks.Load()-beforeChecks, len(sent)-beforeSends, err != nil)
		}
		unavailable.Store(false)
		if status, err := request(); err != nil || status != http.StatusOK || checks.Load() != beforeChecks+2 {
			t.Errorf("changed %s after broker recovery made %d checks and returned status %d with error %t", change.name, checks.Load()-beforeChecks, status, err != nil)
		}
		unavailable.Store(true)
	}
}

// Not parallel: the credential uses the shared HTTP client transport.
func TestEnrollmentCheckRequiresTheBrokersExact401(t *testing.T) {
	for _, row := range []struct {
		name   string
		status int
		body   string
	}{
		{"unavailable", http.StatusServiceUnavailable, `{"code":"ENROLLMENT_NOT_LIVE","error":"enrollment is not live"}`},
		{"invalid error type", http.StatusUnauthorized, `{"code":"ENROLLMENT_NOT_LIVE","error":true}`},
		{"unrecognized error text", http.StatusUnauthorized, `{"code":"PROOF_INVALID","error":"another proof is not live"}`},
		{"trailing JSON", http.StatusUnauthorized, `{"code":"PROOF_INVALID","error":"proof invalid: not live"}{}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newSignInRig(t, nil)
			record := rig.signIn(t, sessionTradePerson)
			record.EnrollmentID = "fixture-enrollment"
			if err := rig.store.Write(record); err != nil {
				t.Fatal("write the enrolled sign-in fixture")
			}
			var checks atomic.Int32
			broker, trades := cacheAuditBroker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/enrollments/self" {
					http.NotFound(w, r)
					return
				}
				if checks.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(row.status)
					_, _ = io.WriteString(w, row.body)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			env := sessionPodEnv(t, broker)
			env[SignInDirVar], env["HOME"] = rig.store.Dir, t.TempDir()
			const origin = "https://example.test"
			credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
			if err != nil {
				t.Fatal("construct session credential")
			}
			sent := 0
			transport := credential.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
				sent++
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}))
			if _, err := credentialCall(t.Context(), transport, origin+"/service"); err == nil {
				t.Error("the first enrollment reply allowed a machine trade")
			}
			if _, err := credentialCall(t.Context(), transport, origin+"/service"); !errors.As(err, new(*NoSignInClientError)) {
				t.Error("the second request did not see the recovered live enrollment")
			}
			if checks.Load() != 2 || len(trades) != 0 || sent != 0 {
				t.Errorf("broker made %d enrollment checks and %d trades, origin got %d requests, want 2, 0, 0", checks.Load(), len(trades), sent)
			}
		})
	}
}

// Not parallel: rows set the process-wide metadata host.
func TestHeldStateFollowsEachEvent(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func(*testing.T) heldOutcome
		want heldOutcome
	}{
		{"held past renewal, the identity read fails and may recover", heldMetadataRow(heldPastRenewal, func(w *heldWorld) {
			w.metadata.mode.Store(metadataFails)
		}), heldOutcome{status: http.StatusOK, sends: 1, cacheKeepsHeld: true}},
		{"held past renewal, the broker refuses the refill for good", heldMetadataRow(heldPastRenewal, func(w *heldWorld) {
			w.broker.refuse.Store(true)
		}), heldOutcome{failed: true, final: true, tokenPosts: 1}},
		{"refused for good, the identity read fails and may recover", heldMetadataRow(heldRefused, func(w *heldWorld) {
			w.metadata.mode.Store(metadataFails)
		}), heldOutcome{failed: true}},
		{"another selection's refill failed, the identity read fails and may recover", heldMetadataRow(heldOtherSelectionFailed, func(w *heldWorld) {
			w.metadata.mode.Store(metadataFails)
		}), heldOutcome{failed: true, cacheKeepsHeld: true}},
		{"held fresh, the origin refuses the token as not active", heldMetadataRow(heldFresh, func(w *heldWorld) {
			w.refuseSent(0)
		}), heldOutcome{status: http.StatusOK, sends: 2, tokenPosts: 1}},
		{"held device login, the file holds another login with the same key", heldDeviceRow(true),
			heldOutcome{failed: true, final: true, replaced: true}},
		{"held device login, the file holds another login with another key", heldDeviceRow(false),
			heldOutcome{failed: true, final: true, replaced: true}},
		{"token file, the origin refuses it and the file is unchanged", heldTokenFileRow(false),
			heldOutcome{status: http.StatusUnauthorized, sends: 1}},
		{"token file, the origin refuses it and the file is replaced", heldTokenFileRow(true),
			heldOutcome{status: http.StatusOK, sends: 2}},
		{"broker outage, a second request waits behind the trade", heldOutageWaiterRow,
			heldOutcome{failed: true, outage: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.run(t); got != row.want {
				t.Errorf("got  %+v\nwant %+v", got, row.want)
			}
		})
	}
}

type heldOutcome struct {
	status                          int
	failed, final, replaced, outage bool
	sends, tokenPosts               int
	cacheKeepsHeld                  bool
}

const heldOrigin = "https://example.test"

type heldBroker struct {
	url    string
	posts  atomic.Int32
	refuse atomic.Bool
	outage atomic.Bool
}

func newHeldBroker(t *testing.T) *heldBroker {
	t.Helper()
	b := &heldBroker{}
	b.url = newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != TokenPath || r.ParseForm() != nil {
			http.NotFound(w, r)
			return
		}
		n := int(b.posts.Add(1))
		w.Header().Set("Content-Type", "application/json")
		if b.outage.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"temporarily_unavailable"}`)
			return
		}
		if b.refuse.Load() {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_, answer := credentialAnswer(n, r.PostForm)
		_ = json.NewEncoder(w).Encode(answer)
	})
	return b
}

type heldWorld struct {
	cfg        SessionCredentialConfig
	credential *SessionCredential
	metadata   *metadataFixture
	broker     *heldBroker
	onRefuse   func()

	mu      sync.Mutex
	sent    []string
	refused map[string]bool
}

func (w *heldWorld) serve(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	presented := r.Header.Get("Authorization")
	w.sent = append(w.sent, presented)
	refuse := w.refused[presented]
	onRefuse := w.onRefuse
	w.mu.Unlock()
	if !refuse {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}
	if onRefuse != nil {
		onRefuse()
	}
	return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"code":"` + oauthwire.TokenNotActiveCode + `"}`))}, nil
}

func (w *heldWorld) refuseSent(i int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.refused == nil {
		w.refused = map[string]bool{}
	}
	w.refused[w.sent[i]] = true
}

func (w *heldWorld) sends() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.sent)
}

func (w *heldWorld) posts() int {
	if w.broker == nil {
		return 0
	}
	return int(w.broker.posts.Load())
}

func (w *heldWorld) request(t *testing.T) (int, error) {
	return credentialCall(watchdogContext(t, 10*time.Second, "the request"), w.credential.Transport(roundtrip.Func(w.serve)), heldOrigin+"/service")
}

func (w *heldWorld) start(t *testing.T) {
	t.Helper()
	w.credential = mustSessionCredential(t, w.cfg)
	if status, err := w.request(t); err != nil || status != http.StatusOK || w.sends() != 1 {
		t.Fatalf("setup request returned status %d with error %v after %d sends; want 200 from one send", status, err, w.sends())
	}
}

func (w *heldWorld) cachedToken(t *testing.T) string {
	t.Helper()
	dir := w.cfg.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(dir, "legion", "tokens"))
	if err != nil {
		t.Fatal("read the session cache directory")
	}
	for _, file := range entries {
		if strings.HasSuffix(file.Name(), ".lock") {
			continue
		}
		var entry sessionCacheEntry
		if json.Unmarshal(readCredentialFixture(t, filepath.Join(dir, "legion", "tokens", file.Name())), &entry) != nil {
			t.Fatal("a session cache entry is not JSON")
		}
		return entry.Token.AccessToken
	}
	return ""
}

func (w *heldWorld) pastRenewal(t *testing.T) {
	t.Helper()
	w.credential.held.token.renewsAt = time.Time{}
	if w.cfg.Getenv("XDG_RUNTIME_DIR") == "" {
		return
	}
	path := onlySessionEntry(t, w.cfg.Getenv("XDG_RUNTIME_DIR"))
	var entry sessionCacheEntry
	if json.Unmarshal(readCredentialFixture(t, path), &entry) != nil {
		t.Fatal("the session cache entry is not JSON")
	}
	entry.Token.RenewsAt = time.Now().Add(-time.Second)
	writeCacheAuditEntry(t, path, entry)
}

func (w *heldWorld) event(t *testing.T, change func()) heldOutcome {
	t.Helper()
	held := w.cachedToken(t)
	sends, posts := w.sends(), w.posts()
	if change != nil {
		change()
	}
	status, err := w.request(t)
	var outage *UnavailableError
	return heldOutcome{
		status: status, failed: err != nil, final: IsFinalRefusal(err), replaced: errors.Is(err, ErrDeviceLoginReplaced),
		outage: errors.As(err, &outage), sends: w.sends() - sends, tokenPosts: w.posts() - posts,
		cacheKeepsHeld: held != "" && w.cachedToken(t) == held,
	}
}

type heldState int

const (
	heldFresh heldState = iota
	heldPastRenewal
	heldRefused
	heldOtherSelectionFailed
)

func heldMetadataRow(state heldState, change func(*heldWorld)) func(*testing.T) heldOutcome {
	return func(t *testing.T) heldOutcome {
		w := &heldWorld{metadata: newMetadataFixture(t), broker: newHeldBroker(t)}
		env := metadataSessionEnv(t, w.broker.url, w.metadata)
		env["XDG_RUNTIME_DIR"] = privateRuntimeFixture(t)
		w.cfg = SessionCredentialConfig{Origin: heldOrigin, Session: sessionTradeName, Getenv: getenvOf(env)}
		w.start(t)
		if state != heldFresh {
			w.pastRenewal(t)
		}
		if state == heldRefused {
			w.broker.refuse.Store(true)
			if _, err := w.request(t); !IsFinalRefusal(err) || w.sends() != 1 {
				t.Fatalf("setup refill gave error %v after %d sends; want a final refusal and no send", err, w.sends()-1)
			}
		}
		if state == heldOtherSelectionFailed {
			writeRoleKey(t, env[KeyDirVar], testKey(t))
			w.broker.outage.Store(true)
			var outage *UnavailableError
			if _, err := w.request(t); !errors.As(err, &outage) || IsFinalRefusal(err) || w.sends() != 1 {
				t.Fatalf("setup refill for another selection gave error %v after %d sends; want the broker's outage and no send", err, w.sends()-1)
			}
			w.broker.outage.Store(false)
		}
		return w.event(t, func() { change(w) })
	}
}

func heldDeviceRow(sameKey bool) func(*testing.T) heldOutcome {
	return func(t *testing.T) heldOutcome {
		w := &heldWorld{broker: newHeldBroker(t)}
		path := filepath.Join(t.TempDir(), "device-login.json")
		key := testKey(t)
		login := deviceLoginCorpusFields{
			CredentialID: "first-fixture-login", RefreshToken: "fixture-refresh", Broker: w.broker.url,
			ExpiresAt: time.Now().Add(time.Hour), AccessToken: "fixture-access", AccessExpiresAt: time.Now().Add(time.Hour),
		}
		writeDeviceLoginSpendFile(t, path, key, login)
		env := map[string]string{IdentityVar: IdentityDeviceLogin, BrokerURLVar: w.broker.url, DeviceLoginFileVar: path}
		w.cfg = SessionCredentialConfig{Origin: heldOrigin, Session: sessionTradeName, Getenv: getenvOf(env)}
		w.start(t)
		w.pastRenewal(t)
		login.CredentialID = "second-fixture-login"
		if !sameKey {
			key = testKey(t)
		}
		return w.event(t, func() { writeDeviceLoginSpendFile(t, path, key, login) })
	}
}

func heldTokenFileRow(replaced bool) func(*testing.T) heldOutcome {
	return func(t *testing.T) heldOutcome {
		env := tokenFileEnv(t)
		file, session, expiry := env[TokenFileVar], env[SessionVar], time.Now().Add(time.Hour)
		replaceTokenFile(t, file, "fixture-file-token-1", session, expiry)
		w := &heldWorld{cfg: SessionCredentialConfig{Origin: heldOrigin, Getenv: getenvOf(env)}}
		w.start(t)
		w.refuseSent(0)
		if replaced {
			w.onRefuse = func() { replaceTokenFile(t, file, "fixture-file-token-2", session, expiry) }
		}
		return w.event(t, nil)
	}
}

func heldOutageWaiterRow(t *testing.T) heldOutcome {
	answered, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	w := &heldWorld{broker: &heldBroker{}}
	w.broker.url = newRawServer(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != TokenPath || r.ParseForm() != nil {
			http.NotFound(rw, r)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		if first.CompareAndSwap(false, true) {
			w.broker.posts.Add(1)
			rw.Header().Set("Retry-After", "1")
			rw.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(rw, `{"error":"temporarily_unavailable"}`)
			close(answered)
			return
		}
		<-release
		_, answer := credentialAnswer(int(w.broker.posts.Add(1)), r.PostForm)
		_ = json.NewEncoder(rw).Encode(answer)
	})
	var freed sync.Once
	free := func() { freed.Do(func() { close(release) }) }
	t.Cleanup(free)
	w.cfg = SessionCredentialConfig{Origin: heldOrigin, Getenv: getenvOf(map[string]string{BrokerURLVar: w.broker.url, tradeAttemptVar: "100"})}
	w.credential = credentialFixture(t, w.cfg)
	holder := make(chan error, 1)
	go func() {
		status, err := w.request(t)
		if err == nil && status != http.StatusOK {
			err = errors.New("the holder's request was not answered 200")
		}
		holder <- err
	}()
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("the broker never answered the first trade with its outage")
	}
	got := w.event(t, nil)
	free()
	if err := <-holder; err != nil || w.posts() != 2 {
		t.Errorf("the request that held the trade through the outage gave %v after %d token posts; want 200 after the outage's one retry", err, w.posts())
	}
	return got
}
