package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestARankedLineWithAFreshReadDueReadsItsPlacesFromTheLastDecision(t *testing.T) {
	t.Parallel()
	opened := projectedAt.Add(-3 * time.Hour)
	approved := 1
	p0Root := lineIssue("LEGION-20", "LEGION-20", "todo", phase.Admitted, "A")
	p0Root.Priority = record.P0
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
			issues: []record.Issue{
				lineIssue("LEGION-10", "LEGION-10", "in_progress", phase.Admitted, "M"),
				lineIssue("LEGION-11", "LEGION-10", "todo", phase.Admitted, "N"),
				p0Root,
			},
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

func TestTheWaitingLineShowsOnlyCurrentNativeTaskReadiness(t *testing.T) {
	t.Parallel()
	const current, stale, stopped = "LEGION-10", "LEGION-11", "LEGION-12"
	ready := treeRoot(current, "in_progress", phase.Testing)
	updated := treeRoot(stale, "in_progress", phase.Testing)
	stoppedRoot := treeRoot(stopped, "in_progress", phase.Testing)
	ready.LastDispatchSeq, updated.LastDispatchSeq, stoppedRoot.LastDispatchSeq = 4, 5, 4
	stoppedRoot.StoppedBy = "LEGION-20"
	observed := record.VisibleBlockers{Revision: 4, ReadyTaskWork: true}
	store := projectionStore{
		issues:     []record.Issue{ready, updated, stoppedRoot},
		lifecycles: []string{current, stale, stopped},
		visible:    map[string]record.VisibleBlockers{current: observed, stale: observed, stopped: observed},
	}
	state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("project the native returning line: %v", err)
	}
	if !reflect.DeepEqual(state.Admission.Waiting, []string{current}) {
		t.Fatalf("waiting line = %v, want only %s", state.Admission.Waiting, current)
	}
	if line := state.Issues[current].WaitingLine; line == nil || line.Kind != "returning" {
		t.Fatalf("waiting line of %s = %+v, want a returning place", current, line)
	}
}

func TestTheWaitingLineExplainsReadyTasksInDispatchRank(t *testing.T) {
	t.Parallel()
	const task, fresh = "LEGION-10", "LEGION-20"
	ready := treeRoot(task, "in_progress", phase.Testing)
	ready.LastDispatchSeq = 4
	store := projectionStore{
		issues:     []record.Issue{ready, treeRoot(fresh, "todo", phase.Admitted)},
		lifecycles: []string{task},
		visible:    map[string]record.VisibleBlockers{task: {Revision: 4, ReadyTaskWork: true}},
		rank: record.RankState{Decision: &record.RankDecision{
			Project: "LEGION", Setting: record.BoardRankAlone, ReadAt: projectedAt,
			Committed: &record.CommittedOrder{Revision: 1, Keys: []string{fresh, task}},
		}},
	}
	state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("project the ranked line: %v", err)
	}
	for _, want := range []struct {
		key    string
		place  int
		reason string
	}{
		{fresh, 1, "It has not started. It is 1st of 1 issue that has not started, in Dispatch's delivery rank."},
		{task, 2, "Its task is ready. It is 2nd of 2 issues on the waiting line from Dispatch's delivery rank."},
	} {
		line := state.Issues[want.key].WaitingLine
		if line == nil || line.Place != want.place || line.Length != 2 {
			t.Fatalf("%s waiting line = %+v, want place %d of 2", want.key, line, want.place)
		}
		if line.Reason != want.reason {
			t.Errorf("%s waiting line explains %q, want %q", want.key, line.Reason, want.reason)
		}
	}
}

func TestTheWaitingLineExplainsWhatGoesAheadOfANewStart(t *testing.T) {
	t.Parallel()
	const owed, fresh, task = "LEGION-30", "LEGION-20", "LEGION-10"
	owedAt := projectedAt.Add(-time.Hour)
	ready := treeRoot(task, "in_progress", phase.Testing)
	ready.LastDispatchSeq = 4
	store := projectionStore{
		issues: []record.Issue{
			treeRoot(owed, "in_progress", phase.Implementing),
			treeRoot(fresh, "todo", phase.Admitted),
			ready,
		},
		lifecycles: []string{owed, task},
		owed:       []record.OwedStart{{Issue: owed, ID: 1, CreatedAt: owedAt}},
		visible:    map[string]record.VisibleBlockers{task: {Revision: 4, ReadyTaskWork: true}},
		rank: record.RankState{Decision: &record.RankDecision{
			Project: "LEGION", Setting: record.BoardRankAlone, ReadAt: projectedAt,
			Committed: &record.CommittedOrder{Revision: 1, Keys: []string{fresh, task, owed}},
		}},
	}
	state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("project the ranked line: %v", err)
	}
	if got, want := state.Admission.Waiting, []string{owed, fresh, task}; !reflect.DeepEqual(got, want) {
		t.Fatalf("waiting line = %v, want %v", got, want)
	}
	line := state.Issues[owed].WaitingLine
	if line == nil || line.Place != 1 || line.Length != 3 {
		t.Fatalf("owed issue's waiting line = %+v, want place 1 of 3", line)
	}
	want := "Its work came back at " + owedAt.UTC().Format(time.RFC3339) +
		". It is 1st of 2 issues whose work came back, and it takes a free slot before the issues that have not started."
	if line.Reason != want {
		t.Errorf("owed issue's waiting line explains %q, want %q", line.Reason, want)
	}
}

func TestTheWaitingLineCountsReadyTasksBeforeNewStarts(t *testing.T) {
	t.Parallel()
	const owed, fresh, task, secondOwed, higher = "LEGION-30", "LEGION-20", "LEGION-10", "LEGION-40", "LEGION-50"
	owedAt := projectedAt.Add(-time.Hour)
	for _, tc := range []struct {
		name        string
		bands       bool
		line        []string
		owedReason  string
		freshReason string
	}{
		{
			name:       "committed order",
			line:       []string{owed, task, fresh},
			owedReason: "It is 1st of 2 issues whose work came back, and they take the free slots before the issues that have not started.",
			freshReason: "It has not started. It is 1st of 1 issue that has not started, in Dispatch's delivery rank, " +
				"and 2 issues whose work came back stand ahead of all of them.",
		},
		{
			name:  "priority bands",
			bands: true,
			line:  []string{higher, owed, secondOwed, task, fresh},
			owedReason: "It waits at P1, its own priority. It is 1st of 3 issues at P1 whose work came back, " +
				"and they take the free slots before the issues at P1 that have not started.",
			freshReason: "It has not started. It waits at P1, its own priority. " +
				"It is 1st of 1 issue at P1 that has not started, in Dispatch's delivery rank, " +
				"and 3 issues at P1 whose work came back stand ahead of all of them.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ready := treeRoot(task, "in_progress", phase.Testing)
			ready.LastDispatchSeq = 4
			ready.MovedAt = projectedAt.Add(-time.Minute)
			decision := &record.RankDecision{
				Project: "LEGION", Setting: record.BoardRankAlone, ReadAt: projectedAt,
				Committed: &record.CommittedOrder{Revision: 1, Keys: []string{task, fresh, owed}},
			}
			store := projectionStore{
				issues: []record.Issue{
					treeRoot(owed, "in_progress", phase.Implementing),
					treeRoot(fresh, "todo", phase.Admitted),
					ready,
				},
				lifecycles: []string{owed, task},
				owed:       []record.OwedStart{{Issue: owed, ID: 1, CreatedAt: owedAt}},
				visible:    map[string]record.VisibleBlockers{task: {Revision: 4, ReadyTaskWork: true}},
				rank:       record.RankState{Decision: decision},
			}
			if tc.bands {
				store.issues = append(store.issues, treeRoot(secondOwed, "in_progress", phase.Implementing))
				for i := range store.issues {
					store.issues[i].Priority = record.P1
				}
				early := treeRoot(higher, "todo", phase.Admitted)
				early.Priority = record.P0
				store.issues = append(store.issues, early)
				store.lifecycles = append(store.lifecycles, secondOwed)
				store.owed = append(store.owed, record.OwedStart{Issue: secondOwed, ID: 2, CreatedAt: owedAt.Add(time.Minute)})
				*decision = record.RankDecision{
					Project: "LEGION", Setting: record.PriorityFirst, ReadAt: projectedAt,
					Bands: []record.RankBand{
						{Band: "P0", Starting: []string{higher}},
						{Band: "P1", Returned: []string{owed, secondOwed, task}, Starting: []string{fresh}},
					},
					First: higher, Waiting: []string{task, fresh, owed, secondOwed, higher},
				}
			}
			state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
			if err != nil {
				t.Fatalf("project the ranked line: %v", err)
			}
			if got := state.Admission.Waiting; !reflect.DeepEqual(got, tc.line) {
				t.Fatalf("waiting line = %v, want %v", got, tc.line)
			}
			for key, want := range map[string]string{
				owed:  "Its work came back at " + owedAt.UTC().Format(time.RFC3339) + ". " + tc.owedReason,
				fresh: tc.freshReason,
			} {
				line := state.Issues[key].WaitingLine
				if line == nil {
					t.Fatalf("%s carries no waiting line", key)
				}
				if line.Reason != want {
					t.Errorf("%s waiting line explains %q, want %q", key, line.Reason, want)
				}
			}
		})
	}
}
