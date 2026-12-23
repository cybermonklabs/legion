package githubrate

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// The calls a github_rate message carries are taken by caller kind, rate resource and status
// class: ci_reconcile's three core 200s and two core 304s, which the Counter's own counts and its
// recorder leave out, ci_workflow_file's GraphQL 502, a call that got no answer, and two calls the
// program refused under a hold of its own before sending them (Counter.Refused) are rows core/2xx
// 3, core/304 2, graphql/5xx 1, none/error 1 and core/refused 2, and every other listed caller is
// there with no calls. A second Take holds no call. The recorder, which feeds the Prometheus
// series, is told of no 304 and of no refused call.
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
			{Resource: Core, StatusClass: "2xx", Count: 3},
			{Resource: Core, StatusClass: Status304, Count: 2},
			{Resource: Core, StatusClass: StatusRefused, Count: 2},
			{Resource: None, StatusClass: StatusError, Count: 1},
		}},
		{Caller: "ci_workflow_file", Calls: []CallCount{{Resource: GraphQL, StatusClass: "5xx", Count: 1}}},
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

// An installation's windows are the Counter's own from GitHub's answers: core and graphql, each with
// its limit, the largest used count an answer named, what remains, and its reset in UTC, and none
// once that reset has passed. The App and None hold no window.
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
	later := reset.Add(time.Hour)
	if _, err := counter.Observe("7", Core, Bucket{Used: 2, Limit: 15000, Reset: later}); err != nil {
		t.Fatal(err)
	}
	second := Window{Resource: Core, Limit: 15000, Remaining: 14998, Used: 2, Reset: later.UTC()}
	if got := counter.Windows("7"); !reflect.DeepEqual(got, []Window{want[0], second, want[1]}) {
		t.Fatalf("overlapping windows = %+v, want both core windows and the GraphQL window", got)
	}
	at = reset
	if got := counter.Windows("7"); !reflect.DeepEqual(got, []Window{second}) {
		t.Fatalf("windows after the first reset = %+v, want the second core window only", got)
	}
}

// A secondary limit the Counter notes is a hold its accumulator takes when the program asked for
// holds (the daemon): installation scope, stops all, cause secondary_limit, set at the
// refusal and ending when GitHub asked, with GitHub's message and Retry-After as its detail. A
// second refusal that asks for no later end sets no second hold, and a program that keeps its own
// ledger of holds (Dispatch) takes none from the Counter.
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

// One continuous hold is one hold_id: holds of one scope that stop the same calls for the same
// cause and overlap, as a burst of refusals each moving the end a little later sets them, are one
// hold in the message, with the first hold's id and start and the latest end and detail: 50
// refusals of one live hold, each a millisecond later than the last, are one entry. A hold that
// extends one an earlier message carried comes again under its id with the later end; one that
// ends no later than the hold held is no news and is not carried again. A hold that starts after
// the last one ended is a new hold, and so is one of another cause.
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

func TestOverlappingHoldsOnDifferentRESTWindowsKeepTheirIDs(t *testing.T) {
	at := time.Unix(2_000_000_000, 0).UTC()
	window := func(reset time.Time) Hold {
		return Hold{
			HoldID:    HoldID("installation:7/core/"+strconv.FormatInt(reset.Unix(), 10), at),
			ScopeKind: ScopeInstallation, ScopeID: "7", Stops: StopsResource, StopsName: Core,
			StartedAt: at, Until: reset, Cause: CausePrimaryLimit,
		}
	}
	first, second := window(at.Add(time.Hour)), window(at.Add(2*time.Hour))
	acc := NewAccumulator()
	acc.AddHold("7", first)
	acc.AddHold("7", second)
	_, got := acc.Take("7")
	if !reflect.DeepEqual(got, []Hold{first, second}) {
		t.Fatalf("overlapping REST holds = %+v, want both window identities", got)
	}
}
