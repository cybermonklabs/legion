//go:build multiprocess

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type generationRig struct {
	*fleet
	hub                       *loginHub
	stable                    string
	first, candidate, request string
	asks                      int
}

func newGenerationRig(t *testing.T) *generationRig {
	t.Helper()
	hub := startLoginHub(t)
	stable, _ := testnats.StartConfig(t, hub.accepting(), []string{"-js"}, false, testnats.AwaitSeed(hub.keys.ServiceSeed))
	return &generationRig{
		fleet: newFleet(t, buildBroker(t), []fleetSecret{{name: "ROLL_AUTO", owner: ada, tier: policy.TierAgent, value: "roll-auto-value"}}),
		hub:   hub, stable: stable.URL(), first: emptyProfilesAt(t, 1),
		candidate: strings.TrimPrefix(emptyProfilesAt(t, 2), "BROKER_PROFILES_FILE="),
		request:   filepath.Join(t.TempDir(), "activation.json"),
	}
}

func (r *generationRig) env(t *testing.T, serviceSeed string, urls ...string) []string {
	t.Helper()
	keys := r.hub.keys
	keys.ServiceSeed = serviceSeed
	return append(calloutSeedEnv(t, keys), r.first, "BROKER_NATS_URLS="+strings.Join(urls, ","),
		"BROKER_CANDIDATE_PROFILES_FILE="+r.candidate, "BROKER_POLICY_ACTIVATION_FILE="+r.request)
}

func (r *generationRig) newer(t *testing.T, publicURL, serviceSeed string, urls ...string) *fleetProcess {
	t.Helper()
	p := r.launchAt(t, publicURL, r.env(t, serviceSeed, urls...)...)
	p.awaitListeningLine(t)
	return p
}

type servingBroker struct {
	*fleetProcess
	login fleetLogin
}

func (r *generationRig) older(t *testing.T, publicURL string) servingBroker {
	t.Helper()
	p := r.serving(t, r.launchAt(t, publicURL, r.env(t, r.hub.keys.ServiceSeed, r.stable)...), publicURL)
	testwait.Until(t, "the older broker to be healthy", func() (string, bool) {
		status, body := healthz(t, p.Addr)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	return servingBroker{p, r.login(t, p, ada)}
}

func (r *generationRig) requireGrants(t *testing.T, broker servingBroker, when string) {
	t.Helper()
	if status, body := healthz(t, broker.Addr); status != http.StatusOK {
		t.Fatalf("GET /healthz at the broker %s = %d %s, want 200", when, status, body)
	}
	r.asks++
	broker.ask(t, broker.login.session(t, broker.fleetProcess, fmt.Sprintf("generation-%d", r.asks)), "ROLL_AUTO", nil).granted(t, "an ask at the broker "+when)
}

func (r *generationRig) requireOlderServe(t *testing.T, began time.Time, span time.Duration, head int64, older ...servingBroker) {
	t.Helper()
	testwait.Until(t, "the older brokers to grant for "+span.String(), func() (time.Duration, bool) {
		ran := testwait.Now().Sub(began)
		for _, broker := range older {
			r.requireGrants(t, broker, fmt.Sprintf("%s after the wait beside the newer one began", ran))
		}
		if now := r.head(t); now.revision != head {
			t.Fatalf("the policy head moved from revision %d to %d", head, now.revision)
		}
		return ran, ran >= span
	})
}

func awaitLoginRefused(t *testing.T, broker *fleetProcess) {
	t.Helper()
	testwait.Until(t, "the hub to refuse the newer broker", func() (float64, bool) {
		refused := scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_login_refused")[""]
		return refused, refused == 1
	})
	testwait.Until(t, "the newer broker to log the refusal", func() (int, bool) {
		lines := len(recordsWith(broker.Log(), loginRefused, map[string]any{"severity": "ERROR"}))
		return lines, lines == 1
	})
}

func (r *generationRig) awaitOffers(t *testing.T, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d registered processes to prepare generation 2", want), func() (int, bool) {
		got := r.count(t, "select count(*) from policy_replicas where prepared_generation = 2 and prepared_snapshot_digest <> ''")
		return got, got == want
	})
}

func (r *generationRig) publish(t *testing.T, addresses ...string) policyrev.ActivationRequest {
	t.Helper()
	profiles, err := readProfiles(r.candidate, nil)
	if err != nil {
		t.Fatal(err)
	}
	request := fixtureActivationRequest()
	request.Addresses, request.ProfileFileDigest = addresses, profiles.FileDigest()
	if err := r.conn.QueryRow(t.Context(), `select r.configuration_digest from policy_head h join policy_revisions r on r.revision = h.revision`).Scan(&request.ConfigurationDigest); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	writeWhole(t, r.request, string(data))
	return request
}

func (r *generationRig) requireActivation(t *testing.T, request policyrev.ActivationRequest) {
	t.Helper()
	testwait.Until(t, "the requested activation to become the committed head", func() (int, bool) {
		matched := r.count(t, `select count(*) from policy_activations a join policy_head h on a.revision = h.revision
			where a.request_id = $1 and a.profile_generation = 2 and a.profile_file_digest = $2 and a.configuration_digest = $3`,
			request.ID, request.ProfileFileDigest, request.ConfigurationDigest)
		return matched, matched == 1
	})
}

func (r *generationRig) requireTakesOver(t *testing.T, broker *fleetProcess, publicURL string) {
	t.Helper()
	r.serving(t, broker, publicURL)
	testwait.Until(t, "the adopted broker to be healthy", func() (string, bool) {
		status, body := healthz(t, broker.Addr)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	r.requireGrants(t, servingBroker{broker, r.login(t, broker, ada)}, "after generation 2 committed")
}

func TestLoginLevelHealthOfAnOlderBrokerBesideARefusedGeneration(t *testing.T) {
	t.Parallel()
	r := newGenerationRig(t)
	seed, public := testnats.User(t)
	old := r.older(t, fleetPublicURL)
	head := r.head(t).revision
	newer := r.newer(t, fleetPublicURL, seed, r.hub.server.URL())
	began := testwait.Now()
	awaitLoginRefused(t, newer)
	if status, body := healthz(t, newer.Addr); status != http.StatusServiceUnavailable || !strings.Contains(body, "LOGIN_LEVEL_REFUSED") {
		t.Fatalf("the newer broker's health = %d %s; want LOGIN_LEVEL_REFUSED", status, body)
	}
	r.awaitOffers(t, 1)
	r.requireOlderServe(t, began, 25*time.Second, head, old)
	request := r.publish(t, fleetPublicURL)
	r.requireOlderServe(t, testwait.Now(), 6*time.Second, head, old)

	r.hub.server.Restart(t, r.hub.at("envoy-auth-1", public))
	r.requireActivation(t, request)
	r.requireTakesOver(t, newer, fleetPublicURL)
}

func TestLoginLevelHealthOfAGenerationOnASilentHub(t *testing.T) {
	t.Parallel()
	r := newGenerationRig(t)
	silent, end := silentAddresses(t, 1)
	defer end()
	old := r.older(t, fleetPublicURL)
	head := r.head(t).revision
	waiting := r.newer(t, fleetPublicURL, r.hub.keys.ServiceSeed, silent...)
	pendingEnv := r.env(t, r.hub.keys.ServiceSeed, r.stable)
	pending := r.launchAt(t, fleetPublicURL, append(pendingEnv, "BROKER_PROFILES_FILE="+r.candidate, "BROKER_CANDIDATE_PROFILES_FILE=")...)
	pending.awaitListeningLine(t)
	pending.AwaitRecord(t, activationWaitMessage, nil)
	r.awaitOffers(t, 3)
	r.requireOlderServe(t, testwait.Now(), 6*time.Second, head, old)
	client := http.Client{Timeout: 500 * time.Millisecond}
	if resp, err := client.Get("http://" + pending.Addr + "/healthz"); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("a broker waiting for its only generation answered /healthz with %d", resp.StatusCode)
	}
	if adopted := recordsWith(pending.Log(), policy.PolicyRevisionMessage, nil); len(adopted) != 0 {
		t.Fatalf("the broker without a committed generation published %v", adopted)
	}

	request := r.publish(t, fleetPublicURL)
	r.requireActivation(t, request)
	r.requireTakesOver(t, waiting, fleetPublicURL)
	r.requireTakesOver(t, pending, fleetPublicURL)
}

func TestLoginLevelHealthOfAGenerationThatOneAddressLacks(t *testing.T) {
	t.Parallel()
	r := newGenerationRig(t)
	seed, public := testnats.User(t)
	silent, end := silentAddresses(t, 1)
	defer end()
	older := []servingBroker{r.older(t, fleetPublicURL), r.older(t, otherPublicURL)}
	head := r.head(t).revision
	waiting := r.newer(t, fleetPublicURL, seed, silent...)
	refused := r.newer(t, otherPublicURL, seed, r.hub.server.URL())
	awaitLoginRefused(t, refused)
	r.awaitOffers(t, 3)
	r.requireOlderServe(t, testwait.Now(), 6*time.Second, head, older...)
	request := r.publish(t, fleetPublicURL, otherPublicURL)
	r.requireOlderServe(t, testwait.Now(), 6*time.Second, head, older...)

	r.hub.server.Restart(t, r.hub.at("envoy-auth-1", public))
	r.requireActivation(t, request)
	r.requireTakesOver(t, refused, otherPublicURL)
	r.requireTakesOver(t, waiting, fleetPublicURL)
}

func TestLoginLevelHealthOfAGenerationThatTheHubRefusesLate(t *testing.T) {
	t.Parallel()
	r := newGenerationRig(t)
	seed, public := testnats.User(t)
	older := []servingBroker{r.older(t, fleetPublicURL), r.older(t, otherPublicURL)}
	head := r.head(t).revision
	r.hub.server.Stop(t)
	newer := r.newer(t, fleetPublicURL, seed, r.hub.server.URL())
	r.awaitOffers(t, 3)
	r.requireOlderServe(t, testwait.Now(), 0, head, older...)

	r.hub.server.Restart(t, r.hub.accepting())
	awaitLoginRefused(t, newer)
	refused := testwait.Now()
	r.awaitOffers(t, 2)
	if took := testwait.Now().Sub(refused); took >= policy.PrepareEvery/2 {
		t.Fatalf("the newer broker took its offer back %s after the refusal: the age of its load ended it, not the refusal", took)
	}
	request := r.publish(t, fleetPublicURL, otherPublicURL)
	r.requireOlderServe(t, testwait.Now(), 6*time.Second, head, older...)

	r.hub.server.Restart(t, r.hub.at("envoy-auth-1", public))
	r.requireActivation(t, request)
	r.requireTakesOver(t, newer, fleetPublicURL)
}
