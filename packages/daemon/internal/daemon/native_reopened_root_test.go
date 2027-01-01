package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
			r.board.feed(root, 2)
			r.board.feed(child, 2)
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
			childAt := func(seq int64, status string) dispatch.WorkflowSnapshot {
				open := status != record.DoneStatus
				return dispatch.WorkflowSnapshot{Issue: child, Project: r.cfg.Project, Revision: seq, Open: open, Status: status, Labeled: tc.labelledChild,
					Parent:    &dispatch.WorkflowTaskReference{Issue: root, TaskKey: childTaskKey},
					Admission: dispatch.WorkflowAdmission{Eligible: open && tc.labelledChild, Rank: new("B1"), BlockedBy: []string{}}}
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
				r.board.feed(root, 2)
				r.board.feed(child, 2)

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

				r.boot()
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
			inOrderPassed := t.Run("in_order", func(t *testing.T) { inOrder = run(t, true) })
			t.Run("child_first", func(t *testing.T) {
				if childFirst := run(t, false); inOrderPassed && childFirst != inOrder {
					t.Fatalf("outcomes differ\nchild-first: %+v\nin-order:    %+v", childFirst, inOrder)
				}
			})
		})
	}
}

type reopenedAncestorCase struct {
	group, row, root, order, depth string
	labelled                       bool
}

func (c reopenedAncestorCase) name() string {
	label := "unlabelled"
	if c.labelled {
		label = "labelled"
	}
	return strings.Join([]string{c.group, c.row + "_" + label, c.root, c.order, c.depth}, "/")
}

func reopenedAncestorCases() []reopenedAncestorCase {
	var cases []reopenedAncestorCase
	for _, row := range []string{"mem", "none", "self", "moved", "stopped"} {
		for _, labelled := range []bool{true, false} {
			for _, order := range []string{"RF-E", "RF-L", "CF-E", "CF-L", "ONE"} {
				cases = append(cases, reopenedAncestorCase{"M1", row, "R1", order, "2L", labelled})
			}
		}
	}
	return cases
}

type reopenedAncestorIssue struct {
	Exists, HandedOver, Slotted     bool
	Tree, Parent, Status, StoppedBy string
	DispatchStatus                  string
	Phase                           phase.Phase
	Generation                      uint64
	LastSeq, ReopenSeq, StopSeq     int64
}

type reopenedAncestorOutcome struct {
	Root, Child reopenedAncestorIssue
}

func TestAReopenedAncestorDecidesItsChildInEveryOrder(t *testing.T) {
	t.Parallel()
	cases := reopenedAncestorCases()
	t.Logf("ENUMERATED %d", len(cases))
	for _, tc := range cases {
		t.Run(tc.name(), func(t *testing.T) {
			t.Parallel()
			var outcome reopenedAncestorOutcome
			cell := t.Name()
			decided := t.Run("decision", func(t *testing.T) { outcome = runReopenedAncestorCase(t, tc, cell) })
			if tc.order == "RF-E" {
				return
			}
			twinCase := tc
			twinCase.order = "RF-E"
			var twin reopenedAncestorOutcome
			if t.Run("root-first", func(t *testing.T) { twin = runReopenedAncestorCase(t, twinCase, "") }) && decided && outcome != twin {
				t.Errorf("TWIN: child decision = %+v, root-first = %+v", outcome, twin)
			}
		})
	}
}

func runReopenedAncestorCase(t *testing.T, tc reopenedAncestorCase, cell string) reopenedAncestorOutcome {
	t.Helper()
	const project = "CAPTURE"
	const oldRoot = "CAPTURE-869"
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
	todo := reopenEvent(1000+seq, writeChild, seq, "issue.updated", mover,
		reopenIssuePayload(writeChild, "todo", writeRoot, tc.labelled, seq))
	w, board, logs := newWriteBoard(t, "todo", seq, nil, nil)
	const capacity = 3
	w.admission = admit.New(w.records, w.engine, capacity, project, w.log)
	closedRoot := *readIssue(t, w.pool, writeRoot)
	closedRoot.Status, closedRoot.DispatchStatus, closedRoot.Phase = record.DoneStatus, record.DoneStatus, phase.Done
	closedRoot.LastDispatchSeq, closedRoot.LingerUntil = 2, new(time.Now().Add(time.Hour))
	putOutboxIssue(t, w.pool, w.records, closedRoot)
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutRankState(ctx, tx, project, record.RankState{
			Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: time.Now()},
		}); err != nil {
			return err
		}
		return records.ReleaseSlot(ctx, tx, writeRoot)
	})
	previousParent, previousLabel := writeRoot, tc.labelled
	if tc.row != "none" {
		child := closedWriteChild()
		child.Generation, child.LastDispatchSeq, child.DispatchStatus, child.HandedOver = 1, 2, record.DoneStatus, tc.labelled
		switch tc.row {
		case "self":
			child.Tree = writeChild
			child.Generation, child.ReadmittedGeneration, child.ReadmittedSeq, child.HandedOver = 2, 2, 1, true
			previousLabel = true
		case "moved":
			old := closedRoot
			old.Key, old.Tree, old.Title = oldRoot, oldRoot, oldRoot
			old.RowVersion = 0
			previousParent = oldRoot
			putOutboxIssue(t, w.pool, w.records, old)
			child.Tree, child.Parent = oldRoot, new(oldRoot)
		}
		putOutboxIssue(t, w.pool, w.records, child)
		switch tc.row {
		case "self":
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
				ran, err := w.engine.RanAsRoot(ctx, tx, child)
				if err == nil && ran != "" {
					err = fmt.Errorf("SETUP: queued self root has evidence it began a standalone run: %s", ran)
				}
				return err
			})
		case "stopped":
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if _, err := records.MarkStoppedBy(ctx, tx, []string{writeChild}, writeChild, "user:a-person"); err != nil {
					return err
				}
				_, err := records.HoldStopSeq(ctx, tx, writeChild, writeChild, 2)
				return err
			})
			child = *readIssue(t, w.pool, writeChild)
			_, fromEvent, err := intake.ReadTaskIssueLifecycle(ctx, func(context.Context, string, int64) (json.RawMessage, bool, error) {
				return todo, true, nil
			}, nativeLifecycleHint(writeChild, seq))
			if err != nil || workflow.TodoMoveClearsStop(child, fromEvent) {
				t.Fatalf("SETUP: the session's todo may clear a person's stop: %v", err)
			}
		}
	}
	board.logs[writeChild] = []json.RawMessage{todo}
	if tc.row == "moved" {
		move := reopenIssuePayload(writeChild, record.DoneStatus, writeRoot, tc.labelled, 3)
		move["changed"] = []string{"parent"}
		board.logs[writeChild] = append([]json.RawMessage{reopenEvent(1003, writeChild, 3, "issue.updated", person, move)}, board.logs[writeChild]...)
	}
	if tc.row == "self" && !tc.labelled {
		edit := reopenIssuePayload(writeChild, record.DoneStatus, writeRoot, false, 3)
		edit["changed"], edit["legion_label_change"] = []string{"labels"}, "removed"
		board.logs[writeChild] = append([]json.RawMessage{reopenEvent(1003, writeChild, 3, "issue.updated", person, edit)}, board.logs[writeChild]...)
	}
	if tc.row != "none" {
		closePayload := reopenIssuePayload(writeChild, record.DoneStatus, previousParent, previousLabel, 2)
		closePayload["closed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		closed := reopenEvent(1002, writeChild, 2, "issue.closed", person, closePayload)
		board.logs[writeChild] = append([]json.RawMessage{closed}, board.logs[writeChild]...)
	}
	board.logs[writeRoot] = []json.RawMessage{
		reopenEvent(1013, writeRoot, 3, "child.status", mover,
			map[string]any{"child_key": writeChild, "from": record.DoneStatus, "to": "todo"}),
		reopenEvent(1014, writeRoot, 4, "issue.updated", parentStatusRuleActor,
			reopenIssuePayload(writeRoot, "in_progress", "", true, 4)),
		reopenEvent(1015, writeRoot, 5, "comment.created", parentStatusRuleActor, map[string]any{"body": "The child reopened."}),
	}
	root, child := shownUnder(writeRoot, "in_progress", "", true), shownUnder(writeChild, "todo", writeRoot, tc.labelled)
	root.LastSeq, child.LastSeq = 5, seq
	root.Project, child.Project = project, project
	root.Labels = []string{dispatch.LegionLabel}
	if tc.labelled {
		child.Labels = []string{dispatch.LegionLabel}
	}
	board.issues = map[string]dispatch.Issue{writeRoot: root, writeChild: child}
	ancestorRequested, releaseAncestor := make(chan string), make(chan struct{})
	w.dispatch = heldReopenListing{heldChildLog{board}, ancestorRequested, releaseAncestor}
	snapshots := func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		row, ok := board.issues[key]
		if !ok {
			return dispatch.WorkflowSnapshot{}, fmt.Errorf("Dispatch fixture has no workflow for %s", key)
		}
		view := dispatch.WorkflowSnapshot{Issue: key, Project: project, Status: row.Status, Open: true, Revision: row.LastSeq,
			Labeled: row.HandedOver, Admission: dispatch.WorkflowAdmission{Eligible: true}}
		if row.Parent != nil {
			view.Parent = &dispatch.WorkflowTaskReference{Issue: *row.Parent, TaskKey: "default/child"}
		}
		return view, nil
	}
	w.admission.UseTaskAdmission(snapshots, func(string) {})
	snapshot, err := snapshots(ctx, writeChild)
	if err != nil {
		t.Fatalf("SETUP: %v", err)
	}
	q, err := newTaskIssueQueue(w, &heldChildSnapshots{snapshot: snapshot}, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatalf("SETUP: create queue: %v", err)
	}
	q.life, q.lifecycleHandlers = t.Context(), admit.Handlers(w.records, project, w.engine, w.admission)
	w.bootStore, w.taskIssues, w.life = openOutboxStore(t, w.pool), q, t.Context()
	list := func(keys ...string) error {
		if left := w.reconcileIssues(ctx, issueReconcileOnGiveUp, keys); left.all || len(left.issues) != 0 {
			return fmt.Errorf("keyed listing %v deferred work: %+v", keys, left)
		}
		return nil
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
	if tc.order == "CF-L" {
		ancestorDone = make(chan issueReconcileOwed, 1)
		go func() {
			own := context.WithValue(ctx, ownReopenListing{}, writeRoot)
			ancestorDone <- w.reconcileIssues(own, issueReconcileOnGiveUp, []string{writeRoot})
		}()
		select {
		case <-ancestorRequested:
		case <-ctx.Done():
			t.Fatal("SETUP: root listing did not reach its held read")
		}
	}
	if strings.HasPrefix(tc.order, "RF-") {
		if err := list(writeRoot); err != nil {
			t.Fatalf("SETUP: root-first read: %v\n%s", err, logs.String())
		}
		if err := pass("matrix-root-first"); err != nil {
			t.Fatalf("END: root-first admission pass: %v\n%s", err, logs.String())
		}
	}
	holders := slotHolders(t, w.pool)
	free := capacity - len(holders)
	if free < 2 {
		t.Fatalf("SETUP: want two available slots before the deciding transaction, holders = %v", holders)
	}
	decision := make(chan error, 1)
	go func() {
		if err := func() error {
			switch tc.order {
			case "RF-E", "CF-E":
				hint := nativeLifecycleHint(writeChild, seq)
				if _, err := q.applyLifecycle(ctx, snapshot, hint, board.IssueEvent); err != nil {
					return fmt.Errorf("apply child event: %w", err)
				}
				id := intake.DispatchEventID(hint.Event)
				spent, err := intake.Applied(ctx, w.pool, "dispatch", []string{id})
				if err != nil {
					return err
				}
				if !spent[id] {
					return fmt.Errorf("child event %s did not apply", id)
				}
				return nil
			case "RF-L", "CF-L":
				return list(writeChild)
			case "ONE":
				return list(writeChild, writeRoot)
			}
			return fmt.Errorf("unknown order %q", tc.order)
		}(); err != nil {
			decision <- err
			return
		}
		decision <- pass("matrix-child")
	}()
	read := func() reopenedAncestorOutcome {
		t.Helper()
		holders := slotHolders(t, w.pool)
		readRow := func(key string) reopenedAncestorIssue {
			row := readIssue(t, w.pool, key)
			if row == nil {
				return reopenedAncestorIssue{}
			}
			return reopenedAncestorIssue{Exists: true, HandedOver: row.HandedOver, Slotted: slices.Contains(holders, key),
				Tree: row.Tree, Parent: intake.ParentKey(row.Parent), Status: row.Status, DispatchStatus: row.DispatchStatus,
				StoppedBy: row.StoppedBy, Phase: row.Phase, Generation: row.Generation, LastSeq: row.LastDispatchSeq,
				ReopenSeq: row.ReadmittedSeq, StopSeq: row.StopSeq}
		}
		return reopenedAncestorOutcome{Root: readRow(writeRoot), Child: readRow(writeChild)}
	}
	startedOutside := func(issue reopenedAncestorIssue) bool {
		return issue.Tree == writeChild && issue.Status != record.DoneStatus
	}
	ticks := time.NewTicker(100 * time.Millisecond)
	defer ticks.Stop()
	polls := 0
	var window reopenedAncestorIssue
deciding:
	for {
		select {
		case err := <-decision:
			if err != nil {
				t.Fatalf("END: child decision did not settle: %v\n%s", err, logs.String())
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
	deferred := q.retryAdmissions[writeChild] || q.retryReads[writeChild] > 0
	deferred = deferred || slices.ContainsFunc(q.retryReplays, func(replay listedReplay) bool {
		return replay.listed.Issue == writeChild
	})
	q.mu.Unlock()
	if deferred {
		t.Fatalf("SETUP: the child's decision was deferred\n%s", logs.String())
	}
	checkpoint := read()
	if startedOutside(checkpoint.Child) {
		window = checkpoint.Child
	}
	outcome := checkpoint
	if cell != "" {
		t.Cleanup(func() {
			data, err := json.Marshal(map[string]any{"cell": cell, "order": tc.order, "checkpoint": checkpoint, "end": outcome,
				"row": tc.row, "labelled": tc.labelled, "root_scenario": tc.root, "free_slots": free, "window_polls": polls})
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
	if r := checkpoint.Root; r.Generation != 2 || r.ReopenSeq != 4 || r.Status != "in_progress" || !r.Slotted {
		t.Errorf("END: want a root readmitted once at rule sequence 4 at the child's decision, got %+v\n%s", r, logs.String())
	}
	if ancestorDone != nil {
		select {
		case <-ancestorDone:
			t.Fatal("SETUP: the root's own listing returned before its held read was released")
		default:
		}
		close(releaseAncestor)
		select {
		case left := <-ancestorDone:
			if left.all || len(left.issues) != 0 {
				t.Fatalf("END: releasing the root left work to read: %+v\n%s", left, logs.String())
			}
		case <-ctx.Done():
			t.Fatal("END: the root's own listing did not finish after release")
		}
		if err := pass("matrix-released"); err != nil {
			t.Fatalf("END: admission pass after releasing the root: %v\n%s", err, logs.String())
		}
		outcome = read()
	}
	var rootWrites, childWrites, childStarts int
	if err := w.pool.QueryRow(ctx, `select
		count(*) filter (where issue = $1 and kind = $3),
		count(*) filter (where issue = $2 and kind = $3),
		count(*) filter (where kind = $4 and payload->>'op' = 'start' and payload->>'role' = 'architect' and payload->>'tree' = $2)
		from outbox`, writeRoot, writeChild, string(record.OutboxKindDispatchStatus), string(record.OutboxKindSupervise)).
		Scan(&rootWrites, &childWrites, &childStarts); err != nil {
		t.Fatalf("SETUP: read admission effects: %v", err)
	}
	if childWrites != 0 || childStarts != 0 {
		t.Errorf("WINDOW: found %d child status writes and %d independent architect starts before the gate opened", childWrites, childStarts)
	}
	if rootWrites != 0 {
		t.Errorf("END: readmitting an active root queued %d status writes", rootWrites)
	}
	if c := outcome.Child; tc.row == "stopped" {
		if !c.Exists || c.Tree != writeRoot || c.StoppedBy != writeChild || c.Slotted {
			t.Errorf("END: want the child's own stop held in its parent's tree, got %+v\n%s", c, logs.String())
		}
	} else if tc.row != "self" || tc.labelled {
		if !c.Exists || c.Tree != writeRoot || c.Parent != writeRoot || c.LastSeq < seq || c.Slotted {
			t.Errorf("END: want the child in its current parent's gated tree without a slot, got %+v\n%s", c, logs.String())
		}
	}
	return outcome
}
