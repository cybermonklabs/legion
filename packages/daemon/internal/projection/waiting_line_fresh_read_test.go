package projection

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheWaitingLineSaysWhyItsOrderIsNotNewer(t *testing.T) {
	t.Parallel()
	const first, second, unplaced = "LEGION-20", "LEGION-10", "LEGION-30"
	store := projectionStore{issues: []record.Issue{
		treeRoot(first, "todo", phase.Admitted), treeRoot(second, "todo", phase.Admitted), treeRoot(unplaced, "todo", phase.Admitted),
	}}
	ranks := record.RankDecision{Project: "LEGION", Setting: record.BoardRankAlone, ReadAt: projectedAt, NoOrder: "RANK_BOUND: A cycle.",
		Ranks: &record.KeyOrder{Revision: 4, Keys: []string{first, second}}}
	kept := ranks
	kept.NoNewer = &record.RankUnread{Reason: "Dispatch did not answer.", Since: projectedAt}
	for name, decision := range map[string]record.RankDecision{"the ranks of the last read": ranks, "the ranks of an earlier read": kept} {
		store.rank.Decision = &decision
		state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
		if err != nil {
			t.Fatalf("%s: project the line: %v", name, err)
		}
		if got, want := state.Admission.Waiting, []string{first, second, unplaced}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: admission.waiting = %v, want %v", name, got, want)
		}
		if rank := state.Admission.Rank; rank == nil || rank.NoOrder != ranks.NoOrder || !reflect.DeepEqual(rank.Unread, decision.NoNewer) {
			t.Errorf("%s: admission.rank = %+v, want the reason of no order %q and of no newer one %+v", name, rank, ranks.NoOrder, decision.NoNewer)
		}
		if line := state.Issues[unplaced].WaitingLine; line == nil || line.PartPlace != 3 || line.PartLength != 3 {
			t.Errorf("%s: the waiting line of %s = %+v, want place 3 of 3", name, unplaced, line)
		}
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
		rank:       committedOrder(fresh, task),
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
		rank:       committedOrder(fresh, task, owed),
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
		rank:       committedOrder(task, fresh, owed),
	}
	state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("project the ranked line: %v", err)
	}
	if got, want := state.Admission.Waiting, []string{owed, task, fresh}; !reflect.DeepEqual(got, want) {
		t.Fatalf("waiting line = %v, want %v", got, want)
	}
	for key, want := range map[string]string{
		owed: "Its work came back at " + owedAt.UTC().Format(time.RFC3339) +
			". It is 1st of 2 issues whose work came back, and they take the free slots before the issues that have not started.",
		fresh: "It has not started. It is 1st of 1 issue that has not started, in Dispatch's delivery rank, " +
			"and 2 issues whose work came back stand ahead of all of them.",
	} {
		line := state.Issues[key].WaitingLine
		if line == nil {
			t.Fatalf("%s carries no waiting line", key)
		}
		if line.Reason != want {
			t.Errorf("%s waiting line explains %q, want %q", key, line.Reason, want)
		}
	}
}
