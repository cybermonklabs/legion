package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type readmissionLaunchBoard struct {
	*eventLogDispatch
	snapshot dispatch.WorkflowSnapshot
	during   func()
}

func (b *readmissionLaunchBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	if during := b.during; during != nil {
		b.during = nil
		during()
	}
	return storedEventsPage(key, after, b.logs[key])
}

func TestALinkedIndependentRootsRecoveredReadmissionPassesItsProcessGate(t *testing.T) {
	t.Parallel()
	const key, parent = "CAPTURE-871", "CAPTURE-870"
	closedAt := time.Date(2026, 10, 23, 17, 0, 2, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		event func() json.RawMessage
		edit  func(*dispatch.WorkflowSnapshot)
		stop  bool
		waits bool
	}{
		{name: "recovered linked root"},
		{name: "a later raw parent edit retains independent identity", event: func() json.RawMessage {
			return nativeStatusMove(key, 10, nativePerson, "todo", map[string]any{"parent": "CAPTURE-872", "changed": []string{"parent"}})
		}},
		{name: "the daemon promotes its readmitted root", event: func() json.RawMessage {
			return nativeStatusMove(key, 10, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, "in_progress", map[string]any{"parent": parent, "changed": []string{"status"}})
		}, edit: func(s *dispatch.WorkflowSnapshot) { s.Status = "in_progress" }},
		{name: "a later park supersedes the old todo", waits: true, event: func() json.RawMessage {
			return nativeStatusMove(key, 10, nativePerson, "backlog", map[string]any{"parent": parent, "changed": []string{"status"}})
		}},
		{name: "a reached stop supersedes the old todo", waits: true, event: func() json.RawMessage {
			return issueEvent(key, 10, intake.StopReachedEventType, nativePerson, map[string]any{"by": "OTHER-1", "by_seq": 5, "cause": "backlog"})
		}},
		{name: "a newer close supersedes the old todo", waits: true, event: func() json.RawMessage {
			return parentRootVerifiedClose(key, parent, 10)
		}},
		{name: "a label removal supersedes the old todo", waits: true, event: func() json.RawMessage {
			return nativeStatusMove(key, 10, nativePerson, "todo", map[string]any{"parent": parent, "changed": []string{"labels"}, "labels": []string{}, "legion_label_change": "removed"})
		}},
		{name: "a closed current issue cannot start", waits: true, edit: func(s *dispatch.WorkflowSnapshot) { s.Open = false }},
		{name: "an unlabeled current issue cannot start", waits: true, edit: func(s *dispatch.WorkflowSnapshot) { s.Labeled = false }},
		{name: "a current read of another issue cannot start", waits: true, edit: func(s *dispatch.WorkflowSnapshot) { s.Issue = "CAPTURE-872" }},
		{name: "a current read of another project cannot start", waits: true, edit: func(s *dispatch.WorkflowSnapshot) { s.Project = "OTHER" }},
		{name: "a stale current snapshot cannot start", waits: true, edit: func(s *dispatch.WorkflowSnapshot) { s.Revision = 8 }},
		{name: "a bound parent task cannot pass as an independent root", waits: true, edit: func(s *dispatch.WorkflowSnapshot) {
			s.Parent = &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/work"}
		}},
		{name: "custody changed during the launch read", waits: true, stop: true, event: func() json.RawMessage {
			return nativeStatusMove(key, 10, nativePerson, "todo", map[string]any{"parent": parent, "changed": []string{"title"}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Parent: new(parent), Project: "CAPTURE", Title: key,
				Phase: phase.Admitted, Generation: 2, ReadmittedGeneration: 2, ReadmittedSeq: 9, LastDispatchSeq: 9,
				Status: "todo", DispatchStatus: "todo", HandedOver: true, ClosedOnChecksAt: &closedAt,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			board := &readmissionLaunchBoard{eventLogDispatch: &eventLogDispatch{logs: map[string][]json.RawMessage{}},
				snapshot: dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Revision: 9, Open: true, Labeled: true, Status: "todo",
					Parent: &dispatch.WorkflowTaskReference{Issue: parent}}}
			if tc.event != nil {
				board.logs[key] = []json.RawMessage{tc.event()}
				board.snapshot.Revision = 10
			}
			if tc.edit != nil {
				tc.edit(&board.snapshot)
			}
			if tc.stop {
				board.during = func() {
					if _, err := pool.Exec(t.Context(), `update issues set stopped_by = key, stop_seq = 10, stop_actor = 'user:a-person' where key = $1`, key); err != nil {
						t.Fatal(err)
					}
				}
			}
			w := &workflowRuntime{pool: pool, records: records, dispatch: board, dispatchProject: "CAPTURE"}
			w.taskIssues = &taskIssueQueue{client: nativeRecoverySnapshots{snapshot: &board.snapshot}}
			start := supervise.Claim{Token: mustClaimToken(t, key, claim.RoleArchitect), Project: "capture", Tree: key, Issue: key,
				Role: claim.RoleArchitect, Generation: 2, ServingGeneration: 1, State: supervise.StateLaunching}
			err := w.checkArchitectProcessStart(t.Context(), start)
			if tc.waits {
				if !errors.Is(err, supervise.ErrLaunchWaits) {
					t.Fatalf("the architect's process gate returned %v, want a held launch", err)
				}
			} else if err != nil {
				t.Fatalf("the recovered independent root's architect cannot pass its process gate: %v", err)
			}
		})
	}
}
