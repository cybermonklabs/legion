package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// While a fresh delivery-rank read is due, admission orders the line by the last decision and
// starts the issues it ranks (blockers.JudgeLine, record.LineFacts.RankRanked), so each member
// reads its place from that same decision: the place, its part's length and its band's priority
// are the ones a current decision gives. A member that decision does not rank waits behind the
// ones it ranks until the next decision, and says so. The control is the same decision current.
//
// The line: a P0 root that has not started; a root whose design gate opened and
// which holds its slot; that root's child, which has not started.
func TestARankedLineWithAFreshReadDueReadsItsPlacesFromTheLastDecision(t *testing.T) {
	t.Parallel()
	opened := projectedAt.Add(-3 * time.Hour)
	approved := 1
	p0Root := lineIssue("LEGION-20", "LEGION-20", "todo", phase.Admitted, "A")
	p0Root.Priority = record.P0
	readyRoot := lineIssue("LEGION-10", "LEGION-10", "in_progress", phase.Admitted, "M")
	readyRoot.WorkStart = &record.WorkStartMark{At: opened}
	readyChild := lineIssue("LEGION-11", "LEGION-10", "todo", phase.Admitted, "N")
	readyChild.WorkStart = &record.WorkStartMark{At: opened}
	decision := func() *record.RankDecision {
		return &record.RankDecision{
			Project: "LEGION", Setting: record.PriorityFirst, ReadAt: projectedAt,
			Bands: []record.RankBand{
				{Band: "P0", Starting: []string{"LEGION-20"}},
				{Band: "none", Returned: []string{"LEGION-10"}, Starting: []string{"LEGION-11"}},
			},
			First: "LEGION-20", Waiting: []string{"LEGION-11", "LEGION-20"},
			Holders: []record.RankHolder{{Issue: "LEGION-10", BelowFirst: true}},
		}
	}
	store := func(rank record.RankState) projectionStore {
		return projectionStore{
			issues:     []record.Issue{readyRoot, readyChild, p0Root},
			lifecycles: []string{"LEGION-10"},
			gates: map[string]map[record.DesignStep]record.DesignGate{
				"LEGION-10": {record.DesignStepSpec: {Issue: "LEGION-10", Step: record.DesignStepSpec, LatestVersion: 1,
					ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 7, At: opened}, EverOpened: true}},
			},
			slots: []record.Slot{{Issue: "LEGION-10", Index: 0, AdmittedAt: opened}},
			rank:  rank,
		}
	}
	none, p0 := api.PriorityView(record.NoPriority), api.PriorityView(record.P0)
	root := api.WaitingLineView{PartPlace: 1, PartLength: 1, Priority: &p0,
		Reason: "It has not started. It waits at P0, its own priority. " +
			"It is 1st of 1 issue at P0 that has not started, in Dispatch's delivery rank."}
	returned := api.WaitingLineView{PartPlace: 1, PartLength: 1, Priority: &none,
		Reason: "Its design gate opened at " + opened.UTC().Format(time.RFC3339) + ". " +
			"It has no priority, so it waits after every issue at P0 to P3. " +
			"It is 1st of 1 issue with no priority whose work came back. " +
			"It already holds its admission slot, so it resumes at the next pass whatever the cap says."}
	child := api.WaitingLineView{PartPlace: 1, PartLength: 1, Priority: &none,
		Reason: "It has not started. It has no priority, so it waits after every issue at P0 to P3. " +
			"It is 1st of 1 issue with no priority that has not started, in Dispatch's delivery rank, " +
			"and 1 issue with no priority whose work came back stands ahead of all of them."}
	newToTheLine := decision()
	newToTheLine.Bands[1].Starting, newToTheLine.Waiting = nil, []string{"LEGION-20"}
	for _, tc := range []struct {
		name   string
		rank   record.RankState
		unread string
		want   map[string]api.WaitingLineView
	}{
		{"control: the decision is current", record.RankState{Decision: decision()}, "",
			map[string]api.WaitingLineView{"LEGION-20": root, "LEGION-10": returned, "LEGION-11": child}},
		{"the decision is kept with a rank input changed since its read",
			record.RankState{Decision: decision(), Unread: &record.RankUnread{
				Reason: "A newer Dispatch rank input changed LEGION-20.", Since: projectedAt}},
			"A newer Dispatch rank input changed LEGION-20.",
			map[string]api.WaitingLineView{"LEGION-20": root, "LEGION-10": returned, "LEGION-11": child}},
		{"an issue new to the line since the decision's read", record.RankState{Decision: newToTheLine},
			record.RankReasonLineChanged,
			map[string]api.WaitingLineView{"LEGION-20": root, "LEGION-10": returned, "LEGION-11": {
				Reason: "Dispatch's last delivery rank decision does not rank it, so it waits behind the 2 issues " +
					"that decision ranks until the daemon reads the next decision."}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Project(context.Background(), Inputs{Store: store(tc.rank), Project: "LEGION", Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			if line := []string{"LEGION-20", "LEGION-10", "LEGION-11"}; !reflect.DeepEqual(got.Admission.Waiting, line) {
				t.Fatalf("admission.waiting = %v, want %v", got.Admission.Waiting, line)
			}
			if rank := got.Admission.Rank; rank == nil || (tc.unread == "") != (rank.Unread == nil) ||
				rank.Unread != nil && rank.Unread.Reason != tc.unread {
				t.Fatalf("admission.rank = %+v, want unread %q", rank, tc.unread)
			}
			for key, want := range tc.want {
				view := got.Issues[key].WaitingLine
				if view == nil {
					t.Fatalf("%s carries no waitingLine", key)
				}
				gotPart := api.WaitingLineView{PartPlace: view.PartPlace, PartLength: view.PartLength, Priority: view.Priority, Reason: view.Reason}
				if !reflect.DeepEqual(gotPart, want) {
					t.Errorf("%s's waitingLine = %s, want %s", key, lineViewSaid(gotPart), lineViewSaid(want))
				}
			}
		})
	}
}
