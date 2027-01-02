package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"authelia.com/provider/oauth2/handler/rfc9449"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const listenerBrokerOrigin = "http://127.0.0.1:9020"

type listenerBrokerAccount string

func (a listenerBrokerAccount) Read() (string, error) { return string(a), nil }

type spentProofsInMemory struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (s *spentProofsInMemory) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	key := jti + "\x00" + htu
	used := s.seen[key]
	s.seen[key] = true
	return used, nil
}

type spentProofsUnanswered struct{}

func (spentProofsUnanswered) CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error) {
	return false, errors.New("nats: no responders available for request")
}

func listenerBrokerTokens(t *testing.T, broker *ciphertokentest.StubBroker) *brokerTokens {
	t.Helper()
	return listenerBrokerTokensOver(t, broker.Server.URL, &spentProofsInMemory{})
}

func listenerBrokerTokensOver(t *testing.T, brokerURL string, replay rfc9449.DPoPReplayStorage, adjust ...func(*ciphertoken.Options)) *brokerTokens {
	t.Helper()
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        brokerURL,
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           listenerBrokerOrigin,
	})
	options := ciphertoken.Options{
		BrokerURL: brokerURL,
		Account:   listenerBrokerAccount("listener-account-token"),
		Origins:   []string{listenerBrokerOrigin},
		Replay:    replay,
		Address:   listenerSourceAddress,
		WaitArm:   testwait.BoundArm(t),
	}
	for _, change := range adjust {
		change(&options)
	}
	verifier, err := ciphertoken.New(options)
	if err != nil {
		t.Fatalf("build the broker-token verifier: %v", err)
	}
	tokens.verifier.Store(verifier)
	return tokens
}

func sessionAnswer(session, person, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:            true,
		Session:           session,
		Person:            person,
		ProjectScope:      ciphertoken.ProjectScopePerson,
		ValidFor:          new(int64(8)),
		ClientID:          ciphertoken.ExchangeClientID,
		Thumbprint:        jkt,
		ProjectsCheckedAt: time.Now().UnixMilli(),
	}
}

func serviceAnswer(session, service, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:            true,
		Session:           session,
		Service:           service,
		ProjectScope:      ciphertoken.ProjectScopePerson,
		ValidFor:          new(int64(8)),
		ClientID:          ciphertoken.ExchangeClientID,
		Thumbprint:        jkt,
		ProjectsCheckedAt: time.Now().UnixMilli(),
	}
}

func readOnlyAnswer(session, service, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      session,
		Service:      service,
		ProjectScope: ciphertoken.ProjectScopeNone,
		Scope:        ciphertoken.ScopeRead,
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

const jobService = "system:serviceaccount:example-ns:example-job"

func jobAnswer(session, scope, jkt string, projects ...string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      session,
		Service:      jobService,
		ProjectScope: scope,
		Projects:     projects,
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func brokerTokenRequest(t *testing.T, caller *ciphertokentest.Caller, method, path, token, body string) *http.Request {
	t.Helper()
	signed := caller.Signed(t, method, listenerBrokerOrigin+path, token)
	ctx, hangUp := context.WithCancel(context.Background())
	context.AfterFunc(testwait.Context(t), hangUp)
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", signed.Header.Get("Authorization"))
	request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	return request
}

func assertBrokerRejectionLog(t *testing.T, logged, wantReason, token, proof string) {
	t.Helper()
	const message = "listener: broker token rejected"
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(logged), "\n") {
		if strings.Contains(line, message) {
			lines++
			if !strings.Contains(line, `"reason":"`+wantReason+`"`) {
				t.Fatalf("rejection line does not name reason %q: %s", wantReason, line)
			}
		}
	}
	want := 0
	if wantReason != "" {
		want = 1
	}
	if lines != want {
		t.Fatalf("logged %d rejection lines, want %d; log: %s", lines, want, logged)
	}
	if token != "" && strings.Contains(logged, token) {
		t.Fatalf("the log repeats the access token it refused: %s", logged)
	}
	if proof != "" && strings.Contains(logged, proof) {
		t.Fatalf("the log repeats the proof it refused: %s", logged)
	}
}

func TestAPIAuthBrokerToken(t *testing.T) {
	t.Parallel()
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, ok := brokerCaller(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"session": caller.Session, "service": caller.Service, "person": caller.Person, "bound": ok})
	})

	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	stranger := ciphertokentest.NewCaller(t)
	const (
		personToken        = "access-token-of-a-person"
		personApproveToken = "access-token-of-a-person-with-approve"
		serviceToken       = "access-token-of-a-service"
		jobNamedToken      = "access-token-of-a-named-job"
		jobPublicToken     = "access-token-of-a-public-job"
		readOnlyToken      = "access-token-that-only-reads"
		revokedToken       = "access-token-that-was-revoked"
		unknownToken       = "access-token-the-broker-never-issued"
		strangerToken      = "access-token-bound-to-another-key"
		machineToken       = "access-token-of-a-machine-login"
	)
	person := sessionAnswer("ses_person", "person@example.com", caller.JKT())
	broker.Says(personToken, person)
	personApprove := sessionAnswer("ses_person_approve", "person@example.com", caller.JKT())
	personApprove.Scope = "person approve"
	broker.Says(personApproveToken, personApprove)
	broker.Says(serviceToken, serviceAnswer("ses_service", "example-fleet", caller.JKT()))
	broker.Says(jobNamedToken, jobAnswer("ses_job_named", ciphertoken.ProjectScopeNamed, caller.JKT(), "ACME"))
	broker.Says(jobPublicToken, jobAnswer("ses_job_public", ciphertoken.ProjectScopePublic, caller.JKT(), "PRIVA", "PRIVB"))
	broker.Says(readOnlyToken, readOnlyAnswer("ses_reader", "example-reader", caller.JKT()))
	broker.Says(revokedToken, ciphertoken.Introspection{Active: false})
	broker.Says(strangerToken, sessionAnswer("ses_person", "ada@example.com", caller.JKT()))
	broker.Says(machineToken, ciphertoken.Introspection{
		Active: true, ValidFor: new(int64(8)), ClientID: "agent-secrets-helper", Thumbprint: caller.JKT(),
	})

	cases := []struct {
		name        string
		configured  bool
		started     bool
		signer      *ciphertokentest.Caller
		token       string
		wantStatus  int
		wantReason  string
		wantCode    string
		wantSession string
		wantPerson  string
		wantService string
	}{
		{
			name:        "admits a token naming a session and a person",
			configured:  true,
			started:     true,
			token:       personToken,
			wantStatus:  http.StatusOK,
			wantSession: "ses_person",
			wantPerson:  person.Person,
		},
		{
			name:        "admits a person approve token as its person's session",
			configured:  true,
			started:     true,
			token:       personApproveToken,
			wantStatus:  http.StatusOK,
			wantSession: personApprove.Session,
			wantPerson:  personApprove.Person,
		},
		{
			name:        "admits a token naming a service and no person",
			configured:  true,
			started:     true,
			token:       serviceToken,
			wantStatus:  http.StatusOK,
			wantSession: "ses_service",
			wantService: "example-fleet",
		},
		{
			name:        "admits a job's named token",
			configured:  true,
			started:     true,
			token:       jobNamedToken,
			wantStatus:  http.StatusOK,
			wantSession: "ses_job_named",
			wantService: jobService,
		},
		{
			name:        "admits a job's public token",
			configured:  true,
			started:     true,
			token:       jobPublicToken,
			wantStatus:  http.StatusOK,
			wantSession: "ses_job_public",
			wantService: jobService,
		},
		{
			name:       "refuses a revoked token",
			configured: true,
			started:    true,
			token:      revokedToken,
			wantStatus: http.StatusUnauthorized,
			wantReason: "not_active",
			wantCode:   "BROKER_TOKEN_NOT_ACTIVE",
		},
		{
			name:       "refuses a token the broker never issued",
			configured: true,
			started:    true,
			token:      unknownToken,
			wantStatus: http.StatusUnauthorized,
			wantReason: "not_active",
			wantCode:   "BROKER_TOKEN_NOT_ACTIVE",
		},
		{
			name:       "refuses a proof signed by a key the token is not bound to",
			configured: true,
			started:    true,
			signer:     stranger,
			token:      strangerToken,
			wantStatus: http.StatusUnauthorized,
			wantReason: "key_mismatch",
		},
		{
			name:       "refuses a live token that is no session's credential",
			configured: true,
			started:    true,
			token:      machineToken,
			wantStatus: http.StatusUnauthorized,
			wantReason: "not_a_session",
		},
		{
			name:       "refuses a token that only reads",
			configured: true,
			started:    true,
			token:      readOnlyToken,
			wantStatus: http.StatusUnauthorized,
			wantReason: "not_a_session",
		},
		{
			name:       "answers a DPoP presentation while the spent-proof bucket is still opening with the starting 503",
			configured: true,
			token:      personToken,
			wantStatus: http.StatusServiceUnavailable,
			wantReason: "starting",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var tokens *brokerTokens
			switch {
			case tc.configured && tc.started:
				tokens = listenerBrokerTokens(t, broker)
			case tc.configured:
				tokens = newBrokerTokens(listenerBrokerConfig{
					BrokerURL:        broker.Server.URL,
					AccountTokenFile: "/var/run/secrets/broker/token",
					Origin:           listenerBrokerOrigin,
				})
			}
			signer := caller
			if tc.signer != nil {
				signer = tc.signer
			}
			request := brokerTokenRequest(t, signer, http.MethodPost, "/v1/messages/publish", tc.token, `{}`)
			recorder := httptest.NewRecorder()
			var logged logtest.Buffer
			handler := next
			if tc.wantStatus != http.StatusOK {
				handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					t.Errorf("the handler behind apiAuth ran for a presentation it should answer %d", tc.wantStatus)
				})
			}

			apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, handler).ServeHTTP(recorder, request)

			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			if tc.wantStatus == http.StatusOK {
				var admitted struct {
					Session string `json:"session"`
					Person  string `json:"person"`
					Service string `json:"service"`
					Bound   bool   `json:"bound"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &admitted); err != nil {
					t.Fatalf("decode what the handler was handed: %v", err)
				}
				if admitted.Bound != (tc.wantSession != "") || admitted.Session != tc.wantSession ||
					admitted.Person != tc.wantPerson || admitted.Service != tc.wantService {
					t.Fatalf("the handler was handed %+v, want session %q, person %q and service %q", admitted, tc.wantSession, tc.wantPerson, tc.wantService)
				}
			} else if body := recorder.Body.String(); tc.wantStatus == http.StatusUnauthorized && strings.Contains(body, tc.wantReason) {
				t.Fatalf("the refusal body names the failure class: %q", body)
			} else if tc.wantStatus == http.StatusUnauthorized {
				var refusal listenerwire.APIError
				if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil || refusal.Code != tc.wantCode || refusal.Error != "unauthorized" {
					t.Fatalf("the refusal body is %s, want error unauthorized and code %q", body, tc.wantCode)
				}
			}
			assertBrokerRejectionLog(t, logged.String(), tc.wantReason, tc.token, request.Header.Get("DPoP"))
		})
	}
}

func TestAPIAuthRefusesAReplayedProof(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-replayed"
	broker.Says(token, sessionAnswer("ses_replay", "ada@example.com", caller.JKT()))
	tokens := listenerBrokerTokens(t, broker)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	signed := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`)
	replay := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(`{}`))
	replay.Host = signed.Host
	replay.Header = signed.Header.Clone()

	first := httptest.NewRecorder()
	apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", io.Discard)}, next).ServeHTTP(first, signed)
	if first.Code != http.StatusNoContent {
		t.Fatalf("the first presentation: status = %d, want 204; body = %s", first.Code, first.Body.String())
	}

	second := httptest.NewRecorder()
	var logged logtest.Buffer
	apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, next).ServeHTTP(second, replay)
	if second.Code != http.StatusUnauthorized {
		t.Fatalf("the replayed proof: status = %d, want 401; body = %s", second.Code, second.Body.String())
	}
	assertBrokerRejectionLog(t, logged.String(), "proof_invalid", token, replay.Header.Get("DPoP"))
}

func TestAPIAuthAnswers503WhenTheBrokerCannotBeReached(t *testing.T) {
	t.Parallel()
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-nobody-answers-about"
	tokens := listenerBrokerTokensOver(t, "http://"+testport.Refused(t), &spentProofsInMemory{})
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	recorder := httptest.NewRecorder()
	var logged logtest.Buffer
	apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, next).
		ServeHTTP(recorder, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`))

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", recorder.Code, recorder.Body.String())
	}
	if retry := recorder.Header().Get("Retry-After"); retry == "" {
		t.Fatal("the 503 carries no Retry-After")
	}
	assertBrokerRejectionLog(t, logged.String(), "unavailable", token, "")
}

func TestAPIAuthAnswersTheBrokersRetryAfterWhenItCouldNotCheckAToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, brokerRetryAfter, retryAfter string }{
		{"the broker's 503 asking 5 s", "5", "5"},
		{"the broker's 503 asking 90 s", "90", "90"},
		{"the broker's 503 naming no wait", "", "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := ciphertokentest.NewStubBroker(t)
			caller := ciphertokentest.NewCaller(t)
			const presented = "access-token-the-broker-could-not-check-its-caller-for"
			broker.Answers(presented, keySetOutage(t, row.brokerRetryAfter).Write)
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

			recorder := httptest.NewRecorder()
			var logged logtest.Buffer
			apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, broker), logger: logging.NewWithWriter("test-machine", &logged)}, next).
				ServeHTTP(recorder, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", presented, `{}`))

			if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != row.retryAfter {
				t.Fatalf("status = %d, Retry-After %q, want 503 with Retry-After %q; body = %s",
					recorder.Code, recorder.Header().Get("Retry-After"), row.retryAfter, recorder.Body.String())
			}
			assertBrokerRejectionLog(t, logged.String(), "unavailable", presented, "")
		})
	}
}

func TestAPIAuthAnswers503WhenTheSpentProofStoreCannotAnswer(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-whose-proof-could-not-be-recorded"
	broker.Says(token, sessionAnswer("ses_unrecorded", "ada@example.com", caller.JKT()))
	tokens := listenerBrokerTokensOver(t, broker.Server.URL, spentProofsUnanswered{})
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	recorder := httptest.NewRecorder()
	var logged logtest.Buffer
	request := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`)
	apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, next).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", recorder.Code, recorder.Body.String())
	}
	if retryAfter := recorder.Header().Get("Retry-After"); retryAfter != "1" {
		t.Fatalf("Retry-After = %q, want 1: the caller is asked to come back", retryAfter)
	}
	assertBrokerRejectionLog(t, logged.String(), brokerTokenCheckFailed, token, request.Header.Get("DPoP"))
}

func TestAPIAuthDoesNotRetryADPoPPresentationAsABearer(t *testing.T) {
	t.Parallel()
	const shared = "expected-token"
	broker := ciphertokentest.NewStubBroker(t)
	tokens := listenerBrokerTokens(t, broker)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler := apiAuth(listenerAPIAuth{token: shared, brokers: tokens, logger: logging.NewWithWriter("test-machine", io.Discard)}, next)

	asDPoP := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	asDPoP.Host = "127.0.0.1:9020"
	asDPoP.Header.Set("Authorization", "DPoP "+shared)
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, asDPoP)
	if refused.Code != http.StatusUnauthorized {
		t.Fatalf("the shared token presented under the DPoP scheme: status = %d, want 401", refused.Code)
	}

	asBearer := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	asBearer.Host = "127.0.0.1:9020"
	asBearer.Header.Set("Authorization", "Bearer "+shared)
	served := httptest.NewRecorder()
	handler.ServeHTTP(served, asBearer)
	if served.Code != http.StatusNoContent {
		t.Fatalf("the shared bearer on a listener that also takes broker tokens: status = %d, want 204", served.Code)
	}
}

func TestAPIAuthLeavesARequestWithNoTokenToTheRuleItAlwaysHad(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	tokens := listenerBrokerTokens(t, broker)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler := apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", io.Discard)}, next)

	served := httptest.NewRecorder()
	loopback := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	loopback.Host = "127.0.0.1:9020"
	handler.ServeHTTP(served, loopback)
	if served.Code != http.StatusNoContent {
		t.Fatalf("an unauthenticated request to an open listener that takes broker tokens: status = %d, want 204; body = %s", served.Code, served.Body.String())
	}

	refused := httptest.NewRecorder()
	rebinding := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	rebinding.Host = "rebind.attacker.example"
	handler.ServeHTTP(refused, rebinding)
	if refused.Code != http.StatusMisdirectedRequest {
		t.Fatalf("a rebinding host on a listener that takes broker tokens: status = %d, want 421", refused.Code)
	}
}

func TestResolveListenerBrokerConfig(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		env         map[string]string
		want        listenerBrokerConfig
		wantMissing []string
	}{
		{
			name: "no variable set takes no broker token",
			env:  map[string]string{},
		},
		{
			name: "a pod names the broker, its projected token and its own origin",
			env: map[string]string{
				EnvBrokerURL:              "https://broker.example",
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
				EnvPublicURL:              "https://listener.example",
			},
			want: listenerBrokerConfig{
				BrokerURL:        "https://broker.example",
				AccountTokenFile: "/var/run/secrets/broker/token",
				Origin:           "https://listener.example",
			},
		},
		{
			name: "a VM names the audience its machine identity is minted for",
			env: map[string]string{
				EnvBrokerURL:            "https://broker.example",
				EnvBrokerGoogleAudience: "legion-broker-pod",
				EnvPublicURL:            "https://listener.example",
			},
			want: listenerBrokerConfig{
				BrokerURL:      "https://broker.example",
				GoogleAudience: "legion-broker-pod",
				Origin:         "https://listener.example",
			},
		},
		{
			name: "an account with no broker names the broker",
			env: map[string]string{
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
				EnvPublicURL:              "https://listener.example",
			},
			wantMissing: []string{EnvBrokerURL},
		},
		{
			name: "an origin with no broker names the broker",
			env:  map[string]string{EnvPublicURL: "https://listener.example"},
			wantMissing: []string{
				EnvBrokerURL,
			},
		},
		{
			name: "two identities are one too many",
			env: map[string]string{
				EnvBrokerURL:              "https://broker.example",
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
				EnvBrokerGoogleAudience:   "legion-broker-pod",
				EnvPublicURL:              "https://listener.example",
			},
			wantMissing: []string{EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience},
		},
		{
			name: "no identity at all names both it could be",
			env: map[string]string{
				EnvBrokerURL: "https://broker.example",
				EnvPublicURL: "https://listener.example",
			},
			wantMissing: []string{EnvBrokerAccountTokenFile, EnvBrokerGoogleAudience},
		},
		{
			name: "a broker with no origin names the origin",
			env: map[string]string{
				EnvBrokerURL:              "https://broker.example",
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
			},
			wantMissing: []string{EnvPublicURL},
		},
		{
			name: "proof origins are read as bare origins, beside the public one",
			env: map[string]string{
				EnvBrokerURL:              "https://broker.example",
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
				EnvPublicURL:              "http://listener.example-tailnet.ts.net:9020",
				EnvProofOrigins:           " https://listener.internal.example , http://10.0.0.7:9020",
			},
			want: listenerBrokerConfig{
				BrokerURL:        "https://broker.example",
				AccountTokenFile: "/var/run/secrets/broker/token",
				Origin:           "http://listener.example-tailnet.ts.net:9020",
				ProofOrigins:     []string{"https://listener.internal.example", "http://10.0.0.7:9020"},
			},
		},
		{
			name: "a broker at a spelling of localhost that Go sends to HTTP_PROXY",
			env: map[string]string{
				EnvBrokerURL:              "http://LOCALHOST:8443",
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
				EnvPublicURL:              "https://listener.example",
			},
			wantMissing: []string{EnvBrokerURL, "HTTP_PROXY"},
		},
		{
			name:        "proof origins alone name the broker",
			env:         map[string]string{EnvProofOrigins: "https://listener.internal.example"},
			wantMissing: []string{EnvBrokerURL, EnvProofOrigins},
		},
		{
			name: "a proof origin with a path is refused by its position",
			env: map[string]string{
				EnvBrokerURL:              "https://broker.example",
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
				EnvPublicURL:              "https://listener.example",
				EnvProofOrigins:           "https://listener.internal.example,https://listener.other.example/v1",
			},
			wantMissing: []string{EnvProofOrigins + " entry 2 of 2"},
		},
		{
			name: "an empty proof origin is refused by its position",
			env: map[string]string{
				EnvBrokerURL:              "https://broker.example",
				EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token",
				EnvPublicURL:              "https://listener.example",
				EnvProofOrigins:           "https://listener.internal.example,",
			},
			wantMissing: []string{EnvProofOrigins + " entry 2 of 2 is empty"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config, err := resolveListenerBrokerConfig(func(key string) string { return tc.env[key] })
			if len(tc.wantMissing) > 0 {
				if err == nil {
					t.Fatalf("resolveListenerBrokerConfig(%v) error = nil, want one naming %v", tc.env, tc.wantMissing)
				}
				for _, named := range tc.wantMissing {
					if !strings.Contains(err.Error(), named) {
						t.Fatalf("resolveListenerBrokerConfig(%v) error = %q, want it to name %s", tc.env, err, named)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveListenerBrokerConfig(%v) error = %v, want nil", tc.env, err)
			}
			if !reflect.DeepEqual(config, tc.want) {
				t.Fatalf("resolveListenerBrokerConfig(%v) = %+v, want %+v", tc.env, config, tc.want)
			}
			if config.configured() != (tc.want.BrokerURL != "") {
				t.Fatalf("configured() = %t for %+v", config.configured(), config)
			}
		})
	}
}

func TestAProofNamingAnOriginTheListenerIsReachedAtIsAdmitted(t *testing.T) {
	t.Parallel()
	const (
		token     = "access-token-of-a-session-at-the-new-name"
		newOrigin = "https://listener.internal.example"
	)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, sessionAnswer("ses_at_the_new_name", "person@example.com", caller.JKT()))
	accountFile := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the listener's own account token: %v", err)
	}
	client := setupPublishTestClient(t)
	env := map[string]string{
		EnvBrokerURL:              broker.Server.URL,
		EnvBrokerAccountTokenFile: accountFile,
		EnvPublicURL:              listenerBrokerOrigin,
	}
	served := func(proofOrigins, signedFor string) int {
		t.Helper()
		env := maps.Clone(env)
		env[EnvProofOrigins] = proofOrigins
		config, err := resolveListenerBrokerConfig(func(key string) string { return env[key] })
		if err != nil {
			t.Fatalf("%s=%q: %v", EnvProofOrigins, proofOrigins, err)
		}
		tokens := newBrokerTokens(config)
		if err := tokens.open(t.Context(), client.Conn, 1); err != nil {
			t.Fatalf("open the spent-proof bucket: %v", err)
		}
		signed := caller.Signed(t, http.MethodGet, signedFor+"/v1/sessions", token)
		request := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
		request.Host = "listener.internal.example"
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
		recorder := httptest.NewRecorder()
		auth := listenerAPIAuth{brokers: tokens, allowedHosts: []string{"listener.internal.example"}, logger: logging.NewWithWriter("test", io.Discard)}
		apiAuth(auth, noContent).ServeHTTP(recorder, request)
		return recorder.Code
	}
	for _, row := range []struct {
		what, proofOrigins, signedFor string
		want                          int
	}{
		{"a proof naming the new name, which ENVOY_PROOF_ORIGINS lists", newOrigin, newOrigin, http.StatusNoContent},
		{"the control: the same proof with ENVOY_PROOF_ORIGINS unset", "", newOrigin, http.StatusUnauthorized},
		{"a proof naming ENVOY_PUBLIC_URL beside the list", newOrigin, listenerBrokerOrigin, http.StatusNoContent},
		{"a proof naming an origin neither variable lists", newOrigin, "https://listener.other.example", http.StatusUnauthorized},
	} {
		if got := served(row.proofOrigins, row.signedFor); got != row.want {
			t.Errorf("%s: status %d, want %d", row.what, got, row.want)
		}
	}
}

func TestAPIAuthReadsOnlyTheDPoPSchemeAsABrokerToken(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	tokens := listenerBrokerTokens(t, broker)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler := apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", io.Discard)}, next)

	for _, authorization := range []string{"DPoP", "DPoP ", "Bearer something"} {
		request := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Authorization", authorization)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("Authorization %q: status = %d, want 204 from the open listener; body = %s", authorization, recorder.Code, recorder.Body.String())
		}
	}
}

func TestAPIAuthWithNoBrokerSettingIsTheListenerItAlwaysWas(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-of-a-session-on-another-listener"
	broker.Says(token, sessionAnswer("ses_elsewhere", "ada@example.com", caller.JKT()))

	issuer := oidctest.New(t)
	verifier := oidc.NewLazyVerifier(issuer.URL(), listenerTestAudience)

	bound := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, bound = brokerCaller(r)
		w.WriteHeader(http.StatusNoContent)
	})

	for _, tc := range []struct {
		name       string
		shared     string
		verifier   *oidc.LazyVerifier
		wantStatus int
	}{
		{
			name:       "an open listener serves it",
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "a listener that requires the shared bearer answers its own 401",
			shared:     "expected-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "a listener that requires a service-account token answers its own 401",
			verifier:   verifier,
			wantStatus: http.StatusUnauthorized,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound = false
			var logged logtest.Buffer
			handler := apiAuth(listenerAPIAuth{token: tc.shared, verifier: tc.verifier, logger: logging.NewWithWriter("test-machine", &logged)}, next)
			request := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`)

			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)

			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			if tc.wantStatus == http.StatusUnauthorized {
				if body := recorder.Body.String(); body != "{\"error\":\"unauthorized\"}\n" {
					t.Fatalf("body = %q, want the one 401 body every refused credential shares", body)
				}
			} else if bound {
				t.Fatal("a listener that takes no broker token handed the route a broker caller")
			}
			if broker.Count() != 0 {
				t.Fatalf("the listener made %d introspections, want none: it takes no broker token", broker.Count())
			}
			assertBrokerRejectionLog(t, logged.String(), "", token, request.Header.Get("DPoP"))
		})
	}

	if got := describeListenerAPIAuth(listenerAPIAuth{token: "expected-token"}, issuer.URL()); got != "shared token and oidc "+issuer.URL() {
		t.Fatalf("describeListenerAPIAuth with no broker setting = %q, want the two bearers alone", got)
	}
}

func resultsAnswer(session, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      session,
		Person:       "ada@example.com",
		ProjectScope: ciphertoken.ProjectScopeResults,
		Projects:     []string{"ACME"},
		Scope:        ciphertoken.ScopeResults,
		CI: &ciphertoken.CIRun{
			Repository: "example-org/example-repo", WorkflowRef: "example-org/example-repo/.github/workflows/ci-results.yaml@refs/heads/topic",
			Ref: "refs/heads/topic", SHA: "0123456789abcdef0123456789abcdef01234567", EventName: "push",
			RunID: "7", RunAttempt: "1", RunnerEnvironment: "github-hosted", CheckRunID: "97",
		},
		ValidFor:   new(int64(8)),
		ClientID:   ciphertoken.ExchangeClientID,
		Thumbprint: jkt,
	}
}

func TestADelegatedTokenIsAdmittedToTheSendRouteAlone(t *testing.T) {
	t.Parallel()
	broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	tokens := listenerBrokerTokensOver(t, broker.Server.URL, &spentProofsInMemory{}, func(options *ciphertoken.Options) { options.ServesDelegation = true })
	handler := apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", io.Discard)}, served)
	for i, row := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/v1/messages/send", http.StatusNoContent},
		{http.MethodPost, "/v1/messages/publish", http.StatusForbidden},
		{http.MethodGet, "/v1/messages/send", http.StatusForbidden},
		{http.MethodGet, "/v1/sessions", http.StatusForbidden},
		{http.MethodGet, "/v1/roles/ACME.triage", http.StatusForbidden},
	} {
		token := fmt.Sprintf("delegated-token-%d", i)
		answer := sessionAnswer("ses_subject", "ada@example.com", caller.Thumbprint)
		answer.ProjectScope, answer.Projects, answer.Subject = ciphertoken.ProjectScopeDelegated, []string{"ACME"}, "ses_subject"
		answer.Act = &oauthwire.Actor{Subject: oauthwire.LegionDaemonSessionPrefix + "ACME"}
		broker.Answers(token, answer.Write)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, brokerTokenRequest(t, caller, row.method, row.path, token, "{}"))
		if recorder.Code != row.want || row.want == http.StatusForbidden && !strings.Contains(recorder.Body.String(), listenerwire.CodeDelegationOnlyToken) {
			t.Errorf("%s %s = %d %s, want %d", row.method, row.path, recorder.Code, recorder.Body.String(), row.want)
		}
	}
}
