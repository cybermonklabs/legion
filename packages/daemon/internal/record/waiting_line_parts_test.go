package record

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func linePartIssue(key, tree, status string, stands phase.Phase, rank string) Issue {
	return Issue{Key: key, Tree: tree, Project: "LEGION", Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func TestWaitingLinePartAndKeyOnEveryEntry(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	opened, owedAt, answeredAt := base.Add(-3*time.Hour), base.Add(-2*time.Hour), base.Add(-time.Hour)
	answered := linePartIssue("LEGION-40", "LEGION-40", "in_progress", phase.AwaitingPerson, "D")
	answered.Awaiting = &Awaiting{Ask: "ask-1", Since: EventMark{Seq: 9},
		AnsweredAt: &answeredAt, AnsweredBy: AnsweredByReply}
	issues := []Issue{
		linePartIssue("LEGION-10", "LEGION-10", "in_progress", phase.Admitted, "M"),
		linePartIssue("LEGION-11", "LEGION-10", "todo", phase.Admitted, "N"),
		linePartIssue("LEGION-12", "LEGION-10", "in_progress", phase.Testing, "O"),
		linePartIssue("LEGION-20", "LEGION-20", "todo", phase.Admitted, "A"),
		answered,
	}
	facts := LineFacts{
		Lifecycles: map[string]treelifecycle.Lifecycle{"LEGION-10": {Tree: "LEGION-10", Authority: treelifecycle.AuthorityWorkflow}},
		Owed:       map[string]OwedStart{"LEGION-12": {Issue: "LEGION-12", ID: 42, CreatedAt: owedAt}},
	}
	slots := []Slot{{Issue: "LEGION-10", Index: 0, AdmittedAt: opened}, {Issue: "LEGION-40", Index: 1, AdmittedAt: answeredAt}}

	want := []LineEntry{
		{Issue: issues[0], Kind: LineFirstPhase, Part: PartReturned, Holds: true},
		{Issue: issues[2], Kind: LineReturning, Part: PartReturned, Since: owedAt},
		{Issue: answered, Kind: LineAnswered, Part: PartReturned, Since: answeredAt, Holds: true},
		{Issue: issues[1], Kind: LineFirstPhase, Part: PartStarting},
		{Issue: issues[3], Kind: LineQueuedRoot, Part: PartStarting},
	}
	words := []struct{ part, kind string }{
		{"returned", "first_phase"}, {"returned", "returning"}, {"returned", "answered"},
		{"starting", "first_phase"}, {"starting", "queued_root"},
	}

	line, _ := Waiting(issues, slots, facts)
	if len(line) != len(want) {
		var got []string
		for _, entry := range line {
			got = append(got, entry.Issue.Key)
		}
		t.Fatalf("the line = %v, want the five members %v", got, []string{"LEGION-10", "LEGION-12", "LEGION-40", "LEGION-11", "LEGION-20"})
	}
	for i, entry := range line {
		expected := want[i]
		if entry.Issue.Key != expected.Issue.Key {
			t.Fatalf("the line's %d member is %s, want %s: returned oldest first, starting by key",
				i+1, entry.Issue.Key, expected.Issue.Key)
		}
		if entry.Part != expected.Part || entry.Kind != expected.Kind ||
			entry.PartPlace != expected.PartPlace || entry.Holds != expected.Holds {
			t.Errorf("%s stands as part %v kind %v, place %d of its part, holding %v; want part %v kind %v, place %d, holding %v",
				entry.Issue.Key, entry.Part, entry.Kind, entry.PartPlace, entry.Holds,
				expected.Part, expected.Kind, expected.PartPlace, expected.Holds)
		}
		if word := words[i]; entry.Part.String() != word.part || entry.Kind.String() != word.kind {
			t.Errorf("%s gives the wire %q and %q, want %q and %q", entry.Issue.Key,
				entry.Part.String(), entry.Kind.String(), word.part, word.kind)
		}
		if !entry.Since.Equal(expected.Since) {
			t.Errorf("%s came back at %v, want %v: the moment that placed it in its part",
				entry.Issue.Key, entry.Since, expected.Since)
		}
		if entry.Band != "" || entry.Priority != NoPriority {
			t.Errorf("%s was assigned rank before Dispatch's decision: band %q, priority %q", entry.Issue.Key, entry.Band, entry.Priority)
		}
	}
}

func TestWaitingOrdersFirstPhaseRootsByAdmissionAge(t *testing.T) {
	t.Parallel()
	owedAt := time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC)
	admittedAt, answeredAt := owedAt.Add(time.Hour), owedAt.Add(2*time.Hour)
	first := linePartIssue("LEGION-10", "LEGION-10", "in_progress", phase.Admitted, "A")
	returning := linePartIssue("LEGION-20", "LEGION-20", "in_progress", phase.Testing, "B")
	answered := linePartIssue("LEGION-30", "LEGION-30", "in_progress", phase.AwaitingPerson, "C")
	answered.Awaiting = &Awaiting{Ask: "ask-1", Since: EventMark{Seq: 9},
		AnsweredAt: &answeredAt, AnsweredBy: AnsweredByReply}
	facts := LineFacts{
		Lifecycles: map[string]treelifecycle.Lifecycle{
			first.Key:     {Tree: first.Key, Authority: treelifecycle.AuthorityWorkflow},
			returning.Key: {Tree: returning.Key, Authority: treelifecycle.AuthorityWorkflow},
		},
		Owed: map[string]OwedStart{returning.Key: {Issue: returning.Key, ID: 42, CreatedAt: owedAt}},
	}
	for _, tc := range []struct {
		name    string
		movedAt time.Time
		slots   []Slot
		want    []string
	}{
		{
			name:    "uses slot admission when the root holds a slot",
			movedAt: owedAt.Add(-time.Hour),
			slots:   []Slot{{Issue: first.Key, AdmittedAt: admittedAt}},
			want:    []string{returning.Key, first.Key, answered.Key},
		},
		{
			name:    "uses the recorded move without a slot",
			movedAt: admittedAt,
			want:    []string{returning.Key, first.Key, answered.Key},
		},
		{
			name: "puts an undated first phase after dated returns",
			want: []string{returning.Key, answered.Key, first.Key},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := first
			root.MovedAt = tc.movedAt
			line, _ := Waiting([]Issue{root, returning, answered}, tc.slots, facts)
			if got := keysOf(WaitingIssues(line)); !slices.Equal(got, tc.want) {
				t.Fatalf("returned line = %v, want %v", got, tc.want)
			}
			for _, entry := range line {
				if entry.Issue.Key == root.Key && (entry.Part != PartReturned || entry.Kind != LineFirstPhase || !entry.Since.IsZero()) {
					t.Errorf("first-phase entry = %+v, want first_phase in returned with no displayed time", entry)
				}
			}
		})
	}
}

func TestWaitingBreaksReturnedAgeTiesByOwedRowThenKey(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	live := map[string]treelifecycle.Lifecycle{}
	owed := map[string]OwedStart{}
	var issues []Issue
	for _, tc := range []struct {
		key string
		id  int64
	}{{"LEGION-1", 42}, {"LEGION-3", 41}, {"LEGION-2", 41}} {
		issues = append(issues, linePartIssue(tc.key, tc.key, "in_progress", phase.Testing, ""))
		live[tc.key] = treelifecycle.Lifecycle{Tree: tc.key, Authority: treelifecycle.AuthorityWorkflow}
		owed[tc.key] = OwedStart{Issue: tc.key, ID: tc.id, CreatedAt: at}
	}
	line, _ := Waiting(issues, nil, LineFacts{Lifecycles: live, Owed: owed})
	want := []string{"LEGION-2", "LEGION-3", "LEGION-1"}
	if got := keysOf(WaitingIssues(line)); !slices.Equal(got, want) {
		t.Fatalf("returned line = %v, want %v for equal work return times", got, want)
	}
	for _, entry := range line {
		if entry.Part != PartReturned || !entry.Since.Equal(at) {
			t.Errorf("entry = %+v, want returned at %s", entry, at)
		}
	}
}
