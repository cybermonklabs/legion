package proxy

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	clockpkg "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

func TestGitHubActionsFreshAnswer(t *testing.T) {
	clock := clocktest.Held()
	r, _ := newRepeatRig(t, Options{Clock: clock, GitHubActionsCache: true})
	readA.hold(r, repeatToken, repeatInstallation)
	readB.hold(r, repeatToken, repeatInstallation)
	firstClient, secondClient := r.client(readA.placeholder), r.client(readB.placeholder)
	firstHeaders := http.Header{"Authorization": {"Bearer " + readA.placeholder}}
	secondHeaders := http.Header{"Authorization": {"Bearer " + readB.placeholder}}
	const path = "/repos/acme/widgets/actions/runs/123/jobs?page=2"
	const cacheHeader = cipheraddr.GitHubActionsCacheHeader
	const rateHeader = "X-Ratelimit-Remaining"

	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"queued"`}, rateHeader: {"0"}}, `{"jobs":[{"status":"queued"}]}`))
	first, original := conditionalGet(t, r, firstClient, path, firstHeaders)
	if first.StatusCode != http.StatusOK || first.Header.Get(rateHeader) != "0" || first.Header.Get(cacheHeader) != "" {
		t.Fatalf("first read returned status %d with headers %v", first.StatusCode, first.Header)
	}

	clock.Set(clock.Now().Add(15 * time.Second))
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"completed"`}}, `{"jobs":[{"status":"completed"}]}`))
	second, body := conditionalGet(t, r, secondClient, path, secondHeaders)
	if n := len(r.requests()); n != 1 || second.StatusCode != first.StatusCode || body != original {
		t.Fatalf("repeat returned %d %q after %d upstream calls, want the first answer and one upstream call", second.StatusCode, body, n)
	}
	if got := second.Header.Get(cacheHeader); got != "hit, age=15s, use legion gh wait-ci" || second.Header.Get(rateHeader) != "" {
		t.Fatalf("cached answer has cache marker %q and rate headers %v", got, second.Header.Values(rateHeader))
	}

	third, body := conditionalGet(t, r, secondClient, "/repos/acme/widgets/actions/runs/123/jobs?page=3", secondHeaders)
	if len(r.requests()) != 2 || third.Header.Get(cacheHeader) != "" || body == original {
		t.Fatalf("another page got a cached answer: %d %q %v", third.StatusCode, body, third.Header)
	}

	clock.Set(clock.Now().Add(45 * time.Second))
	last, body := conditionalGet(t, r, secondClient, path, secondHeaders)
	conditionalValidator(t, r, `"queued"`, "")
	if len(r.requests()) != 3 || last.Header.Get(cacheHeader) != "" || body == original {
		t.Fatalf("expired answer was replayed: %d %q %v", last.StatusCode, body, last.Header)
	}
}

func TestGitHubActionsRevalidationDiscardsOlderCopy(t *testing.T) {
	r, _ := newRepeatRig(t, Options{GitHubActionsCache: true})
	readA.hold(r, repeatToken, repeatInstallation)
	cli := r.client(readA.placeholder)
	headers := http.Header{"Authorization": {"Bearer " + readA.placeholder}}
	const path = "/repos/acme/widgets/actions/runs/123"
	r.answerWith(conditionalAnswer(http.StatusOK, nil, "queued"))
	conditionalGet(t, r, cli, path, headers)

	r.answerWith(conditionalAnswer(http.StatusOK, nil, "completed"))
	revalidate := headers.Clone()
	revalidate.Set("Cache-Control", "no-cache")
	_, current := conditionalGet(t, r, cli, path, revalidate)
	_, repeat := conditionalGet(t, r, cli, path, headers)
	if current != "completed" || repeat != current {
		t.Fatalf("after revalidation returned %q, the next ordinary read returned %q", current, repeat)
	}
}

func TestGitHubActionsCacheRequestScope(t *testing.T) {
	for _, row := range []struct {
		name, method, path, enrollment, token string
		enabled                               bool
		firstStatus                           int
		firstHeaders, secondHeaders           http.Header
		wantHit                               bool
	}{
		{name: "workflow listing", path: "/repos/acme/widgets/actions/workflows/ci.yaml/runs?head_sha=123", enabled: true, wantHit: true},
		{name: "run listing", path: "/repos/acme/widgets/actions/runs?branch=main", enabled: true, wantHit: true},
		{name: "run detail", path: "/repos/acme/widgets/actions/runs/123", enabled: true, wantHit: true},
		{name: "attempt detail", path: "/repos/acme/widgets/actions/runs/123/attempts/2", enabled: true, wantHit: true},
		{name: "repository ID and attempt jobs", path: "/repositories/12/actions/runs/123/attempts/2/jobs", enabled: true, wantHit: true},
		{name: "job detail", path: "/repos/acme/widgets/actions/jobs/123", enabled: true, wantHit: true},
		{name: "check runs by ref", path: "/repos/acme/widgets/commits/main/check-runs", enabled: true, wantHit: true},
		{name: "off"},
		{name: "different enrollment", enrollment: "other-enrollment", enabled: true},
		{name: "different token", token: "another-installation-token", enabled: true},
		{name: "different representation", secondHeaders: http.Header{"Accept": {"application/json"}}, enabled: true},
		{name: "retry after an error", firstStatus: http.StatusServiceUnavailable, enabled: true},
		{name: "caller requires revalidation", secondHeaders: http.Header{"Cache-Control": {"no-cache"}}, enabled: true},
		{name: "caller validator", secondHeaders: http.Header{"If-None-Match": {`"queued"`}}, enabled: true},
		{name: "relay preference without a matching validator", secondHeaders: http.Header{"If-None-Match": {`"queued"`}, "Cipher-Proxy-Github-Relay-Validator": {"true"}}, enabled: true},
		{name: "no-cache with relay validator", firstHeaders: http.Header{"Etag": {`"queued"`}}, secondHeaders: http.Header{"Cache-Control": {"no-cache"}, "If-None-Match": {`"queued"`}, "Cipher-Proxy-Github-Relay-Validator": {"true"}}, enabled: true},
		{name: "wildcard with relay preference", firstHeaders: http.Header{"Etag": {`"queued"`}}, secondHeaders: http.Header{"If-None-Match": {"*"}, "Cipher-Proxy-Github-Relay-Validator": {"true"}}, enabled: true},
		{name: "response requires revalidation", firstHeaders: http.Header{"Cache-Control": {"no-cache"}}, enabled: true},
		{name: "method override header", secondHeaders: http.Header{"X-HTTP-Method-Override": {"DELETE"}}, enabled: true},
		{name: "method override query", path: "/repos/acme/widgets/actions/runs/123?_method=DELETE", enabled: true},
		{name: "job log", path: "/repos/acme/widgets/actions/jobs/123/logs", enabled: true},
		{name: "artifact", path: "/repos/acme/widgets/actions/artifacts/123/zip", enabled: true},
		{name: "write", path: "/repos/acme/widgets/actions/runs/123/rerun", method: http.MethodPost, enabled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := newRepeatRig(t, Options{GitHubActionsCache: row.enabled})
			readA.hold(r, repeatToken, repeatInstallation)
			enrollment := row.enrollment
			if enrollment == "" {
				enrollment = testEnrollID
			}
			token := row.token
			if token == "" {
				token = repeatToken
			}
			r.addGrant(readB.placeholder, readB.id, enrollment, readB.name, token)
			r.grants.setValues(readB.id, map[string]requests.AirlockSecret{readB.name: installationValue(token, repeatInstallation)})
			path, method := row.path, row.method
			if path == "" {
				path = "/repos/acme/widgets/actions/runs/123/jobs"
			}
			if method == "" {
				method = http.MethodGet
			}
			firstHeaders := http.Header{"Authorization": {"Bearer " + readA.placeholder}}
			secondHeaders := http.Header{"Authorization": {"Bearer " + readB.placeholder}}
			maps.Copy(secondHeaders, row.secondHeaders)
			target := "https://" + conditionalHost + path
			status := row.firstStatus
			if status == 0 {
				status = http.StatusOK
			}
			r.answerWith(conditionalAnswer(status, row.firstHeaders, "initial"))
			conditionalRead(t, r, r.client(readA.placeholder), method, target, firstHeaders)
			r.answerWith(conditionalAnswer(http.StatusOK, nil, "next"))
			answer, body := conditionalRead(t, r, r.client(readB.placeholder), method, target, secondHeaders)
			wantCalls, wantBody := 2, "next"
			if row.wantHit {
				wantCalls, wantBody = 1, "initial"
			}
			if len(r.requests()) != wantCalls || body != wantBody || (answer.Header.Get("Cipher-Proxy-GitHub-Cache") != "") != row.wantHit {
				t.Fatalf("repeat returned body %q with headers %v after %d upstream requests, want %q after %d", body, answer.Header, len(r.requests()), wantBody, wantCalls)
			}
		})
	}
}

func TestGitHubActionsFreshCopyHonorsConditionalRequest(t *testing.T) {
	const path = "/repos/acme/widgets/actions/runs/123"
	for _, row := range []struct{ request, response, value string }{
		{request: "If-None-Match", response: "Etag", value: `W/"queued"`},
		{request: "If-Modified-Since", response: "Last-Modified", value: "Wed, 30 Dec 2026 10:00:00 GMT"},
	} {
		t.Run(row.request, func(t *testing.T) {
			r, _ := newRepeatRig(t, Options{GitHubActionsCache: true})
			readA.hold(r, repeatToken, repeatInstallation)
			client := r.client(readA.placeholder)
			headers := http.Header{"Authorization": {"Bearer " + readA.placeholder}}
			r.answerWith(conditionalAnswer(http.StatusOK, http.Header{row.response: {row.value}}, "queued"))
			conditionalGet(t, r, client, path, headers)

			headers.Set(cipheraddr.GitHubRelayValidatorHeader, "true")
			headers.Set(row.request, row.value)
			answer, body := conditionalGet(t, r, client, path, headers)
			if len(r.requests()) != 1 || answer.StatusCode != http.StatusNotModified || body != "" ||
				answer.Header.Get(cipheraddr.GitHubActionsCacheHeader) == "" {
				t.Fatalf("matching condition returned status %d, body %q after %d upstream calls", answer.StatusCode, body, len(r.requests()))
			}
		})
	}
}

// actionsExpiryClock reaches the freshness deadline during lock acquisition.
type actionsExpiryClock struct {
	clockpkg.Clock
	cache  *githubConditionalCache
	expiry time.Time
}

func (c actionsExpiryClock) Now() time.Time {
	if c.cache.mu.TryLock() {
		c.cache.mu.Unlock()
		return c.expiry.Add(-time.Second)
	}
	return c.expiry
}

func TestGitHubActionsCopyExpiresWhileWaitingForLookup(t *testing.T) {
	held := clocktest.Held()
	result := &boundResult{}
	calls := 0
	upstream := conditionalRoundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		result.upstreamStatus = http.StatusOK
		body := "queued"
		if calls > 1 {
			body = "completed"
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})
	transport := &githubActionsTransport{
		base:  &githubConditionalTransport{base: upstream, cache: &githubConditionalCache{}, clock: held, result: result},
		cache: &githubConditionalCache{ttl: time.Minute, maxBytes: githubActionsCacheBytes},
		clock: held, result: result,
	}
	read := func() string {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets/actions/runs/123", nil)
		request.Header.Set("Authorization", "Bearer fixture")
		answer, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		defer answer.Body.Close()
		body, err := io.ReadAll(answer.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if first, repeat := read(), read(); first != "queued" || repeat != first || calls != 1 {
		t.Fatalf("the fixture did not reuse a fresh copy: %q, %q after %d upstream calls", first, repeat, calls)
	}

	transport.clock = actionsExpiryClock{Clock: held, cache: transport.cache, expiry: held.Now().Add(time.Minute)}
	if body := read(); body != "completed" || calls != 2 {
		t.Fatalf("expired copy returned %q after %d upstream calls", body, calls)
	}
}

func TestGitHubActionsCacheKeepsTheNewerResponse(t *testing.T) {
	clock := clocktest.Held()
	cache := &githubConditionalCache{ttl: time.Minute, maxBytes: githubActionsCacheBytes}
	key := githubHash("fixture")
	result := &boundResult{}
	capture := func(value string) *http.Response {
		response := &http.Response{
			StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(value)),
			ContentLength: int64(len(value)),
		}
		readAt := clock.Now()
		cache.capture(response, key, nil, nil, clock, result, githubFreshCopy{readAt: readAt, until: readAt.Add(time.Minute)}, false)
		return response
	}
	finish := func(response *http.Response) {
		t.Helper()
		defer response.Body.Close()
		if _, err := io.ReadAll(response.Body); err != nil {
			t.Fatal(err)
		}
	}
	older := capture("queued")
	clock.Set(clock.Now().Add(time.Second))
	finish(capture("completed"))
	finish(older)

	entry, _ := cache.get(key, nil, clock)
	if entry == nil {
		t.Fatal("the newer response was not retained")
	}
	defer cache.release(entry)
	if got := string(entry.body); got != "completed" {
		t.Fatalf("slower response overwrote the newer one: got %q", got)
	}
}

func TestGitHubActionsCacheInvalidatesOnlyTheRefreshedKey(t *testing.T) {
	clock := clocktest.Held()
	cache := &githubConditionalCache{ttl: time.Minute, maxBytes: githubActionsCacheBytes}
	refreshKey, otherKey := githubHash("refresh"), githubHash("other")
	capture := func(key githubDigest) *http.Response {
		t.Helper()
		response := &http.Response{
			StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("queued")), ContentLength: 6,
		}
		readAt := clock.Now()
		invalidation := cache.startFreshRead(key)
		if invalidation == 0 || !cache.capture(response, key, nil, nil, clock, &boundResult{}, githubFreshCopy{
			readAt: readAt, until: readAt.Add(time.Minute), invalidation: invalidation,
		}, false) {
			t.Fatal("the fixture could not begin a cache capture")
		}
		return response
	}
	other := capture(otherKey)
	cache.invalidateFresh(refreshKey)
	older := capture(refreshKey)
	cache.invalidateFresh(refreshKey)
	for _, answer := range []*http.Response{older, other} {
		if _, err := io.ReadAll(answer.Body); err != nil {
			t.Fatal(err)
		}
		_ = answer.Body.Close()
	}
	if entry, _ := cache.get(refreshKey, nil, clock); entry != nil {
		cache.release(entry)
		t.Error("an older poll was cached after the refresh")
	}
	if entry, _ := cache.get(otherKey, nil, clock); entry != nil {
		cache.release(entry)
	} else {
		t.Error("the unrelated poll was discarded")
	}
}

func TestGitHubActionsCacheRefreshesAfterRepositoryLookup(t *testing.T) {
	clock := clocktest.Held()
	r := newRoutedRigWith(t, newFakeGrants(), Options{Clock: clock, GitHubActionsCache: true}, routedStand(), appGrant(routedApp, "acme"))
	const path = "/repositories/101/actions/runs/123"
	held := r.holder(routedApp, "acme")
	for _, step := range []struct {
		advance      time.Duration
		upstreamBody string
		wantBody     string
		wantRequests int
		wantCacheHit bool
	}{
		{upstreamBody: "waiting", wantBody: "waiting", wantRequests: 2},
		{advance: githubOwnerReaderLife - 30*time.Second, upstreamBody: "queued", wantBody: "queued", wantRequests: 3},
		{advance: 30 * time.Second, upstreamBody: "completed", wantBody: "completed", wantRequests: 5},
		{upstreamBody: "unserved", wantBody: "completed", wantRequests: 5, wantCacheHit: true},
	} {
		clock.Set(clock.Now().Add(step.advance))
		r.answerWith(func(w http.ResponseWriter, req *http.Request, seen proxyrulestest.Request) bool {
			if req.URL.Path == path {
				_, _ = io.WriteString(w, step.upstreamBody)
				return true
			}
			return r.stand.Answer(w, req, seen)
		})
		answer, body := r.call(http.MethodGet, path, "", held)
		if answer.StatusCode != http.StatusOK || body != step.wantBody || len(r.requests()) != step.wantRequests ||
			(answer.Header.Get("Cipher-Proxy-GitHub-Cache") != "") != step.wantCacheHit {
			t.Fatalf("after advancing %s got %d %q after %d requests, headers %v, want %q after %d", step.advance,
				answer.StatusCode, body, len(r.requests()), answer.Header, step.wantBody, step.wantRequests)
		}
	}
}

func TestGitHubActionsCacheDiscardsResponsesWithLateTrailers(t *testing.T) {
	r, _ := newRepeatRig(t, Options{GitHubActionsCache: true})
	readA.hold(r, repeatToken, repeatInstallation)
	cli := r.client(readA.placeholder)
	headers := http.Header{"Authorization": {"Bearer " + readA.placeholder}}
	const path = "/repos/acme/widgets/actions/runs/123"
	r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
		_, _ = io.WriteString(w, "queued")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		w.Header().Set(http.TrailerPrefix+"X-Run-Trailer", "present")
		return true
	})
	first, _ := conditionalGet(t, r, cli, path, headers)
	if first.Trailer.Get("X-Run-Trailer") != "present" {
		t.Fatalf("control did not deliver the trailer: %v", first.Trailer)
	}
	r.answerWith(conditionalAnswer(http.StatusOK, nil, "completed"))
	_, body := conditionalGet(t, r, cli, path, headers)
	if body != "completed" || len(r.requests()) != 2 {
		t.Fatalf("trailer-bearing response was replayed: %q after %d upstream requests", body, len(r.requests()))
	}
}
