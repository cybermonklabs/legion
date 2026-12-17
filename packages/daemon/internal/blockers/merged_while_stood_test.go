package blockers

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const windowBlocker = "OTHER-9"

// windowAt is 2026-12-13 at hour:minute UTC.
func windowAt(hour, minute int) time.Time {
	return time.Date(2026, 12, 13, hour, minute, 0, 0, time.UTC)
}

// windowEvent is one event of windowBlocker's Dispatch log, as Dispatch serves it.
func windowEvent(t *testing.T, seq int64, kind string, at time.Time, payload string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(intake.EventLogEntry{IssueKey: windowBlocker, Seq: seq, Type: kind, CreatedAt: at, Payload: json.RawMessage(payload)})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// windowIssue is the payload of an issue event that leaves the issue at status with no links.
func windowIssue(status string) string {
	return fmt.Sprintf(`{"status":%q,"external_links":[]}`, status)
}

// windowPull is the history of other/repo's pull request number from a branch of other/repo,
// opened at created onto trunk, trunk being the repository's default branch, and merged at merged
// where merged is not zero.
func windowPull(number int, created, merged time.Time) record.BlockerPRHistory {
	pull := record.BlockerPRHistory{Repo: "other/repo", HeadRepo: "other/repo", Number: number, CreatedAt: created, Base: "trunk", DefaultBranch: "trunk"}
	if !merged.IsZero() {
		pull.MergedAt = merged
		pull.Events = []record.BlockerPREvent{{Type: "merged", At: merged}, {Type: "closed", At: merged}}
	}
	return pull
}

// A started issue's cut on a done blocker is decided by one read of the blocker: merged when the
// blocker's work had merged at some moment of the window from the moment Dispatch showed it done at
// the cut's sequence to its first move from done after it, not merged when no moment shows it or
// the read cannot say for any reason a retry cannot change, and undecided while a retry can. The
// work merged at a moment by the rule that ends a wait (workMerged): each planned merge the read
// knows (record.BlockerWindowRead.Planned), from its branch of the blocker's repository, merged
// with no pull request from that branch there open; where the read knows no plan, one merge from
// any branch with no pull request of the blocker open.
func TestMergedWhileStood(t *testing.T) {
	t.Parallel()
	attributed := func(number int) string {
		return fmt.Sprintf(`{"from":null,"to":%q,"repo":"other/repo","number":%d,"source":"branch"}`, windowBlocker, number)
	}
	planned := func(branches ...string) []record.PlannedMerge {
		merges := make([]record.PlannedMerge, len(branches))
		for i, branch := range branches {
			merges[i] = record.PlannedMerge{Repo: "other/repo", Branch: branch}
		}
		return merges
	}
	from := func(pull record.BlockerPRHistory, repo, branch string) record.BlockerPRHistory {
		pull.Repo, pull.HeadRepo, pull.Branch = repo, repo, branch
		return pull
	}
	for _, tc := range []struct {
		name    string
		change  func(t *testing.T, read *record.BlockerWindowRead, cut *record.BlockerCut)
		merged  bool
		decided bool
	}{
		{name: "merged before the stand and closed", merged: true, decided: true},
		{name: "open at the stand and merged inside the window", merged: true, decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Pulls = []record.BlockerPRHistory{windowPull(7, windowAt(11, 0), windowAt(13, 30))}
			}},
		{name: "merged at the stand with a later pull request open at the reopen", merged: true, decided: true,
			change: func(t *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Events[2] = windowEvent(t, 3, "issue.pull_request_attribution_changed", windowAt(13, 0), attributed(8))
				read.CurrentPulls = append(read.CurrentPulls, record.BlockerPullRequest{Repo: "other/repo", Number: 8})
				read.Pulls = append(read.Pulls, windowPull(8, windowAt(11, 45), time.Time{}))
			}},
		{name: "open through the reopen", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Pulls = []record.BlockerPRHistory{windowPull(7, windowAt(11, 0), time.Time{})}
			}},
		{name: "merged beside a second pull request open through the window", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.CurrentPulls = append(read.CurrentPulls, record.BlockerPullRequest{Repo: "other/repo", Number: 8})
				read.Pulls = append(read.Pulls, windowPull(8, windowAt(11, 30), time.Time{}))
			}},
		{name: "merged into another branch", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Pulls[0].Base = "legion/OTHER-3"
			}},
		{name: "merged before the blocker's last reopen before the stand", decided: true,
			change: func(t *testing.T, read *record.BlockerWindowRead, cut *record.BlockerCut) {
				read.Events = []json.RawMessage{
					windowEvent(t, 1, "issue.created", windowAt(8, 0), windowIssue("todo")),
					windowEvent(t, 2, "issue.closed", windowAt(10, 0), windowIssue("done")),
					windowEvent(t, 3, "issue.updated", windowAt(11, 30), windowIssue("in_progress")),
					windowEvent(t, 4, "issue.closed", windowAt(12, 30), windowIssue("done")),
					windowEvent(t, 5, "issue.updated", windowAt(14, 0), windowIssue("in_progress")),
				}
				read.CurrentSeq, cut.Seq = 5, 4
				read.Pulls = []record.BlockerPRHistory{windowPull(7, windowAt(10, 30), windowAt(11, 0))}
			}},
		{name: "a merge at the second of the reopen", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Pulls = []record.BlockerPRHistory{windowPull(7, windowAt(11, 0), windowAt(14, 0))}
			}},
		{name: "a recorded pull request opened after the reopen", merged: true, decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Recorded = []record.BlockerPullRequest{{Repo: "other/repo", Number: 9}}
				read.Pulls = append(read.Pulls, windowPull(9, windowAt(15, 0), time.Time{}))
			}},
		{name: "a link at the cut's sequence", merged: true, decided: true,
			change: func(t *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.CurrentPulls = nil
				read.Events[1] = windowEvent(t, 2, "issue.closed", windowAt(12, 30),
					`{"status":"done","external_links":[{"url":"https://github.com/other/repo/pull/7"}]}`)
			}},
		{name: "no pull request named at any moment", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.CurrentPulls = nil
			}},
		{name: "a status at the cut that is not done", decided: true,
			change: func(_ *testing.T, _ *record.BlockerWindowRead, cut *record.BlockerCut) {
				cut.Seq = 1
			}},
		{name: "a gap in the log", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Events = append(read.Events[:2:2], read.Events[3])
			}},
		{name: "a log that ends before Dispatch's answer", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.CurrentSeq = 5
			}},
		{name: "a Dispatch that names no pull requests", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.CurrentKnown = false
			}},
		{name: "an unreadable candidate", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Pulls[0].Unreadable = true
			}},
		{name: "a merged candidate with no default branch", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Pulls[0].DefaultBranch = ""
			}},
		{name: "a read that failed",
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Complete = false
			}},
		{name: "no move from done after the cut",
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Events, read.CurrentSeq = read.Events[:3], 3
			}},
		{name: "a candidate with no history",
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Pulls = nil
			}},
		{name: "the first of two planned merges", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = planned("legion/OTHER-9.a", "legion/OTHER-9.b")
				read.Pulls[0].Branch = "legion/OTHER-9.a"
			}},
		{name: "both planned merges", merged: true, decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = planned("legion/OTHER-9.a", "legion/OTHER-9.b")
				read.Pulls[0].Branch = "legion/OTHER-9.a"
				read.CurrentPulls = append(read.CurrentPulls, record.BlockerPullRequest{Repo: "other/repo", Number: 8})
				read.Pulls = append(read.Pulls, from(windowPull(8, windowAt(11, 10), windowAt(12, 10)), "other/repo", "legion/OTHER-9.b"))
			}},
		{name: "a planned merge beside a pull request open through the window from a branch no planned merge works on", merged: true, decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = planned("legion/OTHER-9")
				read.Pulls[0].Branch = "legion/OTHER-9"
				read.CurrentPulls = append(read.CurrentPulls, record.BlockerPullRequest{Repo: "other/repo", Number: 8})
				read.Pulls = append(read.Pulls, from(windowPull(8, windowAt(11, 30), time.Time{}), "other/repo", "docs-follow-up"))
			}},
		{name: "the planned branch's name merged in another repository", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = planned("legion/OTHER-9")
				read.Pulls[0].Branch = "docs-follow-up"
				read.CurrentPulls = append(read.CurrentPulls, record.BlockerPullRequest{Repo: "another/repo", Number: 8})
				read.Pulls = append(read.Pulls, from(windowPull(8, windowAt(11, 10), windowAt(12, 0)), "another/repo", "legion/OTHER-9"))
			}},
		{name: "a planned merge whose repository the read did not name", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = []record.PlannedMerge{{Branch: "legion/OTHER-9"}}
				read.Pulls[0].Branch = "legion/OTHER-9"
			}},
		{name: "the planned branch's name merged from a fork's branch", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = planned("legion/OTHER-9")
				read.Pulls[0].Branch, read.Pulls[0].HeadRepo = "legion/OTHER-9", "someone/repo"
			}},
		{name: "control: the planned branch merged from the blocker's own branch", merged: true, decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = planned("legion/OTHER-9")
				read.Pulls[0].Branch = "legion/OTHER-9"
			}},
		{name: "the planned merge in the other name of the blocker's renamed repository", merged: true, decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = []record.PlannedMerge{{Repo: "other/old-repo", Branch: "legion/OTHER-9", Partner: "other/repo"}}
				read.Pulls[0].Branch = "legion/OTHER-9"
			}},
		{name: "control: the planned merge in another name with no rename configured", decided: true,
			change: func(_ *testing.T, read *record.BlockerWindowRead, _ *record.BlockerCut) {
				read.Planned = []record.PlannedMerge{{Repo: "other/old-repo", Branch: "legion/OTHER-9"}}
				read.Pulls[0].Branch = "legion/OTHER-9"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := record.BlockerWindowRead{Blocker: windowBlocker, CurrentSeq: 4, CurrentKnown: true, Complete: true,
				Events: []json.RawMessage{
					windowEvent(t, 1, "issue.created", windowAt(9, 0), windowIssue("in_progress")),
					windowEvent(t, 2, "issue.closed", windowAt(12, 30), windowIssue("done")),
					windowEvent(t, 3, "comment.created", windowAt(13, 0), `{}`),
					windowEvent(t, 4, "issue.updated", windowAt(14, 0), windowIssue("in_progress")),
				},
				CurrentPulls: []record.BlockerPullRequest{{Repo: "other/repo", Number: 7}},
				Pulls:        []record.BlockerPRHistory{windowPull(7, windowAt(11, 0), windowAt(12, 0))}}
			cut := record.BlockerCut{Dependent: "LEGION-2", Blocker: windowBlocker, Generation: 1, Seq: 2}
			if tc.change != nil {
				tc.change(t, &read, &cut)
			}
			if merged, decided := MergedWhileStood(read, cut); merged != tc.merged || decided != tc.decided {
				t.Fatalf("MergedWhileStood = merged %t, decided %t; want merged %t, decided %t", merged, decided, tc.merged, tc.decided)
			}
		})
	}
	t.Run("two cuts at different sequences decided from one read", func(t *testing.T) {
		t.Parallel()
		read := record.BlockerWindowRead{Blocker: windowBlocker, CurrentSeq: 5, CurrentKnown: true, Complete: true,
			Events: []json.RawMessage{
				windowEvent(t, 1, "issue.created", windowAt(8, 0), windowIssue("todo")),
				windowEvent(t, 2, "issue.closed", windowAt(9, 0), windowIssue("done")),
				windowEvent(t, 3, "issue.updated", windowAt(10, 0), windowIssue("in_progress")),
				windowEvent(t, 4, "issue.closed", windowAt(12, 30), windowIssue("done")),
				windowEvent(t, 5, "issue.updated", windowAt(14, 0), windowIssue("in_progress")),
			},
			CurrentPulls: []record.BlockerPullRequest{{Repo: "other/repo", Number: 7}},
			Pulls:        []record.BlockerPRHistory{windowPull(7, windowAt(8, 30), windowAt(11, 0))}}
		early := record.BlockerCut{Dependent: "LEGION-2", Blocker: windowBlocker, Generation: 1, Seq: 2}
		late := record.BlockerCut{Dependent: "LEGION-3", Blocker: windowBlocker, Generation: 1, Seq: 4}
		if merged, decided := MergedWhileStood(read, early); merged || !decided {
			t.Fatalf("the cut at 2 = merged %t, decided %t; want decided not merged: the pull request was open until the reopen at 3", merged, decided)
		}
		if merged, decided := MergedWhileStood(read, late); !merged || !decided {
			t.Fatalf("the cut at 4 = merged %t, decided %t; want merged: the merge at 11:00 came after the reopen at 3", merged, decided)
		}
	})
}
