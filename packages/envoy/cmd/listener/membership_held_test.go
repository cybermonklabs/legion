package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func heldTestTokens(t *testing.T, broker *ciphertokentest.StubBroker, clock *listenerClock) *brokerTokens {
	t.Helper()
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL:        broker.Server.URL,
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           listenerBrokerOrigin,
	})
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   listenerBrokerAccount("listener-account-token"),
		Origins:   []string{listenerBrokerOrigin},
		Replay:    &spentProofsInMemory{},
		Address:   listenerSourceAddress,
		Now:       clock.Now,
		WaitArm:   testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("build the broker-token verifier: %v", err)
	}
	tokens.verifier.Store(verifier)
	return tokens
}

func listenerHeldText(person string) string {
	return "Dispatch holds " + person + "'s credentials; they work again once Dispatch confirms them"
}

func TestAPIAuthRefusesAHeldBrokerToken(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller, stranger := ciphertokentest.NewCaller(t), ciphertokentest.NewCaller(t)
	clock := &listenerClock{now: time.Now()}
	tokens := heldTestTokens(t, broker, clock)

	const person, token = "ada@example.com", "access-token-of-a-held-person"
	held := sessionAnswer("ses_held", person, caller.JKT())
	held.Held = true
	broker.Says(token, held)
	var served int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served++
		w.WriteHeader(http.StatusOK)
	})
	serve := func(request *http.Request) (*httptest.ResponseRecorder, string) {
		t.Helper()
		var logged logtest.Buffer
		response := httptest.NewRecorder()
		apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, next).ServeHTTP(response, request)
		return response, logged.String()
	}

	stolen := brokerTokenRequest(t, stranger, http.MethodPost, "/v1/messages/publish", token, `{}`)
	response, logged := serve(stolen)
	if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), "MEMBERSHIP_HELD") || served != 0 {
		t.Fatalf("the held token under a stranger's proof = %d %s, served %d times; want the 401 every refusal gets, with no code", response.Code, response.Body.String(), served)
	}
	assertBrokerRejectionLog(t, logged, "key_mismatch", token, stolen.Header.Get("DPoP"))

	request := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`)
	response, logged = serve(request)
	var refusal listenerwire.APIError
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	want := listenerHeldText(person)
	if response.Code != http.StatusUnauthorized || refusal.Code != "MEMBERSHIP_HELD" || refusal.Error != want || served != 0 {
		t.Fatalf("%s's broker token, which the broker answers held, = %d %s, served %d times; want 401 MEMBERSHIP_HELD saying %q", person, response.Code, response.Body.String(), served, want)
	}
	assertBrokerRejectionLog(t, logged, "membership_held", token, request.Header.Get("DPoP"))

	released := held
	released.Held = false
	broker.Says(token, released)
	clock.Advance(time.Duration(*held.ValidFor) * time.Second)
	response, logged = serve(brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`))
	if response.Code != http.StatusOK || served != 1 {
		t.Fatalf("%s's broker token once the broker answers her not held = %d %s, served %d times; want 200", person, response.Code, response.Body.String(), served)
	}
	assertBrokerRejectionLog(t, logged, "", token, "")
}

// If this test fails because it is brittle, delete it.
func TestAPIAuthRefusesAHeldBoxTokenNamingNoName(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	tokens := heldTestTokens(t, broker, &listenerClock{now: time.Now()})
	const token = "access-token-of-a-held-box"
	held := serviceAnswer("ses_box", "box", caller.JKT())
	held.Held = true
	broker.Says(token, held)
	var served int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served++
		w.WriteHeader(http.StatusOK)
	})
	var logged logtest.Buffer
	response := httptest.NewRecorder()
	request := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`)
	apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, next).ServeHTTP(response, request)
	var refusal listenerwire.APIError
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	const want = "Dispatch holds the credentials of the person this session's name belongs to; they work again once Dispatch confirms them"
	if response.Code != http.StatusUnauthorized || refusal.Code != "MEMBERSHIP_HELD" || refusal.Error != want || served != 0 {
		t.Fatalf("a box's held broker token naming no person = %d %s, served %d times; want 401 MEMBERSHIP_HELD saying %q", response.Code, response.Body.String(), served, want)
	}
	assertBrokerRejectionLog(t, logged.String(), "membership_held", token, request.Header.Get("DPoP"))
}

const brokerUnavailableText = "whether this token's person may still act could not be read; try again in a minute"

func TestAPIAuthRefusesAnExpiredStanding(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	// The clock stands on a whole second, so the whole seconds the broker counts to the deadline
	// end at the deadline itself.
	clock := &listenerClock{now: time.Now().Truncate(time.Second)}
	tokens := heldTestTokens(t, broker, clock)
	deadline := clock.Now().Add(3 * time.Second)
	const person, heldPerson = "ada@example.com", "bob@example.com"
	const token, heldToken = "access-token-served-until-a-deadline", "held-access-token-carrying-a-deadline"
	served := sessionAnswer("ses_served", person, caller.JKT())
	served.NotHeldUntil, served.ValidFor = deadline.Unix(), new(int64(3))
	broker.Says(token, served)
	held := sessionAnswer("ses_held", heldPerson, caller.JKT())
	held.Held, held.NotHeldUntil = true, deadline.Unix()
	broker.Says(heldToken, held)
	var reached int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		w.WriteHeader(http.StatusOK)
	})
	serve := func(token string) (*httptest.ResponseRecorder, string, string) {
		t.Helper()
		var logged logtest.Buffer
		request := brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`)
		response := httptest.NewRecorder()
		apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", &logged)}, next).ServeHTTP(response, request)
		return response, logged.String(), request.Header.Get("DPoP")
	}
	expect := func(when string, wantServed bool) {
		t.Helper()
		before := reached
		response, logged, proof := serve(token)
		var refusal listenerwire.APIError
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		switch {
		case wantServed && (response.Code != http.StatusOK || reached != before+1):
			t.Fatalf("%s's broker token %s = %d %s, reaching the route %d times; want 200", person, when, response.Code, response.Body.String(), reached-before)
		case !wantServed && (response.Code != http.StatusServiceUnavailable || refusal.Code != "BROKER_UNAVAILABLE" || refusal.Error != brokerUnavailableText || reached != before):
			t.Fatalf("%s's broker token %s = %d %s, reaching the route %d times; want 503 BROKER_UNAVAILABLE saying %q, and no route",
				person, when, response.Code, response.Body.String(), reached-before, brokerUnavailableText)
		case !wantServed && response.Header().Get("Retry-After") != "60":
			t.Fatalf("%s's broker token %s answered Retry-After %q, want 60: its text says to try again in a minute", person, when, response.Header().Get("Retry-After"))
		case !wantServed:
			assertBrokerRejectionLog(t, logged, "deadline_passed", token, proof)
		}
		response, _, _ = serve(heldToken)
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != http.StatusUnauthorized || refusal.Code != "MEMBERSHIP_HELD" || refusal.Error != listenerHeldText(heldPerson) || reached != before+map[bool]int{true: 1}[wantServed] {
			t.Fatalf("%s's held broker token carrying a deadline, %s = %d %s; want 401 MEMBERSHIP_HELD saying %q", heldPerson, when, response.Code, response.Body.String(), listenerHeldText(heldPerson))
		}
	}
	expect("before her deadline", true)
	clock.Advance(deadline.Sub(clock.Now()) - time.Millisecond)
	expect("a millisecond before her deadline, from the kept answer", true)
	if got := broker.Count(); got != 2 {
		t.Fatalf("two presentations of each token before the deadline cost %d introspections, want 2: each answer is kept until its deadline", got)
	}
	// What the broker answers once its gate judges her deadline passed.
	lapsed := served
	lapsed.NotHeldUntil, lapsed.ValidFor = oauthwire.NotHeldUntilPassed, new(int64(0))
	broker.Says(token, lapsed)
	clock.Advance(time.Millisecond)
	expect("at her deadline", false)
	clock.Advance(time.Second)
	expect("a second past her deadline", false)
}
