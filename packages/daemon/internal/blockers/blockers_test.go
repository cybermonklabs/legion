package blockers

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

func TestUnfinishedOfJudgesAListWhoseIssueHasNoRow(t *testing.T) {
	rows := map[string]Row{"LEGION-901": {Status: "done"}, "LEGION-902": {Status: "in_progress"}}
	if got, want := UnfinishedOf(rows, []string{"LEGION-901", "LEGION-902", "LEGION-903"}), []string{"LEGION-902", "LEGION-903"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("UnfinishedOf = %#v, want %#v in the list's own order", got, want)
	}
	if got := UnfinishedOf(rows, nil); got == nil || len(got) != 0 {
		t.Fatalf("UnfinishedOf of no blockers = %#v, want an empty list", got)
	}
}

func TestRowsIndexesTheProjectByKey(t *testing.T) {
	rows := Rows([]record.DispatchIssueRow{
		{Key: "LEGION-900", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-901"}, Seq: 2},
		{Key: "LEGION-901", Project: "LEGION", Status: "done", Blockers: []string{}, Seq: 1},
	})
	want := map[string]Row{
		"LEGION-900": {Status: "todo", Blockers: []string{"LEGION-901"}},
		"LEGION-901": {Status: "done", Blockers: []string{}},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("Rows = %#v, want %#v", rows, want)
	}
	if got := Unfinished(rows, "LEGION-900"); len(got) != 0 {
		t.Fatalf("Unfinished of an issue whose only blocker is done = %#v, want none", got)
	}
}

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
		{Key: "LEGION-208", Tree: "LEGION-208", Phase: phase.Implementing},
		{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted},
		{Key: "LEGION-214", Tree: "LEGION-208", Phase: phase.Admitted},
		{Key: "LEGION-215", Tree: "LEGION-208", Phase: phase.Planning},
		{Key: "LEGION-211", Tree: "LEGION-211", Phase: phase.Admitted},
		{Key: "LEGION-212", Tree: "LEGION-212", Phase: phase.Testing},
		{Key: "LEGION-213", Tree: "LEGION-213", Phase: phase.Admitted},
	}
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

func TestBlockedNamesTheWaitsDispatchJudgesWhereTheMirrorHoldsNone(t *testing.T) {
	parent := "LEGION-208"
	rows := map[string]Row{
		"LEGION-211": {Status: "todo"},
		"LEGION-209": {Status: "todo"},
	}
	issues := []record.Issue{
		{Key: "LEGION-211", Tree: "LEGION-211", Phase: phase.Admitted},
		{Key: "LEGION-209", Tree: "LEGION-208", Parent: &parent, Phase: phase.Admitted},
	}
	line := []record.LineEntry{{Issue: issues[0], Kind: record.LineQueuedRoot}}
	facts := record.LineFacts{TaskIssueWaits: map[string][]string{
		"LEGION-211": {"OTHER-3"},
		"LEGION-209": {"OTHER-4"},
	}}
	want := []record.BlockedIssue{
		{Issue: "LEGION-209", BlockedBy: []string{"OTHER-4"}},
		{Issue: "LEGION-211", BlockedBy: []string{"OTHER-3"}},
	}
	if got := Blocked(rows, issues, line, facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocked = %#v, want %#v: a project whose admission Dispatch judges keeps no mirrored blockers", got, want)
	}
}

func TestBlockedIsEmptyWhenNothingWaitsOnALink(t *testing.T) {
	got := Blocked(map[string]Row{}, []record.Issue{{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted}}, nil, record.LineFacts{})
	if len(got) != 0 || got == nil {
		t.Fatalf("Blocked = %#v, want an empty list", got)
	}
}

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
	}
}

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
