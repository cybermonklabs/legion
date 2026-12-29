package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson/podpersontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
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

func withRoster(t *testing.T, cluster podperson.Cluster, groups *rosterLimiterGroups) func(*api.Deps) {
	t.Helper()
	second := oidctest.New(t)
	return func(d *api.Deps) {
		withNamedIssuers(t, second, []string{"first"})(d)
		d.Enroll.Persons = &podperson.Persons{
			Issuer: "first", Rosters: map[string]string{"engineering": rosterGroup},
			Domain: "example.com", Audiences: []string{podAudience}, Cluster: cluster, Groups: groups,
			Named: map[string]string{},
		}
	}
}

func (ts *testServer) addRosterPod(t *testing.T, cluster *podpersontest.Cluster, owner, name, uid string) string {
	t.Helper()
	token := ts.accountToken(t, rosterPodAccount, uid, 20*time.Minute)
	cluster.AddPod(token, rosterPodAccount, "engineering", name, uid, podpersontest.Owned(owner), podAudience)
	return token
}

func newRosterLimiterServer(t *testing.T) (ts *testServer, groups *rosterLimiterGroups, listedPod, droppedPod string) {
	t.Helper()
	groups = &rosterLimiterGroups{}
	cluster := podpersontest.New()
	roster := withRoster(t, cluster, groups)
	ts = newTestServerWith(t, func(d *api.Deps) {
		roster(d)
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 2},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	return ts, groups, ts.addRosterPod(t, cluster, "ada", "ada-agent-0", "pod-uid-ada"), ts.addRosterPod(t, cluster, "zoe", "zoe-agent-0", "pod-uid-zoe")
}

type rosterFleetPod struct{ token, address string }

func newRosterFleet(t *testing.T, limits *api.LauncherLimits, pods int) (*testServer, []rosterFleetPod) {
	t.Helper()
	return newRosterFleetOn(t, podpersontest.New(), nil, withLimits(limits), pods)
}

func withLimits(limits *api.LauncherLimits) func(*api.Deps) {
	return func(d *api.Deps) { d.LauncherLimits = limits }
}

func newRosterFleetOn(t *testing.T, cluster *podpersontest.Cluster, serving podperson.Cluster, adjust func(*api.Deps), pods int) (*testServer, []rosterFleetPod) {
	t.Helper()
	if serving == nil {
		serving = cluster
	}
	groups := &rosterLimiterGroups{}
	groups.fresh.Store(true)
	roster := withRoster(t, serving, groups)
	ts := newTestServerWith(t, func(d *api.Deps) {
		roster(d)
		d.TrustedProxyHeader = "X-Forwarded-For"
		adjust(d)
	})
	fleet := make([]rosterFleetPod, pods)
	for i := range fleet {
		token := ts.addRosterPod(t, cluster, "ada", fmt.Sprintf("ada-agent-%d", i), fmt.Sprintf("pod-uid-ada-%d", i))
		fleet[i] = rosterFleetPod{token: token, address: fmt.Sprintf("198.51.100.%d", i+1)}
	}
	return ts, fleet
}

type hangsUpCluster struct {
	*podpersontest.Cluster
	inReview bool
	hangUp   atomic.Pointer[context.CancelFunc]
}

func (c *hangsUpCluster) ended() bool {
	hangUp := c.hangUp.Swap(nil)
	if hangUp == nil {
		return false
	}
	(*hangUp)()
	return true
}

func (c *hangsUpCluster) ReviewToken(ctx context.Context, raw string, audiences []string) (podperson.Review, error) {
	if c.inReview && c.ended() {
		return podperson.Review{}, ctx.Err()
	}
	return c.Cluster.ReviewToken(ctx, raw, audiences)
}

func (c *hangsUpCluster) Pod(ctx context.Context, namespace, name string) (podperson.Pod, error) {
	pod, err := c.Cluster.Pod(ctx, namespace, name)
	if !c.inReview {
		c.ended()
	}
	return pod, err
}

func (ts *testServer) fleetLoginBody(t *testing.T, pod rosterFleetPod) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"token":   pod.token,
		"request": signMachineLoginRequest(t, newSigningKey(t), ts.URL, "", "engineering-agent-session", podperson.LoginService),
	})
	if err != nil {
		t.Fatalf("marshal the login: %v", err)
	}
	return body
}

func (ts *testServer) postFleetLogin(pod rosterFleetPod, body []byte) (int, http.Header, []byte, error) {
	request, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/launcher-credentials/token", bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Forwarded-For", pod.address)
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, answer, err
}

func (ts *testServer) endedFleetLogin(t *testing.T, cluster *hangsUpCluster, pod rosterFleetPod) (int, wireError) {
	t.Helper()
	body := ts.fleetLoginBody(t, pod)
	ctx, hangUp := context.WithCancel(t.Context())
	cluster.hangUp.Store(&hangUp)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/launcher-credentials/token", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Forwarded-For", pod.address)
	answer := httptest.NewRecorder()
	ts.handler.ServeHTTP(answer, request)
	if cluster.hangUp.Load() != nil {
		t.Fatalf("the login answered %d %s before it reached the call its caller hangs up in", answer.Code, answer.Body)
	}
	return answer.Code, decode[wireError](t, answer.Body.Bytes())
}

func (ts *testServer) fleetLoginAnswer(t *testing.T, pod rosterFleetPod) (int, http.Header, []byte) {
	t.Helper()
	status, header, body, err := ts.postFleetLogin(pod, ts.fleetLoginBody(t, pod))
	if err != nil {
		t.Fatalf("the login of the pod at %s: %v", pod.address, err)
	}
	return status, header, body
}

func (ts *testServer) fleetLogin(t *testing.T, pod rosterFleetPod) (int, []byte) {
	t.Helper()
	status, _, body := ts.fleetLoginAnswer(t, pod)
	return status, body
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

func TestTwentyPodsOfOneAccountLogInTwiceEachAtOnceUnderTheDefaultLimits(t *testing.T) {
	t.Parallel()
	ts, fleet := newRosterFleet(t, nil, 20)
	type answered struct {
		status int
		body   []byte
		err    error
	}
	bodies := make([][2][]byte, len(fleet))
	for i, pod := range fleet {
		bodies[i] = [2][]byte{ts.fleetLoginBody(t, pod), ts.fleetLoginBody(t, pod)}
	}
	answers := make([][2]answered, len(fleet))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, pod := range fleet {
		wg.Go(func() {
			<-start
			for round, body := range bodies[i] {
				status, _, answer, err := ts.postFleetLogin(pod, body)
				answers[i][round] = answered{status: status, body: answer, err: err}
			}
		})
	}
	close(start)
	wg.Wait()
	for i := range answers {
		for round, got := range answers[i] {
			if got.err != nil || got.status != http.StatusOK {
				t.Errorf("login %d of pod %d of the 20 of %s, all logging in at once, each from its own address, = %d %s, %v; want 200: each pod's logins spend a bucket of its own, and the fleet's 40 fit the account's ceiling", round+1, i+1, rosterPodAccount, got.status, got.body, got.err)
			}
		}
	}
}

func TestAPodLoggingInAtARunawayRateIsRefusedAndItsSiblingIsNot(t *testing.T) {
	t.Parallel()
	ts, fleet := newRosterFleet(t, nil, 2)
	runaway, sibling := fleet[0], fleet[1]
	burst := api.DefaultLauncherLimits.PerLogin.Burst
	for i := range burst {
		if status, body := ts.fleetLogin(t, runaway); status != http.StatusOK {
			t.Fatalf("the runaway pod's login %d of its burst of %d = %d %s, want 200", i+1, burst, status, body)
		}
	}
	for i := range 3 {
		status, body := ts.fleetLogin(t, runaway)
		if refusal := decode[wireError](t, body); status != http.StatusTooManyRequests || refusal.Code != "RATE_LIMITED" ||
			!strings.Contains(refusal.Error, "too many token logins for this pod") {
			t.Fatalf("the runaway pod's login %d past its burst = %d %s, want 429 RATE_LIMITED: too many token logins for this pod", i+1, status, body)
		}
	}
	if status, body := ts.fleetLogin(t, sibling); status != http.StatusOK {
		t.Fatalf("the login of a sibling of the runaway pod = %d %s, want 200: the runaway pod spent its own bucket, not its account's", status, body)
	}
}

func TestThePodsOfOneAccountShareItsCeiling(t *testing.T) {
	t.Parallel()
	ts, fleet := newRosterFleet(t, &api.LauncherLimits{
		PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
		PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 1},
		PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 2},
	}, 3)
	first, second, third := fleet[0], fleet[1], fleet[2]
	if status, body := ts.fleetLogin(t, first); status != http.StatusOK {
		t.Fatalf("the first pod's login = %d %s, want 200", status, body)
	}
	for i := range 3 {
		status, body := ts.fleetLogin(t, first)
		if refusal := decode[wireError](t, body); status != http.StatusTooManyRequests || !strings.Contains(refusal.Error, "too many token logins for this pod") {
			t.Fatalf("the first pod's login %d past its bucket of 1 = %d %s, want 429 RATE_LIMITED: too many token logins for this pod", i+2, status, body)
		}
	}
	if status, body := ts.fleetLogin(t, second); status != http.StatusOK {
		t.Fatalf("the second pod's login = %d %s, want 200: the logins its own bucket refused spent nothing of the account's ceiling of 2", status, body)
	}
	status, body := ts.fleetLogin(t, third)
	if refusal := decode[wireError](t, body); status != http.StatusTooManyRequests || refusal.Code != "RATE_LIMITED" ||
		!strings.Contains(refusal.Error, "too many token logins for this ServiceAccount") {
		t.Fatalf("the third pod's first login, past the account's ceiling of 2 = %d %s, want 429 RATE_LIMITED: too many token logins for this ServiceAccount", status, body)
	}
}

func TestATokenLoginWhoseCallerHungUpKeepsEveryBucketItSpent(t *testing.T) {
	t.Parallel()
	ended := func(t *testing.T, status int, refusal wireError) {
		t.Helper()
		if status != http.StatusServiceUnavailable || refusal.Code != "REQUEST_ENDED" {
			t.Fatalf("the login whose caller hung up = %d %+v, want 503 REQUEST_ENDED", status, refusal)
		}
	}
	refused := func(t *testing.T, what string, status int, body []byte, want string) {
		t.Helper()
		if refusal := decode[wireError](t, body); status != http.StatusTooManyRequests || !strings.Contains(refusal.Error, want) {
			t.Fatalf("%s after the login whose caller hung up = %d %s, want 429 RATE_LIMITED: %s", what, status, body, want)
		}
	}
	t.Run("during the cluster's review of its token", func(t *testing.T) {
		t.Parallel()
		cluster := &hangsUpCluster{Cluster: podpersontest.New(), inReview: true}
		ts, fleet := newRosterFleetOn(t, cluster.Cluster, cluster, withLimits(&api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 1},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 100},
		}), 1)
		status, refusal := ts.endedFleetLogin(t, cluster, fleet[0])
		ended(t, status, refusal)
		status, body := ts.fleetLogin(t, fleet[0])
		refused(t, "the pod's next login from its address", status, body, "too many launcher credential requests")
	})
	t.Run("after its token verified", func(t *testing.T) {
		t.Parallel()
		cluster := &hangsUpCluster{Cluster: podpersontest.New()}
		ts, fleet := newRosterFleetOn(t, cluster.Cluster, cluster, withLimits(&api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 1},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 1},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 1},
		}), 2)
		status, refusal := ts.endedFleetLogin(t, cluster, fleet[0])
		ended(t, status, refusal)
		status, body := ts.fleetLogin(t, fleet[0])
		refused(t, "the pod's next login from its address", status, body, "too many launcher credential requests")
		elsewhere := rosterFleetPod{token: fleet[0].token, address: "198.51.100.200"}
		status, body = ts.fleetLogin(t, elsewhere)
		refused(t, "the pod's next login from another address", status, body, "too many token logins for this pod")
		status, body = ts.fleetLogin(t, fleet[1])
		refused(t, "its sibling's login", status, body, "too many token logins for this ServiceAccount")
	})
}

func TestALoginTheCeilingRefusesKeepsItsPodsBucket(t *testing.T) {
	t.Parallel()
	const refill = 10 * time.Minute
	var later atomic.Int64
	ts, fleet := newRosterFleetOn(t, podpersontest.New(), nil, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 1},
			PerAccount: ratelimit.Limit{Every: refill, Burst: 1},
		}
		d.Clock = clocktest.WithNow(d.Clock, func() time.Time { return time.Now().Add(time.Duration(later.Load())) })
	}, 2)
	if status, body := ts.fleetLogin(t, fleet[0]); status != http.StatusOK {
		t.Fatalf("the first pod's login = %d %s, want 200", status, body)
	}
	status, header, body := ts.fleetLoginAnswer(t, fleet[1])
	if refusal := decode[wireError](t, body); status != http.StatusTooManyRequests || !strings.Contains(refusal.Error, "too many token logins for this ServiceAccount") {
		t.Fatalf("the second pod's login past the account's ceiling of 1 = %d %s, want 429 RATE_LIMITED: too many token logins for this ServiceAccount", status, body)
	}
	if got, want := header.Get("Retry-After"), strconv.Itoa(int(refill/time.Second)); got != want {
		t.Fatalf("the ceiling's refusal says Retry-After %q, want %q: the ceiling's refill", got, want)
	}
	later.Store(int64(refill))
	if status, body := ts.fleetLogin(t, fleet[1]); status != http.StatusOK {
		t.Fatalf("the second pod's login once the broker's clock passed the ceiling's refill = %d %s, want 200: the ceiling's refusal gave back the pod's bucket of 1", status, body)
	}
}
