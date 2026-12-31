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

func TestShownBlockedNamesDispatchsBlockersOnlyForIssuesItsAnswerHolds(t *testing.T) {
	const copied, shown = "LEGION-90", "OTHER-7"
	child := func(key, status string) record.Issue {
		return record.Issue{Key: key, Tree: "LEGION-1", Phase: phase.Admitted, Status: status}
	}
	root := func(key string) record.Issue {
		return record.Issue{Key: key, Tree: key, Phase: phase.Admitted, Status: "todo"}
	}
	readmittedAt := func(seq int64, issue record.Issue) record.Issue {
		issue.ReadmittedSeq = seq
		return issue
	}
	movedToTodoAt := func(seq int64, issue record.Issue) record.Issue {
		issue.TodoMoveSeq = seq
		return issue
	}
	seen := record.VisibleBlockers{Revision: 3, Keys: []string{shown}}
	issues := []record.Issue{
		root("LEGION-10"), root("LEGION-11"), root("LEGION-12"),
		child("LEGION-21", "todo"), child("LEGION-22", "in_progress"), child("LEGION-23", "backlog"),
		root("LEGION-30"), root("LEGION-31"),
		readmittedAt(4, root("LEGION-13")), readmittedAt(3, root("LEGION-14")), readmittedAt(4, child("LEGION-24", "todo")),
		movedToTodoAt(4, root("LEGION-15")), movedToTodoAt(3, root("LEGION-16")), movedToTodoAt(4, child("LEGION-25", "todo")),
	}
	rows := map[string]Row{copied: {Status: "todo"}}
	for _, issue := range issues {
		rows[issue.Key] = Row{Status: issue.Status, Blockers: []string{copied}}
	}
	facts := record.LineFacts{VisibleBlockers: map[string]record.VisibleBlockers{
		"LEGION-10": seen, "LEGION-11": {Revision: 3},
		"LEGION-21": seen, "LEGION-22": seen, "LEGION-23": seen,
		"LEGION-30": seen, "LEGION-31": seen,
		"LEGION-13": seen, "LEGION-14": seen, "LEGION-24": seen,
		"LEGION-15": seen, "LEGION-16": seen, "LEGION-25": seen,
	}}
	line := []record.LineEntry{
		{Issue: issues[0], Kind: record.LineQueuedRoot},
		{Issue: issues[1], Kind: record.LineQueuedRoot},
		{Issue: issues[2], Kind: record.LineQueuedRoot},
		{Issue: issues[6], Kind: record.LineAnswered, Holds: true},
		{Issue: issues[7], Kind: record.LineWaitingOnIssue, Waits: []string{"LEGION-32"}},
		{Issue: issues[8], Kind: record.LineQueuedRoot},
		{Issue: issues[9], Kind: record.LineQueuedRoot},
		{Issue: issues[11], Kind: record.LineQueuedRoot},
		{Issue: issues[12], Kind: record.LineQueuedRoot},
	}
	slots := []record.Slot{{Issue: "LEGION-22"}, {Issue: "LEGION-30"}}
	want := []record.BlockedIssue{
		{Issue: "LEGION-10", BlockedBy: []string{shown}},
		{Issue: "LEGION-12", BlockedBy: []string{copied}},
		{Issue: "LEGION-13", BlockedBy: []string{copied}},
		{Issue: "LEGION-14", BlockedBy: []string{shown}},
		{Issue: "LEGION-15", BlockedBy: []string{copied}},
		{Issue: "LEGION-16", BlockedBy: []string{shown}},
		{Issue: "LEGION-21", BlockedBy: []string{shown}},
		{Issue: "LEGION-24", BlockedBy: []string{copied}},
		{Issue: "LEGION-25", BlockedBy: []string{copied}},
		{Issue: "LEGION-31", BlockedBy: []string{"LEGION-32", shown}},
	}
	if got := ShownBlocked(rows, issues, slots, line, facts); !reflect.DeepEqual(got, want) {
		t.Errorf("ShownBlocked = %+v, want %+v", got, want)
	}
	if got, want := Blocked(rows, issues, line, facts), Blocked(rows, issues, line, record.LineFacts{}); !reflect.DeepEqual(got, want) {
		t.Errorf("the list admission judges by = %+v beside Dispatch's shown blockers, want %+v as without them", got, want)
	}
}

func TestShownBlockedNamesAClosedBlockerOfAReturningIssueWithoutASlot(t *testing.T) {
	t.Parallel()
	waiter := record.Issue{Key: "LEGION-2", Tree: "LEGION-2", Phase: phase.Planning, Status: "in_progress"}
	facts := record.LineFacts{VisibleBlockers: map[string]record.VisibleBlockers{
		waiter.Key: {Revision: 3, Keys: []string{"OTHER-1"}, ClosedWithoutDelivery: []string{"OTHER-1"}},
	}}
	line := []record.LineEntry{{Issue: waiter, Kind: record.LineReturning}}
	got := ShownBlocked(nil, []record.Issue{waiter}, nil, line, facts)
	want := []record.BlockedIssue{{Issue: waiter.Key, BlockedBy: []string{"OTHER-1"}, ClosedWithoutDelivery: []string{"OTHER-1"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("returning issue without a slot has blocked rows %+v, want %+v", got, want)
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
