package blockers

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestWaitsIsDispatchsEligibilityAndHoldsAnIssueItHasNotReported(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rows  map[string]Row
		key   string
		waits bool
	}{
		{
			name: "an issue Dispatch reports not eligible, whatever the mirror says of its blockers",
			rows: map[string]Row{
				"LEGION-900": {Status: "todo", Eligible: false, Known: true},
				"LEGION-901": {Status: "done", Eligible: true, Known: true},
			},
			key:   "LEGION-900",
			waits: true,
		},
		{name: "an issue Dispatch reports eligible", rows: map[string]Row{"LEGION-900": {Status: "todo", Eligible: true, Known: true}}, key: "LEGION-900"},
		{name: "a row whose eligibility Dispatch has not reported", rows: map[string]Row{"LEGION-900": {Status: "todo"}}, key: "LEGION-900", waits: true},
		{name: "a key with no row of its own, which Dispatch has not reported either", rows: map[string]Row{"LEGION-901": {Status: "todo", Known: true}},
			key: "LEGION-900", waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if waits := Waits(tc.rows, tc.key); waits != tc.waits {
				t.Fatalf("Waits(%s) = %t, want %t: admission needs current eligibility (R48), so only Dispatch's report of it eligible "+
					"lets an issue start, and an issue with no report, no row or a row without one, waits", tc.key, waits, tc.waits)
			}
		})
	}
}

func TestRowsIndexesTheProjectByKey(t *testing.T) {
	rows := Rows([]record.DispatchIssueRow{
		{Key: "LEGION-900", Project: "LEGION", Status: "todo", Eligible: new(false), Seq: 2, Place: 3, Placed: true},
		{Key: "LEGION-901", Project: "LEGION", Status: "done", Seq: 1},
	})
	want := map[string]Row{
		"LEGION-900": {Status: "todo", Eligible: false, Known: true, Seq: 2, Place: 3, Placed: true},
		"LEGION-901": {Status: "done", Seq: 1},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("Rows = %#v, want %#v", rows, want)
	}
	if !Waits(rows, "LEGION-900") {
		t.Fatal("an issue Dispatch reports not eligible does not wait, want it waiting on Dispatch's report alone")
	}
	if place, placed := Place(rows)("LEGION-900"); place != 3 || !placed {
		t.Fatalf("the place of LEGION-900 = %d, %t; want 3 in Dispatch's order", place, placed)
	}
	if _, placed := Place(rows)("LEGION-901"); placed {
		t.Fatal("LEGION-901, which Dispatch's order leaves out, is placed")
	}
}

func TestBlockedListsTheWaitingRootsAndTheHeldChildrenByKey(t *testing.T) {
	rows := map[string]Row{
		"LEGION-211": {Status: "todo", Known: true},
		"LEGION-212": {Status: "todo", Known: true},
		"LEGION-213": {Status: "todo", Known: true},
		"LEGION-209": {Status: "todo", Known: true},
		"LEGION-214": {Status: "todo", Eligible: true, Known: true},
		"LEGION-216": {Status: "todo"},
	}
	issues := []record.Issue{
		{Key: "LEGION-208", Tree: "LEGION-208", Phase: phase.Implementing},
		{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted},
		{Key: "LEGION-214", Tree: "LEGION-208", Phase: phase.Admitted},
		{Key: "LEGION-215", Tree: "LEGION-208", Phase: phase.Planning},
		{Key: "LEGION-211", Tree: "LEGION-211", Phase: phase.Admitted},
		{Key: "LEGION-212", Tree: "LEGION-212", Phase: phase.Testing},
		{Key: "LEGION-213", Tree: "LEGION-213", Phase: phase.Admitted},
		{Key: "LEGION-216", Tree: "LEGION-208", Phase: phase.Admitted},
	}
	line := []record.LineEntry{
		{Issue: issues[4], Kind: record.LineQueuedRoot},
		{Issue: issues[5], Kind: record.LineQueuedRoot},
		{Issue: issues[6], Kind: record.LineQueuedRoot},
	}

	want := []record.BlockedIssue{{Issue: "LEGION-209"}, {Issue: "LEGION-211"}, {Issue: "LEGION-212"}, {Issue: "LEGION-213"}, {Issue: "LEGION-216"}}
	if got := Blocked(rows, issues, line, record.LineFacts{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocked = %#v, want %#v by issue key, each naming no blocker: the daemon keeps Dispatch's eligibility alone, and "+
			"LEGION-212, a queued root that carries a run, waits on it as every queued root does (R48)", got, want)
	}
}

func TestBlockedIsEmptyWhenNothingWaitsOnALink(t *testing.T) {
	got := Blocked(map[string]Row{"LEGION-209": {Status: "todo", Eligible: true, Known: true}},
		[]record.Issue{{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted}}, nil, record.LineFacts{})
	if len(got) != 0 || got == nil {
		t.Fatalf("Blocked = %#v, want an empty list: Dispatch reports the one held child eligible, and an issue with no report "+
			"of it would wait (R48)", got)
	}
}

func TestAStartedIssuePastItsReviewWaitsOnNothing(t *testing.T) {
	rows := map[string]Row{}
	for _, tc := range []struct {
		at   phase.Phase
		from phase.Phase
		want bool
	}{
		{at: phase.Implementing, want: true},
		{at: phase.Held, from: phase.Reviewing, want: true},
		{at: phase.Accepting},
		{at: phase.Held, from: phase.Accepting},
		{at: phase.Retro},
		{at: phase.Merging},
	} {
		issue := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Phase: tc.at, Status: "in_progress", DispatchStatus: "in_progress"}
		if tc.from != "" {
			issue.Hold = &record.Hold{From: tc.from, Reason: record.HoldEscalated}
		}
		rows["LEGION-1"] = Row{Status: "in_progress", Known: true}
		if got := waitsOf(rows, issue, record.LineFacts{}).Blocked; got != tc.want {
			t.Errorf("an issue in %s (held from %q) waits on its blockers %t, want %t", tc.at, tc.from, got, tc.want)
		}
	}
}

func TestBlockedNamesAParentsOpenChildrenAndNoBlockerOfAChildDispatchHolds(t *testing.T) {
	parent := "LEGION-10"
	rows := Rows([]record.DispatchIssueRow{
		{Key: "LEGION-11", Status: "todo", Eligible: new(false)},
		{Key: "LEGION-12", Status: "todo", Eligible: new(true)},
		{Key: "LEGION-10", Status: "todo", Eligible: new(true)},
	})
	issues := []record.Issue{
		{Key: "LEGION-10", Tree: "LEGION-10", Phase: phase.Admitted, Status: "todo"},
		{Key: "LEGION-11", Tree: "LEGION-10", Parent: &parent, Phase: phase.Admitted, Status: "todo"},
		{Key: "LEGION-12", Tree: "LEGION-10", Parent: &parent, Phase: phase.Admitted, Status: "todo"},
	}
	facts := record.LineFacts{ChildWaits: map[string]record.ChildWait{parent: {Parent: parent, Open: []record.OpenChild{
		{Key: "LEGION-11", Status: "todo", Released: true},
		{Key: "LEGION-12", Status: "todo", Released: true},
	}}}}
	want := []record.BlockedIssue{
		{Issue: "LEGION-10", BlockedBy: []string{"LEGION-11", "LEGION-12"}},
		{Issue: "LEGION-11"},
	}
	if got := Blocked(rows, issues, nil, facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocked = %#v, want %#v: the parent named with its open children, the child Dispatch reports not eligible with no blocker named", got, want)
	}
}
