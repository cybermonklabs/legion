// packages/envoy/internal/cipher/proxy/github_events_test.go
//
// The rows about GitHub's Event Streams (gh event): a subscription is created for the pull request
// its body's resource_url names, under that repository's installation, and the proxy records which
// secret and installation made it, in the broker's store every pod reads; a later call by the
// subscription's id - its events, its read, its delete - goes under the same installation, on any
// pod. A subscription the broker holds no record of, and the list, which names no repository, go
// to the grant's one installation where it holds one, and are refused by name where it holds more.
// Every row runs under both protocols (TestMain).
package proxy

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// refusedSubscriptionUnknown is the code of a call by the id of a subscription the broker holds no
// record of, on a grant of more than one installation.
const refusedSubscriptionUnknown = "GITHUB_SUBSCRIPTION_UNKNOWN"

// subscriptionGrants is the fake grants with the broker's record of Event Streams subscriptions,
// one record set every pod built on it reads, as every broker pod reads the one store.
type subscriptionGrants struct {
	*fakeGrants
	mu      sync.Mutex
	records map[string]requests.EventSubscription
}

func newSubscriptionGrants(fake *fakeGrants) *subscriptionGrants {
	return &subscriptionGrants{fakeGrants: fake, records: map[string]requests.EventSubscription{}}
}

func (g *subscriptionGrants) RecordEventSubscription(_ context.Context, subscription requests.EventSubscription) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.records[subscription.ID] = subscription
	return nil
}

func (g *subscriptionGrants) EventSubscriptionOf(_ context.Context, id string) (requests.EventSubscription, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	subscription, found := g.records[id]
	return subscription, found, nil
}

// recorded is a copy of every record, by id.
func (g *subscriptionGrants) recorded() map[string]requests.EventSubscription {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.records)
}

// subscribe is the body of an Event Streams create for resource.
func subscribe(resource string) string {
	return `{"resource_url":"` + resource + `","event_types":["pull_request"]}`
}

// subscriptionID is the id the stand made a subscription under, read from its record of the call.
func subscriptionID(t *testing.T, call proxyrulestest.GitHubCall) string {
	t.Helper()
	if call.EventSubscription == "" {
		t.Fatalf("the stand's call %+v made no subscription", call)
	}
	return call.EventSubscription
}

// TestAnEventSubscriptionByPullRequestURLGoesToItsOwnersInstallation: a grant routed over acme and
// beta creates a subscription to beta/b's pull request, named by its web URL, carrying acme's
// placeholder: the create goes under beta's installation, its line names beta, the source
// resource_url and beta's installation, and the broker records the subscription's id with the
// secret, slot and installation that made it. The API form of the URL names its repository too.
// A resource_url that is no pull request names nothing, and is refused before GitHub sees it. The
// named revert: proxy-event-subscription-ignores-resource-url.
// If this test fails because it is brittle, delete it.
func TestAnEventSubscriptionByPullRequestURLGoesToItsOwnersInstallation(t *testing.T) {
	fake := newFakeGrants()
	grants := newSubscriptionGrants(fake)
	rr := newRoutedRigOn(t, fake, grants, routedStand(), appGrant(routedApp, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	for i, row := range []struct {
		resource, account, repository string
		installation                  int64
	}{
		{"https://github.com/beta/b/pull/4", "beta", "beta/b", 7002},
		{"https://api.github.com/repos/acme/a/pulls/2", "acme", "acme/a", 7001},
	} {
		answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe(row.resource), held)
		if answer.StatusCode != http.StatusCreated {
			t.Fatalf("the create for %s answered %d %s; want 201", row.resource, answer.StatusCode, body)
		}
		calls := rr.standCalls(0)
		made := calls[len(calls)-1]
		if made.Installation != row.installation {
			t.Errorf("the create for %s reached the stand under installation %d; want %d", row.resource, made.Installation, row.installation)
		}
		checkAccountLine(t, "the create for "+row.resource, rr.logs.callsAtLeast(t, i+1)[i], routedApp, requests.GitHubSlot(row.account), row.account, "resource_url", row.installation)
		id := subscriptionID(t, made)
		want := requests.EventSubscription{ID: id, Secret: routedApp, Slot: requests.GitHubSlot(row.account), Account: row.account, Repository: row.repository, Installation: row.installation}
		got := grants.recorded()[id]
		if got.ExpiresAt.IsZero() {
			t.Errorf("the broker recorded %s with no expiry; want GitHub's expires_at", id)
		}
		got.ExpiresAt = want.ExpiresAt
		if got != want {
			t.Errorf("the broker recorded %s as %+v; want %+v", id, grants.recorded()[id], want)
		}
	}
	sent := len(rr.standCalls(0))
	answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe("https://github.com/acme/a/issues/3"), held)
	checkRefused(t, rr.rig, "a create for an issue's URL", answer, body, http.StatusBadRequest, refusedUnnamed, "resource_url")
	if calls := rr.standCalls(sent); len(calls) != 0 {
		t.Errorf("the stand saw %+v; want nothing for a refused create", calls)
	}
}

// TestAnEventStreamByTheCreatedIDGoesToTheSameInstallation: a subscription created on one broker
// pod under beta's installation is read, streamed and deleted by its id through another pod,
// carrying acme's placeholder: each call goes under beta's installation, whose subscription it is,
// and names the source subscription; GitHub would answer any other installation 404. The named
// revert: proxy-event-stream-unrecorded.
// If this test fails because it is brittle, delete it.
func TestAnEventStreamByTheCreatedIDGoesToTheSameInstallation(t *testing.T) {
	fake := newFakeGrants()
	grants := newSubscriptionGrants(fake)
	rr := newRoutedRigOn(t, fake, grants, routedStand(), appGrant(routedApp, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe("https://github.com/beta/b/pull/4"), held)
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("the create answered %d %s; want 201", answer.StatusCode, body)
	}
	id := subscriptionID(t, rr.standCalls(0)[len(rr.standCalls(0))-1])
	other := rr.clientAt(secondPod(t, rr.rig), rr.password)
	for j, row := range []struct {
		method, path, says string
		status             int
	}{
		{http.MethodGet, "/event-subscriptions/" + id, `"` + id + `"`, http.StatusOK},
		{http.MethodGet, "/event-subscriptions/" + id + "/events", "github.stream.end", http.StatusOK},
		{http.MethodDelete, "/event-subscriptions/" + id, "", http.StatusNoContent},
	} {
		sent := len(rr.standCalls(0))
		answer, body := rr.do(other, row.method, "https://"+boundHost+row.path, "", "Authorization", "token "+held)
		if answer.StatusCode != row.status || !strings.Contains(body, row.says) {
			t.Fatalf("%s %s through the second pod answered %d %q; want %d holding %q", row.method, row.path, answer.StatusCode, body, row.status, row.says)
		}
		if calls := rr.standCalls(sent); len(calls) != 1 || calls[0].Installation != 7002 {
			t.Errorf("%s %s reached the stand as %+v; want one call under beta's installation 7002", row.method, row.path, calls)
		}
		checkAccountLine(t, row.method+" "+row.path, rr.logs.callsAtLeast(t, j+2)[j+1], routedApp, requests.GitHubSlot("beta"), "beta", "subscription", 7002)
	}
}

// If this test fails because it is brittle, delete it.
func TestSubscriptionCreateRecordsResourceURLInsteadOfHint(t *testing.T) {
	fake := newFakeGrants()
	grants := newSubscriptionGrants(fake)
	rr := newRoutedRigOn(t, fake, grants, routedStand(), appGrant(routedApp, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe("https://github.com/beta/b/pull/4"), held, "Cipher-Repository", "beta/other")
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("create answered %d %q; want 201", answer.StatusCode, body)
	}
	id := subscriptionID(t, rr.standCalls(0)[0])
	record := grants.recorded()[id]
	if record.Repository != "beta/b" || record.Installation != 7002 {
		t.Errorf("recorded repository %q, installation %d; want beta/b, installation 7002", record.Repository, record.Installation)
	}
	path := "/event-subscriptions/" + id
	answer, body = rr.call(http.MethodGet, path, "", held, "Cipher-Repository", "BETA/B")
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, `"resource_url":"https://github.com/beta/b/pull/4"`) {
		t.Errorf("read with the actual repository hint answered %d %q; want 200 and the subscribed URL", answer.StatusCode, body)
	}
	answer, body = rr.call(http.MethodGet, path, "", held, "Cipher-Repository", "beta/other")
	checkRefused(t, rr.rig, "read with the stale hint from create", answer, body, http.StatusForbidden, refusedNotServed)
}

func TestRecordedSubscriptionHintComparisonUsesOnlyASCIIWithoutAllocations(t *testing.T) {
	grants := newSubscriptionGrants(newFakeGrants())
	slot := requests.GitHubSlot("beta")
	if err := grants.RecordEventSubscription(t.Context(), requests.EventSubscription{
		ID: "es_fixture", Secret: routedApp, Slot: slot, Account: "beta", Repository: "beta/kit", Installation: 7002,
	}); err != nil {
		t.Fatal(err)
	}
	app := boundGitHubApp{
		name: routedApp, slots: map[string]string{slot: "fixture-placeholder"},
		value: requests.AirlockSecret{
			Slots: map[string]string{slot: "fixture-token"}, GitHubScopes: map[string]secrets.TokenScope{slot: {InstallationID: 7002}},
		},
	}
	server := &Server{grants: grants}
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/event-subscriptions/es_fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Cipher-Repository", "BETA/KIT")
	if n := testing.AllocsPerRun(100, func() {
		picked, refusal := server.recordedSubscriptionAccount(r, "es_fixture", app)
		if picked.Repository != "beta/kit" || refusal != nil {
			t.Fatalf("ASCII hint picked %+v, refused %+v; want beta/kit", picked, refusal)
		}
	}); n != 0 {
		t.Errorf("matching a mixed-case ASCII hint allocated %.1f times per call; want zero", n)
	}
	r.Header.Set("Cipher-Repository", "BETA/\u212aIT")
	if _, refusal := server.recordedSubscriptionAccount(r, "es_fixture", app); refusal == nil || refusal.code != refusedNotServed {
		t.Fatalf("Kelvin-sign lookalike produced refusal %+v; want %s", refusal, refusedNotServed)
	}
}

func TestRecordedSubscriptionRejectsConflictingRepositoryHint(t *testing.T) {
	fake := newFakeGrants()
	rr := newRoutedRigOn(t, fake, newSubscriptionGrants(fake), routedStand(), appGrant(routedApp, "acme", "beta"))
	held := rr.holder(routedApp, "acme")
	answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe("https://github.com/beta/b/pull/4"), held)
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("create answered %d %q; want 201", answer.StatusCode, body)
	}
	id := subscriptionID(t, rr.standCalls(0)[0])
	path := "/event-subscriptions/" + id
	for _, hint := range []string{"acme/a", "beta/other"} {
		answer, body = rr.call(http.MethodGet, path, "", held, "Cipher-Repository", hint)
		checkRefused(t, rr.rig, hint, answer, body, http.StatusForbidden, refusedNotServed)
	}
	if calls := rr.standCalls(1); len(calls) != 0 {
		t.Fatalf("conflicting hints reached the stand: %+v", calls)
	}
	answer, body = rr.call(http.MethodGet, path, "", held, "Cipher-Repository", "BETA/B")
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("matching hint answered %d %q; want 200", answer.StatusCode, body)
	}
	checkAccountLine(t, "matching hint", rr.logs.callsAtLeast(t, 2)[1], routedApp, requests.GitHubSlot("beta"), "beta", "subscription", 7002)
}

func TestRecordedSubscriptionRejectsReplacedInstallation(t *testing.T) {
	fake := newFakeGrants()
	grants := newSubscriptionGrants(fake)
	rr := newRoutedRigOn(t, fake, grants, routedStand(), appGrant(routedApp, "beta"))
	held := rr.holder(routedApp, "beta")
	answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe("https://github.com/beta/b/pull/4"), held)
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("create answered %d %q; want 201", answer.StatusCode, body)
	}
	id := subscriptionID(t, rr.standCalls(0)[0])
	path := "/event-subscriptions/" + id
	if answer, body = rr.call(http.MethodGet, path, "", held); answer.StatusCode != http.StatusOK {
		t.Fatalf("unchanged installation answered %d %q; want 200", answer.StatusCode, body)
	}
	record := grants.recorded()[id]
	record.Installation = 6012
	if err := grants.RecordEventSubscription(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	for _, headers := range [][]string{nil, {"Cipher-Repository", "beta/b"}} {
		answer, body = rr.call(http.MethodGet, path, "", held, headers...)
		checkRefused(t, rr.rig, "replaced installation", answer, body, http.StatusForbidden, refusedNotServed)
	}
	if calls := rr.standCalls(2); len(calls) != 0 {
		t.Fatalf("requests for the replaced installation reached the stand: %+v", calls)
	}
}

// TestAnUnknownSubscriptionWithTwoInstallationsIsRefusedByName: a call by the id of a
// subscription the broker holds no record of, on a grant of two installations, is refused
// GITHUB_SUBSCRIPTION_UNKNOWN, naming the id, the bound App and its accounts, and
// nothing reaches GitHub: which installation made it cannot be told, and a guess would send one
// installation's token to the other's subscription. The named revert:
// proxy-event-unknown-guesses-first.
// If this test fails because it is brittle, delete it.
func TestAnUnknownSubscriptionWithTwoInstallationsIsRefusedByName(t *testing.T) {
	fake := newFakeGrants()
	rr := newRoutedRigOn(t, fake, newSubscriptionGrants(fake), routedStand(), appGrant(routedApp, "acme", "beta"))
	for _, path := range []string{"/event-subscriptions/es_404/events", "/event-subscriptions/es_404"} {
		answer, body := rr.call(http.MethodGet, path, "", rr.holder(routedApp, "acme"))
		checkRefused(t, rr.rig, path, answer, body, http.StatusBadRequest, refusedSubscriptionUnknown, "es_404", routedApp, "acme", "beta")
	}
	if calls := rr.standCalls(0); len(calls) != 0 {
		t.Errorf("the stand saw %+v; want nothing", calls)
	}
}

// TestAnUnknownSubscriptionWithOneInstallationGoesToIt: a subscription made outside the broker's
// record - here through a pod with no store - read by its id on a grant of one installation goes
// under that installation, the one it can be, and names the source only-installation.
// If this test fails because it is brittle, delete it.
func TestAnUnknownSubscriptionWithOneInstallationGoesToIt(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	held := rr.holder(routedApp, "acme")
	if answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe("https://github.com/acme/a/pull/1"), held); answer.StatusCode != http.StatusCreated {
		t.Fatalf("the create answered %d %s; want 201", answer.StatusCode, body)
	}
	id := subscriptionID(t, rr.standCalls(0)[len(rr.standCalls(0))-1])
	answer, body := rr.call(http.MethodGet, "/event-subscriptions/"+id+"/events", "", held)
	if answer.StatusCode != http.StatusOK || !strings.Contains(body, "github.stream.end") {
		t.Fatalf("the stream of an unrecorded subscription answered %d %q; want 200 and the stream", answer.StatusCode, body)
	}
	checkAccountLine(t, "the unrecorded stream", rr.logs.callsAtLeast(t, 2)[1], routedApp, requests.GitHubSlot("acme"), "acme", "only-installation", 7001)
}

// TestTheSubscriptionListNamesItsRepositoryOrHasOneInstallation: the list of subscriptions names
// no repository. On a grant of two installations it is refused GITHUB_ACCOUNT_UNNAMED, naming the
// header that names one, and with Cipher-Repository it goes under that repository's installation;
// on a grant of one installation it goes under that one.
func TestTheSubscriptionListNamesItsRepositoryOrHasOneInstallation(t *testing.T) {
	two := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	answer, body := two.call(http.MethodGet, "/event-subscriptions", "", two.holder(routedApp, "acme"))
	checkRefused(t, two.rig, "the list on two installations", answer, body, http.StatusBadRequest, refusedUnnamed, "Cipher-Repository")
	answer, body = two.call(http.MethodGet, "/event-subscriptions", "", two.holder(routedApp, "acme"), "Cipher-Repository", "beta/b")
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the list naming beta/b answered %d %s; want 200", answer.StatusCode, body)
	}
	if calls := two.standCalls(0); len(calls) != 1 || calls[0].Installation != 7002 {
		t.Errorf("the list naming beta/b reached the stand as %+v; want one call under beta's installation", calls)
	}
	one := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme"))
	if answer, body := one.call(http.MethodGet, "/event-subscriptions", "", one.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the list on one installation answered %d %s; want 200", answer.StatusCode, body)
	}
	checkAccountLine(t, "the list on one installation", one.logs.callsAtLeast(t, 1)[0], routedApp, requests.GitHubSlot("acme"), "acme", "only-installation", 7001)
}
