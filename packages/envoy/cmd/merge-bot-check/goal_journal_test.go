package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func goalJournalRowOf(t *testing.T, r *goalRecord, number int) int {
	t.Helper()
	for i, row := range r.Journal {
		for _, layer := range row.Layers {
			if layer.Number == number {
				return i
			}
		}
	}
	t.Fatalf("no journal row of #%d", number)
	return -1
}

func goalStagingJobs(ci job) []job {
	return []job{
		{ID: 41, Name: "prepare-packages", HeadSHA: ci.HeadSHA, Status: "completed", Conclusion: "skipped"},
		ci,
		{ID: 42, Name: "package-part", HeadSHA: ci.HeadSHA, Status: "completed", Conclusion: "skipped"},
	}
}

func TestGoalReplaysStagingCIWithSkippedPackages(t *testing.T) {
	t.Parallel()
	actions := fixtureActions(t)
	run := workflowRun{ID: 101, Event: "push", HeadBranch: "automation/merge-bot/019b0234-1234-7000-8000-000000000001/1", HeadSHA: oneJobFixtureSHA, Path: workflowPath(actions.Workflow), Attempt: 1, Status: "completed", Conclusion: "success"}
	ci := job{ID: 31, Name: "ci", HeadSHA: run.HeadSHA, Status: "completed", Conclusion: "success"}
	for _, tc := range []struct {
		name string
		edit func(*runEvidence)
		pass bool
	}{
		{"ci first", func(e *runEvidence) { e.Jobs[0], e.Jobs[1] = e.Jobs[1], e.Jobs[0] }, true},
		{"ci last", func(e *runEvidence) { e.Jobs[2], e.Jobs[1] = e.Jobs[1], e.Jobs[2] }, true},
		{"pull request", func(e *runEvidence) { e.Run.Event = "pull_request" }, false},
		{"main push", func(e *runEvidence) { e.Run.HeadBranch = "main" }, false},
		{"another workflow", func(e *runEvidence) { e.Run.Path = workflowPath("main-cache.yaml") }, false},
		{"missing run head", func(e *runEvidence) { e.Run.HeadSHA = "" }, false},
		{"all jobs on another head", func(e *runEvidence) { e.Run.HeadSHA = "other" }, false},
		{"one sibling on another head", func(e *runEvidence) { e.Jobs[2].HeadSHA = "other" }, false},
		{"a package job ran", func(e *runEvidence) { e.Jobs[0].Conclusion = "success" }, false},
		{"no ci", func(e *runEvidence) { e.Jobs = slices.Delete(e.Jobs, 1, 2) }, false},
		{"ci-ok instead of ci", func(e *runEvidence) { e.Jobs[1].Name = "ci-ok" }, false},
		{"additional ci-ok", func(e *runEvidence) { e.Jobs = append(e.Jobs, job{Name: "ci-ok"}) }, false},
		{"a sole ci on another head", func(e *runEvidence) {
			e.Jobs = []job{ci}
			e.Run.HeadSHA = "other"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := runEvidence{Run: run, Jobs: goalStagingJobs(ci)}
			tc.edit(&evidence)
			var out result
			goalCheckEvidence(&goalRecord{Actions: actions}, landedRecord{Evidence: evidence}, "the landing", nil, &out)
			if len(out.failures) != 0 || (len(out.unknown) == 0) != tc.pass {
				t.Fatalf("replayed evidence = %+v, want pass %v", out, tc.pass)
			}
			evidence.Run.Conclusion = "failure"
			for index := range evidence.Jobs {
				if evidence.Jobs[index].Name == "ci" {
					evidence.Jobs[index].Conclusion = "failure"
				}
			}
			if knownFailedCI(evidence, *actions) != tc.pass {
				t.Fatalf("want known CI failure %v for %+v", tc.pass, evidence)
			}
		})
	}
}

// A run of the split workflow gives its verdict in the verdict job, and no job of the one-job
// workflow runs beside it: a run listing both names is a layout this reader does not know.
func TestGoalKeepsTheVerdictJobOnTheSplitRoute(t *testing.T) {
	t.Parallel()
	actions := fixtureActions(t)
	evidence := runEvidence{
		Run:  workflowRun{ID: 101, Path: workflowPath(actions.Workflow)},
		Jobs: []job{{ID: 1, Name: "checks", Status: "completed", Conclusion: "success"}, {ID: 2, Name: actions.VerdictJob, Status: "completed", Conclusion: "success"}},
	}
	name, single, err := goalRunVerdict(evidence, *actions)
	if err != nil || single || name != actions.VerdictJob {
		t.Fatalf("got %q single=%v error %v; want split evidence read through %s", name, single, err, actions.VerdictJob)
	}
	evidence.Jobs[0].Name = actions.SingleJob
	if _, _, err := goalRunVerdict(evidence, *actions); err == nil {
		t.Fatalf("accepted both %s and %s", actions.SingleJob, actions.VerdictJob)
	}
}

func TestGoalLinksEachLandedCommitThroughTheJournal(t *testing.T) {
	t.Parallel()
	const staging = "019b0234-1234-7000-8000-000000000001"
	for _, tc := range []struct {
		name string
		base func(*goalRecord)
		edit func(t *testing.T, r *goalRecord)
		want fixtureCase
	}{
		{"a passing week reads through the journal", nil, func(*testing.T, *goalRecord) {}, fixtureCase{"week", 0, ""}},
		{"a merge no receipt holds", nil, func(t *testing.T, r *goalRecord) {
			i := goalJournalRowOf(t, r, 2)
			r.Journal = append(r.Journal[:i], r.Journal[i+1:]...)
		}, fixtureCase{"no receipt", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"}},
		{"a merge two receipts hold", nil, func(t *testing.T, r *goalRecord) {
			row := r.Journal[goalJournalRowOf(t, r, 2)]
			row.Staging = "019b0234-1234-7000-8000-000000000009"
			r.Journal = append(r.Journal, row)
		}, fixtureCase{"two receipts", 3, "#2's commit landed-2 maps to 2 receipts of the merge bot"}},
		{"a row still at intent, with a planted confirmed_at", nil, func(t *testing.T, r *goalRecord) {
			row := &r.Journal[goalJournalRowOf(t, r, 2)]
			confirmed := row.IntendedAt.Add(time.Second)
			row.Action, row.ConfirmedAt = "merge", &confirmed
		}, fixtureCase{"at intent", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"}},
		{"an unconfirmed success_posted row", nil, func(t *testing.T, r *goalRecord) {
			row := &r.Journal[goalJournalRowOf(t, r, 2)]
			if row.Action != mergebot.MergeSuccessPosted {
				t.Fatalf("#2's row has action %q; want success_posted", row.Action)
			}
			row.ConfirmedAt = nil
		}, fixtureCase{"unconfirmed", 3, "#2 merged into main at 2026-12-09T07:00:00Z as commit landed-2 by " + goalBotMerger + ", and no receipt of the merge bot holds it"}},
		{"a receipt of a refused call the bot found done", nil, func(t *testing.T, r *goalRecord) {
			row := &r.Journal[goalJournalRowOf(t, r, 2)]
			row.Action, row.RefusedReason = mergebot.MergeFoundDone, "Base branch was modified. Review and try the merge again."
		}, fixtureCase{"found done", 0, ""}},
		{"a receipt at another head", nil, func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Layers[0].Head = "dddddddddddddddddddddddddddddddddddddddd"
		}, fixtureCase{"another head", 3, "#2's commit landed-2: its receipt names #2 at head dddddddddddd, not the merged head bbbbbbbbbbbb"}},
		{"a receipt naming another pull request", nil, func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Layers[0].Number = 9
		}, fixtureCase{"another number", 3, "#2's commit landed-2: its receipt names #9 at head bbbbbbbbbbbb, not the merged head bbbbbbbbbbbb"}},
		{"a receipt whose staging the record does not hold", nil, func(t *testing.T, r *goalRecord) {
			r.Journal[goalJournalRowOf(t, r, 2)].Staging = "019b0234-1234-7000-8000-000000000009"
		}, fixtureCase{"no staging", 3, "019b0234-1234-7000-8000-000000000009"}},
		{"a receipt whose staging does not hold the pull request", nil, func(t *testing.T, r *goalRecord) {
			r.Stagings[0].Members = slices.DeleteFunc(slices.Clone(r.Stagings[0].Members), func(m goalMember) bool { return m.Number == 2 })
		}, fixtureCase{"not a member", 3, "#2 at head bbbbbbbbbbbb is no member of staging " + staging + ", which its receipt names"}},
		{"a merge with no merge commit in its facts", nil, func(t *testing.T, r *goalRecord) {
			r.PullRequests[1].MergeCommitSHA = ""
		}, fixtureCase{"no merge commit", 3, "#2 merged at 2026-12-09T07:00:00Z in the window with no merge_commit_sha in its GitHub facts"}},
		{"a landing with no recorded evidence", nil, func(t *testing.T, r *goalRecord) { r.Landed = nil },
			fixtureCase{"no evidence", 3, "the week's failed-test rule is UNKNOWN: staging " + staging + "'s merges #1, #2, #3 have no readable evidence: no landed record holds that staging"}},
		{"a landed record at another commit", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Commit = "landed-2" },
			fixtureCase{"another commit", 3, "its landed record names commit landed-2 at 2026-12-09T07:00:00Z, not its last merge landed-c at 2026-12-09T07:00:00Z"}},
		{"a landed record at another time", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].MergedAt = r.Landed[0].MergedAt.Add(time.Minute) },
			fixtureCase{"another time", 3, "not its last merge landed-c at 2026-12-09T07:00:00Z"}},
		{"a landed record of a staging no merge binds", nil, func(t *testing.T, r *goalRecord) {
			extra := r.Landed[0]
			extra.Staging = "019b0234-1234-7000-8000-000000000009"
			r.Landed = append(r.Landed, extra)
		}, fixtureCase{"unbound record", 3, "landed record of staging 019b0234-1234-7000-8000-000000000009 at landed-c matches no merge the journal binds"}},
		{"two landed records of one staging", nil, func(t *testing.T, r *goalRecord) { r.Landed = append(r.Landed, r.Landed[0]) },
			fixtureCase{"two records", 3, "staging " + staging + " has more than one landed record"}},
		{"an evidence run that is not the staging's", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.ID = 999 },
			fixtureCase{"another run", 3, "run 999 of the record is not the staging's run 201 completed at attempt 1"}},
		{"an incomplete evidence run", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.Status = "in_progress" },
			fixtureCase{"incomplete run", 3, "is not the staging's run 201 completed at attempt 1"}},
		{"a re-run attempt as evidence", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.Attempt = 2 },
			fixtureCase{"attempt 2", 3, "is not the staging's run 201 completed at attempt 1"}},
		{"an evidence run with no attempt", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.Attempt = 0 },
			fixtureCase{"attempt 0", 3, "is not the staging's run 201 completed at attempt 1"}},
		{"an evidence run at another commit", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.HeadSHA = "other-c" },
			fixtureCase{"another commit", 3, "its staging run 201 ran at other-c, not at the staging's commit staged-c"}},
		{"a pull request run is not staging evidence", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Run.Event = "pull_request" },
			fixtureCase{"pull request run", 3, `its staging run 201 has event "pull_request", not push`}},
		{"a last commit whose tree is not the run's", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].EvidenceTree = "tree-other" },
			fixtureCase{"tree differs", 3, `its last commit landed-c has tree "tree-c", and its staging run's tree is "tree-other"`}},
		{"a tree that is not the staging's", nil, func(t *testing.T, r *goalRecord) { r.Stagings[0].Tree = "tree-other" },
			fixtureCase{"staging tree", 3, `its last commit landed-c has tree "tree-c", and the staging's tree is "tree-other"`}},
		{"a staging with no push run", nil, func(t *testing.T, r *goalRecord) { r.Stagings[0].Pushes = nil },
			fixtureCase{"no run", 3, "its staging run cannot be read: staging " + staging + " has no exact-tree evidence run"}},
		{"an evidence run of no jobs", nil, func(t *testing.T, r *goalRecord) { r.Landed[0].Evidence.Jobs = nil },
			fixtureCase{"no jobs", 3, "landed commit landed-c evidence: run 201 enumerated no jobs"}},
		{"a staging's merges not on main's first-parent history", nil, func(t *testing.T, r *goalRecord) {
			r.MainHistory.Commits = slices.DeleteFunc(r.MainHistory.Commits, func(c goalCommit) bool { return c.Pulls[0].Number >= 1 && c.Pulls[0].Number <= 3 })
			r.Landed = nil
		}, fixtureCase{"not on history", 3, "is not on main's first-parent history at origin/main"}},
		{"a staging pushed twice reads its last push's run", nil, func(t *testing.T, r *goalRecord) {
			r.Stagings[0].Pushes = append([]stagingPushRead{{N: 0, Run: 199}}, r.Stagings[0].Pushes...)
		}, fixtureCase{"week", 0, ""}},
		{"the evidence rule fails through the receipt", goalFailedTest, func(*testing.T, *goalRecord) {},
			fixtureCase{"failed test", 1, "landed commit landed-c, the last merge of staging " + staging + " (#1, #2, #3), added failed target //tests:new"}},
		{"an incomplete failed-target file", goalFailedTest, func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.FailedTargets["31"].Complete = false
		}, fixtureCase{"incomplete", 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"}},
		{"a failed-target file of another version", goalFailedTest, func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.FailedTargets["31"].Version = mergebot.FailedTargetsVersion + 1
		}, fixtureCase{"version", 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"}},
		{"a job that timed out", goalFailedTest, func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.Jobs[0].Conclusion = "timed_out"
		}, fixtureCase{"timed out", 3, "landed commit landed-c evidence job test-x86_64 (2) has no complete failed-target file"}},
		// The report job publishes a run's results and runs no test of the group, so it owes no
		// failed-target file; a second job of that name is no report job and owes one.
		{"a failed report job beside the failed test", goalFailedTest, func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.Jobs = append(r.Landed[0].Evidence.Jobs, job{ID: 77, Name: "report", Status: "completed", Conclusion: "failure"})
		}, fixtureCase{"failed report", 1, "landed commit landed-c, the last merge of staging " + staging + " (#1, #2, #3), added failed target //tests:new"}},
		{"two failed jobs named report beside the failed test", goalFailedTest, func(t *testing.T, r *goalRecord) {
			r.Landed[0].Evidence.Jobs = append(r.Landed[0].Evidence.Jobs,
				job{ID: 77, Name: "report", Status: "completed", Conclusion: "failure"},
				job{ID: 78, Name: "report", Status: "completed", Conclusion: "failure"})
		}, fixtureCase{"two reports", 3, `run 201 has a missing or duplicate job name "report"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			if tc.base != nil {
				tc.base(r)
			}
			tc.edit(t, r)
			checkGoalReplay(t, replayGoal(t, r, nil), tc.want)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestGoalReportsPartialGroupsAndOtherIdentities(t *testing.T) {
	t.Parallel()
	const staging = "019b0234-1234-7000-8000-000000000001"
	for _, tc := range []struct {
		name         string
		edit         func(*goalRecord)
		want, absent []string
	}{
		{"a group that landed whole", nil,
			[]string{"landed through the merge journal: staging " + staging + " merged #1, #2, #3; its last commit landed-c"},
			[]string{"partial", "by another identity"}},
		{"a group that landed in part", goalStopped,
			[]string{"landed through the merge journal: staging " + staging + " merged #1, #2 of its 3 members, partial, judged on staging run 201; its last commit landed-2"}, nil},
		{"a person's merge that matches no receipt", goalPersonMerge("sjawhar", goalPersonAccount),
			[]string{"merged into main by another identity, outside the failed-test rule: #5 by sjawhar"}, nil},
		{"a receipt whose merge a person made", goalFoundDoneByPerson, nil, []string{"by another identity"}},
		{"a week whose failed-test rule is UNKNOWN", goalEdits(goalStopped, goalNoStagingRun), []string{
			"top-ranked 10%: 1 of 3 ready pull requests; median wait 1h0m0s",
			"merges a day: 0.29; the week before's: 0.29",
			"ready and not merged: 0 at the start, 0 at the end",
			"group runs cancelled: 0 of 2",
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := goalWeekRecord(t)
			if tc.edit != nil {
				tc.edit(r)
			}
			report := replayGoal(t, r, nil).report()
			for _, want := range tc.want {
				if !strings.Contains(report, want) {
					t.Errorf("the report omits %q:\n%s", want, report)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(report, absent) {
					t.Errorf("the report gives %q:\n%s", absent, report)
				}
			}
		})
	}
}

func TestGoalRefusesAMergeItCannotAttribute(t *testing.T) {
	t.Parallel()
	r := goalWeekRecord(t)
	r.PullRequests[1].MergedBy = ""
	goalWithoutReceipt(2)(r)
	checkGoalReplay(t, replayGoal(t, r, nil), fixtureCase{"merged_by unread", 3, "#2 merged into main at 2026-12-09T07:00:00Z and the identity that merged it was not read"})
	r = goalWeekRecord(t)
	goalPersonMerge("sjawhar", "")(r)
	checkGoalReplay(t, replayGoal(t, r, nil), fixtureCase{"merged_by.type unread", 3, "#5 merged into main at 2026-12-09T07:30:00Z as commit admin-c by sjawhar, whose account type was not read, and no receipt of the merge bot holds it"})
}
