package blockers

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestUnmetIsTheListDispatchReports(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rows  map[string]Row
		key   string
		want  []string
		waits bool
	}{
		{
			name: "the unmet blockers Dispatch reported, in its order, whatever the mirror says of them",
			rows: map[string]Row{
				"LEGION-900": {Status: "todo", Unmet: []string{"LEGION-902", "LEGION-901"}, Known: true},
				"LEGION-901": {Status: "done", Known: true},
			},
			key:   "LEGION-900",
			want:  []string{"LEGION-902", "LEGION-901"},
			waits: true,
		},
		{
			name:  "no unmet blocker reported",
			rows:  map[string]Row{"LEGION-900": {Status: "todo", Unmet: []string{}, Known: true}},
			key:   "LEGION-900",
			want:  []string{},
			waits: false,
		},
		{
			name:  "a row whose unmet blockers Dispatch has not reported",
			rows:  map[string]Row{"LEGION-900": {Status: "todo"}},
			key:   "LEGION-900",
			want:  []string{},
			waits: true,
		},
		{
			name:  "a key with no row of its own",
			rows:  map[string]Row{"LEGION-901": {Status: "todo", Unmet: []string{"LEGION-902"}, Known: true}},
			key:   "LEGION-900",
			want:  []string{},
			waits: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, waits := Unmet(tc.rows, tc.key)
			if !reflect.DeepEqual(got, tc.want) || waits != tc.waits {
				t.Fatalf("Unmet(%s) = %#v, %t; want %#v, %t", tc.key, got, waits, tc.want, tc.waits)
			}
			if len(got) > 0 {
				got[0] = "LEGION-999"
				if tc.rows[tc.key].Unmet[0] == "LEGION-999" {
					t.Fatalf("Unmet(%s) handed out the row's own list", tc.key)
				}
			}
		})
	}
}

func TestRowsIndexesTheProjectByKey(t *testing.T) {
	rows := Rows([]record.DispatchIssueRow{
		{Key: "LEGION-900", Project: "LEGION", Status: "todo", Unmet: []string{"LEGION-901"}, UnmetKnown: true, Seq: 2, Place: 3, Placed: true},
		{Key: "LEGION-901", Project: "LEGION", Status: "done", Seq: 1},
	})
	want := map[string]Row{
		"LEGION-900": {Status: "todo", Unmet: []string{"LEGION-901"}, Known: true, Seq: 2, Place: 3, Placed: true},
		"LEGION-901": {Status: "done", Seq: 1},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("Rows = %#v, want %#v", rows, want)
	}
	if got, waits := Unmet(rows, "LEGION-900"); !waits || !reflect.DeepEqual(got, []string{"LEGION-901"}) {
		t.Fatalf("Unmet of an issue Dispatch reports blocked by a blocker the mirror reads done = %#v, %t; want Dispatch's list", got, waits)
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
		"LEGION-211": {Status: "todo", Unmet: []string{"LEGION-300"}, Known: true},
		"LEGION-212": {Status: "todo", Unmet: []string{"LEGION-301"}, Known: true},
		"LEGION-213": {Status: "todo", Unmet: []string{"LEGION-302"}, Known: true},
		"LEGION-209": {Status: "todo", Unmet: []string{"LEGION-300"}, Known: true},
		"LEGION-214": {Status: "todo", Unmet: []string{}, Known: true},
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

	want := []record.BlockedIssue{
		{Issue: "LEGION-209", BlockedBy: []string{"LEGION-300"}},
		{Issue: "LEGION-211", BlockedBy: []string{"LEGION-300"}},
		{Issue: "LEGION-213", BlockedBy: []string{"LEGION-302"}},
		{Issue: "LEGION-216", BlockedBy: []string{}},
	}
	if got := Blocked(rows, issues, line, record.LineFacts{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("Blocked = %#v, want %#v by issue key, the child whose unmet blockers Dispatch has not reported held on none named", got, want)
	}
}

func TestBlockedIsEmptyWhenNothingWaitsOnALink(t *testing.T) {
	got := Blocked(map[string]Row{}, []record.Issue{{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted}}, nil, record.LineFacts{})
	if len(got) != 0 || got == nil {
		t.Fatalf("Blocked = %#v, want an empty list", got)
	}
}

func TestAStartedIssuePastItsReviewWaitsOnNothing(t *testing.T) {
	rows := map[string]Row{}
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
		rows["LEGION-1"] = Row{Status: "in_progress", Unmet: []string{"LEGION-9"}, Known: true}
		if got := waitsOf(rows, issue, record.LineFacts{}).Issues; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("an issue in %s (held from %q) waits on %v, want %v", tc.at, tc.from, got, tc.want)
		}
	}
}

func TestBlockedKeepsTheCycleOfAChildBothDecidersName(t *testing.T) {
	parent := "LEGION-10"
	rows := Rows([]record.DispatchIssueRow{
		{Key: "LEGION-11", Status: "todo", Unmet: []string{"LEGION-10"}, UnmetKnown: true},
		{Key: "LEGION-12", Status: "todo", Unmet: []string{"LEGION-900"}, UnmetKnown: true},
		{Key: "LEGION-10", Status: "todo", Unmet: []string{}, UnmetKnown: true},
		{Key: "LEGION-900", Status: "todo", Unmet: []string{}, UnmetKnown: true},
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
