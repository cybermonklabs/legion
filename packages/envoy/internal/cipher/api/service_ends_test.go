package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const askedAccount = "example-asked@example-project.iam.gserviceaccount.com"

func (ts *testServer) asksServiceEnd(t *testing.T, bearer, source string, query url.Values) answered {
	t.Helper()
	return send(t, http.DefaultClient, request(t, http.MethodGet, ts.URL+wire.ServiceEndsPath+"?"+query.Encode(), nil, map[string]string{
		"Authorization": "Bearer " + bearer, "X-Forwarded-For": source,
	}))
}

func (ts *testServer) serviceEnd(t *testing.T, name, record string) wire.ServiceEnd {
	t.Helper()
	got := ts.asksServiceEnd(t, ts.uiToken, "", url.Values{name: {record}})
	if got.status != http.StatusOK || got.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("the end of %s = %d Cache-Control=%q %s, want 200 that no cache keeps", record, got.status, got.header.Get("Cache-Control"), got.body)
	}
	return decode[wire.ServiceEnd](t, got.body)
}

func TestAServiceReadsWhetherAPodOrAnAccountHasEnded(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	first := time.Date(2026, time.March, 4, 5, 6, 7, 600_000_000, time.UTC)
	storeEnd(t, ts.Store.Pool, serviceends.KindPod, leakedPod, first)
	storeEnd(t, ts.Store.Pool, serviceends.KindAccount, askedAccount, first)

	for _, row := range []struct {
		name, by, record string
		want             wire.ServiceEnd
	}{
		{"an ended pod", wire.ServiceEndPod, leakedPod, wire.ServiceEnd{Ended: true, EndedAt: first}},
		{"an ended account", wire.ServiceEndAccount, askedAccount, wire.ServiceEnd{Ended: true, EndedAt: first}},
		{"a pod that the broker has no record of", wire.ServiceEndPod, soundPod, wire.ServiceEnd{}},
		{"an account that nobody ended", wire.ServiceEndAccount, "example-other@example-project.iam.gserviceaccount.com", wire.ServiceEnd{}},
		{"the ended account asked about as a pod", wire.ServiceEndPod, askedAccount, wire.ServiceEnd{}},
		{"the ended pod asked about as an account", wire.ServiceEndAccount, leakedPod, wire.ServiceEnd{}},
	} {
		if got := ts.serviceEnd(t, row.by, row.record); got.Ended != row.want.Ended || !got.EndedAt.Equal(row.want.EndedAt) {
			t.Errorf("%s: answered %+v, want %+v", row.name, got, row.want)
		}
	}

	later := first.Add(time.Hour)
	storeEnd(t, ts.Store.Pool, serviceends.KindAccount, askedAccount, later)
	if got := ts.serviceEnd(t, wire.ServiceEndAccount, askedAccount); !got.EndedAt.Equal(later) {
		t.Errorf("an account ended a second time answers %s, want its last end %s", got.EndedAt, later)
	}
}

func TestAServicesEndThatCannotBeReadIsNoAnswer(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	storeEnd(t, ts.Store.Pool, serviceends.KindPod, leakedPod, time.Time{})
	if _, err := ts.Store.Pool.Exec(t.Context(), `update service_ends set ended_at = 'infinity' where record = $1`, leakedPod); err != nil {
		t.Fatal(err)
	}
	got := ts.asksServiceEnd(t, ts.uiToken, "", url.Values{wire.ServiceEndPod: {leakedPod}})
	if answer := statusAndCode(got.status, got.body); answer != "503 DATABASE_UNAVAILABLE" {
		t.Errorf("a row that the broker cannot read = %s %s, want 503 DATABASE_UNAVAILABLE", answer, got.body)
	}
}

func TestAQuestionAboutAServiceNamesOnePodOrOneAccount(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	for name, query := range map[string]url.Values{
		"neither":             {},
		"both":                {wire.ServiceEndPod: {soundPod}, wire.ServiceEndAccount: {askedAccount}},
		"an empty pod":        {wire.ServiceEndPod: {""}},
		"a pod of 321 bytes":  {wire.ServiceEndPod: {strings.Repeat("a", 321)}},
		"an account too long": {wire.ServiceEndAccount: {strings.Repeat("a", 321)}},
	} {
		got := ts.asksServiceEnd(t, ts.uiToken, "", query)
		if answer := statusAndCode(got.status, got.body); answer != "400 INVALID_REQUEST" {
			t.Errorf("a query that names %s = %s, want 400 INVALID_REQUEST", name, answer)
		}
	}
	if got := ts.serviceEnd(t, wire.ServiceEndAccount, strings.Repeat("a", 320)); got.Ended {
		t.Errorf("an account of 320 bytes that nobody ended = %+v, want not ended", got)
	}
}

func TestOnlyDispatchAndTheListenerAskWhetherAServiceHasEnded(t *testing.T) {
	t.Parallel()
	address := func(name string) string { return "system:serviceaccount:example-ns:asks-as-" + name }
	ts := newTestServerWith(t, func(d *api.Deps) {
		for _, name := range api.KnownCallers() {
			d.APIAccounts[inCluster(address(name))] = ciphertest.Caller(t, name)
		}
	})
	asks := map[string]bool{"dispatch": true, "listener": true}
	for _, name := range api.KnownCallers() {
		want := "403 ACCOUNT_LACKS_POWER"
		if asks[name] {
			want = "200"
		}
		got := ts.asksServiceEnd(t, ts.accountToken(t, address(name), "", time.Hour), "", url.Values{wire.ServiceEndPod: {soundPod}})
		if answer := statusAndCode(got.status, got.body); answer != want {
			t.Errorf("the caller %s = %s, want %s", name, answer, want)
		}
	}
}

func TestTheQuestionAboutAServiceSpendsABucketOfItsOwnBeforeVerification(t *testing.T) {
	t.Parallel()
	var counting *countingAccountTokens
	one := ratelimit.Limit{Every: time.Hour, Burst: 1}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.AccountLimit, d.IntrospectionLimit = &one, &one
		d.ServiceEndLimit = &ratelimit.Limit{Every: time.Hour, Burst: 2}
		d.TrustedProxyHeader = "X-Forwarded-For"
		counting = countVerifications(d)
	})
	forged := ts.tokenSignedBy(t, oidctest.NewKey(t, "service-ends-forger"), dispatchAccount, "", podAudience)
	const source = "198.51.100.80"
	asks := func(bearer, source string) string {
		got := ts.asksServiceEnd(t, bearer, source, url.Values{wire.ServiceEndPod: {soundPod}})
		return statusAndCode(got.status, got.body)
	}
	for range 2 {
		if got := asks(forged, source); got != "401 ACCOUNT_TOKEN_INVALID" {
			t.Fatalf("a forged token inside the burst = %s, want 401 ACCOUNT_TOKEN_INVALID", got)
		}
	}
	verified := counting.verified.Load()
	if got := asks(ts.uiToken, source); got != "429 RATE_LIMITED" {
		t.Errorf("a question past the burst = %s, want 429 RATE_LIMITED", got)
	}
	if now := counting.verified.Load(); now != verified {
		t.Errorf("the question past the burst was verified: %d verifications, and %d before it", now, verified)
	}
	for name, introspects := range map[string]bool{"introspection": true, "the other account routes": false} {
		if status, _, body := accountCall(t, ts, introspects, ts.uiToken, source); status != http.StatusOK {
			t.Errorf("the first call of %s after the questions = %d %s, want 200: they spent its bucket", name, status, body)
		}
	}

	const other = "198.51.100.81"
	drainBucket(t, ts, true, other)
	drainBucket(t, ts, false, other)
	if got := asks(ts.uiToken, other); got != "200" {
		t.Errorf("a question once the two other buckets are empty = %s, want 200", got)
	}
}
