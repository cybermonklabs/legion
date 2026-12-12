package fit

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The repository and the pull requests of these fixtures.
const (
	fixtureRepo = "acme/repo-1"
	firstPull   = 10
	secondPull  = 20
	otherPull   = 30
	fixtureRule = "legion-v20.42.5"
)

// at is a moment of the day given, written as a clock.
func at(t *testing.T, day, clock string) time.Time {
	t.Helper()
	moment, err := time.Parse(time.RFC3339, day+"T"+clock+":00Z")
	if err != nil {
		t.Fatalf("the day %s has no moment %q: %v", day, clock, err)
	}
	return moment
}

// seg is one work segment of a fixture issue: its phase, how long it ran, the word the record
// ends it with and, where the record moves the issue back at its end, the cause of that move
// and the phase it moves to.
type seg struct {
	in      phase.Phase
	minutes int
	outcome string
	cause   string
	to      phase.Phase
}

// issueOf is one issue of a fixture window: it reaches todo at the moment given and runs the
// segments one after another from the moment from, each at its own length.
func issueOf(t *testing.T, day, key, todo, from string, segs ...seg) *window.Issue {
	t.Helper()
	iss := &window.Issue{
		Key:     key,
		Project: "ACME",
		Repo:    fixtureRepo,
		Status:  []window.StatusAt{{At: at(t, day, todo), Status: "todo"}},
		Labels:  []window.LabelsAt{{At: at(t, day, todo), Labels: []string{"legion"}}},
		Rank:    []window.RankAt{{At: at(t, day, todo), Rank: key}},
	}
	moment := at(t, day, from)
	for _, each := range segs {
		ends := moment.Add(time.Duration(each.minutes) * time.Minute)
		iss.Timeline.Segments = append(iss.Timeline.Segments, window.WorkSegment{
			Phase: string(each.in), Start: moment, End: ends, EndedBy: "move", Outcome: each.outcome,
		})
		iss.Timeline.Turns = append(iss.Timeline.Turns, window.Turn{
			Role: string(each.in), Generation: 1, Start: moment, End: ends, EndedBy: "ended",
		})
		if each.cause != "" {
			iss.Timeline.Moves = append(iss.Timeline.Moves, window.PhaseMove{
				At: ends, From: string(each.in), To: string(each.to), Trigger: each.outcome, Cause: each.cause,
			})
		}
		moment = ends
	}
	if len(segs) > 0 && segs[len(segs)-1].outcome == "merged" {
		iss.Timeline.Leaves = []window.Leave{{At: moment, Status: "done"}}
	}
	return iss
}

// fixtureWindow is one recorded window of these tests: twelve hours of one day, with three
// issues of the project whose work the record holds whole, one issue whose work falls in the
// reach around the span and in no part of it, a pull request of another project in the merge
// queue, the repository's merge groups and checks, the signals' record, and GitHub's own
// reasons for the removals, which the classifier is measured against. The minutes given
// stretch the work of each issue, so that two windows of these tests hold different lengths.
func fixtureWindow(t *testing.T, day string, stretch int) window.Window {
	t.Helper()
	one := issueOf(t, day, "ACME-1", "09:00", "09:00",
		seg{in: phase.Planning, minutes: 60 + stretch, outcome: "planner_completed"},
		seg{in: phase.Implementing, minutes: 90 + stretch, outcome: "implementer_completed"},
		seg{in: phase.Reviewing, minutes: 30, outcome: "review_rejected", cause: "review_changes", to: phase.Implementing},
		seg{in: phase.Implementing, minutes: 30 + stretch, outcome: "implementer_completed"},
		seg{in: phase.Reviewing, minutes: 30, outcome: "review_approved"},
		seg{in: phase.Merging, minutes: 40, outcome: "merged"})
	// The read of the merge state and the entry into the merge queue fall just inside the
	// work of the issue in merging, which is the work that holds them.
	oneMerges := one.Timeline.Segments[5].Start
	one.Timeline.MergeStateReads = []window.MergeStateRead{{
		At: oneMerges.Add(time.Minute), ReadAt: oneMerges.Add(time.Minute), Repo: fixtureRepo,
		PullRequest: firstPull, HeadSHA: "h1", Base: "main", Mergeable: "MERGEABLE", MergeState: "clean",
	}}

	two := issueOf(t, day, "ACME-2", "09:30", "09:30",
		seg{in: phase.Planning, minutes: 60, outcome: "planner_completed"},
		seg{in: phase.Implementing, minutes: 90 + stretch, outcome: "implementer_completed"},
		seg{in: phase.Merging, minutes: 60, outcome: "merged"})
	two.Asks = []window.Ask{{
		ID: "ask-1", Opened: at(t, day, "10:45"), Answered: at(t, day, "11:15"), AskedOf: "person-1",
	}}
	twoMerges := two.Timeline.Segments[2].Start

	three := issueOf(t, day, "ACME-3", "08:30", "08:30",
		seg{in: phase.Implementing, minutes: 30, outcome: "implementer_completed"},
		seg{in: phase.Merging, minutes: 30, outcome: "conflict", cause: "conflict", to: phase.Implementing},
		seg{in: phase.Implementing, minutes: 30 + stretch, outcome: "implementer_completed"},
		seg{in: phase.Merging, minutes: 20, outcome: "merged"})

	// The work of this issue falls in the reach around the span and in no part of it, so no
	// fit reads it (reading 10).
	outside := issueOf(t, day, "ACME-8", "07:05", "07:10",
		seg{in: phase.Implementing, minutes: 40, outcome: "implementer_completed"})
	outside.Timeline.Segments = append(outside.Timeline.Segments, window.WorkSegment{
		Phase: string(phase.Merging), Start: at(t, day, "20:10"), End: at(t, day, "20:50"),
		EndedBy: "move", Outcome: "merged",
	})

	w := window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         at(t, day, "08:00"),
		To:           at(t, day, "20:00"),
		Before:       window.Duration(time.Hour),
		After:        window.Duration(time.Hour),
		Parts:        []window.Part{{From: at(t, day, "08:00"), To: at(t, day, "20:00"), Release: fixtureRule, Rule: fixtureRule}},
		Caps:         []window.CapAt{{At: at(t, day, "08:00"), Cap: 3}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues: map[string]*window.Issue{
			"ACME-1": one, "ACME-2": two, "ACME-3": three, "ACME-8": outside,
		},
		Repositories: map[string]*window.Repository{fixtureRepo: {
			BaseBranch: "main",
			BaseCommits: []window.BaseCommit{
				{SHA: "c0", At: at(t, day, "08:30"), PathSet: -1},
				{SHA: "c1", At: at(t, day, "11:00"), PathSet: -1},
				{SHA: "c2", At: at(t, day, "15:00"), PathSet: -1},
			},
			QueueSettings: []window.QueueSettings{{
				Branch: "main",
				From:   at(t, day, "08:00"),
				Source: "history",
				Params: &window.QueueParams{
					MergeMethod: "SQUASH", MaxEntriesToBuild: 2, MinEntriesToMerge: 1, MaxEntriesToMerge: 2,
				},
			}},
			MostGroupsAtOnce: []window.GroupsAtOnce{{Branch: "main", Count: 2, At: at(t, day, "12:30")}},
			MergeGroups: []window.MergeGroup{
				{
					PullRequest: firstPull, Base: "main", BaseSHA: "c1", HeadBranch: "gh-readonly-queue/main/1",
					Start: at(t, day, "14:05"), End: at(t, day, "14:25"), Conclusion: "success",
					Runs: []window.CheckRun{{
						Name: "ci", HeadSHA: "g1", Conclusion: "success",
						Started: at(t, day, "14:05"), Ended: at(t, day, "14:25"),
					}},
				},
				{
					PullRequest: secondPull, Base: "main", BaseSHA: "c1", HeadBranch: "gh-readonly-queue/main/2",
					Start: at(t, day, "12:10"), End: at(t, day, "12:20"), Conclusion: "failure",
					Runs: []window.CheckRun{{
						Name: "ci", HeadSHA: "g2", Conclusion: "failure",
						Started: at(t, day, "12:10"), Ended: at(t, day, "12:20"),
					}},
				},
				// A second group of the first pull request, which is a group the record's own
				// queue built again.
				{
					PullRequest: firstPull, Base: "main", BaseSHA: "c1", HeadBranch: "gh-readonly-queue/main/3",
					Start: at(t, day, "14:30"), End: at(t, day, "14:45"), Conclusion: "success",
					Runs: []window.CheckRun{{
						Name: "ci", HeadSHA: "g3", Conclusion: "success",
						Started: at(t, day, "14:30"), Ended: at(t, day, "14:45"),
					}},
				},
			},
			PullRequests: []window.PullRequest{
				{
					Number: firstPull, Issue: "ACME-1", Base: "main",
					Heads: []window.PRHead{{SHA: "h1", At: at(t, day, "11:00"), PathSet: -1}},
					Checks: []window.CheckRun{{
						Name: "ci", HeadSHA: "h1", Conclusion: "success",
						Started: at(t, day, "11:05"), Ended: at(t, day, "11:20"),
					}},
					QueueStays: []window.QueueStay{{
						Entered: oneMerges.Add(2 * time.Minute), Exited: oneMerges.Add(30 * time.Minute),
						Merged: true, ExitCause: "merged", ExitCauseSource: "classifier",
					}},
				},
				{
					Number: secondPull, Issue: "ACME-2", Base: "main",
					Heads: []window.PRHead{{SHA: "h2", At: at(t, day, "11:00"), PathSet: -1}},
					Checks: []window.CheckRun{{
						Name: "ci", HeadSHA: "h2", Conclusion: "failure",
						Started: at(t, day, "12:02"), Ended: at(t, day, "12:18"),
					}},
					QueueStays: []window.QueueStay{
						{
							Entered: twoMerges.Add(2 * time.Minute), Exited: twoMerges.Add(18 * time.Minute),
							ExitCause: "failed-checks", ExitCauseSource: "classifier",
						},
						{
							Entered: twoMerges.Add(4 * time.Minute), Exited: twoMerges.Add(45 * time.Minute),
							Merged: true, ExitCause: "merged", ExitCauseSource: "classifier",
						},
					},
				},
				{
					Number: otherPull, OtherProject: true, Base: "main",
					QueueStays: []window.QueueStay{{
						Entered: at(t, day, "11:00"), Exited: at(t, day, "11:40"),
						Merged: true, ExitCause: "merged", ExitCauseSource: "github",
					}},
				},
			},
		}},
		Signals: window.SignalSeries{
			Recorded: map[string][]window.Span{
				"provider": {{From: at(t, day, "08:00"), To: at(t, day, "20:00")}},
				"kills":    {{From: at(t, day, "08:00"), To: at(t, day, "20:00")}},
			},
			Provider: []window.ProviderMinute{
				{Minute: at(t, day, "10:00"), Uncached: 1200},
				{Minute: at(t, day, "11:00"), Uncached: 1800},
				{Minute: at(t, day, "12:00"), Uncached: 2400},
			},
			Kills: []window.GuardKill{
				{At: at(t, day, "10:30"), Pod: "legion-acme-acme-1", Role: "implementer", PID: 11},
				{At: at(t, day, "12:30"), Pod: "legion-acme-acme-2", Role: "implementer", PID: 12},
			},
		},
		Validation: &window.Validation{RemovalReasons: []window.ValidationRemovalReason{{
			Repo: fixtureRepo, PR: secondPull, At: at(t, day, "12:20"),
			GitHubReason: "CHECKS_FAILED", GitHubClass: "failed-checks", ClassifierClass: "failed-checks",
		}}},
	}
	return w
}

// fixture is one window of these tests with the name and sha256 a fit records of it.
func fixture(t *testing.T, name, day string, stretch int) Window {
	t.Helper()
	return Window{Name: name, SHA256: name + "-sha", W: fixtureWindow(t, day, stretch)}
}

// TestAFitReadsOnlyEachWindowsOwnSpan proves reading 10: a fit reads the events inside each
// window's own span and none of the reach the window holds before its start or after its end.
func TestAFitReadsOnlyEachWindowsOwnSpan(t *testing.T) {
	t.Parallel()
	inside := Fit([]Window{fixture(t, "one", "2001-03-05", 0)}, "abc1234")

	changed := fixture(t, "one", "2001-03-05", 0)
	outside := changed.W.Issues["ACME-8"]
	for at := range outside.Timeline.Segments {
		outside.Timeline.Segments[at].End = outside.Timeline.Segments[at].End.Add(23 * time.Minute)
		outside.Timeline.Segments[at].Outcome = "tester_failed"
	}
	outside.Timeline.Moves = append(outside.Timeline.Moves, window.PhaseMove{
		At: outside.Timeline.Segments[0].End, From: string(phase.Implementing), To: string(phase.Planning),
		Trigger: "send_back", Cause: "send_back",
	})
	after := Fit([]Window{changed}, "abc1234")

	if !reflect.DeepEqual(inside, after) {
		t.Errorf("a change outside the window's span moved the fit:\n got %+v\nwant %+v", after, inside)
	}
}

// TestAModelsFileReadsBackAsItWasWritten proves the models file a fit writes is the models a
// forecast reads.
func TestAModelsFileReadsBackAsItWasWritten(t *testing.T) {
	t.Parallel()
	models := Fit([]Window{
		fixture(t, "one", "2001-03-05", 0),
		fixture(t, "two", "2001-03-06", 20),
	}, "abc1234")

	path := filepath.Join(t.TempDir(), "models.json")
	if _, _, err := WriteModels(path, models); err != nil {
		t.Fatalf("WriteModels: %v", err)
	}
	read, err := ReadModels(path)
	if err != nil {
		t.Fatalf("ReadModels: %v", err)
	}
	if !reflect.DeepEqual(read, models) {
		t.Errorf("the models read back as\n%+v\nwant\n%+v", read, models)
	}
}

// A forecast draws every conflict through the conflict model of R2, which the run asks at each
// read of a merge state (sim's decideRead), so the chances of a send-back hold no conflict
// cause: a window whose record shows a conflict send-back would otherwise draw that conflict
// twice, once from the chances of its phase and once from the model. Every other cause stands,
// and the conflict the record shows is in the conflict model.
func TestTheChancesOfASendBackHoldNoConflictCause(t *testing.T) {
	t.Parallel()
	// ACME-3 of the fixture is sent back from merging by a conflict, and ACME-1 from reviewing
	// by a review that asked for changes.
	models := Fit([]Window{fixture(t, "one", "2001-03-05", 0)}, "abc1234")
	seen := map[phase.Phase]bool{}
	for _, chance := range models.SendBacks {
		seen[chance.Phase] = true
		for _, cause := range chance.Causes {
			if raw.IsConflict(cause.Cause) {
				t.Errorf("the chances of a send-back in %s hold the cause %q, which the conflict model draws",
					chance.Phase, cause.Cause)
			}
		}
		// Every segment of the phase is still read: the conflict's cause alone is left out,
		// so the chance of each other cause stands over the same segments.
		if chance.Phase == phase.Merging && chance.Segments != 4 {
			t.Errorf("the chances of a send-back in merging were read from %d segments; want 4", chance.Segments)
		}
		if chance.Phase == phase.Reviewing && !slices.Contains(chance.Causes, CauseCount{Cause: "review_changes", Count: 1}) {
			t.Errorf("the chances of a send-back in reviewing hold %+v; want one review that asked for changes",
				chance.Causes)
		}
	}
	for _, in := range []phase.Phase{phase.Merging, phase.Reviewing} {
		if !seen[in] {
			t.Errorf("the chances of a send-back hold none in %s, whose send-back the record shows", in)
		}
	}
	if models.Conflicts.Conflicts != 1 {
		t.Errorf("the conflict model was fitted on %d conflicts; want the one the record shows",
			models.Conflicts.Conflicts)
	}
}

// A fitted segment is one length with its turns, taken whole, so a segment that a turn with no
// end the record shows may reach gives neither: the fit holds one sample fewer for each such
// segment, and the send-back chances, which need no turn, stand. The turn is read from JSON, so
// the test compiles against a window type without the field.
func TestAFitTakesNoSegmentAnUnknownTurnEndMayReach(t *testing.T) {
	t.Parallel()
	samples := func(models Models) int {
		count := 0
		for _, each := range models.Segments {
			for _, outcome := range each.Outcomes {
				count += len(outcome.Lengths)
			}
		}
		return count
	}
	before := Fit([]Window{fixture(t, "one", "2001-03-05", 0)}, "abc1234")
	changed := fixture(t, "one", "2001-03-05", 0)
	iss := changed.W.Issues["ACME-1"]
	from := iss.Timeline.Segments[0].Start
	var turn window.Turn
	text := fmt.Sprintf(`{"role":"tester","generation":1,"start":%q,"endedBy":"open","endUnknown":true}`, from.Format(time.RFC3339))
	if err := json.Unmarshal([]byte(text), &turn); err != nil {
		t.Fatal(err)
	}
	iss.Timeline.Turns = append(iss.Timeline.Turns, turn)
	reached := 0
	for _, segment := range iss.Timeline.Segments {
		if holdsSpan(changed.W, segment.Start, segment.End) && segment.End.After(from) {
			reached++
		}
	}
	after := Fit([]Window{changed}, "abc1234")
	if reached == 0 || samples(after) != samples(before)-reached || !reflect.DeepEqual(after.SendBacks, before.SendBacks) {
		t.Fatalf("the fit holds %d segment samples, %d before the turn; want %d fewer, and send-backs %+v unchanged from %+v",
			samples(after), samples(before), reached, after.SendBacks, before.SendBacks)
	}
}
