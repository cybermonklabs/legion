package api_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const isolationRecord = "0000000000000000000000000000000000000000000000000000000000000000"
const isolationID = "00000000-0000-4000-8000-000000000000"

type bucketIsolationRow struct {
	method, pattern, query, body, contentType string
	introspection, page                       bool
}

func bucketIsolationRows() []bucketIsolationRow {
	return []bucketIsolationRow{
		{method: "POST", pattern: "/v1/oauth/introspect", body: "token=unknown", contentType: "application/x-www-form-urlencoded", introspection: true},
		{method: "POST", pattern: "/v1/oauth/introspect/batch", body: `{"tokens":["unknown"]}`, introspection: true},
		{method: "POST", pattern: "/v1/oauth/revoke", body: "token=unknown", contentType: "application/x-www-form-urlencoded"},
		{method: "GET", pattern: "/v1/pending", query: "?approver=" + testApprover},
		{method: "POST", pattern: "/v1/credential-requests/{record}/approve", body: `{"approver":"` + testApprover + `"}`},
		{method: "POST", pattern: "/v1/credential-requests/{record}/deny", body: `{"approver":"` + testApprover + `"}`},
		{method: "POST", pattern: "/v1/credential-requests/{record}/dismiss", body: `{"approver":"` + testApprover + `"}`},
		{method: "POST", pattern: "/v1/machine-logins/lookup", body: `{"code":"EXAM-PLE1"}`},
		{method: "GET", pattern: "/v1/launcher-credentials", query: "?approver=" + testApprover},
		{method: "POST", pattern: "/v1/launcher-credentials/{id}/revoke-by-approver", body: `{"approver":"` + testApprover + `"}`},
		{method: "GET", pattern: "/v1/grants", query: "?approver=" + testApprover},
		{method: "POST", pattern: "/v1/grants/{id}/revoke-by-approver", body: `{"approver":"` + testApprover + `"}`},
		{method: "GET", pattern: "/v1/person-signins", query: "?person=" + testApprover},
		{method: "POST", pattern: "/v1/person-signins/{id}/revoke", body: `{"person":"` + testApprover + `"}`},
		{method: "POST", pattern: "/v1/person-subjects/revoke", body: `{"person":"` + testApprover + `","issuer":"https://accounts.google.com","subject":"1","holder_subject":"1"}`},
		{method: "GET", pattern: "/v1/grant-log", query: "?since=2026-01-01T00:00:00Z&until=2026-01-02T00:00:00Z"},
		{method: "POST", pattern: "/v1/oauth/exchange/actor-bindings", body: `{}`},
		{method: "POST", pattern: "/v1/oauth/exchange/actor-bindings/end", body: `{}`},
		{method: "POST", pattern: "/v1/oauth/exchange/pod-sessions", body: `{}`},
		{method: "POST", pattern: "/v1/oauth/exchange/pod-sessions/release", body: `{}`},
		{method: "GET", pattern: "/v1/project-repositories", query: "?project=PRIV"},
		{method: "POST", pattern: "/v1/github/app-operations", body: `{}`},
		{method: "GET", pattern: "/v1/nats-hold"},
		{method: "PUT", pattern: "/v1/nats-hold", body: `{}`},
		{method: "POST", pattern: "/v1/nats-hold/restore", body: `{}`},
		{method: "PUT", pattern: "/v1/nats-hold/records", body: `{}`},
		{method: "GET", pattern: "/v1/nats-hold/records"},
		{method: "DELETE", pattern: "/v1/nats-hold/records"},
		{method: "PUT", pattern: "/v1/nats-hold/cutover", body: `{}`},
		{method: "GET", pattern: "/v1/nats-hold/cutover"},
		{method: "GET", pattern: "/v1/nats/sessions/{session}/path"},
		{method: "PUT", pattern: "/v1/nats/sessions/{session}/path", body: `{}`},
		{method: "GET", pattern: "/v1/nats/sessions"},
		{method: "GET", pattern: "/approve/{record}", page: true},
		{method: "POST", pattern: "/approve", page: true},
		{method: "GET", pattern: "/signin/callback", page: true},
		{method: "POST", pattern: "/signin/logout", page: true},
		{method: "GET", pattern: "/signin/status"},
	}
}

func (row bucketIsolationRow) call(t *testing.T, ts *testServer, client *http.Client, address string) answered {
	t.Helper()
	path := strings.NewReplacer("{record}", isolationRecord, "{id}", isolationID, "{session}", pathSession).Replace(row.pattern)
	bearer := ts.uiToken
	switch row.pattern {
	case "/v1/grant-log":
		bearer = ts.accountToken(t, reviewAccount, "", time.Hour)
	case "/v1/oauth/exchange/actor-bindings", "/v1/oauth/exchange/actor-bindings/end",
		"/v1/oauth/exchange/pod-sessions", "/v1/oauth/exchange/pod-sessions/release":
		bearer = ts.accountToken(t, daemonAccount, "", time.Hour)
	}
	contentType := row.contentType
	if contentType == "" {
		contentType = "application/json"
	}
	headers := map[string]string{"X-Forwarded-For": address, "Content-Type": contentType}
	if !row.page && row.pattern != "/signin/status" {
		headers["Authorization"] = "Bearer " + bearer
	}
	return send(t, client, request(t, row.method, ts.URL+path+row.query, strings.NewReader(row.body), headers))
}

func bucketIsolationBurst() int { return len(bucketIsolationRows()) + 5 }

func bucketIsolationServer(t *testing.T) (*testServer, *http.Client) {
	t.Helper()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: bucketIsolationBurst()}
		d.IntrospectionLimit = &ratelimit.Limit{Every: time.Hour, Burst: 3}
		d.TrustedProxyHeader = "X-Forwarded-For"
		d.APIAccounts[inCluster(reviewAccount)] = ciphertest.Caller(t, "access-review")
	})
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return ts, &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func drainBucket(t *testing.T, ts *testServer, introspection bool, address string) {
	t.Helper()
	for range bucketIsolationBurst() + 1 {
		status, _, body := accountCall(t, ts, introspection, ts.uiToken, address)
		if status == http.StatusTooManyRequests {
			if decode[wireError](t, body).Code != "RATE_LIMITED" {
				t.Fatalf("drain answered %d %s, want RATE_LIMITED", status, body)
			}
			return
		}
		if status != http.StatusOK {
			t.Fatalf("drain answered %d %s, want 200 before exhaustion", status, body)
		}
	}
	t.Fatal("the pinned bucket did not refuse after its burst")
}

func TestEveryAccountAndPageRouteHasABucketIsolationRow(t *testing.T) {
	t.Parallel()
	rows := bucketIsolationRows()
	var registered, exercised []string
	for _, route := range api.BucketIsolationRoutes() {
		registered = append(registered, route.Method+" "+route.Pattern)
	}
	for _, row := range rows {
		exercised = append(exercised, row.method+" "+row.pattern)
	}
	slices.Sort(registered)
	slices.Sort(exercised)
	if !slices.Equal(registered, exercised) {
		t.Fatalf("registered spenders = %v\nexercised spenders = %v", registered, exercised)
	}

	ts, client := bucketIsolationServer(t)
	const address = "198.51.100.70"
	drainBucket(t, ts, false, address)
	for _, row := range rows {
		t.Run(row.method+" "+row.pattern, func(t *testing.T) {
			got := row.call(t, ts, client, address)
			if row.introspection {
				active := decode[map[string]any](t, got.body)["active"]
				if row.pattern == "/v1/oauth/introspect/batch" && got.status == http.StatusOK {
					results := decode[oauthwire.IntrospectionBatch](t, got.body).Results
					if len(results) != 1 || results[0].Answer == nil || results[0].Error != nil {
						t.Fatalf("batch after the account drain = %d %s, want one answer", got.status, got.body)
					}
					active = results[0].Answer.Active
				}
				if got.status != http.StatusOK || active != false {
					t.Fatalf("introspection after the account drain = %d %s, want 200 inactive", got.status, got.body)
				}
				return
			}
			if got.status != http.StatusTooManyRequests || got.header.Get("Retry-After") != "3600" {
				t.Fatalf("after the account drain = %d Retry-After=%q %s, want 429 with Retry-After 3600", got.status, got.header.Get("Retry-After"), got.body)
			}
			if row.page {
				requirePageLimitHeaders(t, got.header)
				for _, forbidden := range []string{"serviceaccount", "token"} {
					if strings.Contains(strings.ToLower(string(got.body)), forbidden) {
						t.Errorf("browser bucket refusal names %q, which no browser sent", forbidden)
					}
				}
			} else if decode[wireError](t, got.body).Code != "RATE_LIMITED" {
				t.Fatalf("after the account drain = %s, want RATE_LIMITED", got.body)
			}
		})
	}
}

func TestADrainedIntrospectionBucketRefusesNoApprovalPage(t *testing.T) {
	t.Parallel()
	ts, client := bucketIsolationServer(t)
	const address = "198.51.100.71"
	drainBucket(t, ts, true, address)
	page := bucketIsolationRow{method: "GET", pattern: "/approve/{record}", page: true}
	if got := page.call(t, ts, client, address); got.status != http.StatusFound {
		t.Fatalf("approval page after introspection exhaustion = %d %s, want 302 to sign in", got.status, got.body)
	}
	for _, row := range bucketIsolationRows() {
		if row.introspection || row.pattern == "/approve/{record}" {
			continue
		}
		t.Run(row.method+" "+row.pattern, func(t *testing.T) {
			got := row.call(t, ts, client, address)
			if got.status == http.StatusTooManyRequests || got.status >= 500 {
				t.Fatalf("after introspection exhaustion = %d %s, want a handler answer, not a bucket refusal or outage", got.status, got.body)
			}
			switch row.pattern {
			case "/v1/pending", "/v1/grants", "/v1/launcher-credentials", "/v1/person-signins", "/v1/grant-log", "/signin/status":
				if got.status != http.StatusOK {
					t.Fatalf("healthy control = %d %s, want 200", got.status, got.body)
				}
			}
		})
	}

	id, key := ts.newSessionEnrollment(t, "bucket-isolation", testApprover)
	pending := ts.requestAs(t, key, id, "DEEL_API_KEY")
	if pending.RecordID == nil {
		t.Fatalf("secret request = %+v, want a pending approval", pending)
	}
	browser := ciphertest.NewBrowser(t, ts.URL, isolationSource{base: client.Transport, broker: ts.URL, address: address}, ts.podIssuer)
	browser.SignIn(t, *pending.RecordID, ciphertest.Person(testApprover))
	browser.Decide(t, *pending.RecordID, true)
	if status, body := ts.session(t, key, id, http.MethodGet, "/v1/requests/"+pending.RequestID, nil); status != http.StatusOK || decode[map[string]any](t, body)["state"] != "granted" {
		t.Fatalf("approved request = %d %s, want granted", status, body)
	}
	if res := browser.FromPage(t, "/signin/logout", url.Values{"next": {"/approve/" + *pending.RecordID}}); res.Status != http.StatusOK {
		t.Fatalf("logout = %d %s, want 200", res.Status, res.Body)
	}
}

type isolationSource struct {
	base            http.RoundTripper
	broker, address string
}

func (s isolationSource) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.String(), s.broker+"/") {
		r = r.Clone(r.Context())
		r.Header.Set("X-Forwarded-For", s.address)
	}
	return s.base.RoundTrip(r)
}

func TestTheIntrospectionBucketIs3617ASecondBurst28936(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name             string
		limit            ratelimit.Limit
		burst, perSecond int
	}{
		{"introspection", api.DefaultIntrospectionLimit, 28936, 3617},
		{"account", api.DefaultAccountLimit, 200, 50},
	} {
		t.Run(row.name, func(t *testing.T) {
			bucket := ratelimit.NewKeyed(row.limit)
			take := func(at time.Time, want int) {
				t.Helper()
				for i := range want {
					if !bucket.AllowAt("source", at) {
						t.Fatalf("at %s: request %d of %d refused", at.Sub(t0), i+1, want)
					}
				}
				if bucket.AllowAt("source", at) {
					t.Fatalf("at %s: request %d allowed", at.Sub(t0), want+1)
				}
			}
			take(t0, row.burst)
			for second := 1; second <= 500; second++ {
				take(t0.Add(time.Duration(second)*time.Second), row.perSecond)
			}
			take(t0.Add(508*time.Second), row.burst)
			if !bucket.AllowAt("another-source", t0) {
				t.Fatal("a new source inherited the exhausted bucket")
			}
		})
	}
}

func TestSixSecondRefreshPreservesIntrospectionCapacityAndIsolation(t *testing.T) {
	t.Parallel()
	const population, cycles = 21_700, 10
	start := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, processes := range []int{2, 1} {
		t.Run(fmt.Sprintf("%d-processes", processes), func(t *testing.T) {
			buckets := make([]*ratelimit.Keyed, processes)
			for i := range buckets {
				buckets[i] = ratelimit.NewKeyed(api.DefaultIntrospectionLimit)
				for range api.DefaultIntrospectionLimit.Burst - 1 {
					if !buckets[i].AllowAt("refresh-source", start) {
						t.Fatal("the initial burst ended early")
					}
				}
			}
			accepted, refused := 0, 0
			for request := 1; request <= population*cycles; request++ {
				at := start.Add(time.Duration(request) * 6 * time.Second / population)
				if buckets[(request-1)%processes].AllowAt("refresh-source", at) {
					accepted++
				} else {
					refused++
				}
			}
			t.Logf("six-second refresh processes=%d tokens=%d seconds=60 offered=%d accepted=%d status429=%d",
				processes, population, population*cycles, accepted, refused)
			if refused != 0 {
				t.Errorf("six-second refresh refused %d of %d requests with %d surviving processes", refused, population*cycles, processes)
			}
			for _, bucket := range buckets {
				at := start.Add(60 * time.Second)
				for range api.DefaultIntrospectionLimit.Burst {
					bucket.AllowAt("refresh-source", at)
				}
				if bucket.AllowAt("refresh-source", at) {
					t.Error("a flood exceeded its exhausted address bucket")
				}
				if !bucket.AllowAt("other-source", at) {
					t.Error("another address inherited the refresh source's exhaustion")
				}
			}
		})
	}
	t.Run("route-isolation", func(t *testing.T) {
		ts, client := bucketIsolationServer(t)
		const address = "198.51.100.74"
		drainBucket(t, ts, true, address)
		for _, row := range bucketIsolationRows() {
			if row.introspection {
				continue
			}
			got := row.call(t, ts, client, address)
			if got.status == http.StatusTooManyRequests || got.status >= 500 {
				t.Errorf("%s %s after refresh exhaustion = %d %s", row.method, row.pattern, got.status, got.body)
			}
		}
	})
}

func TestIntrospectionSpendsItsBucketBeforeVerification(t *testing.T) {
	t.Parallel()
	var counting *countingAccountTokens
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.IntrospectionLimit = &ratelimit.Limit{Every: time.Hour, Burst: 2}
		d.TrustedProxyHeader = "X-Forwarded-For"
		counting = countVerifications(d)
	})
	forged := ts.tokenSignedBy(t, oidctest.NewKey(t, "introspection-forger"), dispatchAccount, "", podAudience)
	const source = "198.51.100.72"
	for range 2 {
		status, _, body := accountCall(t, ts, true, forged, source)
		if status != http.StatusUnauthorized || decode[wireError](t, body).Code != "ACCOUNT_TOKEN_INVALID" {
			t.Fatalf("inside introspection burst = %d %s, want 401 ACCOUNT_TOKEN_INVALID", status, body)
		}
	}
	verified, fetched := counting.verified.Load(), ts.podIssuer.JWKSFetches()
	if verified != 2 || fetched == 0 {
		t.Fatalf("admitted forgeries: verified=%d JWKS=%d, want two verifications and a key fetch", verified, fetched)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	for i := range 10 {
		req := request(t, http.MethodPost, ts.URL+"/v1/oauth/introspect", strings.NewReader("token=unknown"), map[string]string{
			"Authorization": "Bearer " + forged, "Content-Type": "application/x-www-form-urlencoded",
		})
		req.Header.Add("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", 100+i))
		req.Header.Add("X-Forwarded-For", fmt.Sprintf("192.0.2.%d, %s", i+1, source))
		got := send(t, client, req)
		if got.status != http.StatusTooManyRequests || got.header.Get("Retry-After") != "3600" || decode[wireError](t, got.body).Code != "RATE_LIMITED" {
			t.Fatalf("past introspection burst = %d %s, want 429 RATE_LIMITED", got.status, got.body)
		}
	}
	if counting.verified.Load() != verified || ts.podIssuer.JWKSFetches() != fetched {
		t.Fatalf("refused calls reached verification/JWKS: verifications %d -> %d, fetches %d -> %d", verified, counting.verified.Load(), fetched, ts.podIssuer.JWKSFetches())
	}
	if status, _, body := accountCall(t, ts, false, ts.uiToken, source); status != http.StatusOK {
		t.Fatalf("healthy relay from exhausted source = %d %s, want 200", status, body)
	}
	for range 2 {
		if status, _, body := accountCall(t, ts, true, ts.uiToken, "198.51.100.73"); status != http.StatusOK {
			t.Fatalf("independent source = %d %s, want 200: exactly one spend per request", status, body)
		}
	}
}
