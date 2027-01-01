package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type readmissionHistoryBoard struct {
	*xpBoard
	pool   *store.Pool
	query  string
	legacy bool
}

func newReadmissionHistoryBoard(t *testing.T, rig *xpRig, legacy bool) *readmissionHistoryBoard {
	t.Helper()
	sql, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), "packages/envoy/internal/dispatch/workflowstore/task_readmission.sql"))
	if err != nil {
		t.Fatal(err)
	}
	query := `with events as (
		select * from jsonb_to_recordset($6::jsonb) as e(id bigint, seq bigint, type text, issue_key text, actor jsonb, payload jsonb)
		where seq <= $7
	) select (` + string(sql) + ")"
	return &readmissionHistoryBoard{xpBoard: rig.board, pool: rig.pool, query: query, legacy: legacy}
}

func (b *readmissionHistoryBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.xpBoard.WorkflowSnapshot(ctx, key)
	if err != nil || b.legacy {
		return snapshot, err
	}
	page, err := b.xpBoard.EventsPage(ctx, key, 0)
	if err != nil {
		return snapshot, err
	}
	lifecycle := &report.TaskLifecycle{}
	var parentChanged, labelChanged, ownStop int64
	for _, raw := range page.Events {
		var event struct {
			Seq     int64  `json:"seq"`
			Type    string `json:"type"`
			Payload struct {
				Changed     []string `json:"changed"`
				LabelChange string   `json:"legion_label_change"`
				Status      string   `json:"status"`
				Rights      bool     `json:"status_rights"`
				By          string   `json:"by"`
				Cause       string   `json:"cause"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return snapshot, err
		}
		if event.Seq > snapshot.Revision {
			continue
		}
		p := event.Payload
		switch event.Type {
		case "issue.closed":
			lifecycle.CloseSeq = event.Seq
		case "issue.updated":
			if slices.Contains(p.Changed, "parent") {
				parentChanged = event.Seq
			}
			if p.LabelChange != "" {
				labelChanged = event.Seq
			}
			if p.LabelChange == "removed" || slices.Contains(p.Changed, "status") && intake.TaskIssueParked(p.Status) ||
				p.Status == "backlog" && p.Rights {
				ownStop = event.Seq
			}
		case "issue.stopped":
			if p.By == key && (p.Cause == "backlog" || p.Cause == "label_removed") {
				ownStop = event.Seq
			}
		}
	}
	stored, err := json.Marshal(append([]json.RawMessage{}, page.Events...))
	if err != nil {
		return snapshot, err
	}
	var fact report.TaskReadmission
	if err := b.pool.QueryRow(ctx, b.query, key, dispatch.DaemonSession(key), max(ownStop, lifecycle.CloseSeq), snapshot.Parent != nil,
		parentChanged, stored, snapshot.Revision).Scan(&fact); err != nil {
		return snapshot, err
	}
	fact.ParentChangeSeq = parentChanged
	fact.RootStartFenceSeq = max(fact.RootStartFenceSeq, parentChanged, labelChanged)
	lifecycle.Readmission, snapshot.Lifecycle = &fact, lifecycle
	return snapshot, nil
}

func (b *readmissionHistoryBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := b.xpBoard.IssueRow(ctx, key)
	if err == nil {
		row.Project, _, _ = strings.Cut(key, "-")
	}
	return row, err
}

func (b *readmissionHistoryBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	listed, err := b.ListIssues(ctx, project, nil)
	return rankFromListing(project, returned, starting, holding, waiting, listed), err
}

func storeReadmissionHistoryMove(board *xpBoard, kind, status string, actor dispatch.Actor, changed []string, extra map[string]any) intake.IssueHint {
	board.setStatus(xpRoot, status)
	board.mu.Lock()
	parent := record.ParentOf(board.issues[xpRoot].parent)
	board.mu.Unlock()
	payload := map[string]any{"key": xpRoot, "title": xpRoot, "status": status, "rank": "Y", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": gcRepo, "changed": changed, "parent": parent}
	for key, value := range extra {
		payload[key] = value
	}
	return board.store(xpRoot, kind, actor, payload)
}

func storeReadmissionHistoryClose(board *xpBoard) intake.IssueHint {
	return storeReadmissionHistoryMove(board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"}, map[string]any{
		"closed_at": time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC),
		"close":     map[string]string{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"},
	})
}

func TestAHistoryBoardProjectsTheReceiptsForAClosedRootsTodo(t *testing.T) {
	t.Parallel()
	rig := newXPRig(t, xpShape{})
	rig.board.put(xpRoot, "in_progress", "", true)
	closed := storeReadmissionHistoryClose(rig.board)
	todo := storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
	for _, legacy := range []bool{false, true} {
		board := newReadmissionHistoryBoard(t, rig, legacy)
		snapshot, err := board.WorkflowSnapshot(t.Context(), xpRoot)
		if err != nil {
			t.Fatal(err)
		}
		fact := intake.TaskReadmissionFact(snapshot)
		if legacy {
			if fact != nil {
				t.Fatalf("the older board carries readmission %+v", fact)
			}
			continue
		}
		if fact == nil || !fact.CloseWasRoot || fact.Close == nil || fact.Close.ID != closed.Event || fact.Close.Seq != closed.Revision ||
			fact.CloseClear == nil || fact.CloseClear.ID != todo.Event || fact.Todo == nil || fact.Todo.ID != todo.Event || fact.Todo.Seq != todo.Revision {
			t.Fatalf("want verified close %d at %d and its clearing Todo %d at %d, got %+v", closed.Event, closed.Revision, todo.Event, todo.Revision, fact)
		}
	}
}
