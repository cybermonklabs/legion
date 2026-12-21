package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logtest"
)

// GitHub keeps several core windows of one installation at once, the endpoint choosing which one
// charges a call, and each reading line names every live window with the process's own calls in
// it. Installation 101's workflows read and repository listing land on window X, which resets 15
// minutes after the start, at used 5076, and a read of a pull request lands on window Y, which
// resets 22 minutes after the start, at used 803. Y lies more than githubrate.ResetDrift after X,
// so the Counter keeps them apart. The API reads a pull request once before the first pass. The
// first line names X, then Y, each with its used count, limit, reset and own calls, the API's call
// on Y; its core_own is the sum of both windows' own calls, and its core_reset is X's, the window
// the reading's own answer named. The reading takes a line in the last minute of each window: the
// regular pass ten minutes in, then X's last minute, then Y's, and then the interval again. Before
// Y's last-minute pass GitHub's answers name X's next window, which resets 75 minutes after the
// start; that line names Y, with the API's call, and the new window, X having reset.
func TestRateReadingLinesNameEveryLiveWindow(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	x, y, nextX := start.Add(15*time.Minute), start.Add(22*time.Minute), start.Add(75*time.Minute)
	github, base := newRateReadingGitHub(t, x, start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 5076, coreLimit: 15000, graphQLUsed: 10, graphQLLimit: 5000})
	github.mu.Lock()
	github.secondReset, github.secondUsed = y, 803
	github.mu.Unlock()
	clock := &steppedClock{at: start, passes: 4, between: func(pass int) {
		if pass != 3 {
			return
		}
		github.change(func(installations []rateInstallation) []rateInstallation {
			installations[0].coreReset = nextX.Unix()
			return installations
		})
	}}
	client := rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounterWithClock(clock.clock().Now)))

	api := githubrate.WithCaller(t.Context(), "api")
	token, err := client.Token(api, 101)
	if err != nil {
		t.Fatalf("mint installation 101's token: %v", err)
	}
	if _, status, header, err := client.Read(api, token, "/repos/acme/widgets/pulls/1"); err != nil || status != http.StatusOK || header.Get("X-RateLimit-Reset") != fmt.Sprint(y.Unix()) {
		t.Fatalf("the API's read of a pull request answered status %d, reset %q, %v; want 200 on window Y", status, header.Get("X-RateLimit-Reset"), err)
	}

	var written logtest.Buffer
	lines := readPasses(t, client, &written, clock)
	if len(lines) != 4 {
		t.Fatalf("got %d readings, want four: %s", len(lines), written.String())
	}
	for i, line := range lines {
		if line["error"] != nil {
			t.Errorf("line %d is an error line: %v", i+1, line)
		}
	}
	first := lines[0]
	wantWindows(t, "line 1", first, githubrate.Core, []lineWindow{
		{Used: 5076, Limit: 15000, Reset: rfc3339(x), Own: map[string]int{rateReadingCaller: 2}},
		{Used: 803, Limit: 15000, Reset: rfc3339(y), Own: map[string]int{"api": 1}},
	})
	if got, want := fmt.Sprint(first["core_own"]), fmt.Sprint(counts(map[string]int{rateReadingCaller: 2, "api": 1})); got != want {
		t.Errorf("line 1's core_own is %s, want %s, the sum of both windows' own calls", got, want)
	}
	if first["core_reset"] != rfc3339(x) || first["core_used"] != float64(5076) || first["before_reset"] != false {
		t.Errorf("line 1 is %v, want core_reset %s and core_used 5076, X's, and before_reset false", first, rfc3339(x))
	}
	if want := []time.Duration{10 * time.Minute, 4*time.Minute + 15*time.Second, 7 * time.Minute, 10 * time.Minute}; !slices.Equal(clock.waits, want) {
		t.Errorf("the waits after the passes are %v, want %v: the interval, X's last minute, Y's last minute, the interval", clock.waits, want)
	}
	if lines[1]["before_reset"] != false {
		t.Errorf("line 2, the regular pass, says before_reset: %v", lines[1])
	}
	if third := lines[2]; third["before_reset"] != true || third["core_reset"] != rfc3339(x) {
		t.Errorf("line 3 is %v, want X's reading in its last minute: before_reset true, core_reset %s", third, rfc3339(x))
	}
	last := lines[3]
	if last["before_reset"] != true {
		t.Errorf("line 4 is %v, want the reading in Y's last minute: before_reset true", last)
	}
	wantWindows(t, "line 4", last, githubrate.Core, []lineWindow{
		{Used: 803, Limit: 15000, Reset: rfc3339(y), Own: map[string]int{"api": 1}},
		{Used: 5076, Limit: 15000, Reset: rfc3339(nextX), Own: map[string]int{rateReadingCaller: 1}},
	})
}

// lineWindow is one entry of a reading line's core_windows or graphql_windows.
type lineWindow struct {
	Used  int            `json:"used"`
	Limit int            `json:"limit"`
	Reset string         `json:"reset"`
	Own   map[string]int `json:"own"`
}

// windowsOf is line's <counter>_windows decoded, and present is whether the line carries it.
func windowsOf(t *testing.T, line map[string]any, counter string) (windows []lineWindow, present bool) {
	t.Helper()
	field, present := line[counter+"_windows"]
	if !present {
		return nil, false
	}
	encoded, err := json.Marshal(field)
	if err != nil {
		t.Fatalf("encode %s_windows again: %v", counter, err)
	}
	if err := json.Unmarshal(encoded, &windows); err != nil {
		t.Fatalf("%s_windows is %s, not a list of windows: %v", counter, encoded, err)
	}
	return windows, true
}

// wantWindows reports an error unless line, what the error names, carries <counter>_windows as
// want: each window's used count, limit, reset and own calls, in order, an own of none matching
// nil.
func wantWindows(t *testing.T, what string, line map[string]any, counter string, want []lineWindow) {
	t.Helper()
	got, present := windowsOf(t, line, counter)
	if !present {
		t.Errorf("%s carries no %s_windows, want %+v: %v", what, counter, want, line)
		return
	}
	if !slices.EqualFunc(got, want, func(a, b lineWindow) bool {
		return a.Used == b.Used && a.Limit == b.Limit && a.Reset == b.Reset && maps.Equal(a.Own, b.Own)
	}) {
		t.Errorf("%s's %s_windows is %+v, want %+v", what, counter, got, want)
	}
}

// rfc3339 is at as a reading line writes a reset: RFC 3339 in UTC.
func rfc3339(at time.Time) string {
	return at.UTC().Format(time.RFC3339)
}

// A reading that reads no counter still keeps the last minute of every window the process's own
// calls hold. The API reads a pull request on window Y, five minutes after the start; GitHub then
// refuses installation 101's token, so the first pass reads no counter and its line carries the
// failure. The next pass is due in Y's last minute, 4 min 15 s on, not the interval later: the
// counter's windows are read whether or not a probe was answered (githubrate.Resets.Read).
func TestARateReadingThatReadsNoCounterKeepsTheWindowsItsCallsHold(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	x, y := start.Add(30*time.Minute), start.Add(5*time.Minute)
	github, base := newRateReadingGitHub(t, x, start.Add(time.Hour),
		rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 5076, coreLimit: 15000, graphQLUsed: 10, graphQLLimit: 5000,
			tokenLife: time.Second})
	github.mu.Lock()
	github.secondReset, github.secondUsed = y, 803
	github.mu.Unlock()
	clock := &steppedClock{at: start, passes: 2}
	client := rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounterWithClock(clock.clock().Now)))

	api := githubrate.WithCaller(t.Context(), "api")
	token, err := client.Token(api, 101)
	if err != nil {
		t.Fatalf("mint installation 101's token: %v", err)
	}
	if _, status, header, err := client.Read(api, token, "/repos/acme/widgets/pulls/1"); err != nil || status != http.StatusOK || header.Get("X-RateLimit-Reset") != fmt.Sprint(y.Unix()) {
		t.Fatalf("the API's read of a pull request answered status %d, reset %q, %v; want 200 on window Y", status, header.Get("X-RateLimit-Reset"), err)
	}
	github.change(failing(101, mintRefused))

	var written logtest.Buffer
	lines := readPasses(t, client, &written, clock)
	if len(lines) != 2 || lines[0]["error"] == nil {
		t.Fatalf("got readings %v, want two, the first carrying the refused token's failure: %s", lines, written.String())
	}
	if want := 4*time.Minute + 15*time.Second; len(clock.waits) == 0 || clock.waits[0] != want {
		t.Errorf("the waits after the passes are %v, want the first %s: Y's last minute", clock.waits, want)
	}
}
