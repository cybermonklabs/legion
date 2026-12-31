package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type otherProjectParentBoard struct {
	*sharedEventBoard
	rows map[string]dispatch.Issue
}

func (b *otherProjectParentBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	row, ok := b.rows[key]
	if !ok {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Message: "the test board has no row of " + key}
	}
	return row, nil
}

func (b *otherProjectParentBoard) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func TestAParkedRootThatRanRestartsAfterAPersonRemovesItsParentOfAnotherProject(t *testing.T) {
	t.Parallel()
	const key, outside = "LEGION-300", "OTHER-7"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	type move struct {
		status string
		parent any
		what   string
	}
	moves := map[int64]move{
		2: {"backlog", outside, "status"},
		3: {"backlog", nil, "parent"},
		4: {"todo", nil, "status"},
	}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	seedNativeParkTree(t, pool, records)
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Parent: record.ParentOf(outside),
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Implementing, Status: "in_progress",
		DispatchStatus: "in_progress", Generation: 1, Rank: "A", LastDispatchSeq: 1, HandedOver: true})
	events := map[int64]json.RawMessage{1001: issueEvent(key, 1, "issue.created", person, map[string]any{"key": key, "title": key,
		"status": "in_progress", "parent": outside, "rank": "A", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets"})}
	for seq, m := range moves {
		events[1000+seq] = nativeStatusMove(key, seq, person, m.status, map[string]any{"parent": m.parent, "changed": []string{m.what}})
	}
	board := &otherProjectParentBoard{sharedEventBoard: &sharedEventBoard{nativeStopBoard: nativeParkBoard(events)}, rows: map[string]dispatch.Issue{}}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	handlers := admit.Handlers(records, "LEGION", engine, admission)
	queue := nativeStopQueue(t, pool, records, board, handlers...)
	queue.work.engine, queue.work.admission, queue.work.handlers = engine, admission, handlers

	statusSeq := int64(1)
	for seq := int64(2); seq <= 4; seq++ {
		m := moves[seq]
		hint := intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 1000 + seq, Revision: seq}
		if m.what == "status" {
			statusSeq, hint.Lifecycle = seq, true
		} else {
			hint.ParentChanged = true
		}
		snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: m.status, Labeled: true, Revision: seq,
			People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: m.status, IssueRevision: seq,
				Changed: &dispatch.WorkflowPeopleSource{EventID: 1000 + statusSeq, Sequence: statusSeq,
					At: time.Date(2026, 10, 23, 17, 0, int(statusSeq), 0, time.UTC), Actor: person}}}}
		queue.client = oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
		row := dispatch.Issue{Key: key, Project: "LEGION", Title: key, Status: m.status, Rank: "A", HandedOver: true, LastSeq: seq,
			ResolvedRepo: "acme/widgets", Labels: []string{dispatch.LegionLabel}}
		if under, ok := m.parent.(string); ok {
			row.Parent = &under
		}
		board.rows[key] = row
		if err := queue.reconcile(t.Context(), hint); err != nil {
			t.Fatalf("reconcile the %s edit at revision %d: %v", m.what, seq, err)
		}
		got := readIssue(t, pool, key)
		t.Logf("after the %s edit at revision %d: parent %q status %s phase %s generation %d stopped by %q last Dispatch sequence %d",
			m.what, seq, intake.ParentKey(got.Parent), got.Status, got.Phase, got.Generation, got.StoppedBy, got.LastDispatchSeq)
		if seq == 2 && got.StoppedBy != key {
			t.Fatalf("premise: the person's park of %s left it stopped by %q, want %s", key, got.StoppedBy, key)
		}
	}
	got := readIssue(t, pool, key)
	if got.Status != "todo" || got.Generation != 2 || got.StoppedBy != "" {
		t.Errorf("%s after the person's move to todo: status %s, generation %d, stopped by %q; want todo, generation 2 and no stop: the move restarts the root",
			key, got.Status, got.Generation, got.StoppedBy)
	}
}
