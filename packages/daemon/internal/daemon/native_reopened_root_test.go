package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

func seedBusReopenHistory(r *busRig, issue record.Issue) {
	person := map[string]any{"kind": "user", "id": "a-person"}
	parent := intake.ParentKey(issue.Parent)
	id := r.freshID()
	r.board.storeEvent(issue.Key, id, reopenEvent(id, issue.Key, 1, "issue.created", person,
		reopenIssuePayload(issue.Key, "backlog", parent, issue.HandedOver, 1)))
	close := reopenIssuePayload(issue.Key, record.DoneStatus, parent, issue.HandedOver, 2)
	close["closed_at"] = time.Now().UTC()
	actor := person
	if issue.ClosedOnChecksAt != nil {
		close["closed_at"] = *issue.ClosedOnChecksAt
		close["close"] = map[string]string{"disposition": "verified", "request_id": "e622ca77-37ea-4bb7-87ce-22337301f970"}
		actor = map[string]any{"kind": "session", "id": dispatch.DaemonSession(issue.Key)}
	}
	id = r.freshID()
	r.board.storeEvent(issue.Key, id, reopenEvent(id, issue.Key, 2, "issue.closed", actor, close))
	r.board.feed(issue.Key, 2)
}

// TestAPersonsReopenOfADoneChildReadmitsTheRootDispatchReopensWithItAndTheChild: the root's run finished, Dispatch
// closed the root and its child, and the root's tree lingers. A person moves the child back to todo. In that one write
// Dispatch's parent-status rule moves the closed root to in_progress (INFRA-3570 R41): the root's history takes the
// child's move (child.status), then the rule's own issue.updated and comment as the system actor
// parent-status-rule. R41: the reopened root needs admission and reruns no completed work; R48: an active issue
// reserves a slot without moving its status again, and an active status write alone grants no slot. So admission
// takes the root again at its next generation, keeps in_progress, takes the priority Dispatch lists, and queues no
// status write. The child re-enters the root's tree even when its todo arrives first. The shut design gate
// holds it until the architect registers the existing approved spec. The daemon takes the write from the bus
// or from Dispatch at boot (R53).
func TestAPersonsReopenOfADoneChildReadmitsTheRootDispatchReopensWithItAndTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		missed         bool
		labelledChild  bool
		closedOnChecks bool
		laterEdit      bool
		childOnly      bool
		readFailure    bool
		duplicateRoot  bool
	}{
		{name: "the bus delivers the write's events"},
		{name: "the bus delivers the write's events over a labelled child", labelledChild: true},
		{name: "the daemon was down when Dispatch committed the write", missed: true, labelledChild: true, closedOnChecks: true},
		{name: "a person's later edit of the root reaches the daemon before the child's move", labelledChild: true, laterEdit: true},
		{name: "the bus delivers only the child's move of a labelled child", labelledChild: true, childOnly: true},
		{name: "C15 the child stays in its tree while the root row read fails", labelledChild: true, childOnly: true, readFailure: true},
		{name: "C16 the root rule event arrives after the child readmitted it", labelledChild: true, childOnly: true, duplicateRoot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
			if tc.missed {
				r.board.parkedListing = false
				r.board.listing()
			}
			root, child := r.key(1), r.key(2)
			spec := docID("reopened-ancestor-spec")
			r.board.approvals.approve(spec, 1, 1)
			now := time.Now().UTC()
			lingers := now.Add(24 * time.Hour)
			closedRoot := r.rootAt(root, phase.Done)
			closedRoot.Status, closedRoot.DispatchStatus, closedRoot.LastDispatchSeq, closedRoot.LingerUntil = record.DoneStatus, record.DoneStatus, 2, &lingers
			// The record holds the priority of an older revision than the one Dispatch lists after the reopen.
			closedRoot.Priority, closedRoot.PrioritySeq = record.P2, 2
			if tc.closedOnChecks {
				closedRoot.ClosedOnChecksAt = &now
			}
			r.seedRoot(closedRoot, record.DesignGate{Step: record.DesignStepSpec, ArtifactID: spec, LatestVersion: 1,
				ApprovedVersion: new(1), EverOpened: true})
			r.board.prioritize(root, liveDispatchPriority{own: new(2)})
			parent := root
			closedChild := record.Issue{Key: child, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &parent,
				Project: r.cfg.Project, Title: child, Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				Rank: "B1", LastDispatchSeq: 2, HandedOver: tc.labelledChild}
			r.seed("the done child", func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, r.records, closedChild, phase.Done)
				return err
			})
			r.board.place(child, record.DoneStatus, root, tc.labelledChild)
			seedBusReopenHistory(r, closedRoot)
			seedBusReopenHistory(r, closedChild)
			const completedKey = "55b6028b-e09a-47ae-a1e3-74a30481d5a9"
			const childTaskKey = "13e05ad2-d09a-4db4-8d37-a5a46f2ae0db"
			const completedAttempt = "2f657138-6461-49e2-8317-bf08deed178a"
			completed := dispatch.WorkflowTask{ID: "completed", BlockID: completedKey, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)}
			delegated := dispatch.WorkflowTask{ID: "child", BlockID: childTaskKey, Role: "implementer", ChildIssue: child, Needs: []string{}}
			plan := &dispatch.WorkflowPlan{ID: "f83ccec1-9e35-4f41-914e-dd249d3c8131", Source: "owner", Generation: 1,
				ArtifactID: new(docID("reopened-ancestor-plan")), Version: new(1), Tasks: []dispatch.WorkflowTask{completed, delegated}}
			rootAt := func(seq int64, status, childStatus string) dispatch.WorkflowSnapshot {
				delegation := dispatch.WorkflowIssueState{Issue: child, Open: childStatus != record.DoneStatus, Status: childStatus}
				open := status != record.DoneStatus
				return dispatch.WorkflowSnapshot{Issue: root, Project: r.cfg.Project, Revision: seq, Open: open, Status: status, Labeled: true,
					Admission: dispatch.WorkflowAdmission{Eligible: open, Rank: new("A1"), BlockedBy: []string{}},
					Plan:      plan, Children: []dispatch.WorkflowChild{{WorkflowIssueState: delegation, TaskKey: childTaskKey, Labeled: tc.labelledChild}},
					Tasks: []dispatch.WorkflowTaskSlot{
						{ID: completed.ID, Key: completedKey, Role: completed.Role, Attempt: completedAttempt},
						{ID: delegated.ID, Key: childTaskKey, Role: delegated.Role, Child: &delegation},
					},
					Attempts: []dispatch.WorkflowAttempt{{ID: completedAttempt, Task: completed.ID, TaskKey: completedKey,
						PlanID: plan.ID, PlanVersion: 1, Definition: completed, Current: true, PassStands: true, Decision: "pass"}}}
			}
			// The bound child's typed admission follows the gate Dispatch reports.
			var admittingChild atomic.Bool
			childAt := func(seq int64, status string) dispatch.WorkflowSnapshot {
				open := status != record.DoneStatus
				return dispatch.WorkflowSnapshot{Issue: child, Project: r.cfg.Project, Revision: seq, Open: open, Status: status, Labeled: tc.labelledChild,
					Parent:    &dispatch.WorkflowTaskReference{Issue: root, TaskKey: childTaskKey},
					Admission: dispatch.WorkflowAdmission{Eligible: open && tc.labelledChild && admittingChild.Load(), Rank: new("B1"), BlockedBy: []string{}}}
			}
			// The child's first phase writes its own plan once it holds its slot. The fake accepts that write and
			// counts it, so a count before the design gate opens shows the child started early.
			var childPlans atomic.Int32
			var failRootRead, rootReadFailed atomic.Bool
			cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
				if failRootRead.Load() && req.Method == http.MethodGet &&
					req.URL.Path == "/api/v2/issues/"+root && req.URL.RawQuery == "exclude=artifacts" {
					rootReadFailed.Store(true)
					w.WriteHeader(http.StatusServiceUnavailable)
					return true
				}
				if req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+root+"/tasks/"+completedKey+"/take" {
					t.Errorf("the daemon tried to take completed task %s on reopened root %s", completedKey, root)
					w.WriteHeader(http.StatusConflict)
					return true
				}
				if id, planned := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"+child+"/plans/"); planned && req.Method == http.MethodPut {
					var written dispatch.TaskPlanWrite
					if err := json.NewDecoder(req.Body).Decode(&written); err != nil {
						t.Errorf("decode the plan write of %s: %v", child, err)
					}
					childPlans.Add(1)
					if err := json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: id, Source: written.Source, Generation: int64(written.Generation)}); err != nil && !clientGone(req, err) {
						t.Errorf("encode the plan of %s: %v", child, err)
					}
					return true
				}
				r.board.mu.Lock()
				var snapshot dispatch.WorkflowSnapshot
				switch {
				case cutoverSnapshot(req, root):
					snapshot = rootAt(r.board.lastSeq(root), r.board.issues[root].status, r.board.issues[child].status)
				case cutoverSnapshot(req, child):
					snapshot = childAt(r.board.lastSeq(child), r.board.issues[child].status)
				default:
					r.board.mu.Unlock()
					return false
				}
				r.board.mu.Unlock()
				if err := json.NewEncoder(w).Encode(snapshot); err != nil && !clientGone(req, err) {
					t.Errorf("encode workflow snapshot of %s: %v", snapshot.Issue, err)
				}
				return true
			})

			// The person's write, as Dispatch commits it: the child's issue.updated at its 3, then on the root the
			// child's child.status at 3, the rule's issue.updated at 4 and the rule's comment at 5 (core's issue write:
			// queueChildStatusEvent, then queueReopenAboveEvents).
			actor := map[string]any{"kind": "user", "id": "a-person"}
			moves := []struct {
				key   string
				event json.RawMessage
			}{
				{child, reopenEvent(r.freshID(), child, 3, "issue.updated", actor, reopenIssuePayload(child, "todo", root, tc.labelledChild, 3))},
				{root, reopenEvent(r.freshID(), root, 3, "child.status", actor, map[string]any{"child_key": child, "from": record.DoneStatus, "to": "todo"})},
				{root, reopenEvent(r.freshID(), root, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(root, "in_progress", "", true, 4))},
				{root, reopenEvent(r.freshID(), root, 5, "comment.created", parentStatusRuleActor, map[string]any{
					"body": "Dispatch moved this issue from `done` to `in_progress` in the write that reopened " + child + " below it.", "anchor": nil})},
			}
			if tc.laterEdit {
				// A person edits the reopened root's title after the write. The bus delivers the root's events, that
				// edit at 6 included, before the child's move, so the root's record can take a revision past the rule's
				// reopen before anything reads it.
				edit := reopenIssuePayload(root, "in_progress", "", true, 6)
				edit["changed"], edit["title"] = []string{"title"}, root+" edited"
				childMove := moves[0]
				moves = append(moves[1:], struct {
					key   string
					event json.RawMessage
				}{root, reopenEvent(r.freshID(), root, 6, "issue.updated", actor, edit)}, childMove)
			}
			commit := func() {
				r.board.place(child, "todo", root, tc.labelledChild)
				r.board.place(root, "in_progress", "", true)
				r.board.prioritize(root, liveDispatchPriority{own: new(1)})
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
			recordOutboxWrites(t, r.st.Pool())
			register := bootReopenedAncestor(t, r)
			testwait.Eventually(t, "the boot's first task roster pass", func() bool {
				return strings.Contains(r.logs.String(), bootPassLine)
			})
			failRootRead.Store(tc.readFailure)
			if !tc.missed {
				commit()
				for _, move := range moves {
					if tc.childOnly && move.key != child {
						// Dispatch holds the root's events, but the bus does not deliver them: only the daemon's own
						// read of the root can find the rule's reopen.
						continue
					}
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

			if tc.readFailure {
				separateTree := func() bool { return readIssue(t, r.st.Pool(), child).Tree == child }
				testwait.Eventually(t, "the child todo's decision during the root read failure", func() bool {
					return rootReadFailed.Load() || separateTree()
				})
				if separateTree() || testwait.Holds(2*time.Second, 100*time.Millisecond, separateTree) {
					t.Fatalf("child became a separate tree while the root row read failed\n%s", r.logs.String())
				}
				failRootRead.Store(false)
			}
			taken := func() bool {
				gotRoot, gotChild := readIssue(t, r.st.Pool(), root), readIssue(t, r.st.Pool(), child)
				return gotRoot.Generation == closedRoot.Generation+1 && gotChild.Generation == closedChild.Generation+1 &&
					taskAdmissionSlot(t.Context(), t, r, root)
			}
			admitted := testwait.Holds(45*time.Second, 100*time.Millisecond, taken)
			gotRoot, gotChild := readIssue(t, r.st.Pool(), root), readIssue(t, r.st.Pool(), child)
			if !admitted || gotRoot.Status != "in_progress" || gotRoot.ReadmittedSeq != 4 || gotRoot.ClosedOnChecksAt != nil || gotRoot.Priority != record.P1 ||
				gotChild.Tree != root || gotChild.Phase != phase.Admitted || gotChild.Status != "todo" {
				t.Fatalf("after the reopen: root %s/%s (Dispatch %s) generation %d at %d, re-admitted at %d, closed on checks %v, priority %v; child %s/%s (Dispatch %s) generation %d at %d in tree %s; "+
					"slots %v; want the root at generation %d, in_progress, re-admitted on the rule's move at 4 with the listed priority %v and holding a slot, and the child re-entered at generation %d\nlog:\n%s",
					gotRoot.Phase, gotRoot.Status, gotRoot.DispatchStatus, gotRoot.Generation, gotRoot.LastDispatchSeq, gotRoot.ReadmittedSeq, gotRoot.ClosedOnChecksAt, gotRoot.Priority,
					gotChild.Phase, gotChild.Status, gotChild.DispatchStatus, gotChild.Generation, gotChild.LastDispatchSeq, gotChild.Tree,
					slotHolders(t, r.st.Pool()), closedRoot.Generation+1, record.P1, closedChild.Generation+1, r.logs.String())
			}
			if tc.duplicateRoot {
				for _, move := range moves[1:] {
					var header struct {
						ID   int64  `json:"id"`
						Type string `json:"type"`
					}
					if err := json.Unmarshal(move.event, &header); err != nil {
						t.Fatal(err)
					}
					subject := dispatchSubject(move.key, header.Type)
					r.handled(r.publishEnvelope(subject, dispatchEnvelope(subject, header.ID, move.event)))
				}
				got := readIssue(t, r.st.Pool(), root)
				if got.Generation != 2 || got.ReadmittedSeq != 4 {
					t.Fatalf("root after its own rule event: generation %d, readmitted at %d, want generation 2 at 4", got.Generation, got.ReadmittedSeq)
				}
			}
			// The grant queues any status write in the transaction that gives the slot, so the outbox's record of its
			// inserts holds it once the root holds the slot, whether or not the outbox has delivered it yet.
			if queued := outboxWrites(t, r.st.Pool(), root, record.OutboxKindDispatchStatus); queued != 0 {
				t.Fatalf("the daemon queued %d status writes of %s; an active issue reserves its slot without moving its status again (R48)", queued, root)
			}
			// With the gate open, a labelled child takes its slot, writes its plan and starts within the first passes
			// after the root's re-admission; the shut gate must hold it through this window.
			startedEarly := func() bool {
				return taskAdmissionSlot(t.Context(), t, r, child) || r.board.wrote(child, "in_progress") || childPlans.Load() != 0 ||
					slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool { return call.Method == "Spawn" && call.Spec.Issue == child })
			}
			if testwait.Holds(5*time.Second, 100*time.Millisecond, startedEarly) {
				t.Fatalf("child %s took a slot, wrote its plan or started before the design gate of %s opened; slots %v\nlog:\n%s",
					child, root, slotHolders(t, r.st.Pool()), r.logs.String())
			}
			if tc.labelledChild {
				admittingChild.Store(true)
				register(root, spec)
				testwait.WithinPolling(t, testwait.Bounded(t, 45*time.Second, time.Second), testwait.Poll,
					"the reopened child to receive its slot after the design gate opens", func() bool {
						return taskAdmissionSlot(t.Context(), t, r, child)
					})
			}
			if slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
				return call.Method == "Spawn" && call.Spec.Issue == root && call.Spec.Role == claim.RoleImplementer
			}) {
				t.Fatalf("the reopened root %s spawned an implementer for its completed task", root)
			}
			for _, write := range r.board.writes() {
				if write.Issue == root && write.Status != "" {
					t.Fatalf("the daemon wrote %s's status %s; an active issue reserves its slot without moving its status again (R48)", root, write.Status)
				}
			}
		})
	}
}

func bootReopenedAncestor(t *testing.T, r *busRig) func(string, string) {
	t.Helper()
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	r.boot(func(o *overrides) {
		o.supervising = func(_ *supervisor, take func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			apply = take
		}
	})
	return func(issue, artifact string) {
		t.Helper()
		if err := registerGateFact(t.Context(), apply, r.cfg.DispatchURL, workflowDispatchToken, issue, record.DesignStepSpec, artifact, 1); err != nil {
			t.Fatal(err)
		}
	}
}

type ownReopenListing struct{}

type heldReopenListing struct {
	heldChildLog
	requested chan<- string
	release   <-chan struct{}
}

func (d heldReopenListing) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if ctx.Value(ownReopenListing{}) == key {
		select {
		case d.requested <- key:
		case <-d.release:
		case <-ctx.Done():
			return dispatch.Issue{}, ctx.Err()
		}
		select {
		case <-d.release:
		case <-ctx.Done():
			return dispatch.Issue{}, ctx.Err()
		}
	}
	row, found := d.issues[key]
	if !found {
		return dispatch.Issue{}, fmt.Errorf("the Dispatch fixture has no row for %s", key)
	}
	return row, nil
}

func TestC9KeyedChildListingReadmitsTheRootWhileItsOwnListingIsHeld(t *testing.T) {
	t.Parallel()
	checkKeyedReopenListing(t, []string{writeRoot}, writeChild)
}

func TestC10KeyedLeafListingReadmitsBothAncestorsWhileTheirOwnListingsAreHeld(t *testing.T) {
	t.Parallel()
	checkKeyedReopenListing(t, []string{writeRoot, writeChild}, writeTodo)
}

func checkKeyedReopenListing(t *testing.T, ancestors []string, leaf string) {
	t.Helper()
	const project = "CAPTURE"
	root, parent := ancestors[0], ancestors[len(ancestors)-1]
	person := map[string]any{"kind": "user", "id": "a-person"}
	payload := reopenIssuePayload(leaf, "todo", parent, true, 3)
	leafAncestors := slices.Clone(ancestors)
	slices.Reverse(leafAncestors)
	payload["ancestors"] = leafAncestors
	todo := reopenEvent(1003, leaf, 3, "issue.updated", person, payload)
	w, board, logs := newWriteBoard(t, "todo", 3, nil, nil)
	closedRoot := *readIssue(t, w.pool, root)
	closedRoot.Status, closedRoot.DispatchStatus, closedRoot.Phase = record.DoneStatus, record.DoneStatus, phase.Done
	closedRoot.LastDispatchSeq, closedRoot.LingerUntil = 2, new(time.Now().Add(time.Hour))
	putOutboxIssue(t, w.pool, w.records, closedRoot)
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.ReleaseSlot(ctx, tx, root)
	})

	chain := append(slices.Clone(ancestors), leaf)
	board.issues = make(map[string]dispatch.Issue, len(chain))
	board.listed = nil
	for i, key := range chain {
		var under string
		if i > 0 {
			under = chain[i-1]
			closed := closedWriteChild()
			closed.Key, closed.Title, closed.Tree, closed.Parent = key, key, root, &under
			closed.Generation, closed.LastDispatchSeq, closed.DispatchStatus, closed.HandedOver = 1, 2, record.DoneStatus, true
			putOutboxIssue(t, w.pool, w.records, closed)
		}
		status, seq := "in_progress", int64(5)
		if key == leaf {
			status, seq = "todo", 3
			board.logs[key] = []json.RawMessage{todo}
		} else {
			below := chain[i+1]
			actor, childStatus := parentStatusRuleActor, "in_progress"
			if below == leaf {
				actor, childStatus = person, "todo"
			}
			firstID := 1013 + 10*int64(i)
			board.logs[key] = []json.RawMessage{
				reopenEvent(firstID, key, 3, "child.status", actor, map[string]any{"child_key": below, "from": record.DoneStatus, "to": childStatus}),
				reopenEvent(firstID+1, key, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(key, "in_progress", under, true, 4)),
				reopenEvent(firstID+2, key, 5, "comment.created", parentStatusRuleActor, map[string]any{"body": "The child reopened."}),
			}
		}
		row := shownUnder(key, status, under, true)
		row.Project, row.LastSeq, row.Labels = project, seq, []string{dispatch.LegionLabel}
		board.issues[key] = row
		board.listed = append(board.listed, summaryOf(row))
	}

	ancestorRequested, releaseAncestors := make(chan string), make(chan struct{})
	w.dispatch = heldReopenListing{heldChildLog{board}, ancestorRequested, releaseAncestors}
	snapshot := dispatch.WorkflowSnapshot{Issue: leaf, Project: project, Status: "todo", Open: true, Revision: 3, Labeled: true,
		Parent: &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/child"}}
	w.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		row, ok := board.issues[key]
		if !ok {
			return dispatch.WorkflowSnapshot{}, fmt.Errorf("the Dispatch fixture has no workflow for %s", key)
		}
		view := dispatch.WorkflowSnapshot{Issue: key, Project: project, Status: row.Status, Open: true, Revision: row.LastSeq, Labeled: true,
			Admission: dispatch.WorkflowAdmission{Eligible: true}}
		if row.Parent != nil {
			view.Parent = &dispatch.WorkflowTaskReference{Issue: *row.Parent, TaskKey: "default/child"}
		}
		return view, nil
	}, func(string) {})
	queue, err := newTaskIssueQueue(w, &heldChildSnapshots{snapshot: snapshot}, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = t.Context(), admit.Handlers(w.records, project, w.engine, w.admission)
	w.bootStore = openOutboxStore(t, w.pool)
	w.taskIssues, w.life = queue, t.Context()

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	eventRequested, releaseEvent := make(chan struct{}), make(chan struct{})
	eventDone := make(chan error, 1)
	go func() {
		_, err := queue.applyLifecycle(ctx, snapshot, nativeLifecycleHint(leaf, 3),
			func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
				close(eventRequested)
				select {
				case <-releaseEvent:
					return board.IssueEvent(ctx, key, id)
				case <-ctx.Done():
					return nil, false, ctx.Err()
				}
			})
		eventDone <- err
	}()
	select {
	case <-eventRequested:
	case <-ctx.Done():
		t.Fatalf("the todo event of %s did not reach its Dispatch read", leaf)
	}

	ancestorsDone := make(chan issueReconcileOwed, len(ancestors))
	for _, ancestor := range ancestors {
		go func() {
			own := context.WithValue(ctx, ownReopenListing{}, ancestor)
			ancestorsDone <- w.reconcileIssues(own, issueReconcileOnGiveUp, []string{ancestor})
		}()
	}
	held := make(map[string]bool, len(ancestors))
	for range ancestors {
		select {
		case key := <-ancestorRequested:
			held[key] = true
		case <-ctx.Done():
			t.Fatalf("the ancestor listings did not reach their Dispatch reads: held %v, want %v", held, ancestors)
		}
	}
	if len(held) != len(ancestors) {
		t.Fatalf("the ancestor listings did not reach distinct Dispatch reads: held %v, want %v", held, ancestors)
	}

	leafDone := make(chan error, 1)
	go func() {
		if left := w.reconcileIssues(ctx, issueReconcileOnGiveUp, []string{leaf}); left.all || len(left.issues) != 0 {
			leafDone <- fmt.Errorf("the listing of %s left work to retry: %+v", leaf, left)
			return
		}
		_, err := w.applyOwedAdmissionPass(ctx, "keyed-reopen-leaf", intake.OwedPass{Since: time.Now()})
		leafDone <- err
	}()
	checkLeafTree := func() *record.Issue {
		got := readIssue(t, w.pool, leaf)
		if got.Tree == leaf {
			t.Fatalf("%s became a separate tree while the ancestors' own listings were held\n%s", leaf, logs.String())
		}
		return got
	}
	checkReopened := func(gotLeaf *record.Issue) {
		if gotLeaf.LastDispatchSeq != 3 || gotLeaf.Generation != 2 || gotLeaf.Tree != root || gotLeaf.Phase != phase.Admitted || gotLeaf.Status != "todo" {
			t.Fatalf("after the keyed listing of %s: leaf = %+v\n%s", leaf, gotLeaf, logs.String())
		}
		for _, key := range ancestors {
			got := readIssue(t, w.pool, key)
			if got.Generation != 2 || got.ReadmittedSeq != 4 || got.Tree != root || got.Phase == phase.Done || got.Status != "in_progress" {
				t.Fatalf("after the keyed listing of %s: ancestor = %+v\n%s", leaf, got, logs.String())
			}
		}
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
listing:
	for {
		checkLeafTree()
		select {
		case err := <-leafDone:
			gotLeaf := checkLeafTree()
			if err != nil {
				t.Fatalf("the listing of %s did not commit: %v\n%s", leaf, err, logs.String())
			}
			checkReopened(gotLeaf)
			break listing
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("the keyed listing of %s did not finish while the ancestors' own listings were held\n%s", leaf, logs.String())
		}
	}

	close(releaseAncestors)
	close(releaseEvent)
	for range ancestors {
		select {
		case left := <-ancestorsDone:
			if left.all || len(left.issues) != 0 {
				t.Fatalf("an ancestor's own listing left work to retry: %+v\n%s", left, logs.String())
			}
		case <-ctx.Done():
			t.Fatal("the ancestor listings did not return after release")
		}
	}
	select {
	case err := <-eventDone:
		if err != nil {
			t.Fatalf("apply the todo event of %s: %v", leaf, err)
		}
	case <-ctx.Done():
		t.Fatalf("the todo event of %s did not return after release", leaf)
	}
	checkReopened(readIssue(t, w.pool, leaf))
}

// TestAChildsTodoWaitsForNoReopenedRootTheDaemonDoesNotReadmit exercises a person's edit of
// a root Dispatch reopens with its child (INFRA-3570 R41). An edit before the daemon reads
// the root makes it ineligible and the child's todo alone admits the child as a separate tree.
// If the edit commits after that read, the child re-enters the reopened root's tree. Delivering
// the edit afterward must leave the same record as delivering the root's reopen, the child's
// todo, and then the edit in order. Removing the legion label stops both issues (R36).
func TestAChildsTodoWaitsForNoReopenedRootTheDaemonDoesNotReadmit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		moved bool
		late  bool
	}{
		{name: "C11_early_label"},
		{name: "C12_early_parent", moved: true},
		{name: "C13_late_label", late: true},
		{name: "C14_late_parent", moved: true, late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			type issueOutcome struct {
				Tree, Parent, Status, DispatchStatus, StoppedBy string
				Phase                                           phase.Phase
				Generation                                      uint64
				LastSeq, ReadmittedSeq, StopSeq                 int64
				HandedOver                                      bool
			}
			type outcome struct{ Root, Child issueOutcome }
			readOutcome := func(issue *record.Issue) issueOutcome {
				got := issueOutcome{Tree: issue.Tree, Phase: issue.Phase, Status: issue.Status, DispatchStatus: issue.DispatchStatus,
					Generation: issue.Generation, LastSeq: issue.LastDispatchSeq, ReadmittedSeq: issue.ReadmittedSeq,
					StoppedBy: issue.StoppedBy, StopSeq: issue.StopSeq, HandedOver: issue.HandedOver}
				if issue.Parent != nil {
					got.Parent = *issue.Parent
				}
				return got
			}
			run := func(t *testing.T, inOrder bool) outcome {
				t.Helper()
				r := newBusRig(t)
				r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
				root, child, other := r.key(1), r.key(2), r.key(3)
				lingers := time.Now().UTC().Add(24 * time.Hour)
				closedRoot := r.rootAt(root, phase.Done)
				closedRoot.Status, closedRoot.DispatchStatus, closedRoot.LastDispatchSeq, closedRoot.LingerUntil = record.DoneStatus, record.DoneStatus, 2, &lingers
				r.seedRoot(closedRoot)
				closedChild := record.Issue{Key: child, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &root,
					Project: r.cfg.Project, Title: child, Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
					Rank: "B1", LastDispatchSeq: 2, HandedOver: true}
				r.seed("the done child", func(ctx context.Context, tx pgx.Tx) error {
					_, err := seedIssueAt(ctx, tx, r.records, closedChild, phase.Done)
					return err
				})
				r.board.place(child, record.DoneStatus, root, true)
				r.board.place(other, "in_progress", "", false)
				seedBusReopenHistory(r, closedRoot)
				seedBusReopenHistory(r, closedChild)

				const completedKey = "8c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e41"
				const childTaskKey = "9d2e3f4a-5b6c-4d7e-8f9a-0b1c2d3e4f52"
				const completedAttempt = "ae3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a63"
				completed := dispatch.WorkflowTask{ID: "completed", BlockID: completedKey, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)}
				delegated := dispatch.WorkflowTask{ID: "child", BlockID: childTaskKey, Role: "implementer", ChildIssue: child, Needs: []string{}}
				plan := &dispatch.WorkflowPlan{ID: "bf4a5b6c-7d8e-4f9a-8b1c-2d3e4f5a6b74", Source: "owner", Generation: 1,
					ArtifactID: new(docID("ineligible-root-plan")), Version: new(1), Tasks: []dispatch.WorkflowTask{completed, delegated}}

				type move struct {
					key, kind string
					id, seq   int64
					raw       json.RawMessage
				}
				event := func(key string, seq int64, kind string, actor, payload map[string]any) move {
					id := r.freshID()
					return move{key, kind, id, seq, reopenEvent(id, key, seq, kind, actor, payload)}
				}
				storeMove := func(m move) {
					r.board.putEvent(m.key, m.id, m.raw)
					r.board.fed[m.key] = m.seq
				}
				publish := func(m move) uint64 {
					subject := dispatchSubject(m.key, m.kind)
					return r.publishEnvelope(subject, dispatchEnvelope(subject, m.id, m.raw))
				}
				person := map[string]any{"kind": "user", "id": "a-person"}
				childTodo := event(child, 3, "issue.updated", person, reopenIssuePayload(child, "todo", root, true, 3))
				rootReopen := []move{
					event(root, 3, "child.status", person, map[string]any{"child_key": child, "from": record.DoneStatus, "to": "todo"}),
					event(root, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(root, "in_progress", "", true, 4)),
					event(root, 5, "comment.created", parentStatusRuleActor, map[string]any{
						"body": "Dispatch moved this issue from `done` to `in_progress` in the write that reopened " + child + " below it.", "anchor": nil}),
				}
				under := ""
				changed := []string{"labels"}
				if tc.moved {
					under, changed = other, []string{"parent"}
				}
				payload := reopenIssuePayload(root, "in_progress", under, tc.moved, 6)
				payload["changed"] = changed
				if !tc.moved {
					payload["legion_label_change"] = "removed"
				}
				edit := event(root, 6, "issue.updated", person, payload)
				childStop := event(child, 4, "issue.stopped", person, map[string]any{"by": root, "by_seq": 6, "cause": "label_removed"})
				commitEdit := func() {
					shown := r.board.issues[root]
					shown.parent, shown.handed = under, tc.moved
					r.board.issues[root] = shown
					storeMove(edit)
					// Dispatch commits the open descendant's own stop notice with the label edit.
					if !tc.moved {
						storeMove(childStop)
					}
				}

				var childListingsHeld atomic.Bool
				rootRowCaptured := make(chan struct{})
				cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
					path, query := req.URL.Path, req.URL.Query()
					row := func(key string) bool {
						return path == "/api/v1/issues/"+key || path == "/api/v2/issues/"+key && !query.Has("include")
					}
					if req.Method == http.MethodGet && row(child) && childListingsHeld.Load() {
						// The keyed admission listing reads IssueRow. The issue worker can still
						// read /workflow and /events with the ID in the bus notification.
						http.Error(w, "child admission listing held", http.StatusServiceUnavailable)
						return true
					}
					r.board.mu.Lock()
					var answer any
					switch {
					case tc.late && !inOrder && req.Method == http.MethodGet && row(root) && r.board.lastSeq(root) == 5:
						// Freeze the row at the rule's reopen, then commit the person's edit before returning the row.
						answer = r.board.issueBody(root)
						commitEdit()
						close(rootRowCaptured)
					case req.Method == http.MethodGet && path == "/api/v1/issues" && query.Get("parent") == root:
						// The R36 stop enumerates descendants through ListChildren, separately from admission.
						answer = []any{r.board.issueBody(child)}
					case cutoverSnapshot(req, root):
						shown, childStatus := r.board.issues[root], r.board.issues[child].status
						delegation := dispatch.WorkflowIssueState{Issue: child, Open: childStatus != record.DoneStatus, Status: childStatus}
						open := shown.status != record.DoneStatus
						answer = dispatch.WorkflowSnapshot{Issue: root, Project: r.cfg.Project, Revision: r.board.lastSeq(root), Open: open, Status: shown.status,
							Labeled: shown.handed, Admission: dispatch.WorkflowAdmission{Eligible: open && shown.handed, Rank: new("A1"), BlockedBy: []string{}},
							Plan: plan, Children: []dispatch.WorkflowChild{{WorkflowIssueState: delegation, TaskKey: childTaskKey, Labeled: true}},
							Tasks: []dispatch.WorkflowTaskSlot{
								{ID: completed.ID, Key: completedKey, Role: completed.Role, Attempt: completedAttempt},
								{ID: delegated.ID, Key: childTaskKey, Role: delegated.Role, Child: &delegation},
							},
							Attempts: []dispatch.WorkflowAttempt{{ID: completedAttempt, Task: completed.ID, TaskKey: completedKey,
								PlanID: plan.ID, PlanVersion: 1, Definition: completed, Current: true, PassStands: true, Decision: "pass"}}}
					case cutoverSnapshot(req, child):
						status := r.board.issues[child].status
						open := status != record.DoneStatus
						answer = dispatch.WorkflowSnapshot{Issue: child, Project: r.cfg.Project, Revision: r.board.lastSeq(child), Open: open, Status: status, Labeled: true,
							Parent:    &dispatch.WorkflowTaskReference{Issue: root, TaskKey: childTaskKey},
							Admission: dispatch.WorkflowAdmission{Eligible: open, Rank: new("B1"), BlockedBy: []string{}}}
					default:
						r.board.mu.Unlock()
						return false
					}
					r.board.mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
						t.Errorf("encode Dispatch response for %s: %v", req.URL, err)
					}
					return true
				})

				var admission *c14AdmissionLog
				if tc.moved && tc.late {
					admission = &c14AdmissionLog{child: child, root: root, done: make(chan struct{})}
					log := slog.New(slog.NewJSONHandler(io.MultiWriter(r.logs, admission), nil))
					r.d = startDaemonLogging(t, r.cfg, r.bootOverrides(), log)
				} else {
					r.boot()
				}
				testwait.Eventually(t, "the boot's first task roster pass", func() bool {
					return strings.Contains(r.logs.String(), bootPassLine)
				})
				childListingsHeld.Store(true)
				r.board.mu.Lock()
				shownRoot, shownChild := r.board.issues[root], r.board.issues[child]
				shownRoot.status, shownChild.status = "in_progress", "todo"
				r.board.issues[root], r.board.issues[child] = shownRoot, shownChild
				storeMove(childTodo)
				for _, m := range rootReopen {
					storeMove(m)
				}
				if !tc.late {
					commitEdit()
				}
				r.board.mu.Unlock()

				read := func() outcome {
					return outcome{readOutcome(readIssue(t, r.st.Pool(), root)), readOutcome(readIssue(t, r.st.Pool(), child))}
				}
				if inOrder {
					for _, m := range rootReopen {
						publish(m)
					}
					if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
						got := read().Root
						return got.Generation == 2 && got.ReadmittedSeq == 4 && got.LastSeq == 5 && got.Status == "in_progress"
					}) {
						t.Fatalf("in-order premise: the root did not take the rule's reopen before the child's todo: %+v\nlog:\n%s", read(), r.logs.String())
					}
				}
				publish(childTodo)
				if !tc.late && !tc.moved {
					if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
						got := read()
						return r.processed(childTodo.id) && got.Child.StoppedBy == root && got.Child.StopSeq == childStop.seq
					}) {
						t.Fatalf("R36: the child's todo must find the committed stop before the root edit is delivered: %+v\n%s", read(), r.logs.String())
					}
					checkpoint := read()
					if checkpoint.Root.Generation != 1 || checkpoint.Child.Generation != 1 || checkpoint.Child.Tree != root ||
						taskAdmissionSlot(t.Context(), t, r, child) || r.board.wrote(child, "in_progress") {
						t.Fatalf("R36: a child whose stop is committed must stay closed in its old tree: %+v\n%s", checkpoint, r.logs.String())
					}
					r.handled(publish(edit))
					got := read()
					if got.Root.Generation != 1 || got.Root.StoppedBy != root || got.Root.StopSeq != edit.seq {
						t.Fatalf("R36: the root's edit must leave it closed and stopped: %+v\n%s", got, r.logs.String())
					}
					return got
				}
				if !tc.late {
					orphanedByEvent := func(logs string) bool {
						return slices.ContainsFunc(loggedMessages(t, logs, "admission orphan"), func(line map[string]any) bool {
							return line["msg"] == "admission orphan" && line["issue"] == child && line["via"] == nil
						})
					}
					if !testwait.Holds(3*time.Second, 25*time.Millisecond, func() bool {
						got := read().Child
						return got.Tree == child && got.Generation == 2 && orphanedByEvent(r.logs.String())
					}) {
						t.Fatalf("within 3s of the child's event, want generation 2 in its own tree through the event path with admission listings held: %+v\nlog:\n%s",
							read(), r.logs.String())
					}
					got, logs := read(), r.logs.String()
					if got.Root.Generation != 1 || got.Root.ReadmittedSeq != 0 || strings.Contains(logs, "a child's todo waits for the re-admission") {
						t.Fatalf("the child must leave immediately and the ineligible root must stay at generation 1: %+v\nlog:\n%s", got, logs)
					}
					return got
				}

				if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
					got := read()
					return got.Root.Generation == 2 && got.Root.ReadmittedSeq == 4 &&
						got.Child.Generation == 2 && got.Child.Tree == root && r.processed(childTodo.id)
				}) {
					t.Fatalf("before delivering the edit, want the root re-admitted on the rule's move at 4 and the child's event to re-enter that tree: %+v\nlog:\n%s",
						read(), r.logs.String())
				}
				if inOrder {
					r.board.mu.Lock()
					commitEdit()
					r.board.mu.Unlock()
				} else {
					select {
					case <-rootRowCaptured:
					default:
						t.Fatal("the late edit was not committed after taking the root's reopened row snapshot")
					}
				}
				echo := publish(edit)
				if tc.moved {
					// The native parent-only hint preserves a running root's Legion tree. It can
					// wake queued roots under the edited issue without applying an issue lifecycle fact.
					r.handled(echo)
					admission.wait(t, r, inOrder)
				} else if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
					got := read()
					return !got.Root.HandedOver && got.Root.Phase == phase.Done && got.Child.Phase == phase.Done &&
						got.Root.StoppedBy == root && got.Child.StoppedBy == root && got.Root.StopSeq == 6 && got.Child.StopSeq == 4
				}) {
					t.Fatalf("R36: removing the root's legion label must stop the root and its open child after re-entry: %+v\nlog:\n%s", read(), r.logs.String())
				}
				got := read()
				if got.Root.Tree != root || got.Child.Tree != root || got.Child.Parent != root ||
					got.Root.Generation != 2 || got.Root.ReadmittedSeq != 4 || got.Child.Generation != 2 {
					t.Fatalf("after the edit, want one readmission and the child still in its root's tree: %+v\nlog:\n%s", got, r.logs.String())
				}
				if tc.moved && (!got.Root.HandedOver || got.Root.StoppedBy != "" || got.Child.StoppedBy != "" ||
					got.Root.DispatchStatus != "in_progress" || got.Child.DispatchStatus != "todo") {
					t.Fatalf("reparenting the admitted root must leave both issues open in the original tree: %+v\nlog:\n%s", got, r.logs.String())
				}
				for _, issue := range []*issueOutcome{&got.Root, &got.Child} {
					prefix := r.cfg.Project + "-"
					issue.Tree = strings.TrimPrefix(issue.Tree, prefix)
					issue.Parent = strings.TrimPrefix(issue.Parent, prefix)
					issue.StoppedBy = strings.TrimPrefix(issue.StoppedBy, prefix)
				}
				return got
			}

			if !tc.late {
				run(t, false)
				return
			}
			var inOrder outcome
			var ranInOrder bool
			inOrderPassed := t.Run("in_order", func(t *testing.T) {
				ranInOrder = true
				inOrder = run(t, true)
			})
			t.Run("child_first", func(t *testing.T) {
				reference := "sibling"
				if tc.moved && !ranInOrder {
					reference = "in_order_reference"
					inOrderPassed = t.Run(reference, func(t *testing.T) {
						ranInOrder = true
						inOrder = run(t, true)
					})
				}
				if tc.moved && (!ranInOrder || !inOrderPassed) {
					t.Fatal("in-order reference failed")
				}
				if childFirst := run(t, false); inOrderPassed && childFirst != inOrder {
					t.Fatalf("outcomes differ\nchild-first: %+v\nin-order:    %+v", childFirst, inOrder)
				}
				if tc.moved {
					if inOrder.Child.Status != "in_progress" {
						t.Fatalf("R48: the readmitted child must settle at local in_progress, got %q", inOrder.Child.Status)
					}
					t.Logf("C14 COMPARE: child-first equals in-order from %s", reference)
				}
			})
		})
	}
}

type c14AdmissionLog struct {
	child, root string
	done        chan struct{}
	once        sync.Once
	reentered   bool
	slotTakes   []string
	promotedAt  string
	slotsAtTake string
}

func (a *c14AdmissionLog) Write(p []byte) (int, error) {
	var entry struct {
		Message string `json:"msg"`
		Issue   string `json:"issue"`
		Tree    string `json:"tree"`
		Time    string `json:"time"`
		Slots   int    `json:"slots"`
	}
	if json.Unmarshal(p, &entry) != nil {
		return len(p), nil
	}
	switch entry.Message {
	case "admission: slot taken":
		if entry.Issue == a.root || entry.Issue == a.child {
			a.slotTakes = append(a.slotTakes, fmt.Sprintf("%s at %s (%d slots)", entry.Issue, entry.Time, entry.Slots))
		}
	case "workflow: a child runs again":
		if entry.Issue == a.child && entry.Tree == a.root {
			a.reentered = true
		}
	case "admission: a child was admitted and its architect is queued":
		if a.reentered && entry.Issue == a.child && entry.Tree == a.root {
			a.once.Do(func() {
				a.promotedAt = entry.Time
				a.slotsAtTake = strings.Join(a.slotTakes, ", ")
				close(a.done)
			})
		}
	}
	return len(p), nil
}

func (a *c14AdmissionLog) wait(t *testing.T, r *busRig, inOrder bool) {
	t.Helper()
	order := "child_first"
	if inOrder {
		order = "in_order"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-a.done:
		t.Logf("C14 SETTLE %s: admitted %s in %s at %s, slot takes: %s", order, a.child, a.root, a.promotedAt, a.slotsAtTake)
	case <-ctx.Done():
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		var reservation json.RawMessage
		err := r.st.Pool().QueryRow(ctx, `select to_jsonb(r) from admission_slot_reservations r where issue = $1`, a.child).Scan(&reservation)
		t.Fatalf("SETTLE: the child's admission never committed (%s), reservation: %s (read: %v)\n%s",
			order, reservation, err, r.logs.String())
	}
}

type reopenedAncestorCase struct {
	group, row, root, order, depth string
	labelled                       bool
	middle                         string
	overtaken                      bool
	foldHeld                       bool
	joinHold                       string
	staleTodo                      bool
	noticeFirst                    bool
	probe                          string
}

func (c reopenedAncestorCase) name() string {
	label := "unlabelled"
	if c.labelled {
		label = "labelled"
	}
	row := c.row
	if c.middle != "" {
		row = c.middle + "_" + row
	}
	return strings.Join([]string{c.group, row + "_" + label, c.root, c.order, c.depth}, "/")
}

// The R2a descendant-stop probes of plan D7 run the facts of the M2/self_labelled/R2a cell with the child's label stop
// notice spent before its earlier todo, or with one named change of those facts (runDescendantStopProbes).
const (
	probeStopTwice            = "delivered-twice"
	probeStopRollback         = "rollback"
	probeStopReload           = "reload"
	probeStopRelabel          = "relabelled"
	probeStopMovedApplied     = "moved-applied"
	probeStopMovedCommitted   = "moved-committed"
	probeStopMovedTodoFirst   = "moved-todo-first"
	probeStopGrandparent      = "grandparent"
	probeStopGrandparentMoved = "grandparent-moved"
	probeStopStaleTodo        = "stale-todo"
)

// reopenMatrixReplayLine is the issue worker's log line for its replay of a label stop notice that it spent before the
// child's earlier todo (plan D7, R6OrderPlanner's proposal). The delivered-twice probe counts it.
const reopenMatrixReplayLine = "issue worker: a spent label stop is applied after its earlier todo"

var errReopenMatrixReplayFault = errors.New("the test failed the replayed label stop notice")

// descendantStop is what a probe asks of the child and its root's label stop. "held": the child holds the root's stop at
// the notice's sequence at the decision and at the end, as in the normal order. "replayed": the child holds it at the
// decision, and the end is logged, because the root's later relabel may readmit the tree and is not control 2's
// question. "free": the root is no longer in the child's chain in Dispatch, so the child does not take its stop (plan
// D7 (c), R67). "recorded": the moved-after-stop gap (plan D7 (c')); the end is logged and only "no start" is asserted.
func (c reopenedAncestorCase) descendantStop() string {
	switch c.probe {
	case probeStopRelabel:
		return "replayed"
	case probeStopMovedApplied, probeStopMovedCommitted, probeStopGrandparentMoved:
		return "free"
	case probeStopMovedTodoFirst:
		return "recorded"
	}
	return "held"
}

func reopenedAncestorCases() []reopenedAncestorCase {
	var cases []reopenedAncestorCase
	for _, row := range []string{"mem", "none", "self", "moved", "stopped"} {
		for _, labelled := range []bool{true, false} {
			for _, order := range []string{"RF-E", "RF-L", "CF-E", "CF-L", "ONE"} {
				cases = append(cases, reopenedAncestorCase{group: "M1", row: row, root: "R1", order: order, depth: "2L", labelled: labelled})
			}
		}
	}
	for _, row := range []string{"mem", "none", "self", "moved"} {
		for _, root := range []string{"R2a", "R2b", "R3a", "R3b", "R4", "R5"} {
			orders := []string{"CF-E", "CF-L"}
			if root != "R4" && root != "R5" {
				orders = append([]string{"RF-E"}, orders...)
			}
			for _, order := range orders {
				cases = append(cases, reopenedAncestorCase{group: "M2", row: row, root: root, order: order, depth: "2L", labelled: true})
			}
		}
	}
	for _, pair := range [][2]string{{"mem", "mem"}, {"mem", "none"}, {"self", "mem"}, {"self", "none"}, {"none", "none"}} {
		for _, order := range []string{"RF-E", "CF-E", "CF-L", "MF", "ONE"} {
			cases = append(cases, reopenedAncestorCase{group: "M3", row: pair[1], root: "R1", order: order, depth: "3L", labelled: true, middle: pair[0]})
		}
	}
	for _, root := range []string{"noroot", "stoppedroot", "liveroot", "boundroot", "linkedroot"} {
		for _, row := range []string{"mem", "none"} {
			for _, order := range []string{"RF-E", "CF-E"} {
				cases = append(cases, reopenedAncestorCase{group: "M4", row: row, root: root, order: order, depth: "2L", labelled: true})
			}
		}
	}
	return cases
}

type reopenedAncestorIssue struct {
	Exists, HandedOver, Slotted     bool
	Tree, Parent, Status, StoppedBy string
	DispatchStatus                  string
	OwnState                        record.IssueState
	Phase                           phase.Phase
	Generation                      uint64
	LastSeq, ReopenSeq, StopSeq     int64
}

type reopenedAncestorOutcome struct {
	Root, Middle, Child, Other reopenedAncestorIssue
}

var errReopenMatrixRead = errors.New("Dispatch could not read the reopened ancestor")

type reopenMatrixChildRead struct{}

type reopenMatrixBoard struct {
	heldReopenListing
	root             string
	fault            string
	recovered        atomic.Bool
	failedReads      atomic.Int32
	late             *dispatch.Issue
	staleChild       *dispatch.Issue
	captureLateEdit  bool
	editCommitted    atomic.Bool
	ancestorObserved atomic.Bool
}

func (b *reopenMatrixBoard) fails(key, read string) bool {
	if key != b.root || b.fault != read || b.recovered.Load() {
		return false
	}
	b.failedReads.Add(1)
	return true
}

func (b *reopenMatrixBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if ctx.Value(ownReopenListing{}) != key && b.fails(key, "row") {
		return dispatch.Issue{}, errReopenMatrixRead
	}
	row, err := b.heldReopenListing.IssueRow(ctx, key)
	if err == nil && b.staleChild != nil && key == b.staleChild.Key {
		return *b.staleChild, nil
	}
	if err != nil || key != b.root || b.late == nil {
		return row, err
	}
	if b.editCommitted.Load() {
		return *b.late, nil
	}
	if b.captureLateEdit && ctx.Value(ownReopenListing{}) != key {
		if !b.editCommitted.CompareAndSwap(false, true) {
			return *b.late, nil
		}
	}
	return row, nil
}

func (b *reopenMatrixBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if b.fails(key, "history") {
		return dispatch.EventPage{}, errReopenMatrixRead
	}
	page, err := b.heldReopenListing.EventsPage(ctx, key, after)
	if err == nil && key == b.root && ctx.Value(reopenMatrixChildRead{}) != nil && len(page.Events) != 0 {
		b.ancestorObserved.Store(true)
	}
	return page, err
}

func (b *reopenMatrixBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	var children []dispatch.IssueSummary
	for _, row := range b.listed {
		if intake.ParentKey(row.Parent) == parent {
			children = append(children, row)
		}
	}
	return children, nil
}

func (b *reopenMatrixBoard) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	keys := make([]string, 0, len(b.listed))
	for _, row := range b.listed {
		keys = append(keys, row.Key)
	}
	return dispatch.RankOrder{Project: project, Revision: 1, Keys: keys}, nil
}

type reopenMatrixWorkflows struct {
	dispatch.TaskIssueClient
	read func(context.Context, string) (dispatch.WorkflowSnapshot, error)
}

func (w reopenMatrixWorkflows) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	return w.read(ctx, key)
}

func seedFinishedReopenTree(t *testing.T, w *workflowRuntime, tree string) {
	t.Helper()
	project, err := claim.ProjectToken(w.dispatchProject)
	if err != nil {
		t.Fatal(err)
	}
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if err := openTreeTx(ctx, tx, w.dispatchProject, tree); err != nil {
			return err
		}
		lifecycle, err := treelifecycle.ReserveCleanup(ctx, tx, project, tree, treelifecycle.AuthorityWorkflow)
		if err != nil {
			return err
		}
		return treelifecycle.ConfirmCleanup(ctx, tx, project, tree, lifecycle.Epoch)
	})
}

func seedReopenRetro(t *testing.T, w *workflowRuntime, issue record.Issue, worker claim.Token, at time.Time) {
	t.Helper()
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, at, false); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, issue.Key, issue.Generation, at); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, issue.Key, issue.Generation, issue.Tree, at, worker, 1)
	})
}

func TestAReopenedAncestorDecidesItsChildInEveryOrder(t *testing.T) {
	t.Parallel()
	cases := reopenedAncestorCases()
	t.Logf("ENUMERATED %d", len(cases))
	for _, tc := range cases {
		t.Run(tc.name(), func(t *testing.T) {
			t.Parallel()
			if tc.root == "noroot" && tc.row == "mem" {
				t.Skip("a member row is created under a recorded parent and tree, and the daemon keeps those issue rows after close")
			}
			var outcome reopenedAncestorOutcome
			cell := t.Name()
			decided := t.Run("decision", func(t *testing.T) { outcome = runReopenedAncestorCase(t, tc, cell) })
			if tc.order == "RF-E" {
				return
			}
			if tc.root == "R2a" && tc.row == "self" && (tc.order == "CF-E" || tc.order == "CF-L") {
				stopped := tc
				stopped.noticeFirst = true
				t.Run("descendant-stop-before-the-todo", func(t *testing.T) {
					runReopenedAncestorCase(t, stopped, "")
				})
			}
			if tc.root == "R2a" && tc.row == "self" && tc.order == "CF-E" {
				runDescendantStopProbes(t, tc)
			}
			if tc.middle == "self" && tc.row == "mem" && tc.order == "CF-E" {
				held := tc
				held.foldHeld = true
				t.Run("verified-fold-waits-for-middle", func(t *testing.T) {
					runReopenedAncestorCase(t, held, "")
				})
			}
			if tc.root == "liveroot" && tc.row == "mem" && tc.order == "CF-E" {
				former := tc
				former.row = "selfr"
				t.Run("former-root-joins-live-parent", func(t *testing.T) {
					runReopenedAncestorCase(t, former, "")
				})
			}
			if tc.root == "R5" && tc.row == "mem" && tc.order == "CF-E" {
				stale := tc
				stale.order, stale.staleTodo = "CF-L", true
				t.Run("undelivered-todo-after-the-new-run-finishes", func(t *testing.T) {
					runReopenedAncestorCase(t, stale, "")
				})
			}
			if tc.root == "R5" && tc.row == "self" {
				for _, hold := range []string{"linger", "clearable-stop", "later-stop"} {
					held := tc
					held.joinHold = hold
					t.Run("join-waits-for-"+hold, func(t *testing.T) {
						runReopenedAncestorCase(t, held, "")
					})
				}
			}
			twinCase := tc
			twinCase.order = "RF-E"
			if tc.root == "R2a" && tc.row == "self" {
				twinCase.noticeFirst = true
			}
			var twin reopenedAncestorOutcome
			twinDecided := t.Run("root-first", func(t *testing.T) { twin = runReopenedAncestorCase(t, twinCase, "") })
			switch {
			case !decided || !twinDecided:
				t.Log("COMPARISON UNKNOWN: decision or root-first run failed")
			case outcome != twin:
				t.Errorf("TWIN: child decision = %+v, root-first = %+v", outcome, twin)
			default:
				t.Log("COMPARISON PASS")
			}
			if tc.root == "R5" && tc.order == "CF-L" {
				delayed := tc
				delayed.overtaken = true
				t.Run("root-commits-during-child-read", func(t *testing.T) {
					got := runReopenedAncestorCase(t, delayed, "")
					if twinDecided && got != twin {
						t.Errorf("TWIN: overtaken listing = %+v, root-first = %+v", got, twin)
					}
				})
			}
		})
	}
}

// runDescendantStopProbes runs the R2a probes of plan D7 beside descendant-stop-before-the-todo (T1), each a subtest of
// the M2/self_labelled/R2a/CF-E/2L cell:
//   - delivered-twice (T4): after T1's END, the todo and the notice delivered again change nothing and replay nothing;
//   - rolls-back-with-its-todo (control 6): a failure after the workflow handler in the replayed notice rolls back the
//     todo's processed mark with the stop, and a second delivery then ends as T1;
//   - read-by-a-reload (scan route): a reload that reads the missed todo and notice holds the child at once;
//   - the-root-is-relabelled (control 2): the root's relabel, committed before the todo, still replays (R36);
//   - the-child-moves-away (1a, delivered) and a-committed-move-away (1b, not delivered; gap 7 notice-first): no
//     replay for a child that Dispatch shows under another parent;
//   - todo-then-a-committed-move-away (gap 7 todo-first): its END is logged beside 1b's, with no start asserted;
//   - from-a-grandparent (8) and from-a-moved-grandparent (9): a self leaf under a member middle (3L), where in 9 the
//     middle moved away from the root after the notice, a move Dispatch committed and did not deliver;
//   - a-park-and-a-todo-before-the-stale-todo (T5): the stale todo leaves the child's newer run as it was.
func runDescendantStopProbes(t *testing.T, tc reopenedAncestorCase) {
	t.Helper()
	probe := func(name, kind string, noticeFirst, grandparent bool) (reopenedAncestorOutcome, bool) {
		t.Helper()
		c := tc
		c.noticeFirst, c.probe = noticeFirst, kind
		if grandparent {
			c.group, c.middle, c.depth = "M3", "mem", "3L"
		}
		var got reopenedAncestorOutcome
		ran := t.Run(name, func(t *testing.T) { got = runReopenedAncestorCase(t, c, "") })
		return got, ran
	}
	probe("descendant-stop-before-the-todo-delivered-twice", probeStopTwice, true, false)
	probe("descendant-stop-before-the-todo-rolls-back-with-its-todo", probeStopRollback, true, false)
	probe("descendant-stop-and-todo-read-by-a-reload", probeStopReload, false, false)
	probe("descendant-stop-then-the-root-is-relabelled", probeStopRelabel, true, false)
	probe("descendant-stop-then-the-child-moves-away-before-the-todo", probeStopMovedApplied, true, false)
	noticeFirst, noticeFirstRan := probe("descendant-stop-then-a-committed-move-away-before-the-todo", probeStopMovedCommitted, true, false)
	todoFirst, todoFirstRan := probe("todo-then-a-committed-move-away-after-the-stop", probeStopMovedTodoFirst, false, false)
	if noticeFirstRan && todoFirstRan {
		t.Logf("GAP7 END: a child moved away after its stop ends todo-first %+v and notice-first %+v", todoFirst.Child, noticeFirst.Child)
	} else {
		t.Log("GAP7 UNKNOWN: an order of the moved-after-stop facts failed")
	}
	probe("descendant-stop-from-a-grandparent-before-the-todo", probeStopGrandparent, true, true)
	probe("descendant-stop-from-a-moved-grandparent-before-the-todo", probeStopGrandparentMoved, true, true)
	probe("descendant-stop-then-a-park-and-a-todo-before-the-stale-todo", probeStopStaleTodo, true, false)
}

func runReopenedAncestorCase(t *testing.T, tc reopenedAncestorCase, cell string) reopenedAncestorOutcome {
	t.Helper()
	const project = "CAPTURE"
	const oldRoot = "CAPTURE-869"
	const outsideRoot = "OTHER-869"
	const absentRoot = "CAPTURE-868"
	const independentRoot = "CAPTURE-867"
	const stoppedSibling = "CAPTURE-866"
	const sparedSibling = "CAPTURE-865"
	rootKey, childKey, parentKey := writeRoot, writeChild, writeRoot
	middleKey, rootParent := "", ""
	switch tc.root {
	case "noroot":
		rootKey, parentKey = absentRoot, absentRoot
	case "linkedroot":
		rootParent = oldRoot
	case "boundroot":
		rootParent = outsideRoot
	}
	if tc.middle != "" {
		middleKey, childKey, parentKey = writeChild, writeTodo, writeChild
	}
	ancestors := []string{parentKey}
	if parentKey != rootKey {
		ancestors = append(ancestors, rootKey)
	}
	if rootParent != "" {
		ancestors = append(ancestors, rootParent)
	}
	reopensRoot := tc.root == "R1" || tc.root == "R3a" || tc.root == "R3b" ||
		tc.root == "R4" || tc.root == "R5" || tc.root == "linkedroot"
	joinsTree := reopensRoot || tc.root == "liveroot"
	cold := tc.middle != "" && tc.order == "ONE"
	// A self child of the M2 cells and of the R2a probes is a former root: it ran as a root, and its tree finished.
	formerRootLeaf := tc.row == "self" && (tc.group == "M2" || tc.root == "R2a")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	person := map[string]any{"kind": "user", "id": "a-person"}
	mover := person
	if tc.row == "stopped" {
		mover = map[string]any{"kind": "session", "id": "ses_parent"}
	}
	seq := int64(3)
	if tc.row == "moved" || tc.row == "self" && !tc.labelled {
		seq++
	}
	todoPayload := reopenIssuePayload(childKey, "todo", parentKey, tc.labelled, seq)
	todoPayload["ancestors"] = ancestors
	todo := reopenEvent(1000+seq, childKey, seq, "issue.updated", mover, todoPayload)
	w, board, logs := newWriteBoard(t, "todo", seq, nil, nil)
	w.bootStore = openOutboxStore(t, w.pool)
	var advanceClock func(time.Time)
	if tc.joinHold == "linger" {
		var clock atomic.Pointer[time.Time]
		clock.Store(new(time.Now()))
		w.now = func() time.Time { return *clock.Load() }
		advanceClock = func(at time.Time) { clock.Store(&at) }
		w.engine = workflow.New(w.records, workflow.Config{Project: project, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), Clock: w.now}, w.log, workflowtest.Core)
	}
	checkProtectedSiblings := cold && tc.middle == "mem" && tc.row == "mem"
	var independentWorker claim.Token
	checkSparedSibling := tc.middle == "self" && tc.row == "mem" && (tc.order == "CF-E" || cold)
	var sparedWorker claim.Token
	var sparedBefore *record.Issue
	var sparedSlot bool
	capacity := 3
	liveFormer := tc.row == "moved" && tc.root == "R5"
	if liveFormer {
		capacity++
	}
	if cold {
		capacity = 1
	}
	if checkProtectedSiblings {
		capacity++
		independent := closedWriteChild()
		independent.Key, independent.Tree, independent.Title = independentRoot, independentRoot, independentRoot
		independent.Status, independent.DispatchStatus, independent.Phase, independent.HandedOver = "in_progress", "in_progress", phase.Implementing, true
		putOutboxIssue(t, w.pool, w.records, independent)
		sibling := closedWriteChild()
		sibling.Key, sibling.Tree, sibling.Title, sibling.DispatchStatus = stoppedSibling, rootKey, stoppedSibling, record.DoneStatus
		putOutboxIssue(t, w.pool, w.records, sibling)
		seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			if err := openTreeTx(ctx, tx, project, independentRoot); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: independentRoot, Index: 1, AdmittedAt: catchUpClock()}); err != nil {
				return err
			}
			if _, err := records.MarkStoppedBy(ctx, tx, []string{stoppedSibling}, stoppedSibling, "user:a-person"); err != nil {
				return err
			}
			_, err := records.HoldStopSeq(ctx, tx, stoppedSibling, stoppedSibling, 1)
			return err
		})
		projectToken, err := claim.ProjectToken(project)
		if err != nil {
			t.Fatalf("SETUP: %v", err)
		}
		independentWorker, err = claim.NewToken(projectToken, independentRoot, claim.RoleImplementer)
		if err != nil {
			t.Fatalf("SETUP: %v", err)
		}
		if _, err := w.bootStore.PutClaim(ctx, supervise.Claim{Token: independentWorker, Project: projectToken, Issue: independentRoot,
			Tree: independentRoot, Role: claim.RoleImplementer, Generation: independent.Generation, State: supervise.StateWorking}); err != nil {
			t.Fatalf("SETUP: seed the independent worker: %v", err)
		}
	}
	if checkSparedSibling {
		sibling := closedWriteChild()
		sibling.Key, sibling.Tree, sibling.Title, sibling.Parent = sparedSibling, sparedSibling, sparedSibling, nil
		sibling.HandedOver, sibling.DispatchStatus = true, record.DoneStatus
		sibling.LingerUntil = new(time.Now().Add(time.Hour))
		putOutboxIssue(t, w.pool, w.records, sibling)
		seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
			return openTreeTx(ctx, tx, project, sparedSibling)
		})
		projectToken, err := claim.ProjectToken(project)
		if err != nil {
			t.Fatalf("SETUP: %v", err)
		}
		sparedWorker, err = claim.NewToken(projectToken, sparedSibling, claim.RoleRetro)
		if err != nil {
			t.Fatalf("SETUP: %v", err)
		}
		if _, err := w.bootStore.PutClaim(ctx, supervise.Claim{Token: sparedWorker, Project: projectToken, Issue: sparedSibling,
			Tree: sparedSibling, Role: claim.RoleRetro, Generation: sibling.Generation, State: supervise.StateWorking}); err != nil {
			t.Fatalf("SETUP: seed the sibling's live retro: %v", err)
		}
		seedReopenRetro(t, w, sibling, sparedWorker, time.Now())
		sparedBefore = readIssue(t, w.pool, sparedSibling)
		sparedSlot = slices.Contains(slotHolders(t, w.pool), sparedSibling)
	}
	w.admission = admit.New(w.records, w.engine, capacity, project, w.log)
	closedRoot := *readIssue(t, w.pool, writeRoot)
	if tc.root != "liveroot" {
		closedRoot.Status, closedRoot.DispatchStatus, closedRoot.Phase = record.DoneStatus, record.DoneStatus, phase.Done
		closedRoot.LastDispatchSeq, closedRoot.LingerUntil = 2, new(time.Now().Add(time.Hour))
		if rootParent != "" {
			closedRoot.Parent = new(rootParent)
		}
		putOutboxIssue(t, w.pool, w.records, closedRoot)
	} else {
		closedRoot.Phase, closedRoot.OwnState = phase.Admitted, record.IssueAdmitted
		putOutboxIssue(t, w.pool, w.records, closedRoot)
	}
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutRankState(ctx, tx, project, record.RankState{
			Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: time.Now()},
		}); err != nil {
			return err
		}
		if tc.root == "liveroot" {
			return nil
		}
		if tc.root == "stoppedroot" {
			if _, err := records.MarkStoppedBy(ctx, tx, []string{rootKey}, rootKey, "user:a-person"); err != nil {
				return err
			}
			if _, err := records.HoldStopSeq(ctx, tx, rootKey, rootKey, 2); err != nil {
				return err
			}
		}
		return records.ReleaseSlot(ctx, tx, writeRoot)
	})
	if cold {
		busy := closedWriteChild()
		busy.Key, busy.Tree, busy.Title, busy.Parent = oldRoot, oldRoot, oldRoot, nil
		busy.Status, busy.DispatchStatus, busy.Phase, busy.HandedOver = "in_progress", "in_progress", phase.Implementing, true
		busy.LastDispatchSeq = 2
		putOutboxIssue(t, w.pool, w.records, busy)
		seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			if err := openTreeTx(ctx, tx, project, oldRoot); err != nil {
				return err
			}
			return records.PutSlot(ctx, tx, record.Slot{Issue: oldRoot, Index: 0, AdmittedAt: catchUpClock()})
		})
	}
	formerStandaloneMiddle := tc.middle == "self" && tc.row == "mem"
	if tc.middle != "" && tc.middle != "none" {
		middle := closedWriteChild()
		middle.Key, middle.Title, middle.Tree, middle.Parent = middleKey, middleKey, rootKey, new(rootKey)
		middle.Generation, middle.LastDispatchSeq, middle.DispatchStatus, middle.HandedOver = 1, 2, record.DoneStatus, true
		if tc.middle == "self" {
			middle.Tree = middleKey
			middle.LingerUntil = new(time.Now().Add(-time.Hour))
		}
		if formerStandaloneMiddle {
			middle.Parent = nil
		}
		putOutboxIssue(t, w.pool, w.records, middle)
		if formerStandaloneMiddle {
			seedFinishedReopenTree(t, w, middleKey)
		}
	}
	previousParent, previousLabel := parentKey, tc.labelled
	if tc.row != "none" {
		child := closedWriteChild()
		child.Key, child.Title, child.Tree, child.Parent = childKey, childKey, rootKey, new(parentKey)
		if tc.middle == "self" {
			child.Tree = middleKey
		}
		child.Generation, child.LastDispatchSeq, child.DispatchStatus, child.HandedOver = 1, 2, record.DoneStatus, tc.labelled
		if tc.foldHeld {
			child.ClosedOnChecksAt = new(time.Now().UTC())
		}
		switch tc.row {
		case "self", "selfr":
			child.Tree = childKey
			child.Generation, child.ReadmittedGeneration, child.ReadmittedSeq, child.HandedOver = 2, 2, 1, true
			previousLabel = true
			if formerRootLeaf {
				child.LingerUntil = new(time.Now().Add(-time.Hour))
			}
			if advanceClock != nil {
				child.LingerUntil = new(w.now().Add(time.Hour))
			}
		case "moved":
			old := closedRoot
			old.Key, old.Tree, old.Title = oldRoot, oldRoot, oldRoot
			old.RowVersion = 0
			previousParent = oldRoot
			if liveFormer {
				old.Status, old.DispatchStatus, old.Phase, old.LingerUntil = "in_progress", "in_progress", phase.Implementing, nil
			}
			putOutboxIssue(t, w.pool, w.records, old)
			child.Tree, child.Parent = oldRoot, new(oldRoot)
			if liveFormer {
				seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					if err := openTreeTx(ctx, tx, project, oldRoot); err != nil {
						return err
					}
					return records.PutSlot(ctx, tx, record.Slot{Issue: oldRoot, Index: 0, AdmittedAt: catchUpClock()})
				})
			}
		}
		putOutboxIssue(t, w.pool, w.records, child)
		if tc.row == "selfr" || formerRootLeaf {
			seedFinishedReopenTree(t, w, childKey)
		}
		switch tc.row {
		case "self":
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
				ran, err := w.engine.RanAsRoot(ctx, tx, child)
				if err == nil && (ran == "") != !formerRootLeaf {
					err = fmt.Errorf("SETUP: unexpected standalone run evidence for %s: %q", tc.group, ran)
				}
				return err
			})
		case "stopped":
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if _, err := records.MarkStoppedBy(ctx, tx, []string{childKey}, childKey, "user:a-person"); err != nil {
					return err
				}
				_, err := records.HoldStopSeq(ctx, tx, childKey, childKey, 2)
				return err
			})
			child = *readIssue(t, w.pool, childKey)
			_, fromEvent, err := intake.ReadTaskIssueLifecycle(ctx, func(context.Context, string, int64) (json.RawMessage, bool, error) {
				return todo, true, nil
			}, nativeLifecycleHint(childKey, seq))
			if err != nil || workflow.TodoMoveClearsStop(child, fromEvent) {
				t.Fatalf("SETUP: the session's todo may clear a person's stop: %v", err)
			}
		}
	}
	board.logs[childKey] = []json.RawMessage{todo}
	if tc.row == "moved" {
		move := reopenIssuePayload(childKey, record.DoneStatus, parentKey, tc.labelled, 3)
		move["changed"] = []string{"parent"}
		board.logs[childKey] = append([]json.RawMessage{reopenEvent(1003, childKey, 3, "issue.updated", person, move)}, board.logs[childKey]...)
	}
	if tc.row == "self" && !tc.labelled {
		edit := reopenIssuePayload(childKey, record.DoneStatus, parentKey, false, 3)
		edit["changed"], edit["legion_label_change"] = []string{"labels"}, "removed"
		board.logs[childKey] = append([]json.RawMessage{reopenEvent(1003, childKey, 3, "issue.updated", person, edit)}, board.logs[childKey]...)
	}
	closePayload := reopenIssuePayload(childKey, record.DoneStatus, previousParent, previousLabel, 2)
	closePayload["closed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	closeActor := person
	if tc.foldHeld {
		closePayload["closed_at"] = *readIssue(t, w.pool, childKey).ClosedOnChecksAt
		closePayload["close"] = map[string]string{"disposition": "verified", "request_id": "e622ca77-37ea-4bb7-87ce-22337301f970"}
		closeActor = map[string]any{"kind": "session", "id": dispatch.DaemonSession(childKey)}
	}
	earlier := []json.RawMessage{
		reopenEvent(1001, childKey, 1, "issue.created", person, reopenIssuePayload(childKey, "backlog", previousParent, previousLabel, 1)),
		reopenEvent(1002, childKey, 2, "issue.closed", closeActor, closePayload),
	}
	board.logs[childKey] = append(earlier, board.logs[childKey]...)
	addRuleMove := func(key, under, below, to string, actor map[string]any, firstID, firstSeq int64) {
		board.logs[key] = []json.RawMessage{
			reopenEvent(firstID, key, firstSeq, "child.status", actor, map[string]any{"child_key": below, "from": record.DoneStatus, "to": to}),
			reopenEvent(firstID+1, key, firstSeq+1, "issue.updated", parentStatusRuleActor,
				reopenIssuePayload(key, "in_progress", under, true, firstSeq+1)),
			reopenEvent(firstID+2, key, firstSeq+2, "comment.created", parentStatusRuleActor, map[string]any{"body": "The child reopened."}),
		}
	}
	board.issues = make(map[string]dispatch.Issue)
	show := func(key, status, under string, labelled bool, seq int64) {
		row := shownUnder(key, status, under, labelled)
		row.Project, row.LastSeq = claim.ProjectOfKey(key), seq
		if labelled {
			row.Labels = []string{dispatch.LegionLabel}
		}
		board.issues[key] = row
	}
	show(childKey, "todo", parentKey, tc.labelled, seq)
	if checkProtectedSiblings {
		show(independentRoot, "in_progress", rootKey, true, 1)
		show(stoppedSibling, record.DoneStatus, rootKey, false, 1)
	}
	if checkSparedSibling {
		show(sparedSibling, record.DoneStatus, rootKey, true, 1)
	}
	if liveFormer || cold {
		show(oldRoot, "in_progress", "", true, 2)
	} else if tc.row == "moved" {
		show(oldRoot, record.DoneStatus, "", true, 2)
	}
	show(rootKey, "in_progress", rootParent, true, 5)
	if middleKey == "" {
		addRuleMove(rootKey, rootParent, childKey, "todo", mover, 1013, 3)
	} else {
		middleFirstSeq, previousMiddleParent := int64(3), rootKey
		if formerStandaloneMiddle {
			middleFirstSeq, previousMiddleParent = 4, ""
		}
		show(middleKey, "in_progress", rootKey, true, middleFirstSeq+2)
		addRuleMove(middleKey, rootKey, childKey, "todo", mover, 1020+middleFirstSeq, middleFirstSeq)
		closedMiddle := reopenIssuePayload(middleKey, record.DoneStatus, previousMiddleParent, true, 2)
		closedMiddle["closed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		earlier := []json.RawMessage{
			reopenEvent(1021, middleKey, 1, "issue.created", person, reopenIssuePayload(middleKey, "backlog", previousMiddleParent, true, 1)),
			reopenEvent(1022, middleKey, 2, "issue.closed", person, closedMiddle),
		}
		if formerStandaloneMiddle {
			reparented := reopenIssuePayload(middleKey, record.DoneStatus, rootKey, true, 3)
			reparented["changed"], reparented["closed_at"] = []string{"parent"}, closedMiddle["closed_at"]
			earlier = append(earlier, reopenEvent(1023, middleKey, 3, "issue.updated", person, reparented))
		}
		board.logs[middleKey] = append(earlier, board.logs[middleKey]...)
		addRuleMove(rootKey, rootParent, middleKey, "in_progress", parentStatusRuleActor, 1013, 3)
	}
	var lateRow *dispatch.Issue
	var earlyStop, lateStop intake.IssueHint
	editPayload := func(under string, labelled bool) map[string]any {
		payload := reopenIssuePayload(rootKey, "in_progress", under, labelled, 6)
		if labelled {
			payload["changed"] = []string{"parent"}
		} else {
			payload["changed"], payload["legion_label_change"] = []string{"labels"}, "removed"
		}
		return payload
	}
	switch tc.root {
	case "R2a":
		show(rootKey, "in_progress", "", false, 6)
		board.logs[rootKey] = append(board.logs[rootKey], reopenEvent(1016, rootKey, 6, "issue.updated", person, editPayload("", false)))
		earlyStop = intake.IssueHint{Issue: childKey, Kind: intake.StopReachedEventType, Event: 1040 + seq, Revision: seq + 1}
		board.logs[childKey] = append(board.logs[childKey], reopenEvent(earlyStop.Event, childKey, earlyStop.Revision, earlyStop.Kind, person,
			map[string]any{"by": rootKey, "by_seq": 6, "cause": "label_removed"}))
		show(childKey, "todo", parentKey, tc.labelled, earlyStop.Revision)
		stoppedAt := record.Issue{StopSeq: earlyStop.Revision}
		if earlyStop.Revision <= seq || stoppedAt.TodoClearsHold(seq) {
			t.Fatalf("SETUP: stop at %d must hold the child against its todo at %d", earlyStop.Revision, seq)
		}
	case "R2b":
		show(rootKey, "in_progress", oldRoot, true, 6)
		show(oldRoot, "in_progress", "", false, 1)
		board.logs[rootKey] = append(board.logs[rootKey], reopenEvent(1016, rootKey, 6, "issue.updated", person, editPayload(oldRoot, true)))
	case "R3a", "R3b":
		under, labelled := "", tc.root == "R3b"
		if labelled {
			under = oldRoot
			show(oldRoot, "in_progress", "", false, 1)
		}
		previous := board.issues[rootKey]
		show(rootKey, "in_progress", under, labelled, 6)
		lateRow = new(board.issues[rootKey])
		board.issues[rootKey] = previous
		board.logs[rootKey] = append(board.logs[rootKey], reopenEvent(1016, rootKey, 6, "issue.updated", person, editPayload(under, labelled)))
		if !labelled {
			lateStop = intake.IssueHint{Issue: childKey, Kind: intake.StopReachedEventType, Event: 1040 + seq, Revision: seq + 1}
			board.logs[childKey] = append(board.logs[childKey], reopenEvent(lateStop.Event, childKey, lateStop.Revision, lateStop.Kind, person,
				map[string]any{"by": rootKey, "by_seq": 6, "cause": "label_removed"}))
		}
	case "linkedroot", "boundroot":
		show(rootParent, "done", "", true, 2)
		if tc.root == "linkedroot" {
			grand := closedRoot
			grand.Key, grand.Title, grand.Tree, grand.Parent, grand.RowVersion = oldRoot, oldRoot, oldRoot, nil, 0
			putOutboxIssue(t, w.pool, w.records, grand)
			show(oldRoot, "in_progress", "", true, 5)
			addRuleMove(oldRoot, "", rootKey, "in_progress", parentStatusRuleActor, 1033, 3)
			seedFinishedReopenTree(t, w, rootKey)
		}
	case "liveroot":
		show(rootKey, "in_progress", "", true, 1)
		delete(board.logs, rootKey)
	case "noroot":
		show(rootKey, "done", "", false, 2)
		delete(board.logs, rootKey)
	}
	board.listed = nil
	for _, key := range append([]string{childKey}, ancestors...) {
		if row := board.issues[key]; row.Project == project {
			board.listed = append(board.listed, summaryOf(row))
		}
	}
	if cold {
		board.listed = append(board.listed, summaryOf(board.issues[oldRoot]))
	}
	if checkProtectedSiblings {
		board.listed = append(board.listed, summaryOf(board.issues[independentRoot]), summaryOf(board.issues[stoppedSibling]))
	}
	if checkSparedSibling {
		board.listed = append(board.listed, summaryOf(board.issues[sparedSibling]))
	}
	if tc.descendantStop() != "held" {
		// The parent that the moved child, or in 3L its middle, goes to: a closed root of the same project.
		former := closedRoot
		former.Key, former.Tree, former.Title, former.RowVersion = oldRoot, oldRoot, oldRoot, 0
		putOutboxIssue(t, w.pool, w.records, former)
		show(oldRoot, record.DoneStatus, "", true, 2)
	}
	// commitEdit stores a later edit of key in Dispatch: the event in key's log, the row Dispatch shows and the listing's
	// summary. A probe commits it between deliveries, never while a delivery runs.
	commitEdit := func(id int64, key, status, under string, labelled bool, seq int64, changed ...string) intake.IssueHint {
		payload := reopenIssuePayload(key, status, under, labelled, seq)
		payload["changed"] = changed
		if slices.Contains(changed, "labels") {
			payload["legion_label_change"] = "removed"
			if labelled {
				payload["legion_label_change"] = "added"
			}
		}
		board.logs[key] = append(board.logs[key], reopenEvent(id, key, seq, "issue.updated", person, payload))
		show(key, status, under, labelled, seq)
		for i := range board.listed {
			if board.listed[i].Key == key {
				board.listed[i] = summaryOf(board.issues[key])
			}
		}
		return intake.IssueHint{Issue: key, Kind: "issue.updated", Event: id, Revision: seq}
	}
	ancestorRequested, releaseAncestor := make(chan string), make(chan struct{})
	wire := &reopenMatrixBoard{
		heldReopenListing: heldReopenListing{heldChildLog{board}, ancestorRequested, releaseAncestor},
		root:              rootKey, late: lateRow, captureLateEdit: strings.HasPrefix(tc.order, "CF-"),
	}
	if earlyStop.Event != 0 && tc.order == "CF-L" {
		older := board.issues[childKey]
		older.LastSeq = seq
		wire.staleChild = &older
	}
	if tc.root == "R4" {
		switch tc.order {
		case "CF-E":
			wire.fault = "history"
		case "CF-L":
			wire.fault = "row"
		}
	} else if tc.root == "linkedroot" && tc.order == "CF-E" {
		wire.fault = "binding"
	}
	w.dispatch = wire
	var todoStamp struct {
		CreatedAt time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(todo, &todoStamp); err != nil {
		t.Fatalf("SETUP: decode child's todo timestamp: %v", err)
	}
	proofRead, releaseChild := make(chan struct{}), make(chan struct{})
	snapshots := func(readCtx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if tc.overtaken && key == childKey && readCtx.Value(reopenMatrixChildRead{}) != nil && wire.ancestorObserved.Load() {
			select {
			case proofRead <- struct{}{}:
			case <-releaseChild:
			case <-readCtx.Done():
				return dispatch.WorkflowSnapshot{}, readCtx.Err()
			}
			select {
			case <-releaseChild:
			case <-readCtx.Done():
				return dispatch.WorkflowSnapshot{}, readCtx.Err()
			}
		}
		if wire.fails(key, "binding") {
			return dispatch.WorkflowSnapshot{}, errReopenMatrixRead
		}
		row, ok := board.issues[key]
		if !ok {
			return dispatch.WorkflowSnapshot{}, fmt.Errorf("Dispatch fixture has no workflow for %s", key)
		}
		if key == rootKey && wire.editCommitted.Load() {
			row = *lateRow
		}
		view := dispatch.WorkflowSnapshot{Issue: key, Project: row.Project, Status: row.Status, Open: row.Status != record.DoneStatus, Revision: row.LastSeq,
			Labeled: row.HandedOver, Admission: dispatch.WorkflowAdmission{Eligible: row.HandedOver}}
		if key != childKey {
			// A positional root plan makes admission use the local design gate. The child still has
			// a task binding and can take a slot if the daemon incorrectly queues it as its own root.
			view.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "spec"}}}
		}
		parentIsPlainLink := key == rootKey && (tc.root == "linkedroot" || tc.root == "R2b" || tc.root == "R3b")
		if row.Parent != nil && key != independentRoot && !parentIsPlainLink {
			view.Parent = &dispatch.WorkflowTaskReference{Issue: *row.Parent, TaskKey: "default/child"}
		}
		if key == childKey && (wire.fault != "" || tc.joinHold == "clearable-stop") {
			view.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: seq,
				Changed: &dispatch.WorkflowPeopleSource{EventID: 1000 + seq, Sequence: seq, At: todoStamp.CreatedAt,
					Actor: dispatch.Actor{Kind: "user", ID: "a-person"}}}}
		}
		return view, nil
	}
	w.admission.UseTaskAdmission(snapshots, w.wakeIssueReconcile)
	snapshot, err := snapshots(ctx, childKey)
	if err != nil {
		t.Fatalf("SETUP: %v", err)
	}
	q, err := newTaskIssueQueue(w, reopenMatrixWorkflows{read: snapshots}, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatalf("SETUP: create queue: %v", err)
	}
	w.admission.UseBoundReopenRetry(q.deferAdmissionReadUntil)
	w.handlers = admit.Handlers(w.records, project, w.engine, w.admission)
	q.life, q.lifecycleHandlers = t.Context(), w.handlers
	var replayFault atomic.Bool
	if tc.probe == probeStopRollback {
		fault := taskLifecycleFactWrite(func(_ context.Context, _ pgx.Tx, fact intake.Fact) error {
			if stop, ok := fact.(intake.StopReached); ok && stop.Issue == childKey && stop.By == rootKey && replayFault.CompareAndSwap(true, false) {
				return errReopenMatrixReplayFault
			}
			return nil
		})
		q.lifecycleHandlers = append(slices.Clone(w.handlers), fault)
	}
	w.taskIssues, w.life = q, t.Context()
	if tc.row == "moved" && lateRow != nil {
		move := intake.IssueHint{Issue: childKey, Kind: "issue.updated", ParentChanged: true, Event: 1003, Revision: 3}
		if err := q.applyTaskTreeEvidence(ctx, snapshot, move, wire.IssueEvent); err != nil {
			t.Fatalf("SETUP: deliver the child's earlier reparent: %v", err)
		}
		if moved := readIssue(t, w.pool, childKey); moved.Tree != oldRoot || intake.ParentKey(moved.Parent) != parentKey || moved.LastDispatchSeq != 3 {
			t.Fatalf("SETUP: the delivered reparent did not produce a current parent and former tree: %+v", moved)
		}
	}
	list := func(keys ...string) error {
		if left := w.reconcileIssues(ctx, issueReconcileOnGiveUp, keys); left.all || len(left.issues) != 0 {
			return fmt.Errorf("keyed listing %v deferred work: %+v", keys, left)
		}
		return nil
	}
	waitForChildReplay := func() {
		testwait.Eventually(t, "the listed child event to finish", func() bool {
			q.mu.Lock()
			defer q.mu.Unlock()
			return q.issues[childKey] == nil
		})
	}
	pass := func(id string) error {
		for attempt := range 8 {
			if _, err := w.applyOwedAdmissionPass(ctx, fmt.Sprintf("%s-%d", id, attempt), intake.OwedPass{Since: time.Now()}); err != nil {
				return err
			}
			owed, paid, _ := w.admission.OwedPasses()
			if owed <= paid {
				return nil
			}
		}
		return fmt.Errorf("admission pass %s still owed after eight attempts", id)
	}
	var ancestorDone chan issueReconcileOwed
	var held []string
	if tc.order == "CF-L" && !tc.overtaken {
		held = []string{rootKey}
		if middleKey != "" {
			held = append(held, middleKey)
		}
		ancestorDone = make(chan issueReconcileOwed, len(held))
		for _, key := range held {
			go func() {
				own := context.WithValue(ctx, ownReopenListing{}, key)
				ancestorDone <- w.reconcileIssues(own, issueReconcileOnGiveUp, []string{key})
			}()
		}
		for range held {
			select {
			case <-ancestorRequested:
			case <-ctx.Done():
				t.Fatal("SETUP: an ancestor's own listing did not reach its held read")
			}
		}
	}
	childHint := nativeLifecycleHint(childKey, seq)
	// The notice is spent before anything else reads the child, in every order: in a root-first order that is before
	// the root's listing, whose stop wakes the child's worker.
	if tc.noticeFirst {
		if err := q.applyStopReached(ctx, earlyStop, wire.IssueEvent); err != nil {
			t.Fatalf("deliver the descendant's stop before its earlier todo: %v\n%s", err, logs.String())
		}
		id := intake.DispatchEventID(earlyStop.Event)
		applied, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
		if err != nil || !applied[id] {
			t.Fatalf("SETUP: the descendant's stop %s must already be marked applied: %v, %v\n%s", id, applied, err, logs.String())
		}
		if child := readIssue(t, w.pool, childKey); child == nil || child.StoppedBy != "" || child.StopSeq != 0 || !child.Behind(seq) {
			t.Fatalf("SETUP: the notice %s must be marked before the todo and without a hold: %+v\n%s", id, child, logs.String())
		}
		t.Logf("SETUP: descendant stop %s is marked applied before the todo without a hold", id)
	}
	if strings.HasPrefix(tc.order, "RF-") {
		if err := list(rootKey); err != nil {
			t.Fatalf("SETUP: root-first read: %v\n%s", err, logs.String())
		}
		if middleKey != "" {
			if err := list(middleKey); err != nil {
				t.Fatalf("SETUP: middle listing after root: %v\n%s", err, logs.String())
			}
		}
		if err := pass("matrix-root-first"); err != nil {
			t.Fatalf("END: root-first admission pass: %v\n%s", err, logs.String())
		}
		if tc.noticeFirst {
			// The root's stop wakes the child's worker from the root's own worker, which list and pass do not wait for;
			// that worker must take the child's todo and replay its spent stop before the todo is delivered.
			testwait.Eventually(t, "the root's issue worker to finish", func() bool {
				q.mu.Lock()
				defer q.mu.Unlock()
				return q.issues[rootKey] == nil
			})
			waitForChildReplay()
			todoID := intake.DispatchEventID(childHint.Event)
			spent, err := intake.Applied(ctx, w.pool, "dispatch", []string{todoID})
			if err != nil {
				t.Fatalf("SETUP: read the processed mark of %s: %v", todoID, err)
			}
			child, replays := readIssue(t, w.pool, childKey), strings.Count(logs.String(), reopenMatrixReplayLine)
			if !spent[todoID] || child == nil || child.StoppedBy != rootKey || child.StopSeq != earlyStop.Revision ||
				child.LastDispatchSeq != seq-1 || replays != 1 {
				t.Errorf("WINDOW: the root-first listing did not take the child's todo and replay its spent stop: todo applied=%t, replay lines=%d, child=%+v\n%s",
					spent[todoID], replays, child, logs.String())
			}
		}
	}
	if tc.order == "MF" {
		if err := list(middleKey); err != nil {
			t.Fatalf("SETUP: middle-first listing: %v\n%s", err, logs.String())
		}
	}
	holders := slotHolders(t, w.pool)
	free := capacity - len(holders)
	if cold && free != 0 || !cold && free < 2 {
		t.Fatalf("SETUP: unexpected free slots %d before the deciding transaction (cold=%t, holders=%v)", free, cold, holders)
	}
	deliverTodo := func() error {
		_, err := q.applyLifecycle(ctx, snapshot, childHint, wire.IssueEvent)
		return err
	}
	checkTodoApplied := func() error {
		id := intake.DispatchEventID(childHint.Event)
		spent, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
		if err == nil && !spent[id] {
			return fmt.Errorf("child event %s did not apply", id)
		}
		return err
	}
	if tc.foldHeld || tc.joinHold != "" {
		heldKey := childKey
		if tc.foldHeld {
			heldKey = middleKey
			local := readIssue(t, w.pool, childKey)
			fold, err := intake.ReadTaskChildFold(ctx, wire.EventsPage, snapshot, *local)
			if err != nil || fold == nil || fold.Reopen.Hint.Event != childHint.Event {
				t.Fatalf("SETUP: the child's history must reach the verified fold at event %d: %+v, %v", childHint.Event, fold, err)
			}
		}
		if tc.joinHold == "clearable-stop" || tc.joinHold == "later-stop" {
			stopSeq := seq - 1
			if tc.joinHold == "later-stop" {
				stopSeq = seq + 1
			}
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if _, err := records.MarkStoppedBy(ctx, tx, []string{childKey}, childKey, "user:a-person"); err != nil {
					return err
				}
				_, err := records.HoldStopSeq(ctx, tx, childKey, childKey, stopSeq)
				return err
			})
			local := readIssue(t, w.pool, childKey)
			_, fromEvent, err := intake.ReadTaskIssueLifecycle(ctx, wire.IssueEvent, childHint)
			if err != nil || !workflow.TodoMoveClearsStop(*local, fromEvent) || local.TodoClearsHold(seq) != (tc.joinHold == "clearable-stop") {
				t.Fatalf("SETUP: wrong release authority for %s at todo %d: %+v, %v", tc.joinHold, seq, local, err)
			}
		}
		local := readIssue(t, w.pool, childKey)
		beforeHeld := readIssue(t, w.pool, heldKey)
		projectToken, err := claim.ProjectToken(project)
		if err != nil {
			t.Fatalf("SETUP: %v", err)
		}
		token, err := claim.NewToken(projectToken, heldKey, claim.RoleRetro)
		if err != nil {
			t.Fatalf("SETUP: %v", err)
		}
		work := supervise.Claim{Token: token, Project: projectToken, Issue: heldKey, Tree: heldKey,
			Role: claim.RoleRetro, Generation: beforeHeld.Generation, State: supervise.StateWorking}
		if _, err := w.bootStore.PutClaim(ctx, work); err != nil {
			t.Fatalf("SETUP: seed live work in the former tree: %v", err)
		}
		if advanceClock != nil {
			seedReopenRetro(t, w, *beforeHeld, token, w.now())
		}
		applied := func() int64 {
			got, err := store.ReadOnly(ctx, w.pool, "read the folded child's applied sequence", func(ctx context.Context, tx pgx.Tx) (int64, error) {
				return w.records.DispatchIssueApplied(ctx, tx, childKey)
			})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		before := applied()
		apply := deliverTodo
		if tc.order == "CF-L" {
			apply = func() error { return list(childKey) }
		}
		if err := apply(); err != nil {
			t.Fatalf("END: the child's decision could not commit its deferral: %v\n%s", err, logs.String())
		}
		if tc.order == "CF-L" && tc.joinHold == "clearable-stop" {
			waitForChildReplay()
		}
		if err := pass("matrix-join-deferred"); err != nil {
			t.Fatalf("END: %v", err)
		}
		gotRoot, gotHeld, gotChild := readIssue(t, w.pool, rootKey), readIssue(t, w.pool, heldKey), readIssue(t, w.pool, childKey)
		if gotRoot.Generation != 2 || gotRoot.ReadmittedSeq != 4 || gotHeld.Tree != beforeHeld.Tree ||
			gotChild.Tree != local.Tree || gotChild.Generation != local.Generation || gotChild.LastDispatchSeq != local.LastDispatchSeq ||
			gotChild.Status != local.Status || gotChild.StoppedBy != local.StoppedBy || gotChild.StopSeq != local.StopSeq || applied() != before {
			t.Errorf("END: deferral must commit the root while leaving the old tree and deciding child alone: root=%+v held=%+v child=%+v", gotRoot, gotHeld, gotChild)
		}
		spent, err := intake.Applied(ctx, w.pool, "dispatch", []string{intake.DispatchEventID(childHint.Event)})
		q.mu.Lock()
		deadline, owed := q.retryAdmissions[childKey]
		q.mu.Unlock()
		canRetry := tc.joinHold != "later-stop"
		if err != nil || spent[intake.DispatchEventID(childHint.Event)] || owed != canRetry {
			t.Errorf("END: deferred todo must be unprocessed: applied=%v err=%v owed=%t, want retry=%t", spent, err, owed, canRetry)
		}
		if tc.foldHeld {
			return reopenedAncestorOutcome{}
		}
		worker, found, err := w.bootStore.ReadClaim(ctx, token)
		if err != nil || !found || worker.Tree != heldKey || worker.State != work.State {
			t.Fatalf("END: deferral changed the live retro: found=%t state=%s tree=%s error=%v", found, worker.State, worker.Tree, err)
		}
		work.State = supervise.StateQueued
		if _, err := w.bootStore.PutClaim(ctx, work); err != nil {
			t.Fatalf("SETUP: record the retro's exit: %v", err)
		}
		if advanceClock != nil {
			if local.LingerUntil == nil || !deadline.Equal(*local.LingerUntil) {
				t.Fatalf("END: the retry deadline %v does not match the old tree's linger %v", deadline, local.LingerUntil)
			}
			q.retry(ctx)
			q.mu.Lock()
			pending, stillWaiting := q.retryAdmissions[childKey]
			q.mu.Unlock()
			w.issueReconcileMu.Lock()
			readQueued := w.issueReconcileOwed.issues[childKey]
			w.issueReconcileMu.Unlock()
			if !stillWaiting || !pending.Equal(deadline) || readQueued {
				t.Fatal("WINDOW: admission retried before the former tree's linger expired")
			}
			advanceClock(deadline.Add(time.Second))
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				_, ended, err := records.EndRetroAfterClose(ctx, tx, childKey, local.Generation, w.now(), record.RetroOutcomeStopped, record.RetroEndAgentGone)
				if err == nil && !ended {
					return errors.New("the former tree's retro was not open at expiry")
				}
				return err
			})
			expiry := intake.LingerExpired{Issue: childKey, Generation: local.Generation}
			if _, err := intake.ApplyFact(ctx, w.pool, "matrix", "old-tree-linger-ended", expiry, w.handlers...); err != nil {
				t.Fatalf("END: expire the former tree's linger: %v", err)
			}
		}
		if canRetry {
			q.retry(ctx)
			w.reconcileOwed(ctx)
			waitForChildReplay()
			if err := pass("matrix-join-after-release"); err != nil {
				t.Fatalf("END: settle the fresh read after the old work ended: %v", err)
			}
		} else if err := apply(); err != nil {
			t.Fatalf("END: the later stop should leave the old row unchanged: %v", err)
		}
		gotChild = readIssue(t, w.pool, childKey)
		if canRetry {
			if gotChild.Tree != rootKey || gotChild.StoppedBy != "" || gotChild.Generation <= local.Generation {
				t.Errorf("END: after the old work ended, the child did not join the reopened tree: %+v\n%s", gotChild, logs.String())
			}
		} else if gotChild.Tree != heldKey || gotChild.StoppedBy != local.StoppedBy || gotChild.StopSeq != local.StopSeq || q.owesRetry() {
			t.Errorf("END: releasing the claim incorrectly cleared the later stop or owed a retry: %+v", gotChild)
		}
		return reopenedAncestorOutcome{}
	}
	decide := func() error {
		switch tc.order {
		case "RF-E", "CF-E", "MF":
			if err := deliverTodo(); err != nil {
				return fmt.Errorf("apply child event: %w", err)
			}
			return checkTodoApplied()
		case "RF-L", "CF-L":
			if !tc.overtaken {
				return list(childKey)
			}
			readCtx := context.WithValue(ctx, reopenMatrixChildRead{}, childKey)
			done := make(chan issueReconcileOwed, 1)
			go func() {
				done <- w.reconcileIssues(readCtx, issueReconcileOnGiveUp, []string{childKey})
			}()
			select {
			case <-proofRead:
			case left := <-done:
				return fmt.Errorf("child listing ended before taking the ancestor proof: %+v", left)
			case <-ctx.Done():
				return fmt.Errorf("child listing did not reach the hold after its ancestor read: %w", ctx.Err())
			}
			if err := list(rootKey); err != nil {
				return err
			}
			if err := pass("matrix-root-overtook-listing"); err != nil {
				return err
			}
			close(releaseChild)
			select {
			case left := <-done:
				if left.all || len(left.issues) != 0 {
					return fmt.Errorf("overtaken child listing left work: %+v", left)
				}
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		case "ONE":
			if cold {
				if err := w.reconcileTaskAdmissionAtBoot(ctx); err != nil {
					return err
				}
				return w.catchUpAwaiting(ctx)
			}
			return list(childKey, rootKey)
		}
		return fmt.Errorf("unknown order %q", tc.order)
	}
	read := func() reopenedAncestorOutcome {
		t.Helper()
		holders := slotHolders(t, w.pool)
		readRow := func(key string) reopenedAncestorIssue {
			if key == "" {
				return reopenedAncestorIssue{}
			}
			row := readIssue(t, w.pool, key)
			if row == nil {
				return reopenedAncestorIssue{}
			}
			return reopenedAncestorIssue{Exists: true, HandedOver: row.HandedOver, Slotted: slices.Contains(holders, key),
				Tree: row.Tree, Parent: intake.ParentKey(row.Parent), Status: row.Status, DispatchStatus: row.DispatchStatus,
				StoppedBy: row.StoppedBy, Phase: row.Phase, OwnState: row.OwnState, Generation: row.Generation, LastSeq: row.LastDispatchSeq,
				ReopenSeq: row.ReadmittedSeq, StopSeq: row.StopSeq}
		}
		outcome := reopenedAncestorOutcome{Root: readRow(rootKey), Middle: readRow(middleKey), Child: readRow(childKey)}
		if liveFormer || tc.root == "linkedroot" {
			outcome.Other = readRow(oldRoot)
		}
		return outcome
	}
	startedOutside := func(issue reopenedAncestorIssue) bool {
		return (joinsTree || earlyStop.Event != 0) && issue.Tree == childKey && (issue.Slotted ||
			issue.Status != record.DoneStatus && (tc.row != "self" || issue.Phase != phase.Done))
	}
	eventApplied := func(event int64) bool {
		t.Helper()
		id := intake.DispatchEventID(event)
		spent, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
		if err != nil {
			t.Fatalf("SETUP: read the processed mark of %s: %v", id, err)
		}
		return spent[id]
	}
	childStopsSeen := func() map[string]record.StopSeen {
		t.Helper()
		seen, err := store.ReadOnly(ctx, w.pool, "read the stops seen of "+childKey, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
			return record.NewStore().StopsSeen(ctx, tx, childKey)
		})
		if err != nil {
			t.Fatalf("SETUP: %v", err)
		}
		return seen
	}
	sameReceipts := func(a, b map[string]record.StopSeen) bool {
		if len(a) != len(b) {
			return false
		}
		for by, seen := range a {
			if other, ok := b[by]; !ok || other.BySeq != seen.BySeq || !other.At.Equal(seen.At) {
				return false
			}
		}
		return true
	}
	switch tc.probe {
	case probeStopRollback:
		receipts := childStopsSeen()
		replayFault.Store(true)
		err := deliverTodo()
		if replayFault.Load() {
			t.Fatalf("SETUP: the todo did not reach the replayed notice, so the failure was not injected: %v\n%s", err, logs.String())
		}
		if !errors.Is(err, errReopenMatrixReplayFault) {
			t.Errorf("END: the todo's delivery returned %v after its replayed notice failed", err)
		}
		if child := readIssue(t, w.pool, childKey); eventApplied(childHint.Event) || !eventApplied(earlyStop.Event) || child == nil ||
			child.StoppedBy != "" || child.StopSeq != 0 || !sameReceipts(childStopsSeen(), receipts) {
			t.Errorf("END: the failed replay did not roll back with its todo: todo applied=%t, notice applied=%t, receipts %+v then %+v, child=%+v\n%s",
				eventApplied(childHint.Event), eventApplied(earlyStop.Event), receipts, childStopsSeen(), child, logs.String())
		}
	case probeStopReload:
		if err := q.reconcile(ctx, intake.IssueHint{Issue: childKey, Reload: true}); err != nil {
			t.Fatalf("SETUP: the child's reload after it missed its todo and its stop notice: %v\n%s", err, logs.String())
		}
		if child := readIssue(t, w.pool, childKey); !eventApplied(childHint.Event) || !eventApplied(earlyStop.Event) || child == nil ||
			child.StoppedBy != rootKey || child.StopSeq != earlyStop.Revision {
			t.Errorf("END: the reload did not take the earlier todo before the stop notice: todo applied=%t, notice applied=%t, child=%+v\n%s",
				eventApplied(childHint.Event), eventApplied(earlyStop.Event), child, logs.String())
		}
	case probeStopRelabel:
		commitEdit(1017, rootKey, "in_progress", rootParent, true, 7, "labels")
	case probeStopMovedApplied, probeStopMovedCommitted:
		move := commitEdit(1040+seq+2, childKey, "todo", oldRoot, tc.labelled, earlyStop.Revision+1, "parent")
		fresh, err := snapshots(ctx, childKey)
		if err != nil || fresh.Parent == nil || fresh.Parent.Issue != oldRoot || fresh.Revision != move.Revision {
			t.Fatalf("SETUP: Dispatch must show the child under %s at %d: %+v, %v", oldRoot, move.Revision, fresh, err)
		}
		snapshot = fresh
		if tc.probe == probeStopMovedApplied {
			move.ParentChanged = true
			if err := q.applyTaskTreeEvidence(ctx, snapshot, move, wire.IssueEvent); err != nil {
				t.Fatalf("SETUP: deliver the child's move away before its todo: %v\n%s", err, logs.String())
			}
			if moved := readIssue(t, w.pool, childKey); moved == nil || intake.ParentKey(moved.Parent) != oldRoot || !eventApplied(move.Event) {
				t.Fatalf("SETUP: the delivered move did not place the child under %s: %+v", oldRoot, moved)
			}
		}
	case probeStopGrandparentMoved:
		commitEdit(1026, middleKey, "in_progress", oldRoot, true, 6, "parent")
	case probeStopStaleTodo:
		deliver := func(what string, hint intake.IssueHint) {
			t.Helper()
			view, err := snapshots(ctx, childKey)
			if err != nil {
				t.Fatalf("SETUP: read the child before %s: %v", what, err)
			}
			snapshot, hint.Lifecycle = view, true
			if _, err := q.applyLifecycle(ctx, view, hint, wire.IssueEvent); err != nil {
				t.Fatalf("SETUP: deliver %s: %v\n%s", what, err, logs.String())
			}
			if !eventApplied(hint.Event) {
				t.Fatalf("SETUP: %s did not apply\n%s", what, logs.String())
			}
		}
		deliver("the park after the stop notice", commitEdit(1040+seq+2, childKey, "backlog", parentKey, tc.labelled, earlyStop.Revision+1, "status"))
		deliver("the person's todo after the park", commitEdit(1040+seq+3, childKey, "todo", parentKey, tc.labelled, earlyStop.Revision+2, "status"))
		if err := pass("matrix-newer-run"); err != nil {
			t.Fatalf("SETUP: settle admission after the newer todo: %v\n%s", err, logs.String())
		}
		newer, receipts := read(), childStopsSeen()
		if c := newer.Child; !c.Exists || c.StoppedBy != "" || c.ReopenSeq <= earlyStop.Revision {
			t.Fatalf("SETUP: the park at %d and the todo at %d must readmit the child after its stop notice at %d: %+v\n%s",
				earlyStop.Revision+1, earlyStop.Revision+2, earlyStop.Revision, newer, logs.String())
		}
		if err := deliverTodo(); err != nil {
			t.Fatalf("END: taking the stale todo after the newer todo: %v\n%s", err, logs.String())
		}
		if err := checkTodoApplied(); err != nil {
			t.Errorf("END: the stale todo never settled: %v", err)
		}
		if err := pass("matrix-stale-todo-after-newer-run"); err != nil {
			t.Fatalf("END: %v", err)
		}
		if after, seen := read(), childStopsSeen(); after != newer || !sameReceipts(seen, receipts) {
			t.Errorf("END: the stale todo disturbed the child's newer run: before=%+v after=%+v, receipts %+v then %+v\n%s",
				newer, after, receipts, seen, logs.String())
		}
		return newer
	}
	faultDeferred := false
	if wire.fault != "" {
		before := read()
		first := decide()
		if tc.order == "CF-E" && errors.Is(first, errReopenMatrixRead) {
			q.retryAfter(ctx, childHint)(first)
		}
		retryQueued := q.owesRetry()
		if wire.failedReads.Load() == 0 || !retryQueued {
			t.Errorf("WINDOW: the %s read fault did not defer the child's decision (faulted reads=%d, retry=%t, error=%v)\n%s",
				wire.fault, wire.failedReads.Load(), retryQueued, first, logs.String())
		}
		if after := read(); after != before {
			t.Errorf("WINDOW: the failed ancestor read changed admission: before=%+v after=%+v", before, after)
		}
		wire.recovered.Store(true)
		if retryQueued {
			faultDeferred = true
			q.retry(ctx)
			w.reconcileOwed(ctx)
			testwait.Eventually(t, "the retry's issue worker to finish", func() bool {
				q.mu.Lock()
				defer q.mu.Unlock()
				return q.issues[childKey] == nil
			})
			q.retry(ctx)
			w.reconcileOwed(ctx)
		}
	}
	decision := make(chan error, 1)
	go func() {
		if !faultDeferred || tc.order == "CF-E" {
			if err := decide(); err != nil {
				decision <- err
				return
			}
		}
		decision <- pass("matrix-child")
	}()
	ticks := time.NewTicker(100 * time.Millisecond)
	defer ticks.Stop()
	polls := 0
	var window reopenedAncestorIssue
deciding:
	for {
		select {
		case err := <-decision:
			if err != nil {
				t.Fatalf("SETUP: child decision did not settle: %v\n%s", err, logs.String())
			}
			break deciding
		case <-ticks.C:
			polls++
			if sampled := read().Child; startedOutside(sampled) {
				window = sampled
			}
		case <-ctx.Done():
			t.Fatalf("END: child decision did not finish\n%s", logs.String())
		}
	}
	q.mu.Lock()
	_, admissionOwed := q.retryAdmissions[childKey]
	deferred := admissionOwed || q.retryReads[childKey] > 0
	deferred = deferred || slices.ContainsFunc(q.retryReplays, func(replay listedReplay) bool {
		return replay.listed.Issue == childKey
	})
	q.mu.Unlock()
	if deferred {
		t.Fatalf("SETUP: the child's decision was deferred\n%s", logs.String())
	}
	checkpoint := read()
	if startedOutside(checkpoint.Child) {
		window = checkpoint.Child
	}
	if earlyStop.Event != 0 {
		if strings.HasPrefix(tc.order, "CF-") && (checkpoint.Root.LastSeq != 2 || checkpoint.Root.StoppedBy != "") {
			t.Errorf("WINDOW: the root's own edit overtook the child: %+v", checkpoint.Root)
		}
		switch c := checkpoint.Child; tc.descendantStop() {
		case "held", "replayed":
			if c.Exists && (c.StoppedBy != rootKey || c.StopSeq != earlyStop.Revision) {
				t.Errorf("END: the child had not taken its own stop notice at the decision: %+v\n%s", c, logs.String())
			}
		case "free":
			if c.StoppedBy == rootKey {
				t.Errorf("END: the child took the label stop of %s, no longer in its chain in Dispatch, at the decision: %+v\n%s", rootKey, c, logs.String())
			}
		}
	}
	switch tc.probe {
	case probeStopReload:
		if err := q.applyStopReached(ctx, earlyStop, wire.IssueEvent); err != nil {
			t.Fatalf("END: deliver the late stop notice after the reload and the late todo: %v\n%s", err, logs.String())
		}
	case probeStopMovedTodoFirst:
		commitEdit(1040+seq+2, childKey, "todo", oldRoot, tc.labelled, earlyStop.Revision+1, "parent")
	}
	outcome := checkpoint
	var afterCapacityRelease []string
	if cell != "" {
		t.Cleanup(func() {
			data, err := json.Marshal(map[string]any{"cell": cell, "order": tc.order, "checkpoint": checkpoint, "end": outcome,
				"row": tc.row, "labelled": tc.labelled, "root_scenario": tc.root, "free_slots": free, "window_polls": polls,
				"fault_reads": wire.failedReads.Load(), "fault_deferred": faultDeferred, "late_edit_committed": wire.editCommitted.Load(),
				"after_capacity_release": afterCapacityRelease})
			if err != nil {
				t.Errorf("SETUP: encode receipt: %v", err)
				return
			}
			t.Logf("RECEIPT %s", data)
		})
	}
	if startedOutside(window) {
		t.Errorf("WINDOW: child entered a separate tree: %+v\n%s", window, logs.String())
	}
	if r := checkpoint.Root; reopensRoot {
		if r.Tree != rootKey || r.Generation != 2 || r.ReopenSeq != 4 || r.Status != "in_progress" || cold && r.Slotted {
			t.Errorf("END: want a root readmitted once at rule sequence 4 at the child's decision, got %+v\n%s", r, logs.String())
		}
	} else if tc.root == "noroot" {
		if r.Exists {
			t.Errorf("END: no row is expected for the closed unrecorded root, got %+v", r)
		}
	} else if r.Generation != 1 || r.ReopenSeq != 0 {
		t.Errorf("END: root has no eligible rule reopen, got %+v\n%s", r, logs.String())
	}
	if tc.root == "boundroot" {
		if r := checkpoint.Root; r.Slotted || r.Phase != phase.Done || r.Tree != rootKey || r.Parent != rootParent {
			t.Errorf("END: the child decision changed the completed tree bound to the other project: %+v", r)
		}
	}
	if lateRow != nil && strings.HasPrefix(tc.order, "CF-") && !wire.editCommitted.Load() {
		t.Errorf("WINDOW: the child decided without taking the root observation that precedes the edit\n%s", logs.String())
	}
	if ancestorDone != nil {
		select {
		case <-ancestorDone:
			t.Fatal("SETUP: the root's own listing returned before its held read was released")
		default:
		}
		close(releaseAncestor)
		for range held {
			select {
			case left := <-ancestorDone:
				if left.all || len(left.issues) != 0 {
					t.Fatalf("END: releasing an ancestor left work to read: %+v\n%s", left, logs.String())
				}
			case <-ctx.Done():
				t.Fatal("END: an ancestor's own listing did not finish after release")
			}
		}
		if err := pass("matrix-released"); err != nil {
			t.Fatalf("END: admission pass after releasing the root: %v\n%s", err, logs.String())
		}
		outcome = read()
	}
	if tc.order == "MF" {
		if err := list(rootKey); err != nil {
			t.Fatalf("END: root's own listing after the middle and child: %v", err)
		}
		if err := pass("matrix-middle-first"); err != nil {
			t.Fatalf("END: middle-first admission pass: %v", err)
		}
		outcome = read()
	}
	if earlyStop.Event != 0 || tc.order == "CF-E" && tc.root == "R2b" {
		if err := list(rootKey); err != nil {
			t.Fatalf("END: read the root after the child's decision: %v\n%s", err, logs.String())
		}
		if err := pass("matrix-early-edit"); err != nil {
			t.Fatalf("END: admission pass after the early root edit: %v\n%s", err, logs.String())
		}
		outcome = read()
	}
	if tc.root == "boundroot" && tc.order == "CF-E" {
		if err := list(rootKey); err != nil {
			t.Fatalf("END: read the cross-project bound root after the child's decision: %v\n%s", err, logs.String())
		}
		if err := pass("matrix-bound-root-after-child"); err != nil {
			t.Fatalf("END: admission pass after reading the cross-project bound root: %v", err)
		}
		outcome = read()
	}
	if lateRow != nil {
		wire.editCommitted.Store(true)
		view, err := snapshots(ctx, rootKey)
		if err != nil {
			t.Fatalf("SETUP: read the edited root: %v", err)
		}
		hint := intake.IssueHint{Issue: rootKey, Kind: "issue.updated", Event: 1016, Revision: 6, Lifecycle: !lateRow.HandedOver,
			ParentChanged: lateRow.Parent != nil}
		if hint.Lifecycle {
			_, err = q.applyLifecycle(ctx, view, hint, wire.IssueEvent)
		} else {
			err = q.applyTaskTreeEvidence(ctx, view, hint, wire.IssueEvent)
		}
		if err != nil {
			t.Fatalf("END: apply the edit after the child's decision: %v\n%s", err, logs.String())
		}
		if lateStop.Event != 0 {
			if err := q.applyStopReached(ctx, lateStop, wire.IssueEvent); err != nil {
				t.Fatalf("END: deliver the descendant stop committed with the label edit: %v\n%s", err, logs.String())
			}
			id := intake.DispatchEventID(lateStop.Event)
			if spent, err := intake.Applied(ctx, w.pool, "dispatch", []string{id}); err != nil || !spent[id] {
				t.Fatalf("END: descendant stop %s did not settle: %v\n%s", id, err, logs.String())
			}
		}
		if err := pass("matrix-late-edit"); err != nil {
			t.Fatalf("END: admission pass after the late root edit: %v", err)
		}
		outcome = read()
		if tc.root == "R3a" && (outcome.Root.HandedOver || outcome.Root.StoppedBy != rootKey || outcome.Child.StoppedBy != rootKey) {
			t.Errorf("END: late label removal did not stop the readmitted tree: %+v\n%s", outcome, logs.String())
		}
		if tc.root == "R3b" && (outcome.Root.Tree != rootKey || outcome.Child.Tree != rootKey || outcome.Root.StoppedBy != "") {
			t.Errorf("END: late reparenting disturbed the readmitted tree: %+v\n%s", outcome, logs.String())
		}
	}
	if tc.staleTodo {
		id := intake.DispatchEventID(childHint.Event)
		spent, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
		if err != nil || spent[id] || outcome.Child.Generation != 2 || outcome.Child.Tree != rootKey {
			t.Fatalf("SETUP: the listed todo must enter the reopened tree before its original event is delivered: %+v, spent=%v, %v",
				outcome, spent, err)
		}
		for _, key := range []string{childKey, rootKey} {
			last := board.issues[key]
			rev := last.LastSeq + 1
			parent := intake.ParentKey(last.Parent)
			close := reopenIssuePayload(key, record.DoneStatus, parent, last.HandedOver, rev)
			close["closed_at"] = time.Now().UTC()
			close["close"] = map[string]string{"disposition": "verified", "request_id": "e622ca77-37ea-4bb7-87ce-22337301f970"}
			event := int64(5000) + rev
			raw := reopenEvent(event, key, rev, "issue.closed", map[string]any{"kind": "session", "id": dispatch.DaemonSession(key)}, close)
			board.logs[key] = append(board.logs[key], raw)
			show(key, record.DoneStatus, parent, last.HandedOver, rev)
			view, err := snapshots(ctx, key)
			if err != nil {
				t.Fatalf("SETUP: read the new close of %s: %v", key, err)
			}
			hint := intake.IssueHint{Issue: key, Kind: "issue.closed", Revision: rev, Event: event}
			if err := q.applyTaskCloseObservation(ctx, hint, view, wire.IssueEvent); err != nil {
				t.Fatalf("SETUP: apply the new close of %s: %v", key, err)
			}
		}
		if err := pass("matrix-finished-run"); err != nil {
			t.Fatalf("SETUP: settle admission after the new closes: %v", err)
		}
		closed := read()
		if r := readIssue(t, w.pool, rootKey); !r.Readmittable() || closed.Child.Status != record.DoneStatus ||
			closed.Child.LastSeq <= seq || closed.Root.Status != record.DoneStatus {
			t.Fatalf("SETUP: the new run must have finished before the delayed todo: %+v", closed)
		}
		if err := deliverTodo(); err != nil {
			t.Fatalf("END: taking the stale todo: %v", err)
		}
		if err := pass("matrix-stale-todo"); err != nil {
			t.Fatalf("END: %v", err)
		}
		if replayed := read(); replayed != closed {
			t.Errorf("END: the stale todo disturbed the finished run: before=%+v after=%+v", closed, replayed)
		}
		return outcome
	}
	if tc.root == "R5" {
		if err := list(rootKey); err != nil {
			t.Fatalf("END: root's own listing after the child: %v", err)
		}
		if err := pass("matrix-before-replay"); err != nil {
			t.Fatalf("END: admission pass before the replay: %v", err)
		}
		outcome = read()
		beforeReplaySlots := slotHolders(t, w.pool)
		for attempt := range 2 {
			if err := deliverTodo(); err != nil {
				t.Fatalf("END: re-delivering the child's todo (%d): %v", attempt+1, err)
			}
			if err := pass(fmt.Sprintf("matrix-replayed-%d", attempt)); err != nil {
				t.Fatalf("END: pass after the child's replay: %v", err)
			}
			next := read()
			if next.Root.Generation != checkpoint.Root.Generation || next.Root.ReopenSeq != checkpoint.Root.ReopenSeq ||
				!slices.Equal(slotHolders(t, w.pool), beforeReplaySlots) || attempt == 1 && next.Child != outcome.Child {
				t.Errorf("END: replay duplicated a readmission or reservation: checkpoint=%+v previous=%+v replay=%+v",
					checkpoint, outcome, next)
			}
			outcome = next
		}
		if err := checkTodoApplied(); err != nil {
			t.Errorf("END: replayed event never settled: %v", err)
		}
	}
	if cold {
		if got := slotHolders(t, w.pool); !slices.Equal(got, holders) {
			t.Fatalf("WINDOW: the deciding transaction changed the occupied slots from %v to %v\n%s", holders, got, logs.String())
		}
		show(oldRoot, "in_progress", "", false, 3)
		payload := reopenIssuePayload(oldRoot, "in_progress", "", false, 3)
		payload["changed"], payload["legion_label_change"] = []string{"labels"}, "removed"
		release := nativeLifecycleHint(oldRoot, 3)
		release.Event = 1093
		board.logs[oldRoot] = []json.RawMessage{reopenEvent(release.Event, oldRoot, release.Revision, release.Kind, person, payload)}
		view, err := snapshots(ctx, oldRoot)
		if err != nil {
			t.Fatalf("SETUP: read the busy tree before its stop: %v", err)
		}
		if _, err := q.applyLifecycle(ctx, view, release, wire.IssueEvent); err != nil {
			t.Fatalf("END: stop the busy tree through the daemon: %v\n%s", err, logs.String())
		}
		if err := w.readRankOrder(ctx); err != nil {
			t.Fatalf("END: read the committed order after the busy tree stopped: %v", err)
		}
		if err := pass("matrix-capacity-returned"); err != nil {
			t.Fatalf("END: slot release left admission work unpaid: %v", err)
		}
		afterCapacityRelease = slotHolders(t, w.pool)
		if slices.Contains(afterCapacityRelease, oldRoot) {
			t.Errorf("END: the stopped tree kept its slot: %v\n%s", afterCapacityRelease, logs.String())
		}
		outcome = read()
	}
	for attempt := 0; attempt < 8 && w.owesIssueReconcile(); attempt++ {
		w.reconcileOwed(ctx)
		if err := pass(fmt.Sprintf("matrix-owed-read-%d", attempt)); err != nil {
			t.Fatalf("END: the admission pass after a requested read failed: %v\n%s", err, logs.String())
		}
		outcome = read()
	}
	if w.owesIssueReconcile() {
		t.Fatalf("END: admission still owes an issue read after eight attempts\n%s", logs.String())
	}
	if (reopensRoot || tc.root == "liveroot") && tc.root != "R3a" && !outcome.Root.Slotted {
		t.Errorf("END: active root did not take its slot, got %+v\n%s", outcome.Root, logs.String())
	}
	if tc.root == "boundroot" {
		if r := outcome.Root; r.Slotted || r.Phase != phase.Done || r.Generation != 1 || r.ReopenSeq != 0 {
			t.Errorf("END: reading the cross-project bound root admitted its completed tree: %+v", r)
		}
	}
	if liveFormer && (!outcome.Other.Slotted || outcome.Other.Tree != oldRoot || outcome.Other.Phase != phase.Implementing) {
		t.Errorf("END: joining the child disturbed the running former tree: %+v", outcome.Other)
	}
	if checkProtectedSiblings {
		team := readIssue(t, w.pool, independentRoot)
		worker, found, err := w.bootStore.ReadClaim(ctx, independentWorker)
		if team == nil || team.Tree != independentRoot || team.Phase != phase.Implementing ||
			!slices.Contains(afterCapacityRelease, independentRoot) || err != nil || !found ||
			worker.Tree != independentRoot || worker.State != supervise.StateWorking {
			t.Errorf("END: readmitting the chain disturbed its independent sibling: team=%+v worker=%s/%s found=%t error=%v slots=%v",
				team, worker.Tree, worker.State, found, err, afterCapacityRelease)
		}
		if stopped := readIssue(t, w.pool, stoppedSibling); stopped == nil ||
			stopped.StoppedBy != stoppedSibling || stopped.StopSeq != 1 || stopped.Phase != phase.Done {
			t.Errorf("END: the readmitted tree resumed a stopped sibling: %+v", stopped)
		}
	}
	if checkSparedSibling {
		got := readIssue(t, w.pool, sparedSibling)
		worker, found, err := w.bootStore.ReadClaim(ctx, sparedWorker)
		retro, retroErr := store.ReadOnly(ctx, w.pool, "read the sibling's spared retro", func(ctx context.Context, tx pgx.Tx) (*record.RunRetro, error) {
			return w.records.RunRetro(ctx, tx, sparedSibling, sparedBefore.Generation)
		})
		if retroErr != nil || retro == nil || !retro.Open() || retro.Agent != sparedWorker {
			t.Errorf("END: the sibling's retro should still be open: %+v, %v", retro, retroErr)
		}
		if got == nil || got.Tree != sparedBefore.Tree || got.Generation != sparedBefore.Generation ||
			got.LingerUntil == nil || !got.LingerUntil.Equal(*sparedBefore.LingerUntil) || got.StoppedBy != sparedBefore.StoppedBy ||
			slices.Contains(slotHolders(t, w.pool), sparedSibling) != sparedSlot ||
			err != nil || !found || worker.Tree != sparedSibling || worker.State != supervise.StateWorking {
			t.Errorf("END: the reopened chain disturbed its sibling's lingering retro: issue=%+v worker=%s/%s found=%t error=%v",
				got, worker.Tree, worker.State, found, err)
		}
	}
	if tc.root == "linkedroot" && (outcome.Other.ReopenSeq != 4 || outcome.Root.Tree != rootKey || outcome.Root.Parent != oldRoot) {
		t.Errorf("END: linked reopen lost an independent tree or its plain parent link: %+v", outcome)
	}
	if middleKey != "" && tc.root == "R2a" {
		t.Logf("the middle of the grandparent probe ends %+v", outcome.Middle)
	} else if middleKey != "" {
		m := outcome.Middle
		if !m.Exists || m.Tree != rootKey || m.Parent != rootKey || m.Status != "in_progress" || m.OwnState != record.IssueAdmitted || m.Slotted {
			t.Errorf("END: middle ancestor did not enter its bound parent's tree at the rule's status, got %+v\n%s", m, logs.String())
		}
	}
	var rootWrites, middleWrites, childWrites, childStarts int
	if err := w.pool.QueryRow(ctx, `select
		count(*) filter (where issue = $1 and kind = $3),
		count(*) filter (where issue = $2 and kind = $3),
		count(*) filter (where kind = $4 and payload->>'op' = 'start' and payload->>'role' = 'architect' and payload->>'tree' = $2),
		count(*) filter (where issue = $5 and kind = $3)
		from outbox`, rootKey, childKey, string(record.OutboxKindDispatchStatus), string(record.OutboxKindSupervise), middleKey).
		Scan(&rootWrites, &childWrites, &childStarts, &middleWrites); err != nil {
		t.Fatalf("SETUP: read admission effects: %v", err)
	}
	if (joinsTree || earlyStop.Event != 0) && (childWrites != 0 || childStarts != 0) {
		t.Errorf("WINDOW: found %d child status writes and %d independent architect starts before the gate opened", childWrites, childStarts)
	}
	if rootWrites != 0 {
		t.Errorf("END: readmitting an active root queued %d status writes", rootWrites)
	}
	if middleWrites != 0 {
		t.Errorf("END: admitting the active middle queued %d status writes", middleWrites)
	}
	if c := outcome.Child; tc.row == "stopped" {
		if !c.Exists || c.Tree != rootKey || c.StoppedBy != childKey || c.Slotted {
			t.Errorf("END: want the child's own stop held in its parent's tree, got %+v\n%s", c, logs.String())
		}
	} else if joinsTree && (tc.row != "self" || tc.labelled) {
		if tc.root == "R3a" {
			c = checkpoint.Child
		}
		if !c.Exists || c.Tree != rootKey || c.Parent != parentKey || c.LastSeq < seq || c.Slotted ||
			c.Status != "todo" || c.OwnState != record.IssueAdmitted {
			t.Errorf("END: want the child in its current parent's gated tree without a slot, got %+v\n%s", c, logs.String())
		}
	}
	if earlyStop.Event != 0 {
		c := outcome.Child
		rootStopped := !outcome.Root.Slotted && outcome.Root.StoppedBy == rootKey && outcome.Root.StopSeq == 6 && !outcome.Root.HandedOver
		switch tc.descendantStop() {
		case "held":
			if !rootStopped || c.Exists && (c.Slotted || c.StoppedBy != rootKey || c.StopSeq != earlyStop.Revision ||
				c.Tree == childKey && (tc.row != "self" || c.Generation != 2 || c.ReopenSeq != 1)) {
				t.Errorf("END: the committed label removal did not hold the child in its old placement: %+v\n%s", outcome, logs.String())
			}
		case "replayed":
			// The replay's own assertion is at the decision above. What the root's later relabel then does to the
			// readmitted tree is another question, so it is logged.
			t.Logf("RELABEL END: after the root took its label again at 7, the cell ends %+v", outcome)
		case "free":
			if !rootStopped || c.Slotted || c.StoppedBy == rootKey {
				t.Errorf("END: the child took the label stop of a root no longer in its chain in Dispatch, or the root did not stop: %+v\n%s", outcome, logs.String())
			}
		default:
			if !rootStopped || c.Slotted {
				t.Errorf("END: the root did not stop, or the child that moved after its stop took a slot: %+v\n%s", outcome, logs.String())
			}
		}
	} else if !joinsTree && (!outcome.Child.Exists || outcome.Child.Tree != childKey) {
		t.Errorf("END: child of an ineligible root did not enter independent admission, got %+v\n%s", outcome.Child, logs.String())
	}
	if tc.probe == probeStopTwice {
		before, slots, receipts := read(), slotHolders(t, w.pool), childStopsSeen()
		if err := deliverTodo(); err != nil {
			t.Fatalf("END: deliver the todo a second time: %v\n%s", err, logs.String())
		}
		if err := q.applyStopReached(ctx, earlyStop, wire.IssueEvent); err != nil {
			t.Fatalf("END: deliver the stop notice a second time: %v\n%s", err, logs.String())
		}
		if err := pass("matrix-delivered-twice"); err != nil {
			t.Fatalf("END: %v", err)
		}
		var writes, starts int
		if err := w.pool.QueryRow(ctx, `select
			count(*) filter (where issue = $1 and kind = $2),
			count(*) filter (where kind = $3 and payload->>'op' = 'start' and payload->>'role' = 'architect' and payload->>'tree' = $1)
			from outbox`, childKey, string(record.OutboxKindDispatchStatus), string(record.OutboxKindSupervise)).Scan(&writes, &starts); err != nil {
			t.Fatalf("SETUP: read the effects of the second delivery: %v", err)
		}
		after, seen, replays := read(), childStopsSeen(), strings.Count(logs.String(), reopenMatrixReplayLine)
		if after != before || !slices.Equal(slotHolders(t, w.pool), slots) || !eventApplied(childHint.Event) || !eventApplied(earlyStop.Event) ||
			writes != 0 || starts != 0 || !sameReceipts(seen, receipts) || replays != 1 {
			t.Errorf("END: the second delivery of the todo and its stop notice changed the child or replayed again: before=%+v after=%+v, slots %v then %v, writes=%d starts=%d, receipts %+v then %+v, replay lines=%d\n%s",
				before, after, slots, slotHolders(t, w.pool), writes, starts, receipts, seen, replays, logs.String())
		}
	}
	return outcome
}
