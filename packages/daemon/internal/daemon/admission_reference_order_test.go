package daemon

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/testadmission"
)

// TestAdmissionReferenceSelectsHighestEligibleFirst is a directed, completed-instance
// differential proof, not an exhaustive search or an inductive result. Exact bounds per case:
// one project, six real Dispatch issues, five ordinary runs, capacity one, eight checkpoints
// at logical hours 0..7, and an eight-hour reference horizon. Two cases use distinct board orders.
// The initial occupant gets two hours of predetermined admitted work; every contender gets one hour.
// Three eligible contenders are filed P0, P1, P3, but both boards put P0 last. A fourth,
// higher-ranked contender genuinely waits on an unfinished, unlabelled Dispatch prerequisite.
// That prerequisite closes at hour 6, after the three eligible contenders finish. Every
// admitted run, including the last formerly blocked one, completes; no open tail is accepted.
//
// The reference gets only the external script, Dispatch's raw board/creation/link records and
// predetermined work. It computes its own shared effective rank in the existing sim.Run.
// Neither production rank order nor observed winners, slots or work durations feed that input.
func TestAdmissionReferenceSelectsHighestEligibleFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		board []int
	}{
		{name: "reverse-filing-order", board: []int{2, 1, 0}},
		{name: "middle-filed-first", board: []int{1, 2, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAdmissionReferenceFixture(t, 1)
			r.begin(0, "initial-occupant")
			occupant := r.file("occupant", "Occupying capacity", 2, true)
			r.change(occupant.Key, map[string]any{"status": "todo"})
			initial := r.observe()

			r.begin(1, "stage-contenders")
			prerequisite := r.file("prerequisite", "Unfinished prerequisite", 2, false)
			contenders := []scratchIssue{
				r.file("p0", "Amber urgent shipment", 0, true),
				r.file("p1", "Birch ordinary repair", 1, true),
				r.file("p3", "Cobalt deferred feature", 3, true),
			}
			blocked := r.file("blocked", "Dahlia dependent delivery", 2, true)
			r.change(blocked.Key, map[string]any{"blocked_by": []string{prerequisite.Key}})
			board := []scratchIssue{blocked}
			for _, at := range tc.board {
				board = append(board, contenders[at])
			}
			// Move through Dispatch's real fractional-rank writes. Neither board matches filing
			// order, and the ineligible issue is above every eligible contender on both boards.
			for at := len(board) - 2; at >= 0; at-- {
				r.change(board[at].Key, map[string]any{"rank": map[string]string{"before": board[at+1].Key}})
			}
			for _, issue := range append(slices.Clone(contenders), blocked) {
				r.change(issue.Key, map[string]any{"status": "todo"})
			}
			staged := r.observe() // P0 must not bypass the occupied ordinary ceiling.

			roots := append([]scratchIssue{occupant}, contenders...)
			roots = append(roots, blocked)
			sources := map[string]admissionReferenceSource{}
			for _, issue := range append(slices.Clone(roots), prerequisite) {
				sources[issue.Key] = r.source(issue.Key)
			}
			for at := 1; at < len(board); at++ {
				if sources[board[at-1].Key].Rank >= sources[board[at].Key].Rank {
					r.fail("scripted-board", board[at].Key, "strictly increasing raw board ranks",
						fmt.Sprint(sources), nil)
				}
			}
			if !slices.Equal(sources[blocked.Key].BlockedBy, []string{prerequisite.Key}) ||
				sources[prerequisite.Key].Status == "done" || len(sources[prerequisite.Key].Labels) != 0 {
				r.fail("scripted-ineligibility", blocked.Key, "an unfinished unlabelled prerequisite",
					fmt.Sprint(sources[blocked.Key], sources[prerequisite.Key]), nil)
			}

			input := admissionReferenceOrderWindow(r, sources, occupant.Key, prerequisite.Key)
			result, grants, err := testadmission.RunReference(input)
			if err != nil {
				t.Fatalf("run the independent admission reference: %v", err)
			}
			if len(grants) != len(roots) {
				r.fail("reference-completion", "", fmt.Sprintf("%d ordinary grants", len(roots)), fmt.Sprint(grants), nil)
			}
			for _, root := range roots {
				issue := result.Issues[root.Key]
				if issue.Done.IsZero() || len(issue.Slots) != 1 || issue.Slots[0].Given.IsZero() {
					r.fail("reference-completion", root.Key, "one finished ordinary run and returned slot", fmt.Sprint(issue), nil)
				}
			}
			comparison := admissionReferenceOrderComparison{rig: r, result: result, grants: grants}
			comparison.check(0, "initial-occupant", initial)
			comparison.check(1, "stage-contenders", staged)

			// End the OBSERVED holder, never a list of model winners. A wrong choice fails the
			// ordinary-grant-order assertion before a later completion can hide the first error.
			previous := staged
			for at, action := range []string{"free-initial-capacity", "finish-first-contender", "finish-second-contender", "finish-third-contender"} {
				hour := at + 2
				r.begin(hour, action)
				admissionReferenceFinishObserved(r, previous)
				previous = r.observe()
				comparison.check(hour, action, previous)
			}
			r.begin(6, "complete-prerequisite")
			r.change(prerequisite.Key, map[string]any{"status": "done"})
			previous = r.observe()
			comparison.check(6, "complete-prerequisite", previous)
			r.begin(7, "finish-unblocked-contender")
			admissionReferenceFinishObserved(r, previous)
			comparison.check(7, "finish-unblocked-contender", r.observe())
			for _, root := range roots {
				issue := r.record(root.Key)
				if issue.Phase != phase.Done || issue.RunPermit != nil {
					r.fail("native-completion", root.Key, "done with no run permit", fmt.Sprint(issue), nil)
				}
			}
		})
	}
}

// admissionReferenceOrderWindow has no observed timeline. All contenders have identical work
// at their arrival, so their simulated start and close move with admission's own decisions.
// Only the prerequisite's external close stays at its scripted hour. Raw priorities and
// creation times are copied even though these two boards settle every comparison by rank.
func admissionReferenceOrderWindow(r *admissionReferenceFixture, sources map[string]admissionReferenceSource, occupant, prerequisite string) window.Window {
	at := func(hour int) time.Time { return r.epoch.Add(time.Duration(hour) * time.Hour) }
	w := window.Window{Format: window.Format, Project: r.cfg.Project, From: at(0), To: at(8),
		TickInterval: window.Duration(time.Hour), GateSteps: []string{"spec"},
		Parts: []window.Part{{From: at(0), To: at(8), Release: "directed-fixture", Commit: "0000000", Rule: record.MainRule.Name}},
		Caps:  []window.CapAt{{At: at(-1), Cap: 1}}, Issues: map[string]*window.Issue{}}
	for key, source := range sources {
		arrival, duration := 1, 1
		if key == occupant {
			arrival, duration = 0, 2
		}
		issue := &window.Issue{Key: key, Project: r.cfg.Project, Repo: liveRepo, Created: source.CreatedAt,
			Rank:   []window.RankAt{{At: at(0), Rank: source.Rank}},
			Labels: []window.LabelsAt{{At: at(0), Labels: slices.Clone(source.Labels)}}}
		if source.Priority != nil {
			issue.Priority = []window.PriorityAt{{At: at(0), Priority: fmt.Sprintf("P%d", *source.Priority)}}
		}
		if key == prerequisite {
			issue.Status = []window.StatusAt{{At: at(0), Status: source.Status}, {At: at(6), Status: "done"}}
		} else {
			issue.Status = []window.StatusAt{{At: at(arrival), Status: "todo"}}
			issue.Timeline.Segments = []window.WorkSegment{{Phase: string(phase.Admitted), Role: "architect",
				Start: at(arrival), End: at(arrival + duration), EndedBy: "move"}}
			issue.Timeline.Leaves = []window.Leave{{At: at(arrival + duration), Status: "done"}}
		}
		for _, blocker := range source.BlockedBy {
			issue.BlockedBy = append(issue.BlockedBy, window.BlockLink{Blocker: blocker, From: at(arrival)})
		}
		w.Issues[key] = issue
	}
	return w
}

func admissionReferenceFinishObserved(r *admissionReferenceFixture, observed admissionReferenceObservation) {
	r.t.Helper()
	if len(observed.Holders) != 1 {
		r.fail("completion-holder", "", "one observed holder to complete", fmt.Sprint(observed.Holders), nil)
	}
	for key := range observed.Holders {
		r.change(key, map[string]any{"status": "done"})
	}
}

type admissionReferenceOrderComparison struct {
	rig      *admissionReferenceFixture
	result   sim.Result
	grants   []testadmission.Offer
	actual   []map[string]bool
	expected []map[string]bool
}

func (c *admissionReferenceOrderComparison) check(hour int, action string, observed admissionReferenceObservation) {
	r := c.rig
	r.t.Helper()
	r.step, r.action = hour, action
	at := r.epoch.Add(time.Duration(hour) * time.Hour)
	var want []string
	for _, grant := range c.grants {
		if !grant.At.After(at) {
			want = append(want, grant.Key)
		}
	}
	if !slices.Equal(observed.Ordinary, want) {
		index := 0
		for index < len(want) && index < len(observed.Ordinary) && want[index] == observed.Ordinary[index] {
			index++
		}
		var expectedIssue, actualIssue string
		if index < len(want) {
			expectedIssue = want[index]
		}
		if index < len(observed.Ordinary) {
			actualIssue = observed.Ordinary[index]
		}
		issue := actualIssue
		if issue == "" {
			issue = expectedIssue
		}
		r.fail("ordinary-grant-order", issue, r.order(want), r.order(observed.Ordinary),
			map[string]string{"expected_order": r.order(want), "actual_order": r.order(observed.Ordinary),
				"expected_issue": expectedIssue, "actual_issue": actualIssue, "grant_index": fmt.Sprint(index)})
	}

	// Keep the old fixed trace's generic transition comparison as well, without allowances.
	c.actual = append(c.actual, observed.Holders)
	c.expected = append(c.expected, testadmission.HoldersAt(c.result, at))
	if differences := testadmission.CompareHolders(c.actual, c.expected); len(differences) != 0 {
		found := differences[0]
		r.fail("holder-transition", found.Issue, found.Expected, found.Actual, nil)
	}

	type release struct {
		at    time.Time
		issue string
	}
	var releases []release
	for key, issue := range c.result.Issues {
		for _, slot := range issue.Slots {
			if !slot.Given.IsZero() && !slot.Given.After(at) {
				releases = append(releases, release{at: slot.Given, issue: key})
			}
		}
	}
	slices.SortFunc(releases, func(a, b release) int { return a.at.Compare(b.at) })
	want = want[:0]
	for _, release := range releases {
		want = append(want, release.issue)
	}
	if !slices.Equal(observed.Released, want) {
		r.fail("release-order", "", r.order(want), r.order(observed.Released), nil)
	}
}
