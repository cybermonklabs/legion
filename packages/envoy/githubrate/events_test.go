package githubrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTheAccumulatorTakesEachCallByCallerResourceAndStatusClass(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	_, server := newLimitServer(t, byPath(reset))
	unavailable := refusingServer(t, http.StatusBadGateway, http.Header{"X-Ratelimit-Resource": {GraphQL}}, `<html>`)
	counter := NewCounter()
	counter.Register("ghs_seven", "7")
	calls := recording(counter)
	accumulator := NewAccumulator("ci_reconcile", "ci_workflow_file", "rate_reading")
	counter.SetAccumulator(accumulator, false)
	client := &http.Client{Transport: counter.Transport("", nil)}

	for range 3 {
		call(t, client, server.URL+"/repos/acme/widgets/actions/runs", "Bearer ghs_seven", "ci_reconcile")
	}
	for range 2 {
		send(t, client, server.URL+"/repos/acme/widgets/pulls/1", http.Header{"Authorization": {"Bearer ghs_seven"}, "If-None-Match": {`"abc"`}}, "ci_reconcile")
	}
	call(t, client, unavailable+"/graphql", "Bearer ghs_seven", "ci_workflow_file")
	refused := errors.New("dial tcp: connection refused")
	broken := &http.Client{Transport: counter.Transport("", roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, refused }))}
	request, err := http.NewRequestWithContext(WithCaller(context.Background(), "ci_reconcile"), http.MethodGet, server.URL+"/repos/acme/widgets", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer ghs_seven")
	if _, err := broken.Do(request); !errors.Is(err, refused) {
		t.Fatalf("a call the transport refused answered %v, want its error", err)
	}
	for range 2 {
		counter.Refused(WithCaller(context.Background(), "ci_reconcile"), "Bearer ghs_seven", Core)
	}

	callers, holds := accumulator.Take("7")
	want := []CallerCalls{
		{Caller: "ci_reconcile", Calls: []CallCount{
			{Resource: Core, Method: http.MethodGet, StatusClass: "2xx", Count: 3},
			{Resource: Core, Method: http.MethodGet, StatusClass: Status304, Count: 2},
			{Resource: Core, StatusClass: StatusRefused, Count: 2},
			{Resource: None, Method: http.MethodGet, StatusClass: StatusError, Count: 1},
		}},
		{Caller: "ci_workflow_file", Calls: []CallCount{{Resource: GraphQL, Method: http.MethodGet, StatusClass: "5xx", Count: 1}}},
		{Caller: "rate_reading", Calls: []CallCount{}},
	}
	if !reflect.DeepEqual(callers, want) {
		t.Fatalf("took\n%+v\nwant\n%+v", callers, want)
	}
	if len(holds) != 0 || holds == nil {
		t.Fatalf("took holds %+v, want an empty list", holds)
	}
	again, _ := accumulator.Take("7")
	for _, caller := range again {
		if len(caller.Calls) != 0 || caller.Calls == nil {
			t.Fatalf("a second Take holds %+v for %s, want no call", caller.Calls, caller.Caller)
		}
	}
	if len(again) != 3 {
		t.Fatalf("a second Take lists %d callers, want the 3 listed", len(again))
	}
	for _, recorded := range calls.take(t) {
		if recorded.Status == http.StatusNotModified || recorded.StatusClass == StatusRefused {
			t.Fatalf("the recorder was told of a 304 or a refused call: %+v", recorded)
		}
	}
}

func TestAttributionPreservesOutboundMethodsAndRequestCount(t *testing.T) {
	wire := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case wire <- r.Method + " " + r.URL.Path:
		default:
			t.Error("unexpected extra GitHub request")
		}
		w.Header().Set("X-RateLimit-Resource", Core)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	counter := NewCounter()
	const token = "fixture-installation-token"
	counter.Register(token, "7")
	accumulator := NewAccumulator()
	counter.SetAccumulator(accumulator, false)
	for _, client := range []*http.Client{server.Client(), {Transport: counter.Transport(server.URL, server.Client().Transport)}} {
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			ctx := WithCaller(t.Context(), "outbox")
			request, err := http.NewRequestWithContext(ctx, method, server.URL+"/repos/acme/widgets/pulls/1", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+token)
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
		}
		if len(wire) != 2 {
			t.Fatalf("got %d outbound requests, want 2", len(wire))
		}
		if got := <-wire; got != "GET /repos/acme/widgets/pulls/1" {
			t.Errorf("first outbound request = %s", got)
		}
		if got := <-wire; got != "PATCH /repos/acme/widgets/pulls/1" {
			t.Errorf("second outbound request = %s", got)
		}
	}

	callers, _ := accumulator.Take("7")
	data, err := json.Marshal(callers)
	if err != nil {
		t.Fatal(err)
	}
	var report []struct {
		Caller string
		Calls  []struct {
			Method string
			Count  int
		}
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if len(report) != 1 || report[0].Caller != "outbox" || len(report[0].Calls) != 2 {
		t.Fatalf("got %s, want one outbox GET and one outbox PATCH", data)
	}
	got := report[0].Calls
	if got[0].Method != http.MethodGet || got[0].Count != 1 || got[1].Method != http.MethodPatch || got[1].Count != 1 {
		t.Fatalf("got %s, want one outbox GET and one outbox PATCH", data)
	}
}

func TestAnInstallationsWindowsAreTheCountersFromGitHubsAnswers(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 42, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	_, server := newLimitServer(t, byPath(reset))
	at := now
	counter := NewCounterWithClock(func() time.Time { return at })
	counter.Register("ghs_seven", "7")
	client := &http.Client{Transport: counter.Transport("", nil)}
	call(t, client, server.URL+"/repos/acme/widgets", "Bearer ghs_seven", "ci_reconcile")
	call(t, client, server.URL+"/graphql", "Bearer ghs_seven", "ci_reconcile")

	want := []Window{
		{Resource: Core, Limit: 15000, Remaining: 15000 - 4213, Used: 4213, Reset: reset.UTC()},
		{Resource: GraphQL, Limit: 15000, Remaining: 15000 - 4213, Used: 4213, Reset: reset.UTC()},
	}
	if got := counter.Windows("7"); !reflect.DeepEqual(got, want) {
		t.Fatalf("windows %+v, want %+v", got, want)
	}
	if got := counter.Windows(AppKey("4242")); len(got) != 0 || got == nil {
		t.Fatalf("the App's windows %+v, want an empty list", got)
	}
	at = reset
	if got := counter.Windows("7"); len(got) != 0 {
		t.Fatalf("windows after the reset %+v, want none", got)
	}
}

func TestASecondaryLimitIsAHoldWithItsCause(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 41, 30, 0, time.UTC)
	limited := refusingServer(t, http.StatusForbidden, http.Header{"Retry-After": {"330"}, "X-Ratelimit-Remaining": {"100"}},
		`{"message":"You have exceeded a secondary rate limit"}`)
	for _, holds := range []bool{true, false} {
		counter := NewCounterWithClock(func() time.Time { return now })
		counter.Register("ghs_seven", "7")
		accumulator := NewAccumulator()
		counter.SetAccumulator(accumulator, holds)
		client := &http.Client{Transport: counter.Transport("", nil)}
		call(t, client, limited+"/repos/acme/widgets", "Bearer ghs_seven", "ci_reconcile")
		call(t, client, limited+"/repos/acme/widgets", "Bearer ghs_seven", "ci_reconcile")
		_, taken := accumulator.Take("7")
		if !holds {
			if len(taken) != 0 {
				t.Fatalf("a program without counter holds took %+v", taken)
			}
			continue
		}
		until := now.Add(330 * time.Second)
		want := []Hold{{
			HoldID: "installation:7@" + strconv.FormatInt(now.UnixMilli(), 10), ScopeKind: ScopeInstallation, ScopeID: "7",
			Stops: StopsAll, StartedAt: now, Until: until, Cause: CauseSecondaryLimit,
			Detail: "You have exceeded a secondary rate limit; Retry-After 330",
		}}
		if !reflect.DeepEqual(taken, want) {
			t.Fatalf("took holds\n%+v\nwant\n%+v", taken, want)
		}
	}
}

// counterHold is how long the counter holds an installation after one answer, and the cause it
// names; a zero counterHold holds nothing.
type counterHold struct {
	wait  time.Duration
	cause Cause
}

func (h counterHold) String() string {
	if h.cause == "" {
		return "no hold"
	}
	return fmt.Sprintf("a hold of %s (%s)", h.wait, h.cause)
}

// TestTheCountersHoldTakesTheRulesReading: GitHub answers a call of a registered installation's
// token, and the counter holds that installation by the refusal rule's reading of the answer
// (HoldOf), with no classifier of its own, until the latest of: the Retry-After of any 4xx but a
// 401; the reset of any 4xx but a 401 that shows X-RateLimit-Remaining 0 and an X-RateLimit-Reset;
// the rule's own hold of a secondary refusal, of an unclassified 429, or of a primary refusal that
// names no reset (its Retry-After, else a minute); the wording floor, its Retry-After, else its
// reset, else a minute, for a 403 or a 422 whose body mentions a rate limit anywhere ("rate limit",
// "secondary rate-limit" or "abuse detection mechanism"), whatever the rule reads it as; and the
// header floor, a minute for a 403, a 422 or a 429 with X-RateLimit-Remaining 0 and no readable
// reset, or with a Retry-After that is neither seconds nor a date, whatever the rule reads it as. A
// refusal of no rate (a 401, a 403 of a non-rate message) holds by the first two and the two floors
// alone, and a 401 by none of them, since its headers describe the caller's address. A hold that
// ends at a reset names the primary limit as its cause, and any other the secondary limit, but a 403
// or a 429 whose body carries GitHub's secondary or abuse wording names the secondary limit
// whatever its headers say, as on main. Only a hold of the secondary limit holds the rate readings
// (SecondaryUntil), since they read past a primary limit: a primary 403 with no request remaining
// and a reset leaves it zero, and a secondary 403 with Retry-After sets it to the hold's end. Only a
// 403 or a 429, the statuses GitHub documents a secondary limit with, holds as secondary: a 404 or a
// 422 whose hold is of the secondary limit is not held at all, as on main, so the floors above hold
// a 404 or a 422 only where its hold ends at a reset. No answer is held for less than it was before
// this rule (today, in each row, main's hold), and no answer main held as the secondary limit is
// held as a primary one; the rule's census of each answer is unchanged: a permission's 403 is still
// counted as one, whatever its hold. The named reverts:
// githubrate-counter-hold-by-its-own-classifier, githubrate-counter-hold-ignores-retry-after,
// githubrate-counter-hold-drops-the-reset-floor, githubrate-counter-hold-floors-take-401,
// githubrate-counter-hold-drops-the-unclassified-floor,
// githubrate-counter-hold-drops-the-wording-floor and
// githubrate-counter-hold-drops-the-header-floor.
func TestTheCountersHoldTakesTheRulesReading(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 3, 41, 30, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(600*time.Second).Unix(), 10)
	const (
		permission = `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest"}`
		primary    = `{"message":"API rate limit exceeded for installation ID 7.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`
		secondary  = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		validation = `{"message":"Validation Failed","errors":[{"resource":"Issue","code":"invalid","field":"title"}]}`
	)
	none := counterHold{}
	secondaryFor := func(wait time.Duration) counterHold { return counterHold{wait, CauseSecondaryLimit} }
	untilReset := counterHold{600 * time.Second, CausePrimaryLimit}
	for _, row := range []struct {
		name         string
		status       int
		header       http.Header
		body         string
		today, after counterHold
		// census is the rule's lines for the answer, each its class, its kind or gap; nil
		// asserts none. censusPending marks the row whose census waits on the rule's non-rate
		// exclusion reading a 403's message before its errors, which asserts no census yet.
		census        []string
		censusPending bool
	}{
		{"(1) a permission 403 with Retry-After 120", http.StatusForbidden, http.Header{"Retry-After": {"120"}}, permission,
			secondaryFor(120 * time.Second), secondaryFor(120 * time.Second), []string{"kind=permission"}, false},
		{"(2) a headerless 403 naming the installation's limit", http.StatusForbidden, http.Header{}, primary,
			secondaryFor(time.Minute), secondaryFor(time.Minute), []string{"class=primary"}, false},
		{"(3) a headerless 429 whose body is no JSON", http.StatusTooManyRequests, http.Header{}, "no",
			secondaryFor(time.Minute), secondaryFor(time.Minute), []string{"class=unclassified", "gap"}, false},
		{"a 401 with Retry-After 120", http.StatusUnauthorized, http.Header{"Retry-After": {"120"}}, `{"message":"Bad credentials"}`,
			none, none, []string{"kind=unauthorized"}, false},
		{"a 404 with Retry-After 120", http.StatusNotFound, http.Header{"Retry-After": {"120"}}, `{"message":"Not Found"}`,
			none, none, nil, false},
		{"a 403 with none remaining and no reset, naming the installation's limit", http.StatusForbidden,
			http.Header{"X-Ratelimit-Remaining": {"0"}}, primary, none, secondaryFor(time.Minute), []string{"class=primary"}, false},
		{"a 403 with none remaining and a reset in 600s, naming the installation's limit", http.StatusForbidden,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, primary, none, untilReset, []string{"class=primary"}, false},
		{"a permission 403 with none remaining and a reset in 600s", http.StatusForbidden,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, permission, none, untilReset, []string{"kind=permission"}, false},
		{"a 403 with none remaining and a reset in 600s, naming the secondary limit, with no Retry-After", http.StatusForbidden,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, secondary,
			counterHold{600 * time.Second, CauseSecondaryLimit}, counterHold{600 * time.Second, CauseSecondaryLimit}, []string{"class=primary"}, false},
		{"a 429 with none remaining and a reset in 600s, naming the secondary limit", http.StatusTooManyRequests,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, secondary,
			counterHold{600 * time.Second, CauseSecondaryLimit}, counterHold{600 * time.Second, CauseSecondaryLimit}, []string{"class=primary"}, false},
		{"a headerless 403 of an undocumented message that mentions a rate limit", http.StatusForbidden, http.Header{},
			`{"message":"Repository rate limit reached for this integration"}`, secondaryFor(time.Minute), secondaryFor(time.Minute),
			[]string{"class=unclassified"}, false},
		{"a headerless 403 of an undocumented message that mentions no rate limit", http.StatusForbidden, http.Header{},
			`{"message":"Repository access blocked"}`, none, none, []string{"class=unclassified"}, false},
		{"a headerless 403 of admin rights", http.StatusForbidden, http.Header{}, `{"message":"Must have admin rights to Repository."}`,
			none, none, []string{"kind=permission"}, false},
		{"a permission 403 with none remaining and no reset", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"0"}}, permission,
			none, secondaryFor(time.Minute), []string{"kind=permission"}, false},
		{"a permission 403 whose Retry-After is neither seconds nor a date", http.StatusForbidden, http.Header{"Retry-After": {"soon"}}, permission,
			secondaryFor(time.Minute), secondaryFor(time.Minute), []string{"kind=permission"}, false},
		{"a headerless permission 403 that mentions a rate limit after its message's own words", http.StatusForbidden, http.Header{},
			`{"message":"Resource not accessible by integration. Retry after the rate limit resets."}`, secondaryFor(time.Minute),
			secondaryFor(time.Minute), []string{"kind=permission"}, false},
		{"a headerless 403 that names the abuse limit after other words", http.StatusForbidden, http.Header{},
			`{"message":"Your request was blocked because you have triggered an abuse detection mechanism."}`, secondaryFor(time.Minute),
			secondaryFor(time.Minute), []string{"class=unclassified"}, false},
		{"a secondary 403 with Retry-After 120", http.StatusForbidden, http.Header{"Retry-After": {"120"}, "X-Ratelimit-Remaining": {"4000"}}, secondary,
			secondaryFor(120 * time.Second), secondaryFor(120 * time.Second), []string{"class=secondary"}, false},
		{"a 403 with none remaining, a reset in 600s and Retry-After 30, naming the installation's limit", http.StatusForbidden,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}, "Retry-After": {"30"}}, primary, none, untilReset,
			[]string{"class=primary"}, false},
		{"a 404 with none remaining and a reset in 600s", http.StatusNotFound, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}},
			`{"message":"Not Found"}`, none, untilReset, nil, false},
		{"a 401 with none remaining and a reset in 600s", http.StatusUnauthorized, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}},
			`{"message":"Bad credentials"}`, none, none, []string{"kind=unauthorized"}, false},
		{"a 401 with none remaining and no reset", http.StatusUnauthorized, http.Header{"X-Ratelimit-Remaining": {"0"}}, `{"message":"Bad credentials"}`,
			none, none, []string{"kind=unauthorized"}, false},
		// POLL 64d65476: the limit its errors name wins over its top-level permission message, so the
		// census counts a rate refusal, of the class its Retry-After names; its hold is unchanged.
		{"a permission 403 whose errors name a limit, with Retry-After 120", http.StatusForbidden, http.Header{"Retry-After": {"120"}},
			`{"message":"Resource not accessible by integration","errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`,
			secondaryFor(120 * time.Second), secondaryFor(120 * time.Second), []string{"class=secondary"}, false},
		{"a headerless 422 of a validation failure", http.StatusUnprocessableEntity, http.Header{}, validation, none, none, nil, false},
		// POLL efb4438d: on a 422, "was submitted too quickly" is a secondary limit's message. The
		// census counts it so; it holds nothing, since only a 403 or a 429 holds as secondary.
		{"a headerless 422 that says it was submitted too quickly", http.StatusUnprocessableEntity, http.Header{},
			`{"message":"Validation Failed","errors":[{"resource":"IssueComment","code":"unprocessable","field":"data","message":"was submitted too quickly"}]}`,
			none, none, []string{"class=secondary"}, false},
		{"a 422 with Retry-After 120", http.StatusUnprocessableEntity, http.Header{"Retry-After": {"120"}}, validation,
			none, none, []string{"class=secondary"}, false},
		{"a 200 with none remaining and a reset in 600s", http.StatusOK, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}},
			`{"id":1}`, none, none, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.today.cause != "" && (row.after.cause == "" || row.after.wait < row.today.wait) ||
				row.today.cause == CauseSecondaryLimit && row.after.cause != CauseSecondaryLimit {
				t.Fatalf("the row holds %s after the change and %s before it; no answer may hold less than it did, nor hold as primary what main held as secondary", row.after, row.today)
			}
			url := refusingServer(t, row.status, row.header, row.body)
			counter := NewCounterWithClock(func() time.Time { return now })
			var logged bytes.Buffer
			counter.quota.Store(NewQuotaObserver(slog.New(slog.NewJSONHandler(&logged, nil)), func() time.Time { return now }))
			counter.Register("ghs_seven", "7")
			accumulator := NewAccumulator()
			counter.SetAccumulator(accumulator, true)
			client := &http.Client{Transport: counter.Transport("", nil)}
			call(t, client, url+"/repos/acme/widgets", "Bearer ghs_seven", "ci_reconcile")
			_, taken := accumulator.Take("7")
			if len(taken) > 1 {
				t.Fatalf("the counter took the holds %+v for one answer; want one at most", taken)
			}
			var got counterHold
			if len(taken) == 1 {
				got = counterHold{taken[0].Until.Sub(now), taken[0].Cause}
				if !taken[0].StartedAt.Equal(now) {
					t.Errorf("the counter's hold %+v starts at %s; want %s, when GitHub answered", taken[0], taken[0].StartedAt, now)
				}
			}
			if got != row.after {
				t.Errorf("the counter holds installation 7 by %s; want %s (before this rule, %s)", got, row.after, row.today)
			}
			var readings time.Time
			if got.cause == CauseSecondaryLimit {
				readings = now.Add(got.wait)
			}
			if until := counter.SecondaryUntil("7"); !until.Equal(readings) {
				t.Errorf("the rate readings' hold of installation 7 (SecondaryUntil) ends at %s; want %s, for %s", until, readings, got)
			}
			if row.censusPending {
				return
			}
			if census := censusLines(t, logged.String()); !slices.Equal(census, row.census) {
				t.Errorf("the rule's census of the answer is %q; want %q:\n%s", census, row.census, logged.String())
			}
		})
	}
}

// censusLines are the refusal lines written to text, each a JSON line, as class=<class> for
// github_quota_refusal, kind=<kind> for github_quota_non_rate_refusal and gap for
// github_quota_inspection_gap.
func censusLines(t *testing.T, text string) []string {
	t.Helper()
	var census []string
	for line := range strings.Lines(text) {
		var written map[string]any
		if err := json.Unmarshal([]byte(line), &written); err != nil {
			t.Fatalf("the line %q is no JSON: %v", line, err)
		}
		switch written["msg"] {
		case QuotaRefusalMsg:
			census = append(census, fmt.Sprint("class=", written["class"]))
		case QuotaNonRateRefusalMsg:
			census = append(census, fmt.Sprint("kind=", written["kind"]))
		case QuotaInspectionGapMsg:
			census = append(census, "gap")
		}
	}
	return census
}

func TestOneContinuousHoldIsOneHoldID(t *testing.T) {
	at := time.Date(2026, 12, 19, 3, 41, 0, 0, time.UTC)
	hold := func(start, end time.Duration, cause Cause, detail string) Hold {
		return Hold{HoldID: HoldID("installation:7", at.Add(start)), ScopeKind: ScopeInstallation, ScopeID: "7", Stops: StopsAll,
			StartedAt: at.Add(start), Until: at.Add(end), Cause: cause, Detail: detail}
	}
	first := hold(0, 60*time.Second, CausePrimaryLimit, "first")
	accumulator := NewAccumulator()
	accumulator.AddHold("7", first)
	for i := 1; i <= 50; i++ {
		step := time.Duration(i) * time.Millisecond
		accumulator.AddHold("7", hold(step, 60*time.Second+step, CausePrimaryLimit, "refusal "+strconv.Itoa(i)))
	}
	accumulator.AddHold("7", hold(3*time.Second, 30*time.Second, CausePrimaryLimit, "inside"))
	accumulator.AddHold("7", hold(4*time.Second, 64*time.Second, CauseSecondaryLimit, "another cause"))
	_, taken := accumulator.Take("7")
	merged := first
	merged.Until, merged.Detail = at.Add(60*time.Second+50*time.Millisecond), "refusal 50"
	want := []Hold{merged, hold(4*time.Second, 64*time.Second, CauseSecondaryLimit, "another cause")}
	if !reflect.DeepEqual(taken, want) {
		t.Fatalf("took %d holds\n%+v\nwant the 51 writes of one live hold as one, and the other cause's\n%+v", len(taken), taken, want)
	}

	accumulator.AddHold("7", hold(50*time.Second, 90*time.Second, CausePrimaryLimit, "extended"))
	accumulator.AddHold("7", hold(51*time.Second, 70*time.Second, CausePrimaryLimit, "no news"))
	_, taken = accumulator.Take("7")
	extended := first
	extended.Until, extended.Detail = at.Add(90*time.Second), "extended"
	if !reflect.DeepEqual(taken, []Hold{extended}) {
		t.Fatalf("the next message took holds\n%+v\nwant the first hold again under its id with the later end\n%+v", taken, []Hold{extended})
	}

	later := hold(2*time.Minute, 3*time.Minute, CausePrimaryLimit, "later")
	accumulator.AddHold("7", later)
	if _, taken = accumulator.Take("7"); !reflect.DeepEqual(taken, []Hold{later}) {
		t.Fatalf("a hold after the last one ended: took\n%+v\nwant a new hold\n%+v", taken, []Hold{later})
	}
}
