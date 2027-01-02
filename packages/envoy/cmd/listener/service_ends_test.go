//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/serviceend"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const soundPod, leakedPod = "0f0e0d0c-0000-4000-8000-000000000001", "0f0e0d0c-0000-4000-8000-000000000002"

type serviceEndsRig struct {
	broker  *ciphertokentest.StubBroker
	clock   *clocktest.Fake
	cluster clusterIssuer
	google  googleStandIn
	auth    listenerAPIAuth
}

func newServiceEndsRig(t *testing.T) *serviceEndsRig {
	t.Helper()
	broker, fake := ciphertokentest.NewStubBroker(t), clocktest.New(time.Now())
	cluster, google := newClusterIssuer(t), newGoogleStandIn(t, listenerGoogleAccount)
	return &serviceEndsRig{broker: broker, clock: fake, cluster: cluster, google: google, auth: listenerAPIAuth{
		verifier: cluster.verifier, accounts: []string{listenerListedSubject}, google: google.identities,
		ends:   serviceend.New(serviceend.NewCipher(broker.Server.URL, listenerBrokerAccount("the listener's own token"), nil), fake, slog.New(slog.DiscardHandler)),
		logger: logging.New("service-ends"),
	}}
}

func (r *serviceEndsRig) podToken(t *testing.T, subject, pod string) string {
	t.Helper()
	claims := r.cluster.issuer.Claims(subject, listenerTestAudience)
	if pod != "" {
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
	}
	return r.cluster.issuer.Mint(t, r.cluster.key, claims)
}

func (r *serviceEndsRig) googleToken(t *testing.T, issued time.Time) string {
	t.Helper()
	claims := r.google.issuer.Claims("118000000000000000001", listenerGoogleAudience)
	claims["iat"], claims["email"], claims["email_verified"] = issued.Unix(), strings.ToUpper(listenerGoogleAccount), true
	return r.google.issuer.Mint(t, r.google.key, claims)
}

func (r *serviceEndsRig) silence() {
	r.broker.AnswersServiceEnds(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"code":"DATABASE_UNAVAILABLE","error":"the database does not answer"}`, http.StatusServiceUnavailable)
	})
}

func (r *serviceEndsRig) requireCall(t *testing.T, when, token string, status int, code string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	apiAuth(r.auth, served).ServeHTTP(recorder, bearerRequest("/v1/sessions", "Bearer "+token))
	requireServiceAnswer(t, when, recorder, status, code)
}

func requireServiceAnswer(t *testing.T, when string, recorder *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var answer listenerwire.APIError
	if recorder.Body.Len() > 0 {
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: decode %q: %v", when, recorder.Body, err)
		}
	}
	if recorder.Code != status || answer.Code != code {
		t.Errorf("%s: %d %s, want %d %s", when, recorder.Code, recorder.Body, status, code)
	}
	if again := recorder.Header().Get("Retry-After"); status == http.StatusServiceUnavailable && again != "1" {
		t.Errorf("%s: a 503 with Retry-After %q, want 1", when, again)
	}
}

func TestAnEndedPodIsRefusedAndTheOtherPodsOfItsServiceAreNot(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	sound, leaked := rig.podToken(t, listenerListedSubject, soundPod), rig.podToken(t, listenerListedSubject, leakedPod)
	podless := rig.podToken(t, listenerListedSubject, "")
	rig.requireCall(t, "the pod before its end", leaked, http.StatusNoContent, "")

	rig.broker.EndPod(leakedPod)
	rig.clock.Advance(serviceend.KeptFor)
	rig.requireCall(t, "the ended pod", leaked, http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "the ended pod with a new token", rig.podToken(t, listenerListedSubject, leakedPod), http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "the other pod", sound, http.StatusNoContent, "")

	rig.silence()
	rig.clock.Advance(serviceend.SilenceLimit - time.Second)
	rig.requireCall(t, "the ended pod while the broker is silent", leaked, http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "the other pod while the broker is silent", sound, http.StatusNoContent, "")
	rig.requireCall(t, "a token without a pod while the broker is silent", podless, http.StatusNoContent, "")
	rig.clock.Advance(serviceend.KeptFor)
	rig.requireCall(t, "the ended pod after ten minutes of silence", leaked, http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "the other pod after ten minutes of silence", sound, http.StatusServiceUnavailable, listenerwire.CodeIdentityUnchecked)
	rig.requireCall(t, "a token without a pod after ten minutes of silence", podless, http.StatusServiceUnavailable, listenerwire.CodeIdentityUnchecked)

	rig.broker.AnswersServiceEnds(nil)
	rig.clock.Advance(serviceend.KeptFor)
	rig.requireCall(t, "the other pod once the broker answers", sound, http.StatusNoContent, "")
}

func TestAnEndedGoogleAccountGetsInWithANewerTokenAlone(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	end := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
	rig.requireCall(t, "the account before its end", rig.googleToken(t, end), http.StatusNoContent, "")
	rig.broker.EndAccount(listenerGoogleAccount, end)
	rig.clock.Advance(serviceend.KeptFor)
	rig.requireCall(t, "a token from before the end", rig.googleToken(t, end.Add(-time.Second)), http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "a token from the second of the end", rig.googleToken(t, end), http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "a newer token", rig.googleToken(t, end.Add(time.Second)), http.StatusNoContent, "")

	again := end.Add(time.Minute)
	rig.broker.EndAccount(listenerGoogleAccount, again)
	rig.clock.Advance(serviceend.KeptFor)
	rig.requireCall(t, "the newer token after a second end", rig.googleToken(t, end.Add(time.Second)), http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "a token from after the second end", rig.googleToken(t, again.Add(time.Second)), http.StatusNoContent, "")
}

func TestAGoogleAccountOnTheGeneralListEndsByItsAddress(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	keys, err := oidc.NewKeys(testwait.Context(t), rig.cluster.issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	rig.auth.verifier = oidc.DiscoveredVerifier(oidc.NewWithKeys(oidc.GoogleIssuer, listenerTestAudience, keys), oidc.WithWaitArm(testwait.BoundArm(t)))
	end := time.Now().Add(-30 * time.Minute).Truncate(time.Second)
	token := func(issued time.Time, email any, verified bool) string {
		claims := rig.cluster.issuer.Claims(listenerListedSubject, listenerTestAudience)
		claims["iss"], claims["iat"], claims["email_verified"] = oidc.GoogleIssuer, issued.Unix(), verified
		if email != nil {
			claims["email"] = email
		}
		return rig.cluster.issuer.Mint(t, rig.cluster.key, claims)
	}
	address := strings.ToUpper(listenerGoogleAccount)
	rig.requireCall(t, "the account before its end", token(end, address, true), http.StatusNoContent, "")
	rig.requireCall(t, "a token without an address", token(end, nil, true), http.StatusUnauthorized, "")
	rig.requireCall(t, "a token whose address Google did not verify", token(end, address, false), http.StatusUnauthorized, "")
	rig.broker.EndAccount(listenerGoogleAccount, end)
	rig.clock.Advance(serviceend.KeptFor)
	rig.requireCall(t, "a token from the second of the end", token(end, address, true), http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	rig.requireCall(t, "a newer token", token(end.Add(time.Second), address, true), http.StatusNoContent, "")
}

func TestATokenThatTheListenerTakesFromNobodyCausesNoQuestion(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	rig.requireCall(t, "an account on no list", rig.podToken(t, listenerUnlistedSubject, soundPod), http.StatusUnauthorized, "")
	rig.requireCall(t, "a Google account on no list", rig.google.token(t, listenerGoogleOtherEmail, true, listenerGoogleAudience), http.StatusUnauthorized, "")
	stranger := newServiceEndsRig(t)
	claims := stranger.cluster.issuer.Claims(listenerListedSubject, listenerTestAudience)
	claims["iss"] = rig.cluster.issuer.URL()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": soundPod}}
	rig.requireCall(t, "a token that its issuer did not sign", stranger.cluster.issuer.Mint(t, stranger.cluster.key, claims), http.StatusUnauthorized, "")
	if asked := rig.broker.ServiceEndQuestions(); len(asked) != 0 {
		t.Errorf("the listener asked the broker %q, want nothing", asked)
	}
}

func TestACheckWaitEndsWithTheServiceThatHoldsIt(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	client := setupPublishTestClient(t)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client}, "service-ends", rig.auth.logger)
	handler := apiAuth(rig.auth, mux)
	const repo, subjects = "example/repo", "notifications.github.example.repo.pr."
	wait := func(pr int, prSubject, pod string) <-chan *httptest.ResponseRecorder {
		return startCIWaitForCredential(t, client, handler, bearerRequest(ciWaitGrantPath(repo, pr), "Bearer "+rig.podToken(t, listenerListedSubject, pod)), prSubject)
	}
	leaked, sound := wait(43, subjects+"43.checks", leakedPod), wait(42, subjects+"42.checks", soundPod)
	rig.broker.EndPod(leakedPod)
	rig.clock.Advance(serviceend.KeptFor)
	ended := testwait.Receive(t, "the end of the ended pod's wait", leaked)
	requireServiceAnswer(t, "the ended pod's wait", ended, http.StatusUnauthorized, listenerwire.CodeServiceEnded)
	if !ended.Flushed {
		t.Error("the ended pod's wait sends its answer only once its reader is deleted, which can outlast the connection")
	}

	payload := publishCIWaitFixture(t, client, subjects+"42.checks", repo, 42, ciWaitGrantSHA)
	if reply := testwait.Receive(t, "the settlement at the other pod's wait", sound); reply.Code != http.StatusOK || strings.TrimSpace(reply.Body.String()) != payload {
		t.Errorf("the other pod's wait answered %d %s, want 200 %s", reply.Code, reply.Body, payload)
	}

	unchecked := wait(44, subjects+"44.checks", soundPod)
	rig.silence()
	rig.clock.Advance(serviceend.SilenceLimit + serviceend.KeptFor)
	requireServiceAnswer(t, "a wait after ten minutes of silence", testwait.Receive(t, "the end of a wait after ten minutes of silence", unchecked), http.StatusServiceUnavailable, listenerwire.CodeIdentityUnchecked)
}

type serviceEndsAnswer func(about serviceend.Service) serviceend.End

func (answer serviceEndsAnswer) Ask(_ context.Context, about serviceend.Service) (serviceend.End, error) {
	return answer(about), nil
}

func TestARequestEndsWithinTenSecondsOfTheEndOfItsService(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for lead := time.Duration(0); lead <= serviceend.KeptFor; lead += 500 * time.Millisecond {
			ended := time.Now().Add(time.Minute)
			auth := listenerAPIAuth{ends: serviceend.New(serviceEndsAnswer(func(about serviceend.Service) serviceend.End {
				return serviceend.End{Ended: about.Pod == leakedPod && !time.Now().Before(ended)}
			}), clock.Real(), slog.New(slog.DiscardHandler))}
			sound, releaseSound := auth.whileAdmitted(t.Context(), serviceCaller{service: serviceend.Service{Pod: soundPod}})
			time.Sleep(time.Minute - lead)
			_ = auth.ends.Judge(t.Context(), serviceend.Service{Pod: leakedPod}, time.Time{})
			leaked, release := auth.whileAdmitted(t.Context(), serviceCaller{service: serviceend.Service{Pod: leakedPod}})
			<-leaked.Done()
			if after := time.Since(ended); !errors.Is(context.Cause(leaked), serviceend.ErrEnded) || after < 0 || after >= 10*time.Second {
				t.Errorf("a request that began %s before its pod's end ended %s after it with %v, want ErrEnded within ten seconds", lead, after, context.Cause(leaked))
			}
			if sound.Err() != nil {
				t.Errorf("the other pod's request ended: %v", context.Cause(sound))
			}
			release()
			releaseSound()
		}
	})
}

func TestAListenerWithNoAnswerAboutServiceEndsStaysOutWhileAnotherAdmitsServices(t *testing.T) {
	t.Parallel()
	receiver := newReceiverRig(t, testnats.URL(t), "first-ready-service-ends", "pod-only", nil, testReceiveTiming(), productionLeaseConfig())
	receiver.receiver.lease.Store(nil)
	deps := openHealthzDeps(t, receiver.client, receiver.receiver)
	rig := newServiceEndsRig(t)
	rig.silence()
	if err := rig.auth.ends.Judge(t.Context(), serviceend.Service{Pod: soundPod}, time.Time{}); !errors.Is(err, serviceend.ErrUnanswered) {
		t.Fatalf("control: the silent broker had this listener judge a service %v, want ErrUnanswered", err)
	}
	serve := func(answer http.HandlerFunc) string {
		server := httptest.NewServer(answer)
		t.Cleanup(server.Close)
		return server.URL
	}
	answers := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for _, c := range []struct {
		name, service string
		waits         bool
	}{
		{"another copy of an earlier release serves", serve(answers(http.StatusOK, `{"status":"healthy"}`)), true},
		{"another copy that the broker answered serves", serve(answers(http.StatusOK, `{"status":"degraded","service_ends":true}`)), true},
		{"another copy serves that the broker never answered", serve(answers(http.StatusOK, `{"status":"healthy","service_ends":false}`)), false},
		{"no copy stands behind the Service", gone.URL, false},
		{"a proxy answers for the empty Service", serve(answers(http.StatusServiceUnavailable, "no healthy upstream")), false},
		{"the Service does not answer", serve(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }), false},
		{"no Service is named", "", false},
	} {
		deps.serviceEnds = newServiceEndsGate(rig.auth.ends, c.service)
		code, body := firstReadyHealthz(t, deps)()
		if c.waits && (code != http.StatusServiceUnavailable || body.Status != listenerwire.HealthStarting || body.Error != waitsForServiceEnds) {
			t.Errorf("%s: /healthz = %d %+v, want 503 starting for the broker's first answer", c.name, code, body)
		}
		if !c.waits && code != http.StatusOK {
			t.Errorf("%s: /healthz = %d %+v, want 200", c.name, code, body)
		}
	}

	var itself atomic.Pointer[http.HandlerFunc]
	var asked atomic.Int64
	own := serve(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		(*itself.Load())(w, r)
	})
	deps.serviceEnds = newServiceEndsGate(rig.auth.ends, own)
	var state atomic.Pointer[listenerDeps]
	state.Store(deps)
	handler := healthzHandler(&state, nil, nil, nil)
	itself.Store(&handler)
	recorder := httptest.NewRecorder()
	handler(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recorder.Code != http.StatusOK || asked.Load() != 1 {
		t.Errorf("a listener whose Service leads to itself: /healthz = %d %s after %d questions, want 200 after one", recorder.Code, recorder.Body, asked.Load())
	}

	var admits atomic.Bool
	deps.serviceEnds = newServiceEndsGate(rig.auth.ends, serve(func(w http.ResponseWriter, _ *http.Request) {
		if !admits.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = w.Write([]byte(`{"status":"healthy"}`))
	}))
	for _, other := range []bool{false, true} {
		admits.Store(other)
		if code, body := firstReadyHealthz(t, deps)(); code != http.StatusOK {
			t.Errorf("a ready copy beside another that serves (%t): /healthz = %d %+v, want 200", other, code, body)
		}
	}

	deps.serviceEnds = newServiceEndsGate(rig.auth.ends, serve(answers(http.StatusOK, `{"status":"healthy"}`)))
	rig.broker.AnswersServiceEnds(nil)
	rig.clock.Advance(serviceend.KeptFor)
	if err := rig.auth.ends.Judge(t.Context(), serviceend.Service{}, time.Time{}); err != nil {
		t.Fatalf("the broker's first answer: %v", err)
	}
	if code, body := firstReadyHealthz(t, deps)(); code != http.StatusOK {
		t.Errorf("/healthz after the broker's first answer = %d %+v, want 200", code, body)
	}
}

func TestHealthzSaysWhetherTheBrokerHasAnsweredAboutServiceEnds(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	read := func(auth listenerAPIAuth) *bool {
		var health listenerwire.Health
		issuerHealthFields(auth, &health)
		return health.ServiceEnds
	}
	if answered := read(rig.auth); answered == nil || *answered {
		t.Errorf("service_ends before the first answer = %v, want false", answered)
	}
	rig.requireCall(t, "a service", rig.podToken(t, listenerListedSubject, soundPod), http.StatusNoContent, "")
	if answered := read(rig.auth); answered == nil || !*answered {
		t.Errorf("service_ends after the first answer = %v, want true", answered)
	}
	if answered := read(listenerAPIAuth{}); answered != nil {
		t.Errorf("service_ends of a listener that asks nobody = %t, want none", *answered)
	}
}

func TestAListenerWithoutAnOriginAsksAboutServiceEndsAlone(t *testing.T) {
	t.Parallel()
	base := map[string]string{EnvBrokerURL: "https://broker.example", EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token"}
	kubernetes := map[string]string{"ENVOY_OIDC_ISSUER": "https://issuer.example", "ENVOY_OIDC_AUDIENCE": "envoy"}
	google := map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": listenerGoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": listenerGoogleAccount}
	origin := map[string]string{EnvPublicURL: "https://listener.example"}
	for _, c := range []struct {
		name         string
		settings     []map[string]string
		asks, tokens bool
		refused      string
	}{
		{name: "services of a cluster and no origin", settings: []map[string]string{base, kubernetes}, asks: true},
		{name: "services of Google and no origin", settings: []map[string]string{base, google}, asks: true},
		{name: "services and an origin", settings: []map[string]string{base, kubernetes, origin}, asks: true, tokens: true},
		{name: "an origin and no service", settings: []map[string]string{base, origin}, tokens: true},
		{name: "services and no broker", settings: []map[string]string{kubernetes, google}},
		{name: "neither", settings: []map[string]string{base}, refused: EnvPublicURL},
		{name: "proof origins without an origin", settings: []map[string]string{base, kubernetes, {EnvProofOrigins: "https://listener.internal.example"}}, refused: EnvPublicURL},
		{name: "no identity for the question", settings: []map[string]string{{EnvBrokerURL: "https://broker.example"}, kubernetes}, refused: EnvBrokerAccountTokenFile},
	} {
		getenv := func(name string) string {
			for _, settings := range c.settings {
				if value, set := settings[name]; set {
					return value
				}
			}
			return ""
		}
		broker, err := resolveListenerBrokerConfig(getenv)
		if c.refused != "" {
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: the settings resolve with %v, want a refusal that names %s", c.name, err, c.refused)
			}
			continue
		}
		if err != nil || broker.configured() != c.tokens {
			t.Errorf("%s: the listener takes broker tokens: %t (%v), want %t", c.name, broker.configured(), err, c.tokens)
		}
		if asks := newServiceEnds(getenv, slog.New(slog.DiscardHandler)) != nil; asks != c.asks {
			t.Errorf("%s: the listener asks about service ends: %t, want %t", c.name, asks, c.asks)
		}
		err = validateNoSessionConsumerGrant(config.Service{NoSessionConsumerGrant: true}, broker)
		if (err != nil) != c.tokens || err != nil && !strings.Contains(err.Error(), bus.NoSessionConsumerGrantEnvVar) {
			t.Errorf("%s: beside %s the settings answer %v, want a refusal %t", c.name, bus.NoSessionConsumerGrantEnvVar, err, c.tokens)
		}
	}
	for value, want := range map[string]string{
		"": "", " http://dispatch-listener.dispatch.svc.cluster.local:9020 ": "http://dispatch-listener.dispatch.svc.cluster.local:9020",
		"dispatch-listener:9020": "refused", "http://dispatch-listener:9020/healthz": "refused",
	} {
		got, err := resolveOwnServiceURL(func(name string) string { return map[string]string{EnvOwnServiceURL: value}[name] })
		if want == "refused" && (err == nil || !strings.Contains(err.Error(), EnvOwnServiceURL)) || want != "refused" && (err != nil || got != want) {
			t.Errorf("%s=%q resolves to %q, %v; want %q", EnvOwnServiceURL, value, got, err, want)
		}
	}
}
