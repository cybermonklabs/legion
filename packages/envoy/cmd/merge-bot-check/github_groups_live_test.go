package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// runGroupsAgainst runs github-groups live against s, then replays its record, and answers the
// live exit, its output and the replay's exit.
func runGroupsAgainst(t *testing.T, s *groupsStandIn) (int, string, int) {
	t.Helper()
	return runGroupsAgainstContext(t, t.Context(), s)
}

func runGroupsAgainstContext(t *testing.T, ctx context.Context, s *groupsStandIn) (int, string, int) {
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
	code := run(ctx, args, &stdout, &stderr)
	out := stdout.String() + stderr.String()
	stdout.Reset()
	stderr.Reset()
	args = []string{"github-groups", "--from-file", record}
	if s.different {
		args = append(args, "--last-group-differs")
	}
	replay := run(ctx, args, &stdout, &stderr)
	return code, out, replay
}

// fastGroupsBounds shortens the measurement's polls and bounds for a local stand-in.
func fastGroupsBounds(t *testing.T, wait time.Duration) {
	t.Helper()
	poll, checks, groups := githubGroupsPoll, requiredChecksWait, githubGroupsWait
	githubGroupsPoll, requiredChecksWait, githubGroupsWait = 5*time.Millisecond, wait, wait
	t.Cleanup(func() { githubGroupsPoll, requiredChecksWait, githubGroupsWait = poll, checks, groups })
}

// The scratch repository is judged by the name and id GitHub answers for it, before any write: a
// name GitHub resolves to cybermonklabs/legion, by full name or by id, and a name it answers as
// another repository are refused with no write made. A write GitHub redirects is never sent on, so
// a renamed repository's 307 cannot carry a write to legion.
func TestGithubGroupsLiveGuardsTheScratchRepository(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(*groupsStandIn)
		message string
	}{
		{"an old name that resolves to legion", func(s *groupsStandIn) { s.repoAs, s.repoID = "cybermonklabs/legion", 1146927990 }, "is cybermonklabs/legion"},
		{"legion's id under another name", func(s *groupsStandIn) { s.repoAs, s.repoID = "acme/spike", 1146927990 }, "is cybermonklabs/legion"},
		{"a name GitHub answers as another repository", func(s *groupsStandIn) { s.repoAs = "acme/renamed" }, "GitHub answers acme/spike as acme/renamed"},
		{"a write GitHub redirects", func(s *groupsStandIn) { s.redirectWrite = true }, "refusing GitHub's redirect of a write"},
		{"a disabled merge-queue ruleset", func(s *groupsStandIn) { s.enforcement = "disabled" }, "enforcement is disabled, not active"},
		{"an evaluate-only merge-queue ruleset", func(s *groupsStandIn) { s.enforcement = "evaluate" }, "enforcement is evaluate, not active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastGroupsBounds(t, 30*time.Second)
			s := newGroupsStandIn(t, false)
			tc.set(s)
			code, out, _ := runGroupsAgainst(t, s)
			wantWrites := 0
			if s.redirectWrite {
				wantWrites = 1 // the write GitHub answered 307, never sent on
			}
			if code != 3 || s.writes != wantWrites || s.legionHits != 0 || len(s.enqueued) != 0 || !strings.Contains(out, tc.message) {
				t.Fatalf("exit %d after %d writes, %d reaching legion, entries %v; want UNKNOWN naming %q and no write sent on: %s", code, s.writes, s.legionHits, s.enqueued, tc.message, out)
			}
		})
	}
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

// A pull request whose head, as GitHub reads it back, is not the commit the run created is
// refused before any check is posted or any entry made: the run measures only its own commits.
func TestGithubGroupsLiveRefusesAPullRequestWhoseHeadIsNotTheRunsCommit(t *testing.T) {
	fastGroupsBounds(t, 30*time.Second)
	s := newGroupsStandIn(t, false)
	s.foreignHead = 1
	code, out, _ := runGroupsAgainst(t, s)
	if code != 3 || len(s.posted) != 0 || len(s.enqueued) != 0 || !strings.Contains(out, "#1's head someone-elses-commit is not the commit head-1 the run created") {
		t.Fatalf("exit %d posted=%d enqueued=%v, want UNKNOWN naming #1 and no check or entry: %s", code, len(s.posted), s.enqueued, out)
	}
}

// The live path times each entry by its AddedToMergeQueueEvent and each pull request by its merge:
// a merge 6 minutes after the last entry fails, live and on replay.
func TestGithubGroupsLiveFailsAMergeLongAfterTheLastEntry(t *testing.T) {
	fastGroupsBounds(t, 30*time.Second)
	s := newGroupsStandIn(t, false)
	s.mergeDelay = 6 * time.Minute
	code, out, replay := runGroupsAgainst(t, s)
	if code != 1 || replay != 1 || !strings.Contains(out, "from the last entry") {
		t.Fatalf("live exit %d, replay exit %d, want 1 naming the last entry: %s", code, replay, out)
	}
}

// A failed head leaves and GitHub rebuilds the merge groups for the remaining entries. The
// different-tree control must keep posting failure until every entered pull request leaves.
func TestGithubGroupsLiveControlOutlastsRebuiltGroups(t *testing.T) {
	fastGroupsBounds(t, time.Hour)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s := newGroupsStandIn(t, true)
	code, out, replay := runGroupsAgainstContext(t, ctx, s)
	if code != 0 || replay != 0 || len(s.queue) != 0 || !s.mergeTime.IsZero() {
		t.Fatalf("exit %d replay %d queued=%v merged=%v: %s", code, replay, s.queue, !s.mergeTime.IsZero(), out)
	}
	rebuilt := 0
	for sha, conclusion := range s.posted {
		if conclusion != "failure" {
			t.Errorf("control posted %s on %s", conclusion, sha)
		}
		if strings.HasPrefix(sha, "group-g") {
			rebuilt++
		}
	}
	if s.generation != 10 || rebuilt == 0 || len(s.dequeued) != 0 {
		t.Fatalf("generation=%d rebuilt posts=%d dequeued=%v, want every entry gone through rebuilt groups", s.generation, rebuilt, s.dequeued)
	}
}

func TestGithubGroupsLiveDequeuesWhatItEnteredOnExit(t *testing.T) {
	fastGroupsBounds(t, 600*time.Millisecond)
	s := newGroupsStandIn(t, true)
	s.keepFailed = true
	code, out, _ := runGroupsAgainst(t, s)
	slices.Sort(s.dequeued)
	if code != 3 || len(s.queue) != 0 || !slices.Equal(s.dequeued, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) || !strings.Contains(out, "did not finish") {
		t.Fatalf("exit %d queued=%v dequeued=%v: %s", code, s.queue, s.dequeued, out)
	}
}

func TestGithubGroupsLiveReportsDeadlineDuringQueueRead(t *testing.T) {
	fastGroupsBounds(t, 600*time.Millisecond)
	s := newGroupsStandIn(t, true)
	s.blockQueueOnce = true
	code, out, _ := runGroupsAgainst(t, s)
	slices.Sort(s.dequeued)
	if code != 3 || len(s.queue) != 0 || !slices.Equal(s.dequeued, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) || !strings.Contains(out, "merge queue measurement did not finish") {
		t.Fatalf("exit %d queued=%v dequeued=%v: %s", code, s.queue, s.dequeued, out)
	}
}

func TestGithubGroupsLivePreservesQueueReadFailureBeforeDeadline(t *testing.T) {
	fastGroupsBounds(t, 30*time.Second)
	s := newGroupsStandIn(t, true)
	s.failQueueOnce = true
	code, out, _ := runGroupsAgainst(t, s)
	slices.Sort(s.dequeued)
	if code != 3 || len(s.queue) != 0 || !slices.Equal(s.dequeued, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) || !strings.Contains(out, "HTTP 503") || strings.Contains(out, "did not finish") {
		t.Fatalf("exit %d queued=%v dequeued=%v: %s", code, s.queue, s.dequeued, out)
	}
}

// A null queue entry list is unreadable, not evidence that the queue became empty.
func TestGithubGroupsLiveNullQueueIsUnknown(t *testing.T) {
	fastGroupsBounds(t, 600*time.Millisecond)
	s := newGroupsStandIn(t, true)
	s.nullEmptyQueue = true
	code, out, _ := runGroupsAgainst(t, s)
	if code != 3 || !strings.Contains(out, "queue") {
		t.Fatalf("exit %d, want UNKNOWN naming the unreadable queue: %s", code, out)
	}
}

func TestGithubGroupsLiveCleansUpAfterPartialEnqueue(t *testing.T) {
	fastGroupsBounds(t, 600*time.Millisecond)
	s := newGroupsStandIn(t, false)
	s.failEnqueueAt = 3
	code, _, _ := runGroupsAgainst(t, s)
	slices.Sort(s.dequeued)
	if code != 3 || len(s.queue) != 0 || !slices.Equal(s.dequeued, []int{1, 2}) {
		t.Fatalf("exit=%d remaining=%v dequeued=%v, want both successful entries removed", code, s.queue, s.dequeued)
	}
}
