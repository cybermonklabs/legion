package api_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const serviceCallerRoleAccount = "system:serviceaccount:engineering:agent-session"

// serviceCallerCluster returns a live, owned pod if asked, so the old path reaches the group read.
type serviceCallerCluster struct {
	reviews atomic.Int64
	pods    atomic.Int64
}

func (c *serviceCallerCluster) ReviewToken(context.Context, string, []string) (podperson.Review, error) {
	c.reviews.Add(1)
	return podperson.Review{Authenticated: true, Username: serviceCallerRoleAccount, PodName: "agent", PodUID: "role-pod"}, nil
}

func (c *serviceCallerCluster) Pod(context.Context, string, string) (podperson.Pod, error) {
	c.pods.Add(1)
	return podperson.Pod{UID: "role-pod", Labels: map[string]string{podperson.OwnerLabel: "ada"}}, nil
}

func (c *serviceCallerCluster) Sandbox(context.Context, string, string) (podperson.Sandbox, error) {
	return podperson.Sandbox{}, podperson.ErrPodNotFound
}

type serviceCallerGroups struct{ reads atomic.Int64 }

func (g *serviceCallerGroups) Membership(string, string) (bool, bool) {
	g.reads.Add(1)
	return true, true
}

func TestServiceCallerRefusesRoleAccountsWithoutClusterOrGroupReads(t *testing.T) {
	t.Parallel()
	cluster, groups := &serviceCallerCluster{}, &serviceCallerGroups{}
	second := oidctest.New(t)
	var persons *podperson.Persons
	var logins map[string]enroll.ServiceLogin
	var operators map[string]string
	ts := newTestServerWith(t, func(d *api.Deps) {
		withNamedIssuers(t, second, []string{"first"})(d)
		persons = &podperson.Persons{
			Issuer: "first", Rosters: map[string]string{"engineering": "engineering@example.com"},
			Domain: "example.com", Audiences: []string{podAudience}, Cluster: cluster, Groups: groups,
			Named: map[string]string{},
		}
		d.Enroll.Persons = persons
		logins = d.Enroll.ServiceLogins
		operators = map[string]string{}
		d.Enroll.PodOperators = operators
	})
	secondKey := second.PublishKey(t, "second-key")
	secondClaims := second.Claims(serviceCallerRoleAccount, podAudience)
	secondClaims["exp"] = time.Now().Add(20 * time.Minute).Unix()
	secondClaims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "role-pod"}}
	otherIssuer := second.Mint(t, secondKey, secondClaims)
	noIssueTimeClaims := ts.podIssuer.Claims(serviceCallerRoleAccount, podAudience)
	delete(noIssueTimeClaims, "iat")
	noIssueTime := ts.podIssuer.Mint(t, ts.podKey, noIssueTimeClaims)
	role := ts.accountToken(t, serviceCallerRoleAccount, "role-pod", 20*time.Minute)
	unbound := ts.accountToken(t, serviceCallerRoleAccount, "", 20*time.Minute)
	forger := oidctest.NewKey(t, "forger")
	forged := ts.podIssuer.Mint(t, forger, ts.podIssuer.Claims(serviceCallerRoleAccount, podAudience))
	expired := ts.accountToken(t, serviceCallerRoleAccount, "role-pod", -time.Hour)
	longLived := ts.accountToken(t, serviceCallerRoleAccount, "role-pod", 2*time.Hour)
	service := ts.accountToken(t, daemonAccount, "daemon-pod", 20*time.Minute)
	unknown := ts.accountToken(t, "system:serviceaccount:engineering:other", "other-pod", 20*time.Minute)

	cases := []struct {
		name, token string
		setup       func()
		status      int
		code        string
	}{
		{"bound role account", role, nil, http.StatusForbidden, "PERSON_ACCOUNT"},
		{"unbound role account", unbound, nil, http.StatusForbidden, "PERSON_ACCOUNT"},
		{"forged role account", forged, nil, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
		{"missing issue time", noIssueTime, nil, http.StatusUnauthorized, "ACCOUNT_TOKEN_TOO_LONG_LIVED"},
		{"role account from another issuer", otherIssuer, nil, http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
		{"expired role account", expired, nil, http.StatusUnauthorized, "ACCOUNT_TOKEN_EXPIRED"},
		{"long-lived role account", longLived, nil, http.StatusUnauthorized, "ACCOUNT_TOKEN_TOO_LONG_LIVED"},
		{"unknown account", unknown, nil, http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
		{"genuine service", service, nil, http.StatusOK, ""},
		{"exact service entry", role, func() {
			logins[serviceCallerRoleAccount] = enroll.ServiceLogin{Service: "legion-daemon", Issuers: []string{"first"}}
		}, http.StatusOK, ""},
		{"exact entry excludes issuer", role, func() {
			logins[serviceCallerRoleAccount] = enroll.ServiceLogin{Service: "legion-daemon", Issuers: []string{"second"}}
		}, http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
		{"mapped exact entry", role, func() {
			logins[serviceCallerRoleAccount] = enroll.ServiceLogin{Service: "legion-daemon", Issuers: []string{"first"}}
			operators[serviceCallerRoleAccount] = "ada@example.com"
		}, http.StatusForbidden, "PERSON_ACCOUNT"},
		{"named outside service logins", role, func() { persons.Named[serviceCallerRoleAccount] = "BROKER_SERVICES names it" }, http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			delete(logins, serviceCallerRoleAccount)
			delete(operators, serviceCallerRoleAccount)
			delete(persons.Named, serviceCallerRoleAccount)
			cluster.reviews.Store(0)
			cluster.pods.Store(0)
			groups.reads.Store(0)
			if tc.setup != nil {
				tc.setup()
			}
			status, body := ts.releasePodSessions(t, tc.token, map[string]any{"sessions": []string{"not-registered"}})
			if status != tc.status {
				t.Errorf("release = %d %s; want %d %s", status, body, tc.status, tc.code)
			} else if tc.code != "" && decode[wireError](t, body).Code != tc.code {
				t.Errorf("release = %d %s; want %s", status, body, tc.code)
			}
			if reviews, pods, reads := cluster.reviews.Load(), cluster.pods.Load(), groups.reads.Load(); reviews != 0 || pods != 0 || reads != 0 {
				t.Errorf("release made %d TokenReviews, %d pod reads, %d group reads; want none", reviews, pods, reads)
			}
		})
	}
}
