package githubrate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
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
