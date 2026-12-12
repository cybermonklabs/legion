package sim

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// waitFixture is the window of the wait tests: an issue that plans for an hour and implements
// for an hour, which the record shows blocked by an issue of the window that never finishes
// from 10:30 until the link is taken off at 11:30.
func waitFixture(t *testing.T) window.Window {
	t.Helper()
	waiting := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "11:00", "12:00"))
	waiting.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "10:30"), To: at(t, "11:30")}}
	return fixtureWindow(t, 2, waiting, fixtureIssue(t, "ACME-9", "10:00"))
}

// A phase under way goes on while its issue waits on a link, and only its next phase start
// waits: the planning the record shows ends at its own moment though the link stood over it,
// and the implementing that follows starts when the link is taken off.
func TestAPhaseGoesOnWhileItsIssueWaitsAndOnlyTheNextStartWaits(t *testing.T) {
	t.Parallel()
	got := runFixture(t, waitFixture(t), Options{
		Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	// Planning runs 10:00 to 11:00 through the wait; implementing is due at 11:00 and waits for
	// the link, so it runs 11:30 to 12:30.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-12:30"}, "12:30"),
		"ACME-9": ran(t, "", nil, ""),
	})
}

// Under a rule that stops the phase, the wait stops the work under way, and what is left of it
// starts again from where it stopped when the issue comes back.
func TestARuleThatStopsThePhaseStopsIt(t *testing.T) {
	t.Parallel()
	got := runFixture(t, waitFixture(t), Options{
		Admission: "test-cap+cap=2+stops=yes", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	// Planning stops at 10:30 with half an hour of its hour left; the link goes at 11:30, the
	// half hour runs to 12:00, and implementing follows it to 13:00.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
		"ACME-9": ran(t, "", nil, ""),
	})
}

// Release 19.57.3 keeps the slot through a link wait, so the architect's send-back at 11:30
// starts implementing at once. A rule that counts started link waits, and an opaque caller,
// still hold that start until the link ends. The ordinary 12:30 due offset stays unchanged.
func TestALinkWaitHoldsASendBackOnlyUnderARuleThatCountsStartedLinks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		admission string
		waiter    IssueResult
		next      IssueResult
		starts    []string
	}{
		{
			admission: "legion-v19.57.3",
			waiter:    ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
			next:      ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
			starts:    []string{"10:00", "11:00", "11:30", "12:30"},
		},
		{
			admission: "legion-v20.42.5",
			waiter:    ran(t, "10:00", []string{"10:00-11:00", "12:15-12:45"}, "13:15"),
			next:      ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			starts:    []string{"10:00", "11:00", "12:15", "12:45"},
		},
		{
			admission: "test-cap+cap=1",
			waiter:    ran(t, "10:00", []string{"10:00-11:00", "12:15-12:45"}, "13:15"),
			next:      ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			starts:    []string{"10:00", "11:00", "12:15", "12:45"},
		},
	} {
		t.Run(row.admission, func(t *testing.T) {
			t.Parallel()
			waiter := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Implementing, "10:00", "11:00"),
				work(t, phase.Accepting, "11:00", "11:30"),
				work(t, phase.Implementing, "11:30", "12:00"),
				work(t, phase.Accepting, "12:30", "13:00"))
			waiter.Timeline.Moves = []window.PhaseMove{sentBack(t, "11:30", phase.Accepting, "backward", "send_back")}
			waiter.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, "11:15"), To: at(t, "12:15")}}
			next := fixtureIssue(t, "ACME-3", "11:00", work(t, phase.Planning, "11:00", "12:00"))
			w := fixtureWindow(t, 1, waiter, next, fixtureIssue(t, "ACME-9", "10:00"))
			opts := Options{Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1}
			r, err := prepare(w, opts)
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			r.loop()
			got := r.result(opts)
			requireIssues(t, got, map[string]IssueResult{
				waiter.Key: row.waiter,
				next.Key:   row.next,
				"ACME-9":   ran(t, "", nil, ""),
			})
			starts := r.issues[waiter.Key].course.LineWaits
			if len(starts) != len(row.starts) {
				t.Fatalf("worker starts = %+v; want starts at %v", starts, row.starts)
			}
			for i, want := range row.starts {
				if !starts[i].At.Equal(at(t, want)) {
					t.Errorf("start %d = %s; want %s", i, clock(starts[i].At), want)
				}
			}
			// Accepting opens no measured link wait. Implementing at 11:30 does, even
			// under the rule that keeps the slot and starts the rework immediately.
			requireWaitHours(t, got.Scorecard, map[string]WaitHours{
				EndedByLinkRemoved: {Count: 1, Hours: 0.75},
			})
		})
	}
}

// Starting admitted architect work does not exempt the first worker phase from its links.
// Before any work starts the same link holds admission itself, under every kind of caller.
func TestALinkWaitStillHoldsAdmissionAndTheFirstWorkerAfterArchitectWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		admission string
		linkFrom  string
		waiter    IssueResult
		next      IssueResult
		starts    []string
	}{
		{
			name: "v19 before admission", admission: "legion-v19.57.3", linkFrom: "09:00",
			waiter: ran(t, "12:15", []string{"12:15-14:15"}, "14:15"),
			next:   ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			starts: []string{"12:15", "13:15"},
		},
		{
			name: "v20 before admission", admission: "legion-v20.42.5", linkFrom: "09:00",
			waiter: ran(t, "12:15", []string{"12:15-14:15"}, "14:15"),
			next:   ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			starts: []string{"12:15", "13:15"},
		},
		{
			name: "opaque before admission", admission: "test-cap+cap=1", linkFrom: "09:00",
			waiter: ran(t, "12:15", []string{"12:15-14:15"}, "14:15"),
			next:   ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			starts: []string{"12:15", "13:15"},
		},
		{
			name: "v19 after architect", admission: "legion-v19.57.3", linkFrom: "10:30",
			waiter: ran(t, "10:00", []string{"10:00-13:15"}, "13:15"),
			next:   ran(t, "13:15", []string{"13:15-14:15"}, "14:15"),
			starts: []string{"10:00", "12:15"},
		},
		{
			name: "v20 after architect", admission: "legion-v20.42.5", linkFrom: "10:30",
			waiter: ran(t, "10:00", []string{"10:00-10:30", "12:15-13:15"}, "13:15"),
			next:   ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			starts: []string{"10:00", "12:15"},
		},
		{
			name: "opaque after architect", admission: "test-cap+cap=1", linkFrom: "10:30",
			waiter: ran(t, "10:00", []string{"10:00-13:15"}, "13:15"),
			next:   ran(t, "13:15", []string{"13:15-14:15"}, "14:15"),
			starts: []string{"10:00", "12:15"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			waiter := fixtureIssue(t, "ACME-1", "10:00",
				work(t, phase.Admitted, "10:00", "11:00"), work(t, phase.Planning, "11:00", "12:00"))
			waiter.Gates = openedGate(t, "09:00")
			waiter.BlockedBy = []window.BlockLink{{Blocker: "ACME-9", From: at(t, row.linkFrom), To: at(t, "12:15")}}
			next := fixtureIssue(t, "ACME-3", "11:00", work(t, phase.Planning, "11:00", "12:00"))
			w := fixtureWindow(t, 1, waiter, next, fixtureIssue(t, "ACME-9", "10:00"))
			opts := Options{Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1}
			r, err := prepare(w, opts)
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			r.loop()
			requireIssues(t, r.result(opts), map[string]IssueResult{
				waiter.Key: row.waiter,
				next.Key:   row.next,
				"ACME-9":   ran(t, "", nil, ""),
			})
			starts := r.issues[waiter.Key].course.LineWaits
			if len(starts) != len(row.starts) {
				t.Fatalf("phase starts = %+v; want starts at %v", starts, row.starts)
			}
			for i, want := range row.starts {
				if !starts[i].At.Equal(at(t, want)) {
					t.Errorf("start %d = %s; want %s", i, clock(starts[i].At), want)
				}
			}
		})
	}
}

// A child's filing is work of its parent, at its offset from the parent's start: a hold that
// moves the parent's start moves the filing, and the child arrives that much later.
func TestAChildsFilingMovesWithItsParentsStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold []window.HoldSpan
		want map[string]IssueResult
	}{
		{
			// The parent starts at its own arrival, files at 10:15 as the record shows, and
			// the child arrives then and starts at once.
			name: "the parent starts when the record started it",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-10:30"}, "10:30"),
				"ACME-2": ran(t, "10:15", []string{"10:15-11:15"}, "11:15"),
			},
		},
		{
			// A hold holds the parent's start to 11:00, an hour after the record's, so the
			// filing a quarter of an hour into its planning falls at 11:15 and the child
			// arrives and starts then.
			name: "a hold moves the parent's start by an hour",
			hold: []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00"), EndedBy: "released"}},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "11:00", []string{"11:00-11:30"}, "11:30"),
				"ACME-2": ran(t, "11:15", []string{"11:15-12:15"}, "12:15"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "10:30"))
			parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:15")}}
			parent.Holds = row.hold
			parent.Gates = openedGate(t, "09:00")
			child := fixtureIssue(t, "ACME-2", "10:15", work(t, phase.Planning, "10:15", "11:15"))
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:15")}}
			got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// An issue that reopens keeps the work the record shows after the reopen: it runs that work
// from the reopen on, takes a slot for it again, and is done when it ends.
func TestAReopenedIssueKeepsItsLaterWork(t *testing.T) {
	t.Parallel()
	reopened := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "13:00", "14:00"))
	reopened.Status = append(reopened.Status, window.StatusAt{At: at(t, "11:00"), Status: "done"},
		window.StatusAt{At: at(t, "13:00"), Status: "todo"})
	reopened.Timeline.Entries = []window.Entry{
		{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1},
		{At: at(t, "13:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
	}
	reopened.Timeline.Leaves = []window.Leave{
		{At: at(t, "11:00"), Status: "done"},
		{At: at(t, "14:00"), Status: "done"},
	}
	got := runFixture(t, fixtureWindow(t, 1, reopened), Options{
		Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "13:00-14:00"}, "14:00"),
	})
}

// A generation may have left before its first observed work. Later housekeeping is no new
// admission, and active status in the next generation cannot reverse the earlier exit.
func TestRecordedWorkUsesItsGenerationsPreWorkExit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		change   func(*testing.T, *window.Issue)
		start    string
		exit     string
		terminal disposition
	}{
		{name: "todo does not readmit"},
		{name: "active status reverses the park", start: "08:00", change: func(_ *testing.T, in *window.Issue) {
			in.Status[2].Status = "in_progress"
		}},
		{name: "a daemon leave still wins", change: func(t *testing.T, in *window.Issue) {
			in.Status[2].Status = "in_progress"
			in.Timeline.Leaves = []window.Leave{{At: at(t, "07:30"), Status: "backlog"}}
		}},
		{name: "a daemon linger still wins", change: func(t *testing.T, in *window.Issue) {
			in.Status[2].Status = "in_progress"
			in.Timeline.Lingers = []window.Linger{{At: at(t, "07:30")}}
		}},
		{name: "a daemon done move still wins", change: func(t *testing.T, in *window.Issue) {
			in.Status[2].Status = "in_progress"
			in.Timeline.Moves = []window.PhaseMove{{At: at(t, "07:30"), From: "admitted", To: "done"}}
		}},
		{name: "arrival fences a missing entry", change: func(_ *testing.T, in *window.Issue) {
			in.Timeline.Entries = nil
		}},
		{name: "an exit at the entry instant stops no generation", start: "08:00", change: func(t *testing.T, in *window.Issue) {
			in.Status[2].Status = "in_progress"
			in.Timeline.Leaves = []window.Leave{{At: at(t, "06:00"), Status: "backlog"}}
		}},
		{name: "the next entry fences later active status", start: "09:30", change: func(t *testing.T, in *window.Issue) {
			in.Timeline.Entries = append(in.Timeline.Entries,
				window.Entry{At: at(t, "09:00"), Tree: in.Key, Generation: 2, Reopen: true})
			in.Status = append(in.Status, window.StatusAt{At: at(t, "09:00:04"), Status: "in_progress"})
			in.Timeline.Segments = append(in.Timeline.Segments,
				window.WorkSegment{Phase: string(phase.Admitted), Start: at(t, "09:30"), EndedBy: "open"})
		}},
		{name: "an authoritative exit after first work stays terminal", start: "08:00", exit: "08:30", terminal: parked,
			change: func(t *testing.T, in *window.Issue) {
				in.Timeline.Leaves = []window.Leave{{At: at(t, "08:30"), Status: "backlog"}}
			}},
		{name: "work before the park keeps its exit", start: "06:30", exit: "07:00", terminal: parked,
			change: func(t *testing.T, in *window.Issue) {
				in.Timeline.Segments = []window.WorkSegment{work(t, phase.Admitted, "06:30", "06:45")}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := fixtureIssue(t, "ACME-1", "06:00",
				window.WorkSegment{Phase: string(phase.Admitted), Start: at(t, "08:00"), EndedBy: "open"})
			in.Timeline.Entries = entered(t, in.Key, "06:00")
			in.Status = append(in.Status,
				window.StatusAt{At: at(t, "07:00"), Status: "backlog"},
				window.StatusAt{At: at(t, "07:00:04"), Status: "todo"})
			if row.change != nil {
				row.change(t, in)
			}
			want := 0
			if row.start != "" {
				want = 1
			}
			end := at(t, "12:00")
			iss := newIssueRun(in, end, nil)
			if len(iss.stages) != want {
				t.Fatalf("recorded stages = %d; want %d", len(iss.stages), want)
			}
			flights := recordedFlight(in, end)
			if len(flights) != want {
				t.Fatalf("recorded flights = %d; want %d", len(flights), want)
			}
			if want == 0 {
				return
			}
			got := iss.stages[0]
			if !got.recBase.Equal(at(t, row.start)) || got.entry != &in.Timeline.Entries[len(in.Timeline.Entries)-1] {
				t.Errorf("stage starts at %s with entry %+v; want %s in the latest generation", got.recBase, got.entry, row.start)
			}
			if got.terminal != row.terminal || !got.exit.Equal(moment(t, row.exit)) {
				t.Errorf("stage exit = %d at %s; want %d at %s", got.terminal, got.exit, row.terminal, row.exit)
			}
			if row.exit != "" {
				end = at(t, row.exit)
			}
			if !flights[0].From.Equal(at(t, row.start)) || !flights[0].To.Equal(end) {
				t.Errorf("recorded flight = %+v; want %s to %s", flights[0], row.start, end)
			}
		})
	}
}

// A hold on an ancestor holds a start at the hold's own recorded time: the child starts when
// the record released the hold, and the same window without the hold starts it at its arrival.
func TestAnAncestorsHoldHoldsAStartAtItsRecordedTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold []window.HoldSpan
		want map[string]IssueResult
	}{
		{
			name: "the ancestor is held from 10:00 to 11:00",
			hold: []window.HoldSpan{{Start: at(t, "10:00"), End: at(t, "11:00"), EndedBy: "released"}},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
		{
			name: "the ancestor is held at no moment",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ancestor := fixtureIssue(t, "ACME-1", "09:00")
			ancestor.Holds = row.hold
			ancestor.Gates = openedGate(t, "09:00")
			child := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
			child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "09:00")}}
			got := runFixture(t, fixtureWindow(t, 2, ancestor, child), Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// A design gate that stands closed holds a member's start until the record opens it.
func TestADesignGateHoldsAStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		gates []window.GateEvent
		want  map[string]IssueResult
	}{
		{
			name: "the tree's gate is registered closed and opens at 11:00",
			gates: []window.GateEvent{
				{At: at(t, "09:30"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1},
				{At: at(t, "11:00"), Kind: "opened", Artifact: "art-1", Version: 1, Open: true},
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
		{
			name: "the tree's gate is registered open",
			gates: []window.GateEvent{
				{At: at(t, "09:30"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true},
			},
			want: map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureIssue(t, "ACME-1", "09:00")
			root.Gates = row.gates
			member := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00"))
			member.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "09:30")}}
			w := fixtureWindow(t, 2, root, member)
			w.GateSteps = []string{"spec"}
			got := runFixture(t, w, Options{
				Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// The daemon's down span holds every start at its recorded time: an issue that arrives while the
// daemon is down starts at the boot that ends the span, and so does a start that falls due
// inside it, while the work already under way runs through it.
func TestADownSpanHoldsEveryStart(t *testing.T) {
	t.Parallel()
	arrived := fixtureIssue(t, "ACME-1", "11:30", work(t, phase.Planning, "11:30", "12:30"))
	working := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Implementing, "11:15", "12:15"))
	w := fixtureWindow(t, 2, arrived, working)
	w.DownSpans = []window.Span{{From: at(t, "11:00"), To: at(t, "12:00")}}
	w.Boots = []window.Boot{{At: at(t, "12:00"), Started: at(t, "12:00")}}
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	// ACME-1 arrives at 11:30, inside the span, and starts at the boot; ACME-2's planning runs
	// as the record shows it, and its implementing, due at 11:15, waits for the boot too.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
		"ACME-2": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
	})
}

// A fact the record places between two pieces of an issue's work stands once the piece before
// it has ended: here the parent files its child at 10:45, after its planning ended at 10:30 and
// before its implementing starts at 11:00, and the child arrives then (and is done at 10:55, so
// the parent's next start waits for no open child). A later stop of the next
// piece cannot unmake work already done.
func TestAChildFiledBetweenTwoPiecesOfWorkArrives(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "10:30"), work(t, phase.Implementing, "11:00", "11:30"))
	parent.Children = []window.ChildFiling{{Child: "ACME-2", At: at(t, "10:45")}}
	parent.Gates = openedGate(t, "10:00")
	child := fixtureIssue(t, "ACME-2", "10:45", work(t, phase.Planning, "10:45", "10:55"))
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:45")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
		Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:30"}, "11:30"),
		"ACME-2": ran(t, "10:45", []string{"10:45-10:55"}, "10:55"),
	})
}

// An open child holds its parent from the moment the record shows it hanging under the parent,
// whatever its Dispatch status, and until it is closed or moved to icebox: the daemon reads
// every open Dispatch child of a parent, a child the architect has filed and not released yet
// among them (record.ChildOpen, record.OpenChildWaits). A child whose arrival its parent's own
// work places comes into being at that filing, which TestAChildsFilingMovesWithItsParentsStart
// holds.
func TestAnOpenChildHoldsItsParentFromItsFilingAndNotItsArrival(t *testing.T) {
	t.Parallel()
	parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "12:00"))
	parent.Gates = openedGate(t, "10:00")
	child := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "11:30"))
	child.Status = []window.StatusAt{{At: at(t, "10:30"), Status: "backlog"}, {At: at(t, "11:00"), Status: "todo"}}
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "10:30")}}
	got := runFixture(t, fixtureWindow(t, 2, parent, child), Options{
		Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	// The child hangs under its parent from 10:30, in backlog: the parent's wait begins there,
	// its slot comes back and its planning stops with an hour and a half left. The child reaches
	// the line at 11:00 and is done at 11:30, and the parent runs the rest to 13:00.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-10:30", "11:30-13:00"}, "13:00"),
		"ACME-2": ran(t, "11:00", []string{"11:00-11:30"}, "11:30"),
	})
}

// A tree's own root starts whatever its own design gate says: the daemon admits a root that
// never ran wherever its gate stands (record.QueuedRoot, record.ran), and the gate holds the
// first phase of an issue standing at admitted only after that (record's firstPhaseStartsNow).
// A member of the tree is held by its tree root's gate all the same, which
// TestADesignGateHoldsAStart holds.
func TestARootThatNeverRanStartsWhateverItsOwnGateSays(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Admitted, "10:00", "11:00"), work(t, phase.Planning, "12:00", "13:00"))
	root.Gates = []window.GateEvent{
		{At: at(t, "09:00"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1},
		{At: at(t, "12:00"), Kind: "opened", Artifact: "art-1", Version: 1, Open: true},
	}
	got := runFixture(t, fixtureWindow(t, 2, root), Options{
		Admission: "main+cap=2", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	// The root takes a slot at 10:00 and its architect writes the design to 11:00; the closed
	// gate then holds its first phase, which starts when the gate opens at 12:00. A gate gives
	// no slot back, so it holds one from its start to its done.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-13:00"}, "13:00"),
	})
}
