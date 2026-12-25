package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAnIdleGraphQLCounterOpensNoWindow(t *testing.T) {
	for _, idle := range []bool{false, true} {
		name := "control: a fixed GraphQL reset"
		if idle {
			name = "an idle GraphQL counter"
		}
		t.Run(name, func(t *testing.T) {
			start := time.Now().Truncate(time.Second)
			github, base := newRateReadingGitHub(t, start.Add(40*time.Minute), start.Add(time.Hour),
				rateInstallation{id: 101, owner: "acme", repository: "acme/widgets", coreUsed: 50, coreLimit: 15000, graphQLLimit: 5000})
			client := rateReadingClient(t, base, githubapp.WithRateCounter(githubrate.NewCounter()))
			clock := &steppedClock{at: start, passes: 3, between: func(pass int) {
				if !idle {
					return
				}
				github.change(func(installations []rateInstallation) []rateInstallation {
					installations[0].graphQLReset = start.Add(time.Duration(pass)*githubrate.Interval + time.Hour).Unix()
					return installations
				})
			}}
			var written logtest.Buffer
			lines := readPasses(t, client, &written, clock)
			if len(lines) != 3 {
				t.Fatalf("got %d lines, want 3: %s", len(lines), written.String())
			}
			for i, line := range lines {
				t.Logf("pass %d: error=%v graphql_used=%v graphql_reset=%v", i+1, line["error"], line["graphql_used"], line["graphql_reset"])
				if line["error"] != nil {
					t.Errorf("pass %d is an error line: %v", i+1, line["error"])
				}
				wantWindows(t, fmt.Sprintf("line %d", i+1), line, githubrate.GraphQL, nil)
			}
			if want := []time.Duration{githubrate.Interval, githubrate.Interval, githubrate.Interval}; !slices.Equal(clock.waits, want) {
				t.Errorf("the waits after the passes are %v, want %v: the idle reset's last minute never comes before the next pass", clock.waits, want)
			}
		})
	}
}
