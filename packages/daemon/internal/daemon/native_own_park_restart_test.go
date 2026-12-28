package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// ownParkBoard is the Dispatch of the own-write park test: the stored events, each issue's event
// pages from them, and each issue's row at the park, as Dispatch answers them. It counts the
// event-page reads, which a task root's history read starts with (recoverVerifiedCloseBeforeTaskStop).
type ownParkBoard struct {
	*nativeStopBoard
	rows        map[string]dispatch.Issue
	historyRead []string
}

func (b *ownParkBoard) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	b.historyRead = append(b.historyRead, "events:"+key)
	page := dispatch.EventPage{Last: after}
	var seqs []int64
	byseq := map[int64]json.RawMessage{}
	for _, raw := range b.events {
		var head struct {
			Seq      int64  `json:"seq"`
			IssueKey string `json:"issue_key"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return page, err
		}
		if head.IssueKey == key && head.Seq > after {
			seqs, byseq[head.Seq] = append(seqs, head.Seq), raw
		}
	}
	slices.Sort(seqs)
	for _, seq := range seqs {
		page.Events, page.Last = append(page.Events, byseq[seq]), seq
	}
	return page, nil
}

func (b *ownParkBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return b.rows[key], nil
}

// TestAPersonsOwnWriteParkThatDispatchCommittedBeforeTheRestartStillHolds: a person asked the daemon
// to move the root to backlog. The daemon recorded the write's asker (own_write_askers names the
// person) and Dispatch committed the write as the daemon's own move at the root's 8, but the daemon
// restarted before it applied it. The event names only the daemon's session. On the native route
// the issue worker must recover the person from the durable asker and hold the root: stopped by
// itself, with its stop's receipt at 8. The control is the same move whose asker names no person
// (the architect's write): it stops nothing. A child's asked park holds the child the same way and
// reads no task-root history, and neither does the asked park of a root Dispatch now shows beneath a
// parent, though its record still reads it as a root.
func TestAPersonsOwnWriteParkThatDispatchCommittedBeforeTheRestartStillHolds(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name       string
		asker      record.OwnWriteAsker
		holds      bool
		child      bool
		reparented bool
	}{
		{name: "a person asked for the backlog", holds: true,
			asker: record.OwnWriteAsker{Issue: root, ReadingSeq: 7, Status: "backlog", Requester: record.RequesterPerson, Person: "smoke", Operation: "legion:set_status:" + root + ":person"}},
		{name: "control: the architect's backlog, whose asker names no person",
			asker: record.OwnWriteAsker{Issue: root, ReadingSeq: 7, Status: "backlog", Requester: claim.RoleArchitect, Operation: "legion:set_status:" + root + ":architect"}},
		{name: "control: a person asked for the backlog of a child, which reads no task-root history", holds: true, child: true,
			asker: record.OwnWriteAsker{Issue: child, ReadingSeq: 7, Status: "backlog", Requester: record.RequesterPerson, Person: "smoke", Operation: "legion:set_status:" + child + ":person"}},
		{name: "control: a person asked for the backlog of a root Dispatch now shows beneath a parent, which reads no task-root history", reparented: true,
			asker: record.OwnWriteAsker{Issue: root, ReadingSeq: 7, Status: "backlog", Requester: record.RequesterPerson, Person: "smoke", Operation: "legion:set_status:" + root + ":person"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			engine.UseTaskSynchronize()
			admission := admit.New(records, engine, 2, "LEGION", quietLogger())
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Tree: root, Project: "LEGION", Title: root,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 7})
			parked, dispatchParent := root, (*string)(nil)
			fields := map[string]any(nil)
			if tc.reparented {
				parent := "LEGION-200"
				dispatchParent, fields = &parent, map[string]any{"parent": parent}
			}
			if tc.child {
				parent := root
				parked, dispatchParent, fields = child, &parent, map[string]any{"parent": root}
				putOutboxIssue(t, pool, records, record.Issue{Key: child, Tree: root, Project: "LEGION", Title: child, Parent: &parent,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing,
					Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", HandedOver: true, LastDispatchSeq: 7})
			}
			recordOwnWriteIn(t, pool, tc.asker)
			board := &ownParkBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
				1008: nativeStatusMove(parked, 8, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(parked)}, "backlog", fields),
			}}, rows: map[string]dispatch.Issue{parked: {Key: parked, Project: "LEGION", Title: parked, Status: "backlog", Parent: dispatchParent,
				HandedOver: true, Labels: []string{dispatch.LegionLabel}, Rank: "A", ResolvedRepo: "acme/widgets", LastSeq: 8}}}
			queue := nativeStopQueue(t, pool, records, board, admit.Handlers(records, "LEGION", engine, admission)...)
			var snapshotParent *dispatch.WorkflowTaskReference
			if dispatchParent != nil {
				snapshotParent = &dispatch.WorkflowTaskReference{Issue: *dispatchParent}
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: parked, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 8, Parent: snapshotParent}
			if _, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(parked, 8)); err != nil {
				t.Fatalf("the daemon's own backlog of %s at 8, read after the restart: %v", parked, err)
			}
			if tc.reparented {
				if len(board.historyRead) != 0 {
					t.Fatalf("the asked park of %s, which Dispatch shows beneath LEGION-200, read the event pages %v; want no task-root history read", root, board.historyRead)
				}
				return
			}
			got := readIssue(t, pool, parked)
			var receipt int64
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
				err := tx.QueryRow(ctx, `select coalesce(max(by_seq), 0) from issue_stops_seen where issue = $1 and by_key = $1`, parked).Scan(&receipt)
				return err
			})
			if tc.holds && (got.StoppedBy != parked || receipt != 8) {
				t.Fatalf("%s after the daemon's own backlog at 8 that a person asked for = stopped by %q, receipt at %d; want it stopped by itself with its receipt at 8",
					parked, got.StoppedBy, receipt)
			}
			if !tc.holds && got.StoppedBy != "" {
				t.Fatalf("%s after the architect's backlog at 8 = stopped by %q; want no stop", parked, got.StoppedBy)
			}
			if tc.child && len(board.historyRead) != 0 {
				t.Fatalf("the asked park of the child %s read the event pages %v, want no task-root history read", child, board.historyRead)
			}
		})
	}
}
