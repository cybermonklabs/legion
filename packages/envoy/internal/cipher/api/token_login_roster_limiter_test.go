// token_login_roster_limiter_test.go drives POST /v1/launcher-credentials/token for a person's pod
// of a role namespace, on the real broker api_test.go mounts, while the namespace's roster group
// has no fresh read: the route's own answer is 503 ROSTER_UNAVAILABLE (roster_unavailable_test.go
// pins that answer at the writer), and this file pins what such an answer costs the pod's source
// address, which only the route decides.
package api_test

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const (
	// rosterPodAccount is the one account every person's pod of the role namespace engineering
	// runs as, which no setting of the test server names: such a pod logs in as
	// podperson.LoginService, as the person its owner label names.
	rosterPodAccount = "system:serviceaccount:engineering:agent-session"
	rosterGroup      = "engineering@example.com"
	// rosterListed is the person the roster group lists, and rosterDropped one it does not, each
	// the owner of a pod of their own below.
	rosterListed  = "ada@example.com"
	rosterDropped = "zoe@example.com"
)

// rosterLimiterGroups is the broker's group reader with one group, the engineering roster, which
// lists rosterListed alone. fresh is whether its last read is two hours old or newer: false is a
// group with no fresh read, which admits nobody and says nothing about any person, and a test
// turns it on to answer as a group the reader has just read.
type rosterLimiterGroups struct{ fresh atomic.Bool }

func (g *rosterLimiterGroups) Membership(group, login string) (listed, fresh bool) {
	return group == rosterGroup && login == rosterListed, g.fresh.Load()
}

// newRosterLimiterServer is the test server with the role namespace engineering rostered to
// rosterLimiterGroups, a cluster stand-in holding one pod of rosterListed and one of
// rosterDropped, and a per-address bucket of two requests an hour — the bucket this file measures
// — beside a per-account bucket wide enough that no row here reaches it. It answers each pod's
// own projected token, which the cluster accepts as that pod's.
func newRosterLimiterServer(t *testing.T) (ts *testServer, groups *rosterLimiterGroups, listedPod, droppedPod string) {
	t.Helper()
	groups = &rosterLimiterGroups{}
	cluster := podpersontest.New()
	second := oidctest.New(t)
	ts = newTestServerWith(t, func(d *api.Deps) {
		// A person's pod is taken only from the cluster its roster names, by the issuer name a
		// deployment's BROKER_K8S_OIDC_ISSUER gives it, so the server's own issuer is named.
		withNamedIssuers(t, second, []string{"first"})(d)
		d.Enroll.Persons = &podperson.Persons{
			Issuer: "first", Rosters: map[string]string{"engineering": rosterGroup},
			Domain: "example.com", Audiences: []string{podAudience}, Cluster: cluster, Groups: groups,
			Named: map[string]string{},
		}
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 2},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	pod := func(owner, name, uid string) string {
		token := ts.accountToken(t, rosterPodAccount, uid, 20*time.Minute)
		cluster.AddPod(token, rosterPodAccount, "engineering", name, uid, podpersontest.Owned(owner), podAudience)
		return token
	}
	return ts, groups, pod("ada", "ada-agent-0", "pod-uid-ada"), pod("zoe", "zoe-agent-0", "pod-uid-zoe")
}

// rosterPodLogin posts a person's pod's token to POST /v1/launcher-credentials/token under a fresh
// key, with the request object such a pod signs: one launcher_credential detail naming the person
// login service, the service the broker resolves a person's pod's account to, on a host of the
// pod's own (a launcher_credential identifier is a hostname, so it is not the account's
// <namespace>/<name>, which the broker takes from the token itself).
func (ts *testServer) rosterPodLogin(t *testing.T, token string) (int, []byte) {
	t.Helper()
	return ts.tokenLogin(t, token, signMachineLoginRequest(t, newSigningKey(t), ts.URL, "", "engineering-agent-session", podperson.LoginService))
}

// TestAPersonsPodLoginWhoseRosterIsStaleSpendsNoAddressBucket: a person's pod whose namespace's
// roster group has no fresh read is answered 503 ROSTER_UNAVAILABLE, which decides nothing about
// the person and which the pod sends again. Such an answer must give back the pod's source
// address's request: the pod retries through the outage, and were those retries spent, the
// address's bucket would be empty a few retries in and the pod's first login once the roster is
// read again would be refused 429 — the outage would outlive itself. So four logins from one
// address with a bucket of two are each answered 503, none 429, and once the group is read the
// bucket is still whole: the pod logs in twice and is refused the third time, which is the
// control that the bucket is still a bucket.
func TestAPersonsPodLoginWhoseRosterIsStaleSpendsNoAddressBucket(t *testing.T) {
	t.Parallel()
	ts, groups, ada, _ := newRosterLimiterServer(t)
	for i := range 4 {
		status, body := ts.rosterPodLogin(t, ada)
		if status != http.StatusServiceUnavailable || decode[wireError](t, body).Code != "ROSTER_UNAVAILABLE" {
			t.Fatalf("ada's pod's login %d with no fresh read of the roster = %d %s, want 503 ROSTER_UNAVAILABLE: such a login spends none of its address's bucket of 2", i+1, status, body)
		}
	}
	groups.fresh.Store(true)
	for i, want := range []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests} {
		status, body := ts.rosterPodLogin(t, ada)
		if status != want {
			t.Fatalf("ada's pod's login %d once the roster is read again = %d %s, want %d: the address's bucket of 2 is whole, and still a bucket", i+1, status, body, want)
		}
	}
}

// TestAPersonsPodLoginRefusedOnAFreshRosterSpendsItsAddressBucket is the other half of the rule,
// and the control that the request given back above is the unavailable answer's alone: a login a
// fresh read refuses is final, and keeps what it spent, as every refusal does. A fresh read that
// does not list the pod's owner is 403 PERSON_NOT_ENTITLED, and a token the issuer never signed
// is 401 TOKEN_INVALID; from one address with a bucket of two, each is refused twice and the
// third login is 429.
func TestAPersonsPodLoginRefusedOnAFreshRosterSpendsItsAddressBucket(t *testing.T) {
	t.Parallel()
	t.Run("a person the roster does not list", func(t *testing.T) {
		t.Parallel()
		ts, groups, _, zoe := newRosterLimiterServer(t)
		groups.fresh.Store(true)
		for i, want := range []struct {
			status int
			code   string
		}{{http.StatusForbidden, "PERSON_NOT_ENTITLED"}, {http.StatusForbidden, "PERSON_NOT_ENTITLED"}, {http.StatusTooManyRequests, "RATE_LIMITED"}} {
			status, body := ts.rosterPodLogin(t, zoe)
			if status != want.status || decode[wireError](t, body).Code != want.code {
				t.Fatalf("the login %d of a pod of %s, whom the fresh roster does not list, = %d %s, want %d %s", i+1, rosterDropped, status, body, want.status, want.code)
			}
		}
	})
	t.Run("a token the issuer never signed", func(t *testing.T) {
		t.Parallel()
		ts, groups, _, _ := newRosterLimiterServer(t)
		groups.fresh.Store(true)
		forged := ts.podIssuer.Mint(t, oidctest.NewKey(t, "forger"), ts.podIssuer.Claims(rosterPodAccount, podAudience))
		for i, want := range []struct {
			status int
			code   string
		}{{http.StatusUnauthorized, "TOKEN_INVALID"}, {http.StatusUnauthorized, "TOKEN_INVALID"}, {http.StatusTooManyRequests, "RATE_LIMITED"}} {
			status, body := ts.rosterPodLogin(t, forged)
			if status != want.status || decode[wireError](t, body).Code != want.code {
				t.Fatalf("the forged login %d claiming %s = %d %s, want %d %s", i+1, rosterPodAccount, status, body, want.status, want.code)
			}
		}
	})
}
