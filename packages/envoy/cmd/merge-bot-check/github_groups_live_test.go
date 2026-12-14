package main

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runGroupsAgainst runs github-groups live against s, then replays its record, and answers the
// live exit, its output and the replay's exit.
func runGroupsAgainst(t *testing.T, s *groupsStandIn) (int, string, int) {
	t.Helper()
	server := httptest.NewServer(s.handler())
	defer server.Close()
	t.Setenv("GH_TOKEN", "test-installation-token")
	record := filepath.Join(t.TempDir(), "groups.json")
	args := []string{"github-groups", "--repo", "acme/spike", "--entries", "10", "--github-api", server.URL, "--record", record}
	if s.different {
		args = append(args, "--last-group-differs")
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	out := stdout.String() + stderr.String()
	stdout.Reset()
	stderr.Reset()
	args = []string{"github-groups", "--from-file", record}
	if s.different {
		args = append(args, "--last-group-differs")
	}
	replay := run(t.Context(), args, &stdout, &stderr)
	return code, out, replay
}

// fastGroupsBounds shortens the measurement's polls and bounds for a local stand-in.
func fastGroupsBounds(t *testing.T, wait time.Duration) {
	t.Helper()
	poll, checks, groups := githubGroupsPoll, requiredChecksWait, githubGroupsWait
	githubGroupsPoll, requiredChecksWait, githubGroupsWait = 5*time.Millisecond, wait, wait
	t.Cleanup(func() { githubGroupsPoll, requiredChecksWait, githubGroupsWait = poll, checks, groups })
}

func TestGithubGroupsLiveCreatesAndMeasuresTheWholeGroup(t *testing.T) {
	fastGroupsBounds(t, 30*time.Second)
	for _, tc := range []struct {
		different bool
		appID     int64
	}{{false, 5341240}, {true, 5341240}, {false, 1}, {false, 0}} {
		t.Run(fmt.Sprintf("different=%v/app=%d", tc.different, tc.appID), func(t *testing.T) {
			s := newGroupsStandIn(t, tc.different)
			s.appID = tc.appID
			s.emptyAfterAll = tc.different
			want := 0
			if tc.appID != queueWriterAppID {
				want = 3
			}
			code, out, replay := runGroupsAgainst(t, s)
			if code != want || replay != want {
				t.Fatalf("live exit %d, replay exit %d, want %d: %s", code, replay, want, out)
			}
			if s.postedEarly {
				t.Error("posted an earlier group's result before the final group existed")
			}
			if want == 0 {
				if s.opened != 10 || len(s.enqueued) != 10 || len(s.posted) != 10 {
					t.Fatalf("opened=%d enqueued=%v posted=%d", s.opened, s.enqueued, len(s.posted))
				}
			} else if s.opened != 1 || len(s.enqueued) != 0 || len(s.posted) != 0 {
				t.Fatalf("unverified App entered the queue: opened=%d enqueued=%v posted=%d", s.opened, s.enqueued, len(s.posted))
			}
		})
	}
}

// GitHub refuses to enter a pull request whose required check is still running (the live run of
// 2026-12-14). The checker waits, within requiredChecksWait, until every required check but
// merge-bot has succeeded at each head, from the App the ruleset pins, before it enters any.
func TestGithubGroupsLiveEntersOnlyAfterRequiredChecksSucceed(t *testing.T) {
	t.Run("pr-title arrives late at the last head", func(t *testing.T) {
		fastGroupsBounds(t, 30*time.Second)
		s := newGroupsStandIn(t, false)
		s.pinnedApp = 15368
		s.titleAfter[10] = 3
		code, out, replay := runGroupsAgainst(t, s)
		if code != 0 || replay != 0 || len(s.refused) != 0 || len(s.enqueued) != 10 || s.mergeTime.IsZero() {
			t.Fatalf("exit %d replay %d refused=%v enqueued=%v merged=%v: %s", code, replay, s.refused, s.enqueued, !s.mergeTime.IsZero(), out)
		}
	})
	for _, tc := range []struct {
		name, wantPR string
		setup        func(*groupsStandIn)
	}{
		{"pr-title never succeeds at one head", "#3", func(s *groupsStandIn) { s.titleAfter[3] = -1 }},
		{"newer pr-title failed after an older success", "#3", func(s *groupsStandIn) { s.newerFailed[3] = true }},
		// The ruleset pins Actions' App, and the only pr-title run is another App's.
		{"pr-title from an App the ruleset does not pin", "#1", func(s *groupsStandIn) { s.titleApp = queueWriterAppID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastGroupsBounds(t, 300*time.Millisecond)
			s := newGroupsStandIn(t, false)
			s.pinnedApp = 15368
			tc.setup(s)
			code, out, _ := runGroupsAgainst(t, s)
			if code != 3 || len(s.enqueued) != 0 || len(s.refused) != 0 || !strings.Contains(out, tc.wantPR) || !strings.Contains(out, "pr-title") {
				t.Fatalf("exit %d enqueued=%v refused=%v, want UNKNOWN naming the pull request and entering none: %s", code, s.enqueued, s.refused, out)
			}
		})
	}
}
