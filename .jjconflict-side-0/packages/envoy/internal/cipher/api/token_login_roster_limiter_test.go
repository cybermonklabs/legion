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
	rosterPodAccount = "system:serviceaccount:engineering:agent-session"
	rosterGroup      = "engineering@example.com"
	rosterListed     = "ada@example.com"
	rosterDropped    = "zoe@example.com"
)

type rosterLimiterGroups struct{ fresh atomic.Bool }

func (g *rosterLimiterGroups) Membership(group, login string) (listed, fresh bool) {
	return group == rosterGroup && login == rosterListed, g.fresh.Load()
}

func newRosterLimiterServer(t *testing.T) (ts *testServer, groups *rosterLimiterGroups, listedPod, droppedPod string) {
	t.Helper()
	groups = &rosterLimiterGroups{}
	cluster := podpersontest.New()
	second := oidctest.New(t)
	ts = newTestServerWith(t, func(d *api.Deps) {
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

func (ts *testServer) rosterPodLogin(t *testing.T, token string) (int, []byte) {
	t.Helper()
	return ts.tokenLogin(t, token, signMachineLoginRequest(t, newSigningKey(t), ts.URL, "", "engineering-agent-session", podperson.LoginService))
}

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
