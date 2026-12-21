package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logtest"
)

// An answer on a second window of one counter is that window's reading, written on the line beside
// the window read before, for each counter. The first pass reads the counter at used 803 in a
// window that resets 20 minutes after the start, and the second at used 5477. In the control row
// GitHub's second answer names the same reset, so the line names one window. In the other it names
// a reset 27 minutes 35 seconds later, a second window: the line's <counter>_used and
// <counter>_reset are that answer's, the window it named, and <counter>_windows names the first
// window at 803 and the second at 5477. No line is a github_rate_conflict line.
func TestRateReadingWritesBothWindowsOfOneCounter(t *testing.T) {
	for _, resource := range []string{githubrate.Core, githubrate.GraphQL} {
		for _, second := range []bool{false, true} {
			name := "control: same window"
			if second {
				name = "an answer on a second window"
			}
			t.Run(resource+"/"+name, func(t *testing.T) {
				start := time.Now().Truncate(time.Second)
				held := start.Add(20 * time.Minute)
				answerReset := held
				if second {
					answerReset = held.Add(27*time.Minute + 35*time.Second)
				}
				github, base := newRateReadingGitHub(t, held, held,
					rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 803, coreLimit: 15000, graphQLUsed: 803, graphQLLimit: 15000})
				clock := &steppedClock{at: start, passes: 2, between: func(int) {
					github.change(func(installations []rateInstallation) []rateInstallation {
						if resource == githubrate.Core {
							installations[0].coreUsed = 5477
							installations[0].coreReset = answerReset.Unix()
						} else {
							installations[0].graphQLUsed = 5477
							installations[0].graphQLReset = answerReset.Unix()
						}
						return installations
					})
				}}
				client := rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounterWithClock(clock.clock().Now)))
				var written logtest.Buffer
				lines := readPasses(t, client, &written, clock)
				if len(lines) != 2 {
					t.Fatalf("got %d readings, want 2: %s", len(lines), written.String())
				}
				if lines[1]["error"] != nil || lines[1][resource+"_used"] != float64(5477) || lines[1][resource+"_reset"] != rfc3339(answerReset) {
					t.Errorf("the second line is %v, want no error and the answer's window: %s_used 5477, %s_reset %s", lines[1], resource, resource, rfc3339(answerReset))
				}
				// The reading's own calls are core calls: the listing and the workflows read at the
				// first pass, the workflows read alone at the second, which the remembered
				// repository spares a listing. It makes no GraphQL query.
				var want []lineWindow
				switch {
				case resource == githubrate.GraphQL && !second:
					want = []lineWindow{{Used: 5477, Limit: 15000, Reset: rfc3339(held)}}
				case resource == githubrate.GraphQL:
					want = []lineWindow{{Used: 803, Limit: 15000, Reset: rfc3339(held)}, {Used: 5477, Limit: 15000, Reset: rfc3339(answerReset)}}
				case !second:
					want = []lineWindow{{Used: 5477, Limit: 15000, Reset: rfc3339(held), Own: map[string]int{rateReadingCaller: 3}}}
				default:
					want = []lineWindow{
						{Used: 803, Limit: 15000, Reset: rfc3339(held), Own: map[string]int{rateReadingCaller: 2}},
						{Used: 5477, Limit: 15000, Reset: rfc3339(answerReset), Own: map[string]int{rateReadingCaller: 1}},
					}
				}
				wantWindows(t, "the second line", lines[1], resource, want)
				for _, line := range logtest.JSONLines(t, written.String()) {
					if line["msg"] == "github_rate_conflict" {
						t.Errorf("the reading wrote a github_rate_conflict line: %v", line)
					}
				}
			})
		}
	}
}
