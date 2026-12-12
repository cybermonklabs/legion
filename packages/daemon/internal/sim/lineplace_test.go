package sim

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The tests of this file hold the place an issue takes in the line to the daemon's own line
// (record's waiting line at legion-v19.57.3, legion-v20.42.5, legion-v22.14.1 and today): the
// work that came back stands first, oldest first, and the work that never started after it, by
// the board rank of the root of the tree the daemon's record names it in and then by its own.

// ranked gives in its board rank from the day's start.
func ranked(t *testing.T, in *window.Issue, rank string) *window.Issue {
	t.Helper()
	in.Rank = []window.RankAt{{At: at(t, "00:00"), Rank: rank}}
	return in
}

// treeRoots is three issues of no work of the fixture window: ACME-3, the root of a tree whose
// design gate stands open from 08:00, ranked b, which Dispatch links under ACME-5, ranked z; and
// ACME-4, the root of another tree with its gate open from 08:00, ranked m, under no parent.
func treeRoots(t *testing.T) []*window.Issue {
	t.Helper()
	under := ranked(t, &window.Issue{Key: "ACME-3", Project: "ACME", Gates: openedGate(t, "08:00")}, "b")
	under.Parents = []window.ParentLink{{Parent: "ACME-5", From: at(t, "06:00")}}
	return []*window.Issue{
		under,
		ranked(t, &window.Issue{Key: "ACME-4", Project: "ACME", Gates: openedGate(t, "08:00")}, "m"),
		ranked(t, &window.Issue{Key: "ACME-5", Project: "ACME"}, "z"),
	}
}

// inTree puts in in the tree whose root is tree, by the daemon's entry at entry and by its
// Dispatch parent link from 06:00.
func inTree(t *testing.T, in *window.Issue, tree, entry string) *window.Issue {
	t.Helper()
	in.Parents = []window.ParentLink{{Parent: tree, From: at(t, "06:00")}}
	in.Timeline.Entries = entered(t, tree, entry)
	return in
}

// The line orders the work that never started by the board rank of the root of the tree the
// daemon's record names it in, not by the issue at the top of its Dispatch parent links: ACME-10
// is a member of ACME-3's tree, ranked b, though Dispatch puts ACME-5, ranked z, above that root;
// ACME-20 is a member of ACME-4's tree, ranked m. Both reach the line at 10:00 with an hour of
// implementing and one slot between them, so ACME-10 works first, from 10:00 to 11:00, and ACME-20
// from 11:00 to 12:00, under every rule whatever their own ranks.
func TestTheLineRanksNewWorkByTheTreeTheDaemonNamesIt(t *testing.T) {
	t.Parallel()
	for _, admission := range recordedReleases {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			first := inTree(t, ranked(t, fixtureIssue(t, "ACME-10", "10:00", work(t, phase.Implementing, "10:00", "11:00")), "y"),
				"ACME-3", "10:00")
			second := inTree(t, ranked(t, fixtureIssue(t, "ACME-20", "10:00", work(t, phase.Implementing, "10:00", "11:00")), "a"),
				"ACME-4", "10:00")
			got := runFixture(t, fixtureWindow(t, 1, append(treeRoots(t), first, second)...), Options{
				Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-3":  ran(t, "", nil, ""),
				"ACME-4":  ran(t, "", nil, ""),
				"ACME-5":  ran(t, "", nil, ""),
				"ACME-10": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
				"ACME-20": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			})
		})
	}
}

// A run that does the work its record did places each issue in the line where its record does,
// so the share of priority the holders take is the record's: an issue that waits for its next
// start stands in the part of the work that came back where an earlier piece of its work has
// ended, from that piece's end, and among the work that never started otherwise, by the rank of
// the root of the tree the daemon names it in.
//
// Over the window from 08:00 to 10:00, with one slot, ACME-1 holds the slot from before the
// window's start for its implementing, which runs to 11:00, and ACME-2 stands in testing from
// 07:00 to 11:00 with no slot, a phase v22.14.1 keeps a slot in, both with no worker in a turn;
// so ACME-2 waits for a slot for the whole window, the one pair of a holder and a waiting issue:
//
//   - each in a tree of its own and with no earlier work, ACME-2, ranked A, stands above ACME-1,
//     ranked B, in the work that never started: a share of 1;
//   - with ACME-1 a member of ACME-3's tree, ranked b under ACME-5, ranked z, and ACME-2 a member
//     of ACME-4's tree, ranked m, ACME-1 stands above: a share of 0;
//   - with ACME-2's planning from 06:00 to 07:00 before its testing, its work came back at 07:00,
//     and it stands above ACME-1, which has ended no earlier piece, whatever their ranks: a share
//     of 1;
//   - with ACME-1's planning from 06:00 to 06:30 before its implementing as well, both stand in
//     the work that came back, ACME-1 from 06:30, before ACME-2 from 07:00: a share of 0.
func TestARunAndItsRecordPlaceTheirIssuesInTheLineAlike(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		holder, waiter       []window.WorkSegment
		holderRank, waitRank string
		trees                bool
		want                 float64
	}{
		{
			name:       "each in a tree of its own",
			holder:     []window.WorkSegment{work(t, phase.Implementing, "07:00", "11:00")},
			waiter:     []window.WorkSegment{work(t, phase.Testing, "07:00", "11:00")},
			holderRank: "B", waitRank: "A", want: 1,
		},
		{
			name:       "each a member of another tree",
			holder:     []window.WorkSegment{work(t, phase.Implementing, "07:00", "11:00")},
			waiter:     []window.WorkSegment{work(t, phase.Testing, "07:00", "11:00")},
			holderRank: "B", waitRank: "A", trees: true, want: 0,
		},
		{
			name:   "the waiting issue's work came back",
			holder: []window.WorkSegment{work(t, phase.Implementing, "07:00", "11:00")},
			waiter: []window.WorkSegment{
				work(t, phase.Planning, "06:00", "07:00"), work(t, phase.Testing, "07:00", "11:00"),
			},
			holderRank: "A", waitRank: "Z", want: 1,
		},
		{
			name: "both issues' work came back",
			holder: []window.WorkSegment{
				work(t, phase.Planning, "06:00", "06:30"), work(t, phase.Implementing, "06:30", "11:00"),
			},
			waiter: []window.WorkSegment{
				work(t, phase.Planning, "06:00", "07:00"), work(t, phase.Testing, "07:00", "11:00"),
			},
			holderRank: "Z", waitRank: "A", want: 0,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder := ranked(t, fixtureIssue(t, "ACME-1", "06:00", row.holder...), row.holderRank)
			holder.Timeline.Slots = []window.SlotSpan{{Start: holder.Timeline.Segments[0].Start, End: at(t, "11:00")}}
			waiter := ranked(t, fixtureIssue(t, "ACME-2", "06:00", row.waiter...), row.waitRank)
			issues := []*window.Issue{holder, waiter}
			if row.trees {
				issues = append(treeRoots(t), inTree(t, holder, "ACME-3", "06:00"), inTree(t, waiter, "ACME-4", "06:00"))
			}
			w := fixtureWindow(t, 1, issues...)
			w.To = at(t, "10:00")
			want := PriorityTaken{Rule: row.want, Rank: row.want, PriorityFirst: row.want}
			if got := Score(w).PriorityTaken; got != want {
				t.Errorf("the record gives priorityTaken %+v; want %+v", got, want)
			}
			got := runFixture(t, w, Options{Admission: "legion-v22.14.1", Merge: "recorded", Priority: "rank", Seed: 1})
			if got.Scorecard.PriorityTaken != want {
				t.Errorf("the run gives priorityTaken %+v; want %+v", got.Scorecard.PriorityTaken, want)
			}
		})
	}
}
