package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// parentStatusRuleActor is the actor of each event Dispatch writes when the parent-status rule moves an ancestor
// (core.ParentStatusRuleActor, contracts.DispatchStatusCommentActor in packages/envoy).
var parentStatusRuleActor = map[string]any{"kind": "system", "id": "parent-status-rule"}

// reopenEvent is one event of Dispatch's numbered history as Dispatch stores and publishes it. Dispatch sets notify
// for a person's write and for child.status, and never for a system actor (events.Broker.Notify).
func reopenEvent(id int64, key string, seq int64, kind string, actor map[string]any, payload map[string]any) json.RawMessage {
	raw, err := json.Marshal(map[string]any{
		"id": id, "issue_key": key, "artifact_id": nil, "project": key[:strings.LastIndex(key, "-")], "seq": seq, "type": kind,
		"actor": actor, "notify": kind == "child.status" || actor["kind"] == "user", "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": payload,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

// reopenIssuePayload is the payload of Dispatch's issue.updated of a write that reopens a closed issue
// (core.buildIssueWriteEventPayload): the status and closed_at changed.
func reopenIssuePayload(key, status, parent string, labelled bool, seq int64) map[string]any {
	labels, ancestors := []string{}, []string{}
	var under any
	if parent != "" {
		under, ancestors = parent, []string{parent}
	}
	if labelled {
		labels = []string{dispatch.LegionLabel}
	}
	return map[string]any{"key": key, "project": key[:strings.LastIndex(key, "-")], "title": key, "status": status, "rank": "a0",
		"parent": under, "ancestors": ancestors, "labels": labels, "changed": []string{"status", "closed_at"}, "closed_at": nil,
		"last_seq": seq, "resolved_repo": liveRepo, "blocked_by": []string{}, "external_links": []any{}}
}

// TestAPersonsReopenOfADoneChildReadmitsTheRootDispatchReopensWithItAndTheChild: the root's run finished, Dispatch
// closed the root and its child, and the root's tree lingers. A person moves the child back to todo. In that one write
// Dispatch's parent-status rule moves the closed root to in_progress (INFRA-3570 R41): the root's history takes the
// child's move (child.status), the rule's own issue.updated and its comment, each as the system actor
// parent-status-rule. R41: the reopened root needs admission and reruns no completed work; R48: an active issue
// reserves a slot without moving its status again, and an active status write alone grants no slot. So admission
// takes the root again at its next generation, keeps in_progress and writes no status, and the child re-enters the
// tree at its next generation and asks for a slot of its own. The daemon takes the write whether the bus delivers its
// events or the daemon was down and reads it from Dispatch's current facts at its boot (R53).
func TestAPersonsReopenOfADoneChildReadmitsTheRootDispatchReopensWithItAndTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		missed bool
	}{
		{name: "the bus delivers the write's events"},
		{name: "the daemon was down when Dispatch committed the write", missed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			r.board.rootWorkflows = true
			if tc.missed {
				r.board.parkedListing = false
				r.board.listing()
			}
			root, child := r.key(1), r.key(2)
			lingers := time.Now().Add(24 * time.Hour)
			closedRoot := r.rootAt(root, phase.Done)
			closedRoot.Status, closedRoot.DispatchStatus, closedRoot.LastDispatchSeq, closedRoot.LingerUntil = record.DoneStatus, record.DoneStatus, 2, &lingers
			r.seedRoot(closedRoot)
			parent := root
			closedChild := record.Issue{Key: child, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &parent,
				Project: r.cfg.Project, Title: child, Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				Rank: "B1", LastDispatchSeq: 2}
			r.seed("the done child", func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, r.records, closedChild, phase.Done)
				return err
			})
			r.board.place(child, record.DoneStatus, root, false)
			r.board.feed(root, 2)
			r.board.feed(child, 2)
			childAt := func(seq int64, status string) dispatch.WorkflowSnapshot {
				return dispatch.WorkflowSnapshot{Issue: child, Project: r.cfg.Project, Revision: seq, Open: status != record.DoneStatus, Status: status,
					Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}, Admission: dispatch.WorkflowAdmission{BlockedBy: []string{}}}
			}
			r.board.showWorkflow(child, childAt(2, record.DoneStatus))

			// The person's write, as Dispatch commits it: the child's issue.updated at its 3, then on the root the
			// child's child.status at 3, the rule's issue.updated at 4 and the rule's comment at 5 (core's issue write:
			// queueChildStatusEvent, then queueReopenAboveEvents).
			person := map[string]any{"kind": "user", "id": "a-person"}
			moves := []struct {
				key   string
				event json.RawMessage
			}{
				{child, reopenEvent(r.freshID(), child, 3, "issue.updated", person, reopenIssuePayload(child, "todo", root, false, 3))},
				{root, reopenEvent(r.freshID(), root, 3, "child.status", person, map[string]any{"child_key": child, "from": record.DoneStatus, "to": "todo"})},
				{root, reopenEvent(r.freshID(), root, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(root, "in_progress", "", true, 4))},
				{root, reopenEvent(r.freshID(), root, 5, "comment.created", parentStatusRuleActor, map[string]any{
					"body": "Dispatch moved this issue from `done` to `in_progress` in the write that reopened " + child + " below it.", "anchor": nil})},
			}
			commit := func() {
				r.board.place(child, "todo", root, false)
				r.board.place(root, "in_progress", "", true)
				r.board.showWorkflow(child, childAt(3, "todo"))
				for _, move := range moves {
					var header struct {
						ID  int64 `json:"id"`
						Seq int64 `json:"seq"`
					}
					if err := json.Unmarshal(move.event, &header); err != nil {
						t.Fatal(err)
					}
					r.board.storeEvent(move.key, header.ID, move.event)
					r.board.feed(move.key, header.Seq)
				}
			}
			if tc.missed {
				commit()
			}
			r.boot()
			testwait.Eventually(t, "the boot's first task roster pass", func() bool {
				return strings.Contains(r.logs.String(), bootPassLine)
			})
			if !tc.missed {
				commit()
				for _, move := range moves {
					var header struct {
						ID   int64  `json:"id"`
						Type string `json:"type"`
					}
					if err := json.Unmarshal(move.event, &header); err != nil {
						t.Fatal(err)
					}
					subject := dispatchSubject(move.key, header.Type)
					r.publishEnvelope(subject, dispatchEnvelope(subject, header.ID, move.event))
				}
			}

			taken := func() bool {
				gotRoot, gotChild := readIssue(t, r.st.Pool(), root), readIssue(t, r.st.Pool(), child)
				slots := slotHolders(t, r.st.Pool())
				return gotRoot.Generation == closedRoot.Generation+1 && gotChild.Generation == closedChild.Generation+1 &&
					slices.Contains(slots, root) && slices.Contains(slots, child)
			}
			deadline := time.Now().Add(90 * time.Second)
			for time.Now().Before(deadline) && !taken() {
				time.Sleep(250 * time.Millisecond)
			}
			gotRoot, gotChild := readIssue(t, r.st.Pool(), root), readIssue(t, r.st.Pool(), child)
			if !taken() || gotRoot.Status != "in_progress" || gotRoot.ReadmittedSeq != 4 {
				issues := []record.Issue{*gotRoot, *gotChild}
				_, err := store.ReadOnly(t.Context(), r.st.Pool(), "diagnose reopened root admission", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					facts, err := record.ReadLineFacts(ctx, tx, r.records, r.cfg.Project, issues, nil)
					if err != nil {
						return false, err
					}
					line, held := record.Waiting(issues, nil, facts)
					lifecycle, gate := facts.Lifecycles[root], facts.Gates[root]
					t.Logf("DIAG root admitted at generation %d, lifecycle %+v open %t, gate %+v open %t ever opened %t, queued root %t, live roots %v, line %+v, held %+v",
						gotRoot.Generation, lifecycle, lifecycle.OpenUnderWorkflow(), gate, gate.Open(), gate.EverOpened(),
						record.QueuedRoot(*gotRoot, lifecycle, gate), record.LiveRoots(issues, facts), line, held)
					return true, nil
				})
				if err != nil {
					t.Logf("DIAG admission facts unavailable: %v", err)
				}
				t.Fatalf("after the reopen: root %s/%s (dispatch %s) generation %d at %d, re-admitted at %d, linger %v; child %s/%s (dispatch %s) generation %d at %d in tree %s; "+
					"slots %v; want the root at generation %d, in_progress, re-admitted on the rule's move at 4, and the child at generation %d, each holding a slot\nlog:\n%s",
					gotRoot.Phase, gotRoot.Status, gotRoot.DispatchStatus, gotRoot.Generation, gotRoot.LastDispatchSeq, gotRoot.ReadmittedSeq, gotRoot.LingerUntil,
					gotChild.Phase, gotChild.Status, gotChild.DispatchStatus, gotChild.Generation, gotChild.LastDispatchSeq, gotChild.Tree,
					slotHolders(t, r.st.Pool()), closedRoot.Generation+1, closedChild.Generation+1, r.logs.String())
			}
			for _, write := range r.board.writes() {
				if write.Issue == root && write.Status != "" {
					t.Fatalf("the daemon wrote %s's status %s; an active issue reserves its slot without moving its status again (R48)", root, write.Status)
				}
			}
		})
	}
}
