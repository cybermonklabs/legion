package blockers

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Unfinished is the whole judgement the mirror exists for, and it is read inside a transaction
// that can ask Dispatch nothing: what it does not know, it treats as still blocking.
func TestUnfinishedHoldsOnEveryBlockerThatIsNotDone(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows map[string]Row
		key  string
		want []string
	}{
		{
			name: "done is the Dispatch status done, exactly",
			rows: map[string]Row{
				"LEGION-900": {Status: "todo", Blockers: []string{"LEGION-901", "LEGION-902", "LEGION-903", "LEGION-904"}},
				"LEGION-901": {Status: "done"},
				"LEGION-902": {Status: "backlog"},
				"LEGION-903": {Status: "icebox"},
				"LEGION-904": {Status: "in_progress"},
			},
			key:  "LEGION-900",
			want: []string{"LEGION-902", "LEGION-903", "LEGION-904"},
		},
		{
			name: "a blocker with no row of its own is not done",
			rows: map[string]Row{
				"LEGION-900": {Status: "todo", Blockers: []string{"LEGION-901", "LEGION-902"}},
				"LEGION-902": {Status: "done"},
			},
			key:  "LEGION-900",
			want: []string{"LEGION-901"},
		},
		{
			name: "a key with no row of its own waits on nothing",
			rows: map[string]Row{"LEGION-901": {Status: "todo"}},
			key:  "LEGION-900",
			want: []string{},
		},
		{
			name: "nothing unfinished is an empty answer",
			rows: map[string]Row{
				"LEGION-900": {Status: "todo", Blockers: []string{"LEGION-901", "LEGION-902"}},
				"LEGION-901": {Status: "done"},
				"LEGION-902": {Status: "done"},
			},
			key:  "LEGION-900",
			want: []string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Unfinished(tc.rows, tc.key)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Unfinished(%s) = %#v, want %#v in the row's own order", tc.key, got, tc.want)
			}
		})
	}
}

// UnfinishedOf judges a list its caller holds, so an issue the mirror has no row of yet is judged
// all the same, and by the same rule as a mirrored one: a blocker with no row is not done.
func TestUnfinishedOfJudgesAListWhoseIssueHasNoRow(t *testing.T) {
	rows := map[string]Row{"LEGION-901": {Status: "done"}, "LEGION-902": {Status: "in_progress"}}
	if got, want := UnfinishedOf(rows, []string{"LEGION-901", "LEGION-902", "LEGION-903"}), []string{"LEGION-902", "LEGION-903"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("UnfinishedOf = %#v, want %#v in the list's own order", got, want)
	}
	if got := UnfinishedOf(rows, nil); got == nil || len(got) != 0 {
		t.Fatalf("UnfinishedOf of no blockers = %#v, want an empty list", got)
	}
}

// Every caller reads its project's mirror in one query and judges in memory, so the rows arrive
// as a slice and are indexed by key once.
func TestRowsIndexesTheProjectByKey(t *testing.T) {
	rows := Rows([]record.DispatchIssueRow{
		{Key: "LEGION-900", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-901"}, Seq: 2},
		{Key: "LEGION-901", Project: "LEGION", Status: "done", Blockers: []string{}, Seq: 1},
	})
	want := map[string]Row{
		"LEGION-900": {Status: "todo", Blockers: []string{"LEGION-901"}, Seq: 2},
		"LEGION-901": {Status: "done", Blockers: []string{}, Seq: 1},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("Rows = %#v, want %#v", rows, want)
	}
	if got := Unfinished(rows, "LEGION-900"); len(got) != 0 {
		t.Fatalf("Unfinished of an issue whose only blocker is done = %#v, want none", got)
	}
}

// Blocked is the one list the state shows and the tick notice carries: a waiting root promotion
// would skip and a child the workflow holds at `admitted`, together and sorted by issue key, each
// with what it still waits on. A root carrying a run is never judged, a child of a tree that is
// past `admitted` has already started, and an issue whose blockers are all done is in neither
// half.
func TestBlockedListsTheWaitingRootsAndTheHeldChildrenByKey(t *testing.T) {
	rows := map[string]Row{
		"LEGION-211": {Status: "todo", Blockers: []string{"LEGION-300"}},
		"LEGION-212": {Status: "todo", Blockers: []string{"LEGION-301"}},
		"LEGION-213": {Status: "todo", Blockers: []string{"LEGION-302"}},
		"LEGION-209": {Status: "todo", Blockers: []string{"LEGION-300", "LEGION-303"}},
		"LEGION-214": {Status: "todo", Blockers: []string{"LEGION-303"}},
		"LEGION-300": {Status: "in_progress"},
		"LEGION-301": {Status: "in_progress"},
		"LEGION-303": {Status: "done"},
	}
	issues := []record.Issue{
		// The root of a live tree, admitted and slotted, with a child held behind an unfinished
		// issue and one whose blockers are all done.
		{Key: "LEGION-208", Tree: "LEGION-208", Phase: phase.Implementing},
		{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted},
		{Key: "LEGION-214", Tree: "LEGION-208", Phase: phase.Admitted},
		// A child already past `admitted`: its own start read the links once and is done with them.
		{Key: "LEGION-215", Tree: "LEGION-208", Phase: phase.Planning},
		// Three roots in the waiting line: one blocked, one carrying a run into a tree of its own,
		// and one whose blocker Dispatch has not recorded at all.
		{Key: "LEGION-211", Tree: "LEGION-211", Phase: phase.Admitted},
		{Key: "LEGION-212", Tree: "LEGION-212", Phase: phase.Testing},
		{Key: "LEGION-213", Tree: "LEGION-213", Phase: phase.Admitted},
	}
	// The line as admission reads it: three roots whose trees have still to be opened.
	line := []record.LineEntry{
		{Issue: issues[4], Kind: record.LineQueuedRoot},
		{Issue: issues[5], Kind: record.LineQueuedRoot},
		{Issue: issues[6], Kind: record.LineQueuedRoot},
	}

	want := []record.BlockedIssue{
		{Issue: "LEGION-209", BlockedBy: []string{"LEGION-300"}},
		{Issue: "LEGION-211", BlockedBy: []string{"LEGION-300"}},
		{Issue: "LEGION-213", BlockedBy: []string{"LEGION-302"}},
	}
	if got := Blocked(rows, issues, line, record.LineFacts{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocked = %#v, want %#v by issue key", got, want)
	}
}

// Nothing blocked is an empty list, never nil: the state serves it as an array and the notice
// leaves it out.
func TestBlockedIsEmptyWhenNothingWaitsOnALink(t *testing.T) {
	got := Blocked(map[string]Row{}, []record.Issue{{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted}}, nil, record.LineFacts{})
	if len(got) != 0 || got == nil {
		t.Fatalf("Blocked = %#v, want an empty list", got)
	}
}

// What a started issue waits on, for the release of its row, is asked only of an issue whose
// phase keeps a row (record.KeepsSlot). The same unfinished link holds an issue in implementing
// or held from reviewing, and holds nothing of one in accepting or held from it, in retro or in
// merging: those phases keep their row and give none back, and their work goes on whatever the
// link says. So no wait is kept through that row either (KeptWaits), and the rule that names the
// wait names the phase as well, whatever order the admission pass runs its releases in.
func TestAStartedIssuePastItsReviewWaitsOnNothing(t *testing.T) {
	rows := Rows([]record.DispatchIssueRow{{Key: "LEGION-9", Status: "in_progress"}})
	for _, tc := range []struct {
		at   phase.Phase
		from phase.Phase
		want []string
	}{
		{at: phase.Implementing, want: []string{"LEGION-9"}},
		{at: phase.Held, from: phase.Reviewing, want: []string{"LEGION-9"}},
		{at: phase.Accepting},
		{at: phase.Held, from: phase.Accepting},
		{at: phase.Retro},
		{at: phase.Merging},
	} {
		issue := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Phase: tc.at, Status: "in_progress", DispatchStatus: "in_progress"}
		if tc.from != "" {
			issue.Hold = &record.Hold{From: tc.from, Reason: record.HoldEscalated}
		}
		rows["LEGION-1"] = Row{Status: "in_progress", Blockers: []string{"LEGION-9"}}
		if got := waitsOf(rows, issue, record.LineFacts{}).Issues; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("an issue in %s (held from %q) waits on %v, want %v", tc.at, tc.from, got, tc.want)
		}
		if kept := KeptWaits(rows, issue, record.LineFacts{}); len(kept) != 0 {
			t.Errorf("an issue in %s (held from %q) keeps a wait on %v through its row, want none", tc.at, tc.from, kept)
		}
	}
}

// A child of a running tree that waits at admitted on its own blocked_by link to its parent, which
// waits for its open children, stands in two deciders at once: the child hold reads its link
// (Holds), which names the parent as a blocker, and the children-first judgement reads the same
// link as a cycle (record.OpenChild.Cycle, record.ChildWaitRows). Blocked keeps one row for the
// child, with the parent named once in blockedBy and named as the cycle, whichever row comes
// first. The parent's own row names its open child and no cycle, and a child of the same parent
// held by a link to an issue outside the chain is the control: a plain blocked row.
func TestBlockedKeepsTheCycleOfAChildBothDecidersName(t *testing.T) {
	parent := "LEGION-10"
	rows := Rows([]record.DispatchIssueRow{
		{Key: "LEGION-11", Status: "todo", Blockers: []string{"LEGION-10"}},
		{Key: "LEGION-12", Status: "todo", Blockers: []string{"LEGION-900"}},
		{Key: "LEGION-10", Status: "todo"},
		{Key: "LEGION-900", Status: "todo"},
	})
	issues := []record.Issue{
		{Key: "LEGION-10", Tree: "LEGION-10", Phase: phase.Admitted, Status: "todo"},
		{Key: "LEGION-11", Tree: "LEGION-10", Parent: &parent, Phase: phase.Admitted, Status: "todo"},
		{Key: "LEGION-12", Tree: "LEGION-10", Parent: &parent, Phase: phase.Admitted, Status: "todo"},
	}
	facts := record.LineFacts{ChildWaits: map[string]record.ChildWait{parent: {Parent: parent, Open: []record.OpenChild{
		{Key: "LEGION-11", Status: "todo", Released: true, Cycle: parent},
		{Key: "LEGION-12", Status: "todo", Released: true},
	}}}}
	want := []record.BlockedIssue{
		{Issue: "LEGION-10", BlockedBy: []string{"LEGION-11", "LEGION-12"}},
		{Issue: "LEGION-11", BlockedBy: []string{"LEGION-10"}, Cycle: parent},
		{Issue: "LEGION-12", BlockedBy: []string{"LEGION-900"}},
	}
	if got := Blocked(rows, issues, nil, facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocked = %#v, want %#v: the child's link row and its cycle row merged into one row that names the cycle", got, want)
	}
}
