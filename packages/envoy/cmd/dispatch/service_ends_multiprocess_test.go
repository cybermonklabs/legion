//go:build multiprocess && testhooks

package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type serviceEndsRig struct {
	database *store.Store
	broker   *ciphertokentest.StubBroker
	issuer   *oidctest.Issuer
	key      *oidctest.Key
}

func newServiceEndsRig(t *testing.T) *serviceEndsRig {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	issuer := oidctest.New(t)
	return &serviceEndsRig{database: storetest.Open(t), broker: ciphertokentest.NewStubBroker(t), issuer: issuer, key: issuer.PublishKey(t, "pod-key")}
}

func (r *serviceEndsRig) start(t *testing.T) *dispatchProcess {
	t.Helper()
	return startDispatchProcessWith(t, databaseURLOf(t, r.database), dispatchOptions{
		SigningKey: multiprocessSigningKey,
		Env: map[string]string{
			"DISPATCH_SERVER_URL":                       multiprocessServerURL,
			"DISPATCH_OIDC_ISSUER":                      r.issuer.URL(),
			"DISPATCH_OIDC_AUDIENCE":                    issuerDownAudience,
			"DISPATCH_TEST_OIDC_GIVE_UP":                clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
			"DISPATCH_AGENT_SECRETS_URL":                r.broker.Server.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account-token", "dispatch-account-token\n"),
		},
	})
}

func (r *serviceEndsRig) silence() {
	r.broker.AnswersServiceEnds(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"code":"DATABASE_UNAVAILABLE","error":"the database does not answer"}`, http.StatusServiceUnavailable)
	})
}

func (r *serviceEndsRig) requirePod(t *testing.T, p *dispatchProcess, uid string, status int, code string) {
	t.Helper()
	claims := r.issuer.Claims("system:serviceaccount:legion:legion-worker", issuerDownAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
	got, body := bearerWhoami(t, p, r.issuer.Mint(t, r.key, claims))
	if got != status || (code != "" && errorCodeOf(body) != code) {
		t.Fatalf("the pod %s: %d %s, want %d %s", uid, got, body, status, code)
	}
}

func TestAServerStartedInAnOutageOfTheBrokerServesOnceItHasAnAnswer(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	older := rig.start(t)
	waitReadyz(t, older)
	instance := roleRegistryInstance(t, rig.database, older)
	testwait.Eventually(t, "the registry to say that the older server admits services", func() bool {
		return upkeepSQLBool(t, rig.database, `select coalesce(admits_services, false) from server_processes where instance::text = $1`, instance)
	})
	rig.requirePod(t, older, "sound-pod", http.StatusOK, "")

	rig.silence()
	newer := rig.start(t)
	waitReadyz(t, newer, "service_ends")
	if status, health := newer.healthUnder(t, testwait.Context(t)); status != http.StatusServiceUnavailable || health.OK {
		t.Errorf("/healthz of the newer server = %d %s, want 503", status, health)
	}
	rig.requirePod(t, newer, "sound-pod", http.StatusServiceUnavailable, "SERVICE_CALLER_UNCHECKED")
	rig.requirePod(t, older, "sound-pod", http.StatusOK, "")

	rig.broker.EndPod("leaked-pod")
	rig.broker.AnswersServiceEnds(nil)
	waitReadyz(t, newer)
	for _, server := range []*dispatchProcess{older, newer} {
		rig.requirePod(t, server, "sound-pod", http.StatusOK, "")
		rig.requirePod(t, server, "leaked-pod", http.StatusUnauthorized, "SERVICE_CALLER_ENDED")
	}
}

func TestServersThatAllStartInAnOutageOfTheBrokerServePeople(t *testing.T) {
	t.Parallel()
	rig := newServiceEndsRig(t)
	rig.silence()
	for _, server := range []*dispatchProcess{rig.start(t), rig.start(t)} {
		waitReadyz(t, server)
		server.call(t, http.MethodGet, "/api/v2/me", "", http.StatusOK)
		rig.requirePod(t, server, "sound-pod", http.StatusServiceUnavailable, "SERVICE_CALLER_UNCHECKED")
	}
}
