package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// A conflicting answer remains rate evidence even when the normal reading holds a lower window.
func TestRateReadingLogsConflictingAnswer(t *testing.T) {
	for _, resource := range []string{githubrate.Core, githubrate.GraphQL} {
		for _, conflict := range []bool{false, true} {
			name := "control: same window"
			if conflict {
				name = "a non-idle conflict"
			}
			t.Run(resource+"/"+name, func(t *testing.T) {
				start := time.Now().Truncate(time.Second)
				held := start.Add(20 * time.Minute)
				answerReset := held
				if conflict {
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
				wantUsed := float64(5477)
				if conflict {
					wantUsed = 803
				}
				if lines[1]["error"] != nil || lines[1][resource+"_used"] != wantUsed || lines[1][resource+"_reset"] != held.UTC().Format(time.RFC3339) {
					t.Fatalf("the normal reading lost its accepted window: %v", lines[1])
				}
				conflicts := 0
				for _, line := range logtest.JSONLines(t, written.String()) {
					if line["msg"] != githubrate.ConflictMsg {
						continue
					}
					conflicts++
					if _, hasError := line["error"]; hasError || line["conflict"] == nil || line["conflict"] == "" {
						t.Errorf("a conflict must have conflict text and no error field: %v", line)
					}
					if line["counter"] != resource || line[resource+"_used"] != float64(5477) || line[resource+"_limit"] != float64(15000) || line[resource+"_reset"] != answerReset.UTC().Format(time.RFC3339) {
						t.Errorf("the conflict must carry the raw answer, not the held counter: %v", line)
					}
					for _, field := range []string{"program", "process", "app_id", "owner", "installation_id"} {
						if line[field] == nil || line[field] == "" || line[field] != lines[1][field] {
							t.Errorf("conflict identity %s = %v, reading identity = %v", field, line[field], lines[1][field])
						}
					}
				}
				wantConflicts := 0
				if conflict {
					wantConflicts = 1
				}
				if conflicts != wantConflicts {
					t.Fatalf("got %d conflict records, want %d: %s", conflicts, wantConflicts, written.String())
				}
			})
		}
	}
}
