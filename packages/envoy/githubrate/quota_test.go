package githubrate

import (
	"bytes"
	"cmp"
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

// TestTheOldRelaysObserverReadsByTheRefusalRule: ObserveHTTPQuotaResponse and
// ObserveGraphQLQuotaResponse, to which the old Legion daemon's gh relay hands each of GitHub's
// answers, read each by the refusal rule, as ReadAnswer reads the same answer: Kind is the rule's
// class, NonRate the rule's kind of a refusal of no rate, and inspected whether the body the rule
// needed was read whole. So "API rate limit exceeded" with no rate header is primary, not
// secondary; a documented non-rate 403 (a permission, SAML enforcement, an IP allow list, a
// suspended installation) is no rate refusal and names its kind, whatever its headers name, unless
// its body carries rate evidence, which wins (POLL 64d65476); a 401 is no rate refusal and names
// unauthorized; a 422 is a refusal only on rate evidence; a body the rule cannot read whole is the
// rule's gap, unclassified where the headers name no limit; and a query's 200 is read by its errors
// and its headers. The relay writes a rate refusal from Kind alone, so a non-rate row's Kind is
// NoLimit. The controls: a secondary 403 with Retry-After is secondary, a query's 200 typed
// RATE_LIMITED is primary, a 422 of a validation failure is none, and a query's 200 cut off is a
// gap, under both readers. Each answer is observed once, and its body passes on unchanged.
//
// The named revert: githubrate-old-relay-reads-by-its-own-classifier.
func TestTheOldRelaysObserverReadsByTheRefusalRule(t *testing.T) {
	t.Parallel()
	const (
		installationsLimit = `{"message":"API rate limit exceeded for installation ID 101."}`
		secondaryLimit     = `{"message":"You have exceeded a secondary rate limit."}`
		badCredentials     = `{"message":"Bad credentials"}`
	)
	headerless := http.Header{}
	remaining := http.Header{"X-Ratelimit-Remaining": {"20"}}
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}}
	retryAfter := func(value string) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {"20"}, "Retry-After": {value}}
	}
	padded := `{"message":"You have exceeded a secondary rate limit.","documentation_url":"` + strings.Repeat("a", limitPeek) + `"}`
	for _, row := range []struct {
		name      string
		graphQL   bool
		status    int
		header    http.Header
		body      string
		kind      LimitKind
		nonRate   string
		inspected bool
	}{
		{"a permission's 403 that quotes a name", false, http.StatusForbidden, remaining,
			`{"message":"Resource not accessible by integration for 'rate limit docs'."}`, NoLimit, NonRatePermission, true},
		{"a permission's 403 with incidental secondary wording", false, http.StatusForbidden, remaining,
			`{"message":"Resource not accessible by integration for 'secondary rate limit'."}`, NoLimit, NonRatePermission, true},
		{"a permission's 403 whose documentation names a limit", false, http.StatusForbidden, remaining,
			`{"message":"Resource not accessible by integration","documentation_url":"https://example.test/secondary rate limit"}`, NoLimit, NonRatePermission, true},
		{"a 403 naming the installation's limit beside requests remaining", false, http.StatusForbidden, remaining, installationsLimit, PrimaryLimit, "", true},
		{"a headerless 403 naming the installation's limit", false, http.StatusForbidden, headerless, installationsLimit, PrimaryLimit, "", true},
		{"a 403 naming the secondary limit", false, http.StatusForbidden, remaining, secondaryLimit, SecondaryLimit, "", true},
		{"a 403 of a body with its message twice", false, http.StatusForbidden, remaining,
			`{"message":"You have exceeded a secondary rate limit.","message":"Resource not accessible by integration"}`, UnclassifiedLimit, "", false},
		{"a 403 of a body cut off, with Retry-After 30", false, http.StatusForbidden, retryAfter("30"), secondaryLimit[:40], SecondaryLimit, "", false},
		{"a permission's 403 whose Retry-After is no number", false, http.StatusForbidden, retryAfter("no retry"),
			`{"message":"Resource not accessible by integration."}`, NoLimit, NonRatePermission, true},
		{"a permission's 403 whose Retry-After is negative", false, http.StatusForbidden, retryAfter("-30"),
			`{"message":"Resource not accessible by integration."}`, NoLimit, NonRatePermission, true},
		{"a 403 of a body that is no JSON, with an HTTP-date Retry-After", false, http.StatusForbidden, retryAfter("Wed, 21 Oct 2015 07:28:00 GMT"),
			`{"message":`, SecondaryLimit, "", false},
		{"a SAML enforcement 403", false, http.StatusForbidden, remaining,
			`{"message":"Resource protected by organization SAML enforcement. You must grant your Personal Access Token access to this organization."}`, NoLimit, NonRateSAMLEnforcement, true},
		{"an IP allow list 403", false, http.StatusForbidden, remaining,
			`{"message":"Although you appear to have the correct authorization credentials, the acme organization has an IP allow list enabled, and your IP address is not permitted to access this resource."}`,
			NoLimit, NonRateIPAllowList, true},
		{"a suspended installation's 403", false, http.StatusForbidden, remaining, `{"message":"This installation has been suspended"}`, NoLimit, NonRateSuspendedInstallation, true},
		// POLL 64d65476: the limit its errors name wins over its top-level permission message.
		{"a permission's 403 whose errors name the secondary limit, with Retry-After 60", false, http.StatusForbidden, retryAfter("60"),
			`{"message":"Resource not accessible by integration","errors":[{"message":"You have exceeded a secondary rate limit."}]}`, SecondaryLimit, "", true},
		{"a 401 with no request remaining", false, http.StatusUnauthorized, spent, badCredentials, NoLimit, NonRateUnauthorized, true},
		{"a 422 of a validation failure with Retry-After 60", false, http.StatusUnprocessableEntity, retryAfter("60"), ruleValidation, SecondaryLimit, "", true},
		{"a 422 of a validation failure with no request remaining", false, http.StatusUnprocessableEntity, spent, ruleValidation, PrimaryLimit, "", true},
		{"a 422 of a validation failure", false, http.StatusUnprocessableEntity, remaining, ruleValidation, NoLimit, "", true},
		{"a headerless 403 whose body passes the inspection limit", false, http.StatusForbidden, headerless, padded, UnclassifiedLimit, "", false},
		{"a headerless 403 of a body in an encoding the rule does not read", false, http.StatusForbidden, http.Header{"Content-Encoding": {"br"}},
			secondaryLimit, UnclassifiedLimit, "", false},
		{"a secondary 403 with Retry-After 120", false, http.StatusForbidden, retryAfter("120"), secondaryLimit, SecondaryLimit, "", true},
		{"a 404", false, http.StatusNotFound, remaining, `{"message":"Not Found"}`, NoLimit, "", true},
		{"a query's 200 typed RATE_LIMITED", true, http.StatusOK, headerless, ruleTyped, PrimaryLimit, "", true},
		{"a query's 200 typed RATE_LIMITED, with Retry-After 60", true, http.StatusOK, retryAfter("60"), ruleTyped, SecondaryLimit, "", true},
		{"a query's 200 typed RATE_LIMITED naming no limit", true, http.StatusOK, headerless, `{"errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`, UnclassifiedLimit, "", true},
		{"a query's 200 whose errors are a permission's FORBIDDEN and a RATE_LIMITED", true, http.StatusOK, headerless,
			`{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"},{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`,
			PrimaryLimit, "", true},
		{"a query's 200 cut off", true, http.StatusOK, headerless, ruleTyped[:40], NoLimit, "", false},
		{"a query's headerless 403 naming the installation's limit", true, http.StatusForbidden, headerless, installationsLimit, PrimaryLimit, "", true},
		{"a query's 403 of a permission's message", true, http.StatusForbidden, remaining, rulePermission, NoLimit, NonRatePermission, true},
		{"a query's 401", true, http.StatusUnauthorized, headerless, badCredentials, NoLimit, NonRateUnauthorized, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			response := &http.Response{StatusCode: row.status, Header: row.header.Clone(), Body: io.NopCloser(strings.NewReader(row.body))}
			var observed []QuotaResponse
			var whole []bool
			observe := func(answer QuotaResponse, inspected bool) {
				observed, whole = append(observed, answer), append(whole, inspected)
			}
			if row.graphQL {
				ObserveGraphQLQuotaResponse("101", response, time.Now(), observe)
			} else {
				ObserveHTTPQuotaResponse("101", "/repos/acme/widgets", response, time.Now(), observe)
			}
			body, err := io.ReadAll(response.Body)
			if closeErr := response.Body.Close(); err != nil || closeErr != nil || string(body) != row.body {
				t.Fatalf("the body the relay passes on = %q, read error %v, close error %v; want it unchanged", body, err, closeErr)
			}
			if len(observed) != 1 {
				t.Fatalf("the relay's observer observed the answer %d times; want once", len(observed))
			}
			got := observed[0]
			if got.Kind != row.kind || got.NonRate != row.nonRate || whole[0] != row.inspected {
				t.Errorf("the relay's observer read class %q, NonRate %q, inspected %t; want class %q, NonRate %q, inspected %t",
					got.Kind.RefusalClass(), got.NonRate, whole[0], row.kind.RefusalClass(), row.nonRate, row.inspected)
			}
			passed, reading := ReadAnswer(row.status, row.header.Clone(), io.NopCloser(strings.NewReader(row.body)), row.graphQL)
			_, _ = io.Copy(io.Discard, passed)
			_ = passed.Close()
			if class, gap := reading.Class(); got.Kind.RefusalClass() != class || got.NonRate != reading.NonRate() || whole[0] == gap {
				t.Errorf("the relay's observer read class %q, NonRate %q, inspected %t; ReadAnswer reads the same answer as class %q, NonRate %q, gap %t",
					got.Kind.RefusalClass(), got.NonRate, whole[0], class, reading.NonRate(), gap)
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
	if want := []QuotaSource{{Installation: "101", Resource: GraphQL}, {Installation: "101", Resource: "unknown"}}; !reflect.DeepEqual(snapshot.Sources, want) || len(snapshot.Refusals) != 0 {
		t.Errorf("sources = %+v and refusals = %+v, want %+v and none", snapshot.Sources, snapshot.Refusals, want)
	}
}

// A call signed with the App's JSON Web Token has no installation, so its refusal is observed
// under the App's key (AppKey) and the App, and each refusal adds to the count of its source and
// class.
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
	want := []QuotaRefusal{{QuotaSource: QuotaSource{Installation: "app-4242", Resource: Core, App: "4242"}, Class: "primary", At: now, Count: 2}}
	snapshot := quota.Snapshot()
	if !reflect.DeepEqual(snapshot.Refusals, want) {
		t.Errorf("refusals = %+v, want %+v", snapshot.Refusals, want)
	}
	if len(snapshot.Windows) != 0 {
		t.Errorf("windows = %+v, want none: the App's key names no installation's budget", snapshot.Windows)
	}
}

// A process that keeps no observer, such as the secrets broker, writes for each answer GitHub
// answered 403 or 429 (LogRefusal) the lines the observer writes for it by the refusal rule, with
// the App where it names one, and nothing for any other answer; an answer whose body it did not
// read whole, or read and could not decode as GitHub's error, is classed by its headers alone and
// named a gap. A permission's 403 is no rate refusal and writes its own line
// (TestANonRateRefusalWritesARecordOfItsKind).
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
	padded := `{"message":"You have exceeded a secondary rate limit.","documentation_url":"` + strings.Repeat("a", limitPeek) + `"}`
	spent := http.Header{"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Remaining": {"0"}}
	for _, row := range []struct {
		name         string
		installation string
		status       int
		header       http.Header
		body         string
		cut          bool
		class        string
		lines        []string
	}{
		{"a secondary 403", AppKey("7"), http.StatusForbidden, http.Header{"X-Ratelimit-Resource": {"core"}, "X-Github-Request-Id": {"F00D:1:2:3"}},
			secondary, false, "secondary", []string{QuotaRefusalMsg}},
		{"a secondary 403 whose body was cut off", AppKey("7"), http.StatusForbidden, http.Header{"X-Ratelimit-Resource": {"core"}}, secondary, true,
			"unclassified", []string{QuotaRefusalMsg, QuotaInspectionGapMsg}},
		{"a secondary 403 with Retry-After past the inspection limit", AppKey("7"), http.StatusForbidden, http.Header{"Retry-After": {"60"}}, padded, false,
			"secondary", []string{QuotaRefusalMsg, QuotaInspectionGapMsg}},
		{"a primary 403", "101", http.StatusForbidden, spent, primary, false, "primary", []string{QuotaRefusalMsg}},
		{"a headerless primary 403 of a credential the process cannot name", "", http.StatusForbidden, http.Header{}, primary, false, "primary", []string{QuotaRefusalMsg}},
		{"a primary 403 whose body was cut off", AppKey("7"), http.StatusForbidden, spent, primary, true, "primary", []string{QuotaRefusalMsg, QuotaInspectionGapMsg}},
		{"a primary 429 whose body is no JSON", AppKey("7"), http.StatusTooManyRequests, http.Header{"X-Ratelimit-Remaining": {"0"}}, "not json", false,
			"primary", []string{QuotaRefusalMsg, QuotaInspectionGapMsg}},
		{"a permission's 403 with no request remaining", AppKey("7"), http.StatusForbidden, spent, `{"message":"Resource not accessible by integration"}`, false, "", []string{"github_quota_non_rate_refusal"}},
		{"a 200", AppKey("7"), http.StatusOK, http.Header{"X-Ratelimit-Resource": {"core"}}, `[]`, false, "", nil},
	} {
		var logged, named, observed bytes.Buffer
		LogRefusal(slog.New(slog.NewJSONHandler(&logged, untimed)), row.installation, "", "/app/installations", row.status, row.header, []byte(row.body), !row.cut, now)
		LogRefusal(slog.New(slog.NewJSONHandler(&named, untimed)), row.installation, "4242", "/app/installations", row.status, row.header, []byte(row.body), !row.cut, now)
		NewQuotaObserver(slog.New(slog.NewJSONHandler(&observed, untimed)), func() time.Time { return now }).
			ObserveResponse(row.installation, "/app/installations", &http.Response{StatusCode: row.status, Header: row.header, Body: snapshotBody([]byte(row.body), !row.cut)})
		wantInstallation := cmp.Or(row.installation, UnknownInstallation)
		var messages []string
		for line := range strings.Lines(named.String()) {
			var written struct {
				Msg          string `json:"msg"`
				Installation string `json:"installation"`
				App          string `json:"app"`
				Class        string `json:"class"`
			}
			if err := json.Unmarshal([]byte(line), &written); err != nil || written.Installation != wantInstallation || written.App != "4242" {
				t.Errorf("%s: LogRefusal wrote %q (%v), want a JSON line naming installation %s and app 4242", row.name, line, err, wantInstallation)
			}
			if written.Msg == QuotaRefusalMsg && written.Class != row.class {
				t.Errorf("%s: the refusal line names class %q, want %q", row.name, written.Class, row.class)
			}
			messages = append(messages, written.Msg)
		}
		var observedLines strings.Builder
		for line := range strings.Lines(observed.String()) {
			if !strings.Contains(line, `"msg":"`+QuotaSeenMsg+`"`) {
				observedLines.WriteString(line)
			}
		}
		if !slices.Equal(messages, row.lines) || logged.String() != observedLines.String() {
			t.Errorf("%s: LogRefusal wrote\n%s\nwant the lines %v, as the observer writes them:\n%s", row.name, logged.String(), row.lines, observedLines.String())
		}
	}
}

// TestANonRateRefusalWritesARecordOfItsKind: an answer GitHub refused for something other than a
// rate limit, a 401 of a credential it does not take or a 403 of one of its non-rate messages,
// writes one github_quota_non_rate_refusal line, from LogRefusal and from the observer alike,
// naming its kind, its status, the credential and its App, the resource, GitHub's request id and
// the moment its headers arrived, so a census of GitHub's refusals by credential shows it. It
// writes no github_quota_refusal and no gap line, and the observer counts no rate refusal for it,
// so no count of rate refusals counts it. A 403 whose top-level message is a non-rate one writes
// that line of that message's kind, and no github_quota_refusal, unless an error names a limit:
// then the limit wins, and it writes github_quota_refusal alone (POLL 64d65476; the named revert:
// githubrate-rule-non-rate-before-limit-words); a 403 whose top-level message names a limit beside
// an error of a non-rate message, and a 403 whose body was cut off, stay rate refusals; a 404 and a
// 200 write nothing. The named revert: githubrate-non-rate-refusal-writes-nothing.
func TestANonRateRefusalWritesARecordOfItsKind(t *testing.T) {
	t.Parallel()
	const nonRate = "github_quota_non_rate_refusal"
	now := time.Unix(1_900_000_000, 0)
	untimed := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && len(groups) == 0 {
			return slog.Attr{}
		}
		return a
	}}
	answered := func(pairs ...string) http.Header {
		header := http.Header{"X-Ratelimit-Resource": {"core"}, "X-Github-Request-Id": {"F00D:1:2:3"}}
		for i := 0; i+1 < len(pairs); i += 2 {
			header.Set(pairs[i], pairs[i+1])
		}
		return header
	}
	const permission = `{"message":"Resource not accessible by integration"}`
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		body   string
		cut    bool
		kind   string
		lines  []string
	}{
		{"a suspended installation's 403 with Retry-After", http.StatusForbidden, answered("Retry-After", "60"),
			`{"message":"This installation has been suspended","documentation_url":"https://docs.github.com/rest"}`, false, "suspended_installation", []string{nonRate}},
		{"an integration's permission 403 with no request remaining", http.StatusForbidden, answered("X-Ratelimit-Remaining", "0"), permission, false, "permission", []string{nonRate}},
		{"a fine-grained token's permission 403", http.StatusForbidden, answered(), `{"message":"Resource not accessible by personal access token"}`, false, "permission", []string{nonRate}},
		{"an admin-rights 403", http.StatusForbidden, answered(), `{"message":"Must have admin rights to Repository."}`, false, "permission", []string{nonRate}},
		{"a SAML enforcement 403", http.StatusForbidden, answered(),
			`{"message":"Resource protected by organization SAML enforcement. You must grant your Personal Access Token access to this organization."}`, false, "saml_enforcement", []string{nonRate}},
		{"an IP allow list 403", http.StatusForbidden, answered(),
			"{\"message\":\"Although you appear to have the correct authorization credentials, the `o` organization has an IP allow list enabled, and your IP address is not permitted to access this resource.\"}",
			false, "ip_allow_list", []string{nonRate}},
		{"a 401 of bad credentials", http.StatusUnauthorized, answered(), `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest"}`, false, "unauthorized", []string{nonRate}},
		{"a 401 whose body was cut off", http.StatusUnauthorized, answered(), `{"message":"Bad cre`, true, "unauthorized", []string{nonRate}},
		{"a permission's 403 whose errors name the installation's limit", http.StatusForbidden, answered(),
			`{"message":"Resource not accessible by integration","errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`, false, "", []string{QuotaRefusalMsg}},
		{"a permission's 403 whose errors name the secondary limit", http.StatusForbidden, answered(),
			`{"message":"Resource not accessible by integration","errors":[{"message":"You have exceeded a secondary rate limit"}]}`, false, "", []string{QuotaRefusalMsg}},
		{"a 403 naming the secondary limit beside an error of a permission's message", http.StatusForbidden, answered(),
			`{"message":"You have exceeded a secondary rate limit","errors":[{"message":"Resource not accessible by integration"}]}`, false, "", []string{QuotaRefusalMsg}},
		{"a permission's 403 whose body was cut off", http.StatusForbidden, answered(), permission[:20], true, "", []string{QuotaRefusalMsg, QuotaInspectionGapMsg}},
		{"a 404", http.StatusNotFound, answered(), `{"message":"Not Found"}`, false, "", nil},
		{"a 200", http.StatusOK, answered(), `[]`, false, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logged, named, observed bytes.Buffer
			LogRefusal(slog.New(slog.NewJSONHandler(&logged, untimed)), "7", "", "/installation/repositories", row.status, row.header, []byte(row.body), !row.cut, now)
			LogRefusal(slog.New(slog.NewJSONHandler(&named, untimed)), "7", "4242", "/installation/repositories", row.status, row.header, []byte(row.body), !row.cut, now)
			observer := NewQuotaObserver(slog.New(slog.NewJSONHandler(&observed, untimed)), func() time.Time { return now })
			observer.ObserveResponse("7", "/installation/repositories", &http.Response{StatusCode: row.status, Header: row.header, Body: snapshotBody([]byte(row.body), !row.cut)})
			var messages []string
			for line := range strings.Lines(named.String()) {
				var written map[string]any
				if err := json.Unmarshal([]byte(line), &written); err != nil {
					t.Fatalf("LogRefusal wrote %q: %v", line, err)
				}
				messages = append(messages, written["msg"].(string))
				if written["msg"] != nonRate {
					continue
				}
				want := map[string]any{
					"level": "WARN", "msg": nonRate, "kind": row.kind, "status": float64(row.status), "resource": "core",
					"installation": "7", "app": "4242", "request_id": "F00D:1:2:3", "observed_timestamp_seconds": float64(now.Unix()),
				}
				if !reflect.DeepEqual(written, want) {
					t.Errorf("LogRefusal wrote the non-rate line\n%v\nwant\n%v", written, want)
				}
			}
			if !slices.Equal(messages, row.lines) {
				t.Errorf("LogRefusal wrote the lines %v, want %v:\n%s", messages, row.lines, named.String())
			}
			var observedLines strings.Builder
			for line := range strings.Lines(observed.String()) {
				if !strings.Contains(line, `"msg":"`+QuotaSeenMsg+`"`) {
					observedLines.WriteString(line)
				}
			}
			if logged.String() != observedLines.String() {
				t.Errorf("LogRefusal wrote\n%s\nwant what the observer writes:\n%s", logged.String(), observedLines.String())
			}
			if refusals := observer.Snapshot().Refusals; row.kind != "" && len(refusals) != 0 {
				t.Errorf("the observer counted the rate refusals %+v for a non-rate refusal, want none", refusals)
			}
		})
	}
}

// TestACountedRateLimitReadsRefusalIsReadByTheRule: Dispatch's counted transport hands each answer
// to GET /rate_limit, the read GitHub does not charge, to the refusal rule as it hands every other
// answer, by the rule's own predicate: a 401 of a credential GitHub no longer takes writes one
// github_quota_non_rate_refusal of kind unauthorized, naming the token's installation and App and
// the moment the answer arrived, and a permission's 403 one of kind permission; neither writes a
// github_quota_refusal, and a 200 writes neither. The named revert:
// githubrate-counting-transport-403-429-only.
func TestACountedRateLimitReadsRefusalIsReadByTheRule(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_900_000_000, 0)
	untimed := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && len(groups) == 0 {
			return slog.Attr{}
		}
		return a
	}}
	for _, row := range []struct {
		name   string
		status int
		body   string
		kind   string
	}{
		{"a 401 of bad credentials", http.StatusUnauthorized, `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest"}`, NonRateUnauthorized},
		{"a permission's 403", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, NonRatePermission},
		{"a 200", http.StatusOK, `{"resources":{}}`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := refusingServer(t, row.status, http.Header{"X-Ratelimit-Resource": {"core"}, "X-Github-Request-Id": {"F00D:1:2:3"}}, row.body)
			counter := NewCounterWithClock(func() time.Time { return now })
			var logged bytes.Buffer
			counter.quota.Store(NewQuotaObserver(slog.New(slog.NewJSONHandler(&logged, untimed)), func() time.Time { return now }))
			counter.RegisterInstallation("ghs_known", "101", "4242")
			client := &http.Client{Transport: counter.Transport(url, nil)}
			call(t, client, url+"/rate_limit", "Bearer ghs_known", "outbox")
			var nonRate []map[string]any
			for line := range strings.Lines(logged.String()) {
				var written map[string]any
				if err := json.Unmarshal([]byte(line), &written); err != nil {
					t.Fatalf("the observer wrote %q: %v", line, err)
				}
				switch written["msg"] {
				case QuotaNonRateRefusalMsg:
					nonRate = append(nonRate, written)
				case QuotaRefusalMsg, QuotaInspectionGapMsg:
					t.Errorf("the counted read of /rate_limit answered %d wrote %v; want no rate refusal and no gap", row.status, written)
				}
			}
			if row.kind == "" {
				if len(nonRate) != 0 {
					t.Errorf("the counted read of /rate_limit answered %d wrote the non-rate lines %v; want none", row.status, nonRate)
				}
				return
			}
			if len(nonRate) != 1 {
				t.Fatalf("the counted read of /rate_limit answered %d wrote %d %s lines; want one, the rule's reading of it (all lines:\n%s)", row.status, len(nonRate), QuotaNonRateRefusalMsg, logged.String())
			}
			want := map[string]any{
				"level": "WARN", "msg": QuotaNonRateRefusalMsg, "kind": row.kind, "status": float64(row.status), "resource": "core",
				"installation": "101", "app": "4242", "request_id": "F00D:1:2:3", "observed_timestamp_seconds": float64(now.Unix()),
			}
			if !reflect.DeepEqual(nonRate[0], want) {
				t.Errorf("the counted read of /rate_limit wrote the non-rate line\n%v\nwant\n%v", nonRate[0], want)
			}
		})
	}
}

// TestAGitHub422IsARateRefusalOnlyOnItsRateEvidence: GitHub answers a call 422, the status of a
// request it could not process, which it also gives a call it refuses for a rate. The refusal rule
// reads a 422 by the rate evidence it reads a 403's by: X-RateLimit-Remaining 0 is a primary
// refusal, else a Retry-After a secondary one, else a message that names a limit names it. Such a
// 422 writes one github_quota_refusal of its class, from LogRefusal and from the counter's
// observer alike. The counter holds the rate readings for none of them, as on main: only a 403 or a
// 429, the statuses GitHub documents a secondary limit with, holds them, and a 403 of the same
// headers and body holds them for its Retry-After, or a minute for a secondary message or a
// primary refusal that names no reset. A 422 of a validation failure, with requests remaining and no
// Retry-After, is no refusal: it writes no line (no rate refusal, no non-rate refusal, no gap) and
// holds nothing. The named revert: githubrate-rule-drops-the-422-branch.
func TestAGitHub422IsARateRefusalOnlyOnItsRateEvidence(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_900_000_000, 0)
	untimed := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && len(groups) == 0 {
			return slog.Attr{}
		}
		return a
	}}
	answered := func(pairs ...string) http.Header {
		header := http.Header{"X-Ratelimit-Resource": {"core"}, "X-Github-Request-Id": {"F00D:1:2:3"}}
		for i := 0; i+1 < len(pairs); i += 2 {
			header.Set(pairs[i], pairs[i+1])
		}
		return header
	}
	const validation = `{"message":"Validation Failed","errors":[{"resource":"Issue","code":"invalid","field":"title"}],"documentation_url":"https://docs.github.com/rest/issues/issues#create-an-issue"}`
	for _, row := range []struct {
		name   string
		header http.Header
		body   string
		class  string
		hold   time.Duration
	}{
		{"a 422 with no request remaining", answered("X-Ratelimit-Remaining", "0"), validation, "primary", time.Minute},
		{"a 422 with Retry-After", answered("Retry-After", "120", "X-Ratelimit-Remaining", "4000"), validation, "secondary", 2 * time.Minute},
		{"a 422 naming the secondary limit", answered("X-Ratelimit-Remaining", "4000"),
			`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, "secondary", time.Minute},
		{"a 422 of a validation failure", answered("X-Ratelimit-Remaining", "4000"), validation, "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var lines []string
			if row.class != "" {
				lines = []string{QuotaRefusalMsg}
			}
			var logged bytes.Buffer
			LogRefusal(slog.New(slog.NewJSONHandler(&logged, untimed)), "101", "4242", "/repos/acme/widgets/issues", http.StatusUnprocessableEntity, row.header, []byte(row.body), true, now)
			if written := refusalLines(t, logged.String(), row.class); !slices.Equal(written, lines) {
				t.Errorf("LogRefusal wrote the lines %v; want %v:\n%s", written, lines, logged.String())
			}
			holds := map[int]time.Duration{}
			for _, status := range []int{http.StatusUnprocessableEntity, http.StatusForbidden} {
				url := refusingServer(t, status, row.header, row.body)
				counter := NewCounterWithClock(func() time.Time { return now })
				var observed bytes.Buffer
				counter.quota.Store(NewQuotaObserver(slog.New(slog.NewJSONHandler(&observed, untimed)), func() time.Time { return now }))
				counter.RegisterInstallation("ghs_known", "101", "4242")
				client := &http.Client{Transport: counter.Transport(url, nil)}
				call(t, client, url+"/repos/acme/widgets/issues", "Bearer ghs_known", "outbox")
				if until := counter.SecondaryUntil("101"); !until.IsZero() {
					holds[status] = until.Sub(now)
				}
				if status != http.StatusUnprocessableEntity {
					continue
				}
				if written := refusalLines(t, observed.String(), row.class); !slices.Equal(written, lines) {
					t.Errorf("the counter's observer wrote the lines %v for the counted call answered 422; want %v:\n%s", written, lines, observed.String())
				}
			}
			if holds[http.StatusUnprocessableEntity] != 0 || holds[http.StatusForbidden] != row.hold {
				t.Errorf("the counter holds installation 101 for %s after the 422 and for %s after a 403 of the same headers and body; want none after the 422 and %s after the 403",
					holds[http.StatusUnprocessableEntity], holds[http.StatusForbidden], row.hold)
			}
		})
	}
}

// refusalLines are the messages of the refusal lines (github_quota_refusal,
// github_quota_non_rate_refusal, github_quota_inspection_gap) written to text, each a JSON line;
// a github_quota_refusal line must name class.
func refusalLines(t *testing.T, text, class string) []string {
	t.Helper()
	var messages []string
	for line := range strings.Lines(text) {
		var written map[string]any
		if err := json.Unmarshal([]byte(line), &written); err != nil {
			t.Fatalf("the line %q is no JSON: %v", line, err)
		}
		switch written["msg"] {
		case QuotaRefusalMsg:
			if written["class"] != class || written["installation"] != "101" || written["app"] != "4242" {
				t.Errorf("the refusal line %v names class %v of installation %v and app %v; want class %q of installation 101 and app 4242",
					written, written["class"], written["installation"], written["app"], class)
			}
			messages = append(messages, QuotaRefusalMsg)
		case QuotaNonRateRefusalMsg, QuotaInspectionGapMsg:
			messages = append(messages, written["msg"].(string))
		}
	}
	return messages
}

// TestTheObserverWritesASeenLinePerSourceAndHour: the first answer the observer sees from a source
// in a clock hour writes github_quota_seen, naming the credential, the App and the resource, so a
// reader can tell a credential's hour with no refusal from an hour this process never saw it; a
// second answer in that hour writes none, and the next hour's first writes one again. The hours a
// source was seen in are a set: an answer of hour H that reaches the observer after one of H+1, as
// one whose body its caller read for minutes does, writes none, and neither does the next answer of
// H+1.
func TestTheObserverWritesASeenLinePerSourceAndHour(t *testing.T) {
	t.Parallel()
	hour := time.Unix(1_900_000_000, 0).Truncate(time.Hour)
	now := hour.Add(10 * time.Minute)
	url := refusingServer(t, http.StatusOK, http.Header{"X-Ratelimit-Resource": {"core"}}, `{}`)
	counter := NewCounterWithClock(func() time.Time { return now })
	var logged bytes.Buffer
	counter.quota.Store(NewQuotaObserver(slog.New(slog.NewJSONHandler(&logged, nil)), func() time.Time { return now }))
	counter.RegisterInstallation("ghs_first", "101", "4242")
	client := &http.Client{Transport: counter.Transport(url, nil)}
	call(t, client, url+"/repos/acme/widgets", "Bearer ghs_first", "outbox")
	now = hour.Add(50 * time.Minute)
	call(t, client, url+"/repos/acme/widgets", "Bearer ghs_first", "outbox")
	call(t, client, url+"/repos/acme/widgets", "Bearer a-persons-token", "outbox")
	now = hour.Add(70 * time.Minute)
	call(t, client, url+"/repos/acme/widgets", "Bearer ghs_first", "outbox")
	now = hour.Add(55 * time.Minute)
	call(t, client, url+"/repos/acme/widgets", "Bearer ghs_first", "outbox")
	now = hour.Add(80 * time.Minute)
	call(t, client, url+"/repos/acme/widgets", "Bearer ghs_first", "outbox")
	type seen struct {
		Installation, App, Resource string
		At                          int64 `json:"observed_timestamp_seconds"`
	}
	var got []seen
	for line := range strings.Lines(logged.String()) {
		var written struct {
			Msg string `json:"msg"`
			seen
		}
		if err := json.Unmarshal([]byte(line), &written); err != nil {
			t.Fatalf("the observer wrote %q: %v", line, err)
		}
		if written.Msg == QuotaSeenMsg {
			got = append(got, written.seen)
		}
	}
	want := []seen{
		{"101", "4242", Core, hour.Add(10 * time.Minute).Unix()},
		{UnknownInstallation, "", Core, hour.Add(50 * time.Minute).Unix()},
		{"101", "4242", Core, hour.Add(70 * time.Minute).Unix()},
	}
	if !slices.Equal(got, want) {
		t.Errorf("seen lines = %+v, want %+v", got, want)
	}
}

// TestARefusalLineNamesItsHTTPStatus: each writer of github_quota_refusal, LogRefusal (the secrets
// broker), the observer (ObserveResponse) and the counter's transport (Dispatch), names the HTTP
// status GitHub answered with, as an integer, status. A 429 with no Retry-After while requests
// remain and a 403 whose message the refusal rule does not know are both unclassified, so the
// status is what tells the two apart afterwards (INFRA-3663, for INFRA-8862's alert split). The
// named revert: githubrate-refusal-line-drops-status.
func TestARefusalLineNamesItsHTTPStatus(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_900_000_000, 0)
	for _, row := range []struct {
		name   string
		status int
		body   string
	}{
		{"a 429 with no Retry-After and requests remaining", http.StatusTooManyRequests, `{"message":"Too many requests"}`},
		{"a 403 whose message the rule does not know", http.StatusForbidden, `{"message":"A message GitHub has not documented"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			header := http.Header{"X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Remaining": {"4000"}}
			var broker, observer, counted bytes.Buffer
			LogRefusal(slog.New(slog.NewJSONHandler(&broker, nil)), "101", "4242", "/repos/acme/widgets", row.status, header, []byte(row.body), true, now)
			NewQuotaObserver(slog.New(slog.NewJSONHandler(&observer, nil)), func() time.Time { return now }).
				ObserveResponse("101", "/repos/acme/widgets", &http.Response{StatusCode: row.status, Header: header, Body: snapshotBody([]byte(row.body), true)})
			url := refusingServer(t, row.status, header, row.body)
			counter := NewCounterWithClock(func() time.Time { return now })
			counter.quota.Store(NewQuotaObserver(slog.New(slog.NewJSONHandler(&counted, nil)), func() time.Time { return now }))
			counter.RegisterInstallation("ghs_known", "101", "4242")
			call(t, &http.Client{Transport: counter.Transport(url, nil)}, url+"/repos/acme/widgets", "Bearer ghs_known", "outbox")
			for _, writer := range []struct {
				name string
				log  *bytes.Buffer
			}{{"LogRefusal", &broker}, {"the observer", &observer}, {"the counter's transport", &counted}} {
				refusals := 0
				for line := range strings.Lines(writer.log.String()) {
					var written struct {
						Msg    string `json:"msg"`
						Class  string `json:"class"`
						Status *int   `json:"status"`
					}
					if err := json.Unmarshal([]byte(line), &written); err != nil {
						t.Fatalf("%s wrote %q: %v", writer.name, line, err)
					}
					if written.Msg != QuotaRefusalMsg {
						continue
					}
					refusals++
					if written.Class != "unclassified" || written.Status == nil || *written.Status != row.status {
						t.Errorf("%s wrote the refusal line %q; want class unclassified and status %d", writer.name, line, row.status)
					}
				}
				if refusals != 1 {
					t.Errorf("%s wrote %d refusal lines; want one:\n%s", writer.name, refusals, writer.log.String())
				}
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
