package projection

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestWaitingLinePartAndKeyReachTheProjectedView(t *testing.T) {
	opened, owedAt, answeredAt := projectedAt.Add(-3*time.Hour), projectedAt.Add(-2*time.Hour), projectedAt.Add(-time.Hour)
	approved := 1
	answered := lineIssue("LEGION-40", "LEGION-40", "in_progress", phase.AwaitingPerson, "D")
	answered.Awaiting = &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 9},
		AnsweredAt: &answeredAt, AnsweredBy: record.AnsweredByReply}
	p0Root := lineIssue("LEGION-20", "LEGION-20", "todo", phase.Admitted, "A")
	p0Root.Priority = record.P0
	store := projectionStore{
		issues: []record.Issue{
			lineIssue("LEGION-10", "LEGION-10", "in_progress", phase.Admitted, "M"),
			lineIssue("LEGION-11", "LEGION-10", "todo", phase.Admitted, "N"),
			lineIssue("LEGION-12", "LEGION-10", "in_progress", phase.Testing, "O"),
			p0Root,
			answered,
		},
		lifecycles: []string{"LEGION-10"},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-10": {record.DesignStepSpec: {Issue: "LEGION-10", Step: record.DesignStepSpec, LatestVersion: 1,
				ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 7, At: opened}, EverOpened: true}},
		},
		owed: []record.OwedStart{{Issue: "LEGION-12", ID: 42, CreatedAt: owedAt}},
		slots: []record.Slot{{Issue: "LEGION-10", Index: 0, AdmittedAt: opened},
			{Issue: "LEGION-40", Index: 1, AdmittedAt: answeredAt}},
		mirror: []record.DispatchIssueRow{orderRow("LEGION-10", 0), orderRow("LEGION-40", 1), orderRow("LEGION-20", 2),
			orderRow("LEGION-11", 3), orderRow("LEGION-12", 4)},
		orderRevision: 3,
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	line := []string{"LEGION-10", "LEGION-40", "LEGION-20", "LEGION-11", "LEGION-12"}
	if !reflect.DeepEqual(got.Admission.Waiting, line) {
		t.Fatalf("admission.waiting = %#v, want %#v: this test reads each member of that line", got.Admission.Waiting, line)
	}
	if rank := got.Admission.Rank; rank == nil || rank.Setting != record.BoardRankAlone ||
		!reflect.DeepEqual(rank.Order, line) || rank.Revision != 3 {
		t.Fatalf("admission.rank = %+v, want board rank alone with the line's order %v at the committed order's revision 3", rank, line)
	}
	holds, waits := true, false
	want := map[string]api.WaitingLineView{
		"LEGION-10": {Place: 1, Length: 5, Part: "returned", Kind: "first_phase", PartPlace: 1, PartLength: 3,
			HoldsSlot: &holds, Since: &opened,
			Reason: "Its design gate opened at " + opened.UTC().Format(time.RFC3339) + ". " +
				"It is 1st of 3 issues whose work came back. " +
				"It already holds its admission slot, so it resumes at the next pass whatever the cap says."},
		"LEGION-40": {Place: 2, Length: 5, Part: "returned", Kind: "answered", PartPlace: 2, PartLength: 3,
			HoldsSlot: &holds, Since: &answeredAt,
			Reason: "A person answered it, and its work came back at " + answeredAt.UTC().Format(time.RFC3339) + ". " +
				"It is 2nd of 3 issues whose work came back. It already holds its admission slot, " +
				"so it resumes at the next pass whatever the cap says."},
		"LEGION-20": {Place: 3, Length: 5, Part: "starting", Kind: "queued_root", PartPlace: 1, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "A", RootKey: "LEGION-20", LegacyRootRank: "A",
			Reason: "It has not started. It is 1st of 2 issues that have not started, in Dispatch's delivery rank, " +
				"and 2 issues whose work came back stand ahead of it."},
		"LEGION-11": {Place: 4, Length: 5, Part: "starting", Kind: "first_phase", PartPlace: 2, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "N", RootKey: "LEGION-10", LegacyRootRank: "M",
			Reason: "It has not started. It is 2nd of 2 issues that have not started, in Dispatch's delivery rank, " +
				"and 2 issues whose work came back stand ahead of it."},
		"LEGION-12": {Place: 5, Length: 5, Part: "returned", Kind: "returning", PartPlace: 3, PartLength: 3,
			HoldsSlot: &waits, Since: &owedAt,
			Reason: "Its work came back at " + owedAt.UTC().Format(time.RFC3339) + ". " +
				"It is 3rd of 3 issues whose work came back, " +
				"and 2 issues that have not started stand ahead of it in Dispatch's delivery rank."},
	}
	for _, member := range line {
		view := got.Issues[member].WaitingLine
		if view == nil {
			t.Fatalf("%s stands in %v and carries no waitingLine", member, line)
		}
		if !reflect.DeepEqual(*view, want[member]) {
			t.Errorf("%s's waitingLine = %s, want %s", member, lineViewSaid(*view), lineViewSaid(want[member]))
		}
	}

	returned := []record.DispatchIssueRow{unmetRow("LEGION-10"), unmetRow("LEGION-12"), unmetRow("LEGION-40")}
	for _, tc := range []struct {
		name     string
		mirror   []record.DispatchIssueRow
		order    []string
		starting []string
	}{
		{"Dispatch's order places LEGION-20 alone, so it stands first, and the rest stand returned first, then by key",
			[]record.DispatchIssueRow{orderRow("LEGION-20", 0), unmetRow("LEGION-11")},
			[]string{"LEGION-20", "LEGION-10", "LEGION-12", "LEGION-40", "LEGION-11"}, []string{"LEGION-20", "LEGION-11"}},
		{"Dispatch's order places none, so the returned stand first and the new starts by key",
			[]record.DispatchIssueRow{unmetRow("LEGION-20"), unmetRow("LEGION-11")},
			[]string{"LEGION-10", "LEGION-12", "LEGION-40", "LEGION-11", "LEGION-20"}, []string{"LEGION-11", "LEGION-20"}},
	} {
		store.mirror = append(slices.Clone(returned), tc.mirror...)
		got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
		if err != nil {
			t.Fatalf("%s: Project: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got.Admission.Waiting, tc.order) {
			t.Errorf("%s: admission.waiting = %v, want %v: the whole line stands in Dispatch's order (R58), and returned work "+
				"goes first only where that order places neither", tc.name, got.Admission.Waiting, tc.order)
		}
		for place, key := range tc.starting {
			if view := got.Issues[key].WaitingLine; view == nil || view.PartPlace != place+1 || view.PartLength != 2 {
				t.Errorf("%s: %s's waitingLine = %+v, want part place %d of 2", tc.name, key, view, place+1)
			}
		}
	}
}

func lineViewSaid(view api.WaitingLineView) string {
	said, err := json.Marshal(view)
	if err != nil {
		return fmt.Sprintf("a view that will not marshal, %+v: %v", view, err)
	}
	return string(said)
}
