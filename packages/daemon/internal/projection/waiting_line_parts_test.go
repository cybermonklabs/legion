package projection

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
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
	store := projectionStore{
		issues: []record.Issue{
			lineIssue("LEGION-10", "LEGION-10", "in_progress", phase.Admitted, "M"),
			lineIssue("LEGION-11", "LEGION-10", "todo", phase.Admitted, "N"),
			lineIssue("LEGION-12", "LEGION-10", "in_progress", phase.Testing, "O"),
			lineIssue("LEGION-20", "LEGION-20", "todo", phase.Admitted, "A"),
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
		rank: committedOrder("LEGION-11", "LEGION-20", "LEGION-40", "LEGION-12", "LEGION-10"),
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	line := []string{"LEGION-10", "LEGION-12", "LEGION-40", "LEGION-11", "LEGION-20"}
	if !reflect.DeepEqual(got.Admission.Waiting, line) {
		t.Fatalf("admission.waiting = %#v, want %#v: this test reads each member of that line", got.Admission.Waiting, line)
	}
	if rank := got.Admission.Rank; rank == nil || rank.Setting != record.BoardRankAlone ||
		!reflect.DeepEqual(rank.Order, line) || rank.Revision != 1 || rank.Unread != nil {
		t.Fatalf("admission.rank = %+v, want the committed order for %v", rank, line)
	}
	holds, waits := true, false
	want := map[string]api.WaitingLineView{
		"LEGION-10": {Place: 1, Length: 5, Part: "returned", Kind: "first_phase", PartPlace: 1, PartLength: 3,
			HoldsSlot: &holds, Since: &opened,
			Reason: "Its design gate opened at " + opened.UTC().Format(time.RFC3339) + ". " +
				"It is 1st of 3 issues whose work came back. " +
				"It already holds its admission slot, so it resumes at the next pass whatever the cap says."},
		"LEGION-12": {Place: 2, Length: 5, Part: "returned", Kind: "returning", PartPlace: 2, PartLength: 3,
			HoldsSlot: &waits, Since: &owedAt,
			Reason: "Its work came back at " + owedAt.UTC().Format(time.RFC3339) + ". " +
				"It is 2nd of 3 issues whose work came back, " +
				"and they take the free slots before the issues that have not started."},
		"LEGION-40": {Place: 3, Length: 5, Part: "returned", Kind: "answered", PartPlace: 3, PartLength: 3,
			HoldsSlot: &holds, Since: &answeredAt,
			Reason: "A person answered it, and its work came back at " + answeredAt.UTC().Format(time.RFC3339) + ". " +
				"It is 3rd of 3 issues whose work came back. It already holds its admission slot, " +
				"so it resumes at the next pass whatever the cap says."},
		"LEGION-11": {Place: 4, Length: 5, Part: "starting", Kind: "first_phase", PartPlace: 1, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "N", RootKey: "LEGION-10", LegacyRootRank: "M",
			Reason: "It has not started. It is 1st of 2 issues that have not started, " +
				"in Dispatch's delivery rank, and 3 issues whose work came back stand ahead of all of them."},
		"LEGION-20": {Place: 5, Length: 5, Part: "starting", Kind: "queued_root", PartPlace: 2, PartLength: 2,
			HoldsSlot: &waits, OwnRank: "A", RootKey: "LEGION-20", LegacyRootRank: "A",
			Reason: "It has not started. It is 2nd of 2 issues that have not started, " +
				"in Dispatch's delivery rank, and 3 issues whose work came back stand ahead of all of them."},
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

	olderDaemons := record.RankDecision{Project: "LEGION", Setting: record.PriorityFirst, Bands: []record.RankBand{
		{Returned: []string{"LEGION-10", "LEGION-12", "LEGION-40"}, Starting: []string{"LEGION-11", "LEGION-20"}}}}
	store.rank = record.RankState{Decision: &olderDaemons}
	got, err = Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project by an order that an older daemon stored: %v", err)
	}
	if !reflect.DeepEqual(got.Admission.Waiting, line) {
		t.Fatalf("by an order that an older daemon stored the line is %v, want %v", got.Admission.Waiting, line)
	}
	for _, member := range line {
		byPriority := want[member]
		byPriority.Priority = new(api.PriorityView(record.NoPriority))
		if view := got.Issues[member].WaitingLine; view == nil || !reflect.DeepEqual(*view, byPriority) {
			t.Errorf("by priority first %s's waitingLine = %+v, want %s", member, view, lineViewSaid(byPriority))
		}
	}

	store.rank = record.RankState{}
	got, err = Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project without an order: %v", err)
	}
	if rank := got.Admission.Rank; rank == nil || rank.Order == nil || len(rank.Order) != 0 ||
		rank.ReadAt != nil || rank.Setting != "" || rank.Unread == nil || rank.Unread.Reason == "" || !rank.Unread.Since.IsZero() {
		t.Fatalf("admission.rank = %+v, want an order that was never read", rank)
	}
	if len(got.Admission.Waiting) != len(line) {
		t.Fatalf("an unread order left %v in the line, want %d members", got.Admission.Waiting, len(line))
	}
	for _, key := range got.Admission.Waiting {
		view := got.Issues[key].WaitingLine
		if view == nil || view.PartPlace != 0 || view.PartLength != 0 || view.Priority != nil ||
			view.Reason != "The daemon starts no issue from the line until it reads the project's order in Dispatch." {
			t.Errorf("%s: view = %+v, want the unread reason and no ranked place", key, view)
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
