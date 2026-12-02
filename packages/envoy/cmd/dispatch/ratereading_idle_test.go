package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/logtest"
)

// GitHub names an idle hourly counter's reset an hour after each answer (GET /rate_limit, used 0).
// An installation nobody spends GraphQL on is read every Interval. Control: a fixed reset.
func TestRateReadingIdleGraphQLCounterHasNoConflict(t *testing.T) {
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
			clock := &passClock{fake: clocktest.New(start), passes: 3, between: func(pass int) {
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
			}
			conflicts := 0
			for _, line := range logtest.JSONLines(t, written.String()) {
				if line["msg"] == githubrate.ConflictMsg {
					conflicts++
				}
			}
			if conflicts != 0 {
				t.Errorf("got %d conflict records, want 0: %s", conflicts, written.String())
			}
		})
	}
}
