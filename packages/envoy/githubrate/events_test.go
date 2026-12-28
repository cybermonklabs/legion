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

// A window never names a lower count than an answer GitHub gave for it, until that answer's own
// reset. Installation 7's REST window is at 8,900 with a reset 20 minutes off; an answer of 9,000
// whose reset is 40 minutes off, which the window does not take for the conflicting reset, raises
// the count the window names to 9,000 at the window's own reset. The strongest live count is that
// 9,000, named when the conflicting answer came. Installation 8's window is at 1 with a reset 30
// minutes off; a refusal at 15,000 whose reset is 6 seconds off raises it to 15,000 for those 6
// seconds, and from that reset on the window names 1 again. The controls: a window that drops the
// conflicting answer names 8,900; one that keeps it past its reset names 15,000 after it.
func TestAConflictingAnswerNeverLowersTheCountAWindowNames(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	at := now
	counter := NewCounterWithClock(func() time.Time { return at })
	reset := now.Add(20 * time.Minute)
	if _, err := counter.Observe("7", Core, Bucket{Used: 8900, Limit: 15000, Reset: reset}); err != nil {
		t.Fatal(err)
	}
	at = now.Add(time.Minute)
	if _, err := counter.Observe("7", Core, Bucket{Used: 9000, Limit: 15000, Reset: now.Add(40 * time.Minute)}); err == nil {
		t.Fatal("an answer whose reset is 20 minutes from the window's was taken, want a conflict")
	}
	want := []Window{{Resource: Core, Limit: 15000, Remaining: 15000 - 9000, Used: 9000, Reset: reset}}
	if got := counter.Windows("7"); !reflect.DeepEqual(got, want) {
		t.Errorf("after a conflicting answer of 9,000 the windows are %+v, want %+v", got, want)
	}
	counter.mu.Lock()
	strongest, ok := counter.strongestLocked("7", Core)
	counter.mu.Unlock()
	if !ok || strongest.used != 9000 || !strongest.at.Equal(now.Add(time.Minute)) {
		t.Errorf("the strongest live count is %+v (%t), want 9,000 named at %v, when the conflicting answer came",
			strongest, ok, now.Add(time.Minute))
	}
	if _, err := counter.Observe("8", Core, Bucket{Used: 1, Limit: 15000, Reset: now.Add(31 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	refusalReset := at.Add(6 * time.Second)
	if _, err := counter.Observe("8", Core, Bucket{Used: 15000, Limit: 15000, Reset: refusalReset}); err == nil {
		t.Fatal("a refusal whose reset is 30 minutes from the window's was taken, want a conflict")
	}
	if got := counter.Windows("8"); len(got) != 1 || got[0].Used != 15000 {
		t.Errorf("before the refusal's reset installation 8's windows are %+v, want one at 15,000", got)
	}
	at = refusalReset
	if got := counter.Windows("8"); len(got) != 1 || got[0].Used != 1 {
		t.Errorf("at the refusal's reset installation 8's windows are %+v, want one at 1", got)
	}
}

// A conflicting answer holds the count it names until its own reset, whatever conflicting answer
// comes after it. Installation 7's REST window is at 8,900 with a reset 20 minutes off. A minute
// later an answer of 9,000 whose reset is 40 minutes off, and then one of 9,001 whose reset is 5
// minutes off, each conflict with the window. At 6 minutes, past the 9,001's reset, an answer of
// 8,900 names the window again: the window names 9,000, since the 9,000 answer's reset has not
// passed. The control: a Counter that keeps one conflict, the last, names 8,900.
func TestAConflictWhoseResetHasNotPassedStillHoldsTheCount(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	at := now
	counter := NewCounterWithClock(func() time.Time { return at })
	if _, err := counter.Observe("7", Core, Bucket{Used: 8900, Limit: 15000, Reset: now.Add(20 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	at = now.Add(time.Minute)
	for _, conflict := range []Bucket{
		{Used: 9000, Limit: 15000, Reset: now.Add(40 * time.Minute)},
		{Used: 9001, Limit: 15000, Reset: now.Add(5 * time.Minute)},
	} {
		if _, err := counter.Observe("7", Core, conflict); err == nil {
			t.Fatalf("an answer of %d whose reset is %v off was taken, want a conflict", conflict.Used, conflict.Reset.Sub(now))
		}
	}
	at = now.Add(6 * time.Minute)
	if _, err := counter.Observe("7", Core, Bucket{Used: 8900, Limit: 15000, Reset: now.Add(20 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if got := counter.Windows("7"); len(got) != 1 || got[0].Used != 9000 {
		t.Errorf("at T+6m, after the 9,001 conflict's reset, the windows are %+v, want 9,000 used: the 9,000 answer's"+
			" reset T+40m has not passed", got)
	}
}

// strongestAt reads counter's strongest live count of installation 7's REST core counter at the
// clock *at is set to.
func strongestAt(counter *Counter, at *time.Time, now time.Time) (observation, bool) {
	*at = now
	counter.mu.Lock()
	defer counter.mu.Unlock()
	return counter.strongestLocked("7", Core)
}

// The strongest live count is the highest used count among the answers whose own reset has not
// passed, each reset's count kept on its own, with the newest time an answer named that count.
// R2a's answers (8,900 at T+20m, then at T+1m 9,000 at T+40m and 9,001 at T+5m, then at T+6m 8,900
// at T+20m) leave 9,000 at T+40m, named at T+1m, at T+6m and at T+30m, and nothing at T+41m. An
// entry lives until its own reset, whatever higher count another reset names: 8,000 at T+50m and
// then 9,000 at T+10m leave 8,000 at T+11m. Of two equal counts, the one named last gives the time:
// 9,000 at T+20m named at T+1m and 9,000 at T+40m named at T+5m give T+5m. A lower answer at an
// entry's reset leaves its time, and an equal one moves it. Resets a second apart are two entries:
// 8,000 at R and 9,000 at R+1s leave 9,000 at R. A weaker count at another reset, named after a
// stronger one, leaves the stronger: 9,000 at T+36m and then 100 at T+12m leave 9,000, and Admit
// refuses at a ceiling of 9,000. An ordinary answer of 0 used adds no entry, and a reading of 0 at a
// reset still to come does. The controls: a Counter that answered the latest entry gives 8,900 or
// its time; one that answered the entry it added last gives 100 and admits; one that dropped an
// entry for a higher count at another reset gives nothing at T+11m; one that kept the older time of
// two equal counts gives T+1m; one whose lower answer moved the time gives the later time; one that
// merged nearby resets keeping the earlier gives nothing at R.
func TestStrongestAnswersTheHighestLiveCountAndItsTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	observe := func(counter *Counter, at *time.Time, when time.Time, used int, reset time.Time) {
		*at = when
		_, _ = counter.Observe("7", Core, Bucket{Used: used, Limit: 15000, Reset: reset})
	}
	fresh := func() (*Counter, *time.Time) {
		at := now
		return NewCounterWithClock(func() time.Time { return at }), &at
	}
	t.Run("the count of an answer whose reset has not passed", func(t *testing.T) {
		t.Parallel()
		counter, at := fresh()
		observe(counter, at, now, 8900, now.Add(20*time.Minute))
		observe(counter, at, now.Add(time.Minute), 9000, now.Add(40*time.Minute))
		observe(counter, at, now.Add(time.Minute), 9001, now.Add(5*time.Minute))
		observe(counter, at, now.Add(6*time.Minute), 8900, now.Add(20*time.Minute))
		for _, when := range []time.Duration{6 * time.Minute, 30 * time.Minute} {
			got, ok := strongestAt(counter, at, now.Add(when))
			if !ok || got.used != 9000 || !got.reset.Equal(now.Add(40*time.Minute)) || !got.at.Equal(now.Add(time.Minute)) {
				t.Errorf("at T+%v the strongest is %+v (%t), want 9,000 at T+40m named at T+1m", when, got, ok)
			}
		}
		if got, ok := strongestAt(counter, at, now.Add(41*time.Minute)); ok {
			t.Errorf("at T+41m the strongest is %+v, want none: every reset has passed", got)
		}
	})
	t.Run("each entry lives until its own reset", func(t *testing.T) {
		t.Parallel()
		counter, at := fresh()
		observe(counter, at, now, 8000, now.Add(50*time.Minute))
		observe(counter, at, now.Add(time.Minute), 9000, now.Add(10*time.Minute))
		if got, ok := strongestAt(counter, at, now.Add(11*time.Minute)); !ok || got.used != 8000 || !got.reset.Equal(now.Add(50*time.Minute)) {
			t.Errorf("at T+11m the strongest is %+v (%t), want 8,000 at T+50m", got, ok)
		}
	})
	t.Run("of equal counts the one named last", func(t *testing.T) {
		t.Parallel()
		counter, at := fresh()
		observe(counter, at, now.Add(time.Minute), 9000, now.Add(20*time.Minute))
		observe(counter, at, now.Add(5*time.Minute), 9000, now.Add(40*time.Minute))
		if got, ok := strongestAt(counter, at, now.Add(6*time.Minute)); !ok || got.used != 9000 || !got.at.Equal(now.Add(5*time.Minute)) {
			t.Errorf("the strongest of two 9,000 entries is %+v (%t), want the one named at T+5m", got, ok)
		}
	})
	t.Run("a lower answer leaves the time and an equal one moves it", func(t *testing.T) {
		t.Parallel()
		counter, at := fresh()
		reset := now.Add(30 * time.Minute)
		observe(counter, at, now, 9000, reset)
		observe(counter, at, now.Add(2*time.Minute), 8000, reset)
		if got, ok := strongestAt(counter, at, now.Add(2*time.Minute)); !ok || got.used != 9000 || !got.at.Equal(now) {
			t.Errorf("after a lower answer the strongest is %+v (%t), want 9,000 named at T", got, ok)
		}
		observe(counter, at, now.Add(3*time.Minute), 9000, reset)
		if got, ok := strongestAt(counter, at, now.Add(3*time.Minute)); !ok || got.used != 9000 || !got.at.Equal(now.Add(3*time.Minute)) {
			t.Errorf("after an equal answer the strongest is %+v (%t), want 9,000 named at T+3m", got, ok)
		}
	})
	t.Run("resets a second apart are two entries", func(t *testing.T) {
		t.Parallel()
		counter, at := fresh()
		reset := now.Add(30 * time.Minute)
		observe(counter, at, now, 8000, reset)
		observe(counter, at, now, 9000, reset.Add(time.Second))
		if got, ok := strongestAt(counter, at, reset); !ok || got.used != 9000 {
			t.Errorf("at R the strongest is %+v (%t), want the 9,000 whose reset is R+1s", got, ok)
		}
	})
	t.Run("a weaker count at another reset named after a stronger one leaves the stronger", func(t *testing.T) {
		t.Parallel()
		counter, at := fresh()
		observe(counter, at, now, 9000, now.Add(36*time.Minute))
		observe(counter, at, now, 100, now.Add(12*time.Minute))
		if got, ok := strongestAt(counter, at, now.Add(time.Minute)); !ok || got.used != 9000 || !got.reset.Equal(now.Add(36*time.Minute)) {
			t.Errorf("after 9,000 at T+36m and then 100 at T+12m the strongest is %+v (%t), want 9,000 at T+36m", got, ok)
		}
		ticket, res := counter.Admit("7", Core, func(Window) int { return 9000 }, time.Hour, false)
		if ticket != nil || res.Verdict != AtCeiling {
			t.Errorf("after 9,000 at T+36m and then 100 at T+12m Admit answered %v with a ticket %t, want AtCeiling and none",
				res.Verdict, ticket != nil)
		}
	})
	t.Run("a reading's 0 enters and an ordinary 0 does not", func(t *testing.T) {
		t.Parallel()
		counter, at := fresh()
		reset := now.Add(30 * time.Minute)
		observe(counter, at, now, 0, reset)
		if got, ok := strongestAt(counter, at, now); ok {
			t.Errorf("after an ordinary answer of 0 the strongest is %+v, want none", got)
		}
		counter.ObserveReading("7", Core, Bucket{Used: 0, Limit: 15000, Reset: reset})
		if got, ok := strongestAt(counter, at, now); !ok || got.used != 0 || !got.reset.Equal(reset) {
			t.Errorf("after a reading of 0 the strongest is %+v (%t), want 0 at R", got, ok)
		}
	})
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
