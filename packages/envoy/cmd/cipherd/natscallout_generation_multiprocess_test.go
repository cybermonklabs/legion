//go:build multiprocess

package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type generationRig struct {
	*fleet
	hub           *loginHub
	first, second string
	asks          int
}

func newGenerationRig(t *testing.T) *generationRig {
	t.Helper()
	return &generationRig{
		fleet: newFleet(t, buildBroker(t), []fleetSecret{{name: "ROLL_AUTO", owner: ada, tier: policy.TierAgent, value: "roll-auto-value"}}),
		hub:   startLoginHub(t), first: emptyProfilesAt(t, 1), second: emptyProfilesAt(t, 2),
	}
}

func (r *generationRig) env(t *testing.T, profiles, serviceSeed string, urls ...string) []string {
	t.Helper()
	keys := r.hub.keys
	keys.ServiceSeed = serviceSeed
	return append(calloutSeedEnv(t, keys), profiles, "BROKER_NATS_URLS="+strings.Join(urls, ","))
}

// newer starts a broker of the second generation, which finds the hub at urls.
func (r *generationRig) newer(t *testing.T, publicURL, serviceSeed string, urls ...string) *fleetProcess {
	t.Helper()
	p := r.launchAt(t, publicURL, r.env(t, r.second, serviceSeed, urls...)...)
	p.awaitListeningLine(t)
	return p
}

type servingBroker struct {
	*fleetProcess
	login fleetLogin
}

func (r *generationRig) older(t *testing.T, publicURL string) servingBroker {
	t.Helper()
	p := r.serving(t, r.launchAt(t, publicURL, r.env(t, r.first, r.hub.keys.ServiceSeed, r.hub.server.URL())...), publicURL)
	testwait.Until(t, "the older broker to be healthy", func() (string, bool) {
		status, body := healthz(t, p.Addr)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	return servingBroker{p, r.login(t, p, ada)}
}

func (r *generationRig) requireGrants(t *testing.T, broker servingBroker, when string) {
	t.Helper()
	if status, body := healthz(t, broker.Addr); status != http.StatusOK {
		t.Fatalf("GET /healthz at the older broker %s = %d %s, want 200", when, status, body)
	}
	r.asks++
	broker.ask(t, broker.login.session(t, broker.fleetProcess, fmt.Sprintf("generation-%d", r.asks)), "ROLL_AUTO", nil).granted(t, "an ask at the older broker "+when)
}

// requireOlderServe asks each older broker for a grant until span has passed since began, while the newer
// ones are away from the generation that they brought.
func (r *generationRig) requireOlderServe(t *testing.T, began time.Time, span time.Duration, head int64, older []servingBroker, newer ...*fleetProcess) {
	t.Helper()
	testwait.Until(t, "the older brokers to grant for "+span.String(), func() (time.Duration, bool) {
		ran := testwait.Now().Sub(began)
		for _, broker := range older {
			r.requireGrants(t, broker, fmt.Sprintf("%s after the wait beside the newer one began", ran))
		}
		return ran, ran >= span
	})
	if now := r.head(t); now.revision != head {
		t.Fatalf("the policy head moved from revision %d to %d", head, now.revision)
	}
	silent := http.Client{Timeout: 500 * time.Millisecond}
	for _, broker := range newer {
		if adopted := recordsWith(broker.Log(), policy.PolicyRevisionMessage, nil); len(adopted) != 0 {
			t.Fatalf("a newer broker published %v", adopted)
		}
		if resp, err := silent.Get("http://" + broker.Addr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			t.Fatalf("a broker that waits to make its generation current answers /healthz with %d", resp.StatusCode)
		}
	}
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

func (r *generationRig) requireTakesOver(t *testing.T, broker *fleetProcess, publicURL string) {
	t.Helper()
	r.serving(t, broker, publicURL)
	r.requireGrants(t, servingBroker{broker, r.login(t, broker, ada)}, "that made its generation current")
}

// TestLoginLevelHealthOfAnOlderBrokerBesideARefusedGeneration has the hub refuse the key of a broker that
// brings a newer policy generation. Were that generation current, each older broker would refuse each grant.
func TestLoginLevelHealthOfAnOlderBrokerBesideARefusedGeneration(t *testing.T) {
	t.Parallel()
	r := newGenerationRig(t)
	seed, public := testnats.User(t)
	old := r.older(t, fleetPublicURL)
	head := r.head(t).revision
	newer := r.newer(t, fleetPublicURL, seed, r.hub.server.URL())
	began := testwait.Now()
	awaitLoginRefused(t, newer)
	r.requireOlderServe(t, began, 25*time.Second, head, []servingBroker{old}, newer)

	r.hub.server.Restart(t, r.hub.at("envoy-auth-1", public))
	r.requireTakesOver(t, newer, fleetPublicURL)
}

func TestLoginLevelHealthOfAGenerationOnASilentHub(t *testing.T) {
	t.Parallel()
	r := newGenerationRig(t)
	silent, end := silentAddresses(t, 1)
	defer end()
	r.older(t, fleetPublicURL)
	r.requireTakesOver(t, r.newer(t, fleetPublicURL, r.hub.keys.ServiceSeed, silent...), fleetPublicURL)
}

func (r *generationRig) offers(t *testing.T) int {
	t.Helper()
	return r.count(t, "select count(*) from policy_replicas where profile_generation = 2 and snapshot_digest <> ''")
}

// TestLoginLevelHealthOfAGenerationThatOneAddressLacks has two addresses. The hub says nothing to the newer
// broker of the one, and refuses that of the other.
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
	waiting.AwaitRecord(t, activationWaitMessage, nil)
	if got := r.offers(t); got != 1 {
		t.Fatalf("%d newer brokers offer their generation, want the one whose hub says nothing", got)
	}
	r.requireOlderServe(t, testwait.Now(), 6*time.Second, head, older, waiting, refused)

	r.hub.server.Restart(t, r.hub.at("envoy-auth-1", public))
	r.requireTakesOver(t, refused, otherPublicURL)
	r.requireTakesOver(t, waiting, fleetPublicURL)
}

// TestLoginLevelHealthOfAGenerationThatTheHubRefusesLate has the hub refuse a newer broker that already
// offers its generation, and still waits for the other address.
func TestLoginLevelHealthOfAGenerationThatTheHubRefusesLate(t *testing.T) {
	t.Parallel()
	r := newGenerationRig(t)
	seed, public := testnats.User(t)
	older := []servingBroker{r.older(t, fleetPublicURL), r.older(t, otherPublicURL)}
	head := r.head(t).revision
	r.hub.server.Stop(t)
	newer := r.newer(t, fleetPublicURL, seed, r.hub.server.URL())
	awaitOffers := func(what string, want int) {
		t.Helper()
		testwait.Until(t, "the newer broker "+what, func() (int, bool) {
			got := r.offers(t)
			return got, got == want
		})
	}
	awaitOffers("to offer its generation after the hub's silence", 1)

	r.hub.server.Restart(t, r.hub.accepting())
	awaitLoginRefused(t, newer)
	refused := testwait.Now()
	awaitOffers("to take its offer back once the hub refuses it", 0)
	if took := testwait.Now().Sub(refused); took >= policy.PrepareEvery/2 {
		t.Fatalf("the newer broker took its offer back %s after the refusal: the age of its load ended it, not the refusal", took)
	}
	r.requireOlderServe(t, testwait.Now(), 0, head, older, newer)

	r.hub.server.Restart(t, r.hub.at("envoy-auth-1", public))
	awaitOffers("to offer its generation again once the hub accepts it", 1)
}
