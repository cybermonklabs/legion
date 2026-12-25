package githubrate

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGitHubQuotaConcurrentResetWindows(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	q := NewQuotaObserver(slog.New(slog.NewJSONHandler(io.Discard, nil)), func() time.Time { return now })
	first, second := now.Add(10*time.Minute), now.Add(11*time.Minute)
	answer := func(installation, path string, status, used int, reset time.Time) {
		t.Helper()
		h := make(http.Header)
		h.Set("X-RateLimit-Resource", "core")
		h.Set("X-RateLimit-Limit", "100")
		h.Set("X-RateLimit-Used", strconv.Itoa(used))
		h.Set("X-RateLimit-Remaining", strconv.Itoa(100-used))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		q.ObserveResponse(installation, path, &http.Response{StatusCode: status, Header: h, Body: http.NoBody})
	}
	answer("101", "/repos/fixture/rate_limit", http.StatusOK, 82, first)
	answer("101", "/repos/fixture/rate_limit", http.StatusOK, 70, second)
	answer("202", "/repos/fixture/rate_limit", http.StatusOK, 3, first)
	answer("101", "/rate_limit", http.StatusOK, 100, first)
	answer("101", "/repos/fixture/rate_limit", http.StatusNotModified, 100, first)
	answer("", "/repos/fixture/rate_limit", http.StatusForbidden, 100, first)

	snapshot := q.Snapshot()
	type windowKey struct {
		installation string
		reset        time.Time
	}
	got := make(map[windowKey]int)
	for _, row := range snapshot.Windows {
		got[windowKey{row.Installation, row.Reset}] = row.Used
	}
	if len(snapshot.Windows) != 3 {
		t.Errorf("got %d windows, want three: %+v", len(snapshot.Windows), snapshot.Windows)
	}
	for _, row := range []struct {
		installation string
		reset        time.Time
		used         int
	}{
		{"101", first.UTC(), 82}, {"101", second.UTC(), 70}, {"202", first.UTC(), 3},
	} {
		key := windowKey{row.installation, row.reset}
		if got[key] != row.used {
			t.Errorf("installation %s, reset %v: used = %d, want %d", row.installation, row.reset, got[key], row.used)
		}
	}
	if len(snapshot.Refusals) != 1 || snapshot.Refusals[0].Installation != "" || snapshot.Refusals[0].Class != "primary" {
		t.Errorf("refusals = %+v, want one actual primary with no invented installation", snapshot.Refusals)
	}
}

func TestHTTPQuotaRequiresAnAffirmativeGitHubRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, retryAfter string
		kind                   LimitKind
		inspected              bool
	}{
		{"permission that quotes a name", `{"message":"Resource not accessible by integration for 'rate limit docs'."}`, "", NoLimit, true},
		{"incidental secondary wording", `{"message":"Resource not accessible by integration for 'secondary rate limit'."}`, "", NoLimit, true},
		{"documentation is not a message", `{"message":"Resource not accessible by integration","documentation_url":"https://example.test/secondary rate limit"}`, "", NoLimit, true},
		{"primary wording without a header", `{"message":"API rate limit exceeded for installation ID 101."}`, "", SecondaryLimit, true},
		{"provider secondary wording", `{"message":"You have exceeded a secondary rate limit."}`, "", SecondaryLimit, true},
		{"duplicate messages", `{"message":"You have exceeded a secondary rate limit.","message":"Resource not accessible by integration"}`, "", NoLimit, false},
		{"malformed reply keeps retry header", `{"message":"You have exceeded a secondary rate limit."`, "30", SecondaryLimit, false},
		{"non-numeric retry header is not proof", `{"message":"Resource not accessible by integration."}`, "no retry", NoLimit, true},
		{"negative retry header is not proof", `{"message":"Resource not accessible by integration."}`, "-30", NoLimit, true},
		{"HTTP-date retry header survives invalid body", `{"message":`, "Wed, 21 Oct 2015 07:28:00 GMT", SecondaryLimit, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"X-Ratelimit-Remaining": {"20"}},
				Body:       io.NopCloser(strings.NewReader(row.body)),
			}
			if row.retryAfter != "" {
				response.Header.Set("Retry-After", row.retryAfter)
			}
			count := 0
			ObserveHTTPQuotaResponse("101", "/repos/acme/widgets", response, time.Now(), func(answer QuotaResponse, inspected bool) {
				count++
				if answer.Kind != row.kind || inspected != row.inspected {
					t.Errorf("receipt = (%v, inspected=%t), want (%v, inspected=%t)", answer.Kind, inspected, row.kind, row.inspected)
				}
			})
			body, err := io.ReadAll(response.Body)
			if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(body) != row.body {
				t.Fatalf("body changed: got %q, read error %v, close error %v", body, err, closeErr)
			}
			if count != 1 {
				t.Fatalf("observed %d replies, want one", count)
			}
		})
	}
}

func TestCountedQuotaDoesNotPublishLegacyPacingAsARefusal(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const body = `{"message":"Resource not accessible by integration for 'rate limit docs'."}`
	url := refusingServer(t, http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"20"}}, body)
	counter := NewCounterWithClock(func() time.Time { return now })
	quota := counter.EnableQuotaObservation()
	counter.Register("fixture", "101")
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/repos/acme/widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture")
	response, err := counter.Transport(url, nil).RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(response.Body)
	if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(got) != body {
		t.Fatalf("body changed: got %q, read error %v, close error %v", got, err, closeErr)
	}
	if until := counter.SecondaryUntil("101"); !until.Equal(now.Add(time.Minute)) {
		t.Errorf("legacy hold = %s, want %s", until, now.Add(time.Minute))
	}
	if got := quota.Snapshot().Refusals; len(got) != 0 {
		t.Errorf("permission reply appeared as a quota refusal: %v", got)
	}
}

// Every answer the counter observes names its source, refused or not, so a reader can serve the
// source's refusal count at 0 before its first refusal; a query's answer that names no resource is
// GraphQL's.
func TestAnAnsweredCallNamesItsSourceWithNoRefusal(t *testing.T) {
	t.Parallel()
	url := refusingServer(t, http.StatusOK, http.Header{}, `{"data":{"viewer":{"login":"fixture"}}}`)
	counter := NewCounter()
	quota := counter.EnableQuotaObservation()
	counter.Register("fixture", "101")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := "/repos/acme/widgets"
		if method == http.MethodPost {
			path = "/graphql"
		}
		request, err := http.NewRequestWithContext(t.Context(), method, url+path, strings.NewReader(`{"query":"{viewer{login}}"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer fixture")
		response, err := counter.Transport(url, nil).RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}
	snapshot := quota.Snapshot()
	slices.SortFunc(snapshot.Sources, func(a, b QuotaSource) int { return strings.Compare(a.Resource, b.Resource) })
	if want := []QuotaSource{{"101", GraphQL}, {"101", "unknown"}}; !reflect.DeepEqual(snapshot.Sources, want) || len(snapshot.Refusals) != 0 {
		t.Errorf("sources = %+v and refusals = %+v, want %+v and none", snapshot.Sources, snapshot.Refusals, want)
	}
}

// A call signed with the App's JSON Web Token has no installation, so its refusal is observed
// under the App's key (AppKey), and each refusal adds to the count of its source and class.
func TestAnAppJWTRefusalIsObservedUnderTheApp(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_900_000_000, 0)
	const body = `{"message":"API rate limit exceeded for app ID 4242."}`
	url := refusingServer(t, http.StatusForbidden, http.Header{
		"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Used": {"5000"},
		"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)},
	}, body)
	counter := NewCounterWithClock(func() time.Time { return now })
	quota := counter.EnableQuotaObservation()
	counter.RegisterApp("app-jwt")
	for range 2 {
		request, err := http.NewRequestWithContext(WithApp(t.Context(), "4242"), http.MethodGet, url+"/app/installations", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer app-jwt")
		response, err := counter.Transport(url, nil).RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(response.Body)
		if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(got) != body {
			t.Fatalf("body changed: got %q, read error %v, close error %v", got, err, closeErr)
		}
	}
	want := []QuotaRefusal{{QuotaSource: QuotaSource{"app-4242", Core}, Class: "primary", At: now, Count: 2}}
	snapshot := quota.Snapshot()
	if !reflect.DeepEqual(snapshot.Refusals, want) {
		t.Errorf("refusals = %+v, want %+v", snapshot.Refusals, want)
	}
	if len(snapshot.Windows) != 0 {
		t.Errorf("windows = %+v, want none: the App's key names no installation's budget", snapshot.Windows)
	}
}

// An answer GitHub gave to a call Cipher made with the App's JSON Web Token, which the caller
// relays (ObserveAppAnswer), is observed under the App's key as the counter's own call is.
func TestAnAppAnswerRelayedByAnotherProcessIsObservedUnderTheApp(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_900_000_000, 0)
	header := http.Header{"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Remaining": {"4000"}, "X-Ratelimit-Used": {"1000"},
		"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)}}
	body := []byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
	var none *Counter
	none.ObserveAppAnswer("4242", "/app/installations", http.StatusForbidden, header, body)
	NewCounter().ObserveAppAnswer("4242", "/app/installations", http.StatusForbidden, header, body)
	counter := NewCounterWithClock(func() time.Time { return now })
	quota := counter.EnableQuotaObservation()
	counter.ObserveAppAnswer("4242", "/app/installations", http.StatusOK, header, []byte(`[]`))
	if sources := quota.Snapshot().Sources; !reflect.DeepEqual(sources, []QuotaSource{{"app-4242", Core}}) {
		t.Errorf("sources after the App's 200 = %+v, want the App's core budget, so its refusal count is served at 0", sources)
	}
	counter.ObserveAppAnswer("4242", "/app/installations", http.StatusForbidden, header, []byte(`{"message":"Resource not accessible by integration"}`))
	counter.ObserveAppAnswer("4242", "/app/installations", http.StatusForbidden, header, body)
	want := []QuotaRefusal{{QuotaSource: QuotaSource{"app-4242", Core}, Class: "secondary", At: now, Count: 1}}
	snapshot := quota.Snapshot()
	if !reflect.DeepEqual(snapshot.Refusals, want) {
		t.Errorf("refusals = %+v, want %+v", snapshot.Refusals, want)
	}
	if len(snapshot.Windows) != 0 {
		t.Errorf("windows = %+v, want none: the App's key names no installation's budget", snapshot.Windows)
	}
}

// A process that keeps no observer, such as the secrets broker, writes for each answer GitHub
// refused (LogRefusal) the lines the observer writes for it, and nothing for any other answer; an
// answer whose body it did not read whole is read from its headers alone.
func TestALoggedRefusalIsWrittenAsTheObserverWritesIt(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_900_000_000, 0)
	untimed := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && len(groups) == 0 {
			return slog.Attr{}
		}
		return a
	}}
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	const primary = `{"message":"API rate limit exceeded for installation ID 7."}`
	spent := http.Header{"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Remaining": {"0"}}
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		body   string
		cut    bool
		lines  []string
	}{
		{"a secondary 403", http.StatusForbidden, http.Header{"X-Ratelimit-Resource": {"core"}, "X-Github-Request-Id": {"F00D:1:2:3"}},
			secondary, false, []string{QuotaRefusalMsg}},
		{"a secondary 403 whose body was cut off", http.StatusForbidden, http.Header{"X-Ratelimit-Resource": {"core"}}, secondary, true,
			[]string{QuotaInspectionGapMsg}},
		{"a primary 403", http.StatusForbidden, spent, primary, false, []string{QuotaRefusalMsg}},
		{"a primary 403 whose body was cut off", http.StatusForbidden, spent, primary, true, []string{QuotaRefusalMsg, QuotaInspectionGapMsg}},
		{"a primary 429 whose body is no JSON", http.StatusTooManyRequests, http.Header{"X-Ratelimit-Remaining": {"0"}}, "not json", false,
			[]string{QuotaRefusalMsg, QuotaInspectionGapMsg}},
		{"a permission's 403", http.StatusForbidden, nil, `{"message":"Resource not accessible by integration"}`, false, nil},
		{"a 200", http.StatusOK, http.Header{"X-Ratelimit-Resource": {"core"}}, `[]`, false, nil},
	} {
		var logged, observed bytes.Buffer
		LogRefusal(slog.New(slog.NewJSONHandler(&logged, untimed)), AppKey("7"), "/app/installations", row.status, row.header, []byte(row.body), !row.cut, now)
		NewQuotaObserver(slog.New(slog.NewJSONHandler(&observed, untimed)), func() time.Time { return now }).
			ObserveResponse(AppKey("7"), "/app/installations", &http.Response{StatusCode: row.status, Header: row.header, Body: snapshotBody([]byte(row.body), !row.cut)})
		var messages []string
		for line := range strings.Lines(logged.String()) {
			var written struct {
				Msg          string `json:"msg"`
				Installation string `json:"installation"`
			}
			if err := json.Unmarshal([]byte(line), &written); err != nil || written.Installation != "app-7" {
				t.Errorf("%s: LogRefusal wrote %q (%v), want a JSON line naming installation app-7", row.name, line, err)
			}
			messages = append(messages, written.Msg)
		}
		if !slices.Equal(messages, row.lines) || logged.String() != observed.String() {
			t.Errorf("%s: LogRefusal wrote\n%s\nwant the lines %v, as the observer writes them:\n%s", row.name, logged.String(), row.lines, observed.String())
		}
	}
}

func TestClassifyAnswerReadsARefusalAsTheQuotaObserverDoes(t *testing.T) {
	t.Parallel()
	const rateLimited = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	_, _ = writer.Write([]byte(rateLimited))
	_ = writer.Close()
	for _, row := range []struct {
		name              string
		status            int
		header            http.Header
		body              string
		complete, graphQL bool
		want              LimitKind
	}{
		{"a 403 with no request remaining", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, `{"message":"API rate limit exceeded for installation ID 7."}`, true, false, PrimaryLimit},
		{"a 403 naming the secondary limit", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"4000"}}, secondary, true, false, SecondaryLimit},
		{"a 403 that quotes a name", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"4000"}}, `{"message":"Resource not accessible by integration for 'secondary rate limit'."}`, true, false, NoLimit},
		{"a 403 whose wording was not read whole", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"4000"}}, secondary[:20], false, false, NoLimit},
		{"a 429 with no header", http.StatusTooManyRequests, http.Header{}, `{"message":"slow down"}`, true, false, SecondaryLimit},
		{"a query's 200 GitHub answers RATE_LIMITED with no exhausted header", http.StatusOK, http.Header{}, rateLimited, true, true, PrimaryLimit},
		{"a query's gzipped 200 RATE_LIMITED", http.StatusOK, http.Header{"Content-Encoding": {"gzip"}}, zipped.String(), true, true, PrimaryLimit},
		{"a query's 200 not read whole", http.StatusOK, http.Header{}, rateLimited[:30], false, true, NoLimit},
		{"a query's 200 that spends the last point", http.StatusOK, http.Header{"X-Ratelimit-Remaining": {"0"}}, `{"data":{"viewer":{"login":"RATE_LIMITED"}}}`, true, true, NoLimit},
		{"a REST 200 holding the word", http.StatusOK, http.Header{}, rateLimited, true, false, NoLimit},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ClassifyAnswer(row.status, row.header, []byte(row.body), row.complete, row.graphQL); got != row.want {
				t.Errorf("ClassifyAnswer = %v, want %v", got, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaBlockedObservationDoesNotBlockRegistration(t *testing.T) {
	t.Parallel()
	now := time.Unix(24680, 0).UTC()
	accounting := make(chan struct{})
	var clockMu sync.Mutex
	var readsUntilAccounting int
	counter := NewCounterWithClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		if readsUntilAccounting > 0 {
			readsUntilAccounting--
			if readsUntilAccounting == 0 {
				close(accounting)
			}
		}
		return now
	})
	quota := counter.EnableQuotaObservation()
	counter.Register("fixture-first", "101")

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.invalid/repos/fixture/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture-first")
	header := make(http.Header)
	header.Set("X-RateLimit-Resource", "core")
	header.Set("X-RateLimit-Limit", "100")
	header.Set("X-RateLimit-Used", "25")
	header.Set("X-RateLimit-Remaining", "75")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(time.Minute).Unix(), 10))
	transport := counter.CountingTransport("", nativeTransport(func(*http.Request) (*http.Response, error) {
		clockMu.Lock()
		readsUntilAccounting = 2
		clockMu.Unlock()
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody}, nil
	}))

	replied := make(chan error, 1)
	func() {
		quota.mu.Lock()
		defer quota.mu.Unlock()
		go func() {
			_, err := transport.RoundTrip(request)
			replied <- err
		}()
		testwait.Receive(t, "response reaching the accounting clock", accounting)
		registered := make(chan struct{})
		go func() {
			counter.Register("fixture-second", "202")
			close(registered)
		}()
		testwait.Receive(t, "registering another token while quota observation is blocked", registered)
		select {
		case err := <-replied:
			t.Fatalf("response returned before the quota lock was released: %v", err)
		default:
		}
	}()
	if err := testwait.Receive(t, "response after releasing the quota lock", replied); err != nil {
		t.Fatal(err)
	}
	windows := quota.Snapshot().Windows
	if len(windows) != 1 || windows[0].Installation != "101" || windows[0].Used != 25 {
		t.Fatalf("window after releasing the quota lock = %+v, want installation 101 with 25 used", windows)
	}
}
