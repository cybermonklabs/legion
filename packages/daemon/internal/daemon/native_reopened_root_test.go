package daemon

import (
	"context"
	"encoding/json"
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
			person := whoMakers()[0]
			r.board.approvals.showBody(spec, artifactShown(root, person.shown("approved", 1, 1)))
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
			r.boot()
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
				testwait.Eventually(t, "the failed root row read", rootReadFailed.Load)
				if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
					return readIssue(t, r.st.Pool(), child).Tree == child
				}) {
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
			architect := r.registerArchitect(root)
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
				if status, failure := r.registerGate(t, architect, registerBody("reopened-ancestor-spec", 1, "", 0)); status != http.StatusOK {
					t.Fatalf("register the approved spec of %s: HTTP %d %s", root, status, failure)
				}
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

type ownReopenListing struct{}

type heldReopenListing struct {
	heldChildLog
	requested chan<- struct{}
	release   <-chan struct{}
}

func (d heldReopenListing) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if ctx.Value(ownReopenListing{}) == true && key == writeRoot {
		close(d.requested)
		select {
		case <-d.release:
		case <-ctx.Done():
			return dispatch.Issue{}, ctx.Err()
		}
	}
	return d.issues[key], nil
}

func TestC9KeyedChildListingReadmitsTheRootWhileItsOwnListingIsHeld(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "a-person"}
	todo := reopenEvent(1003, writeChild, 3, "issue.updated", person, reopenIssuePayload(writeChild, "todo", writeRoot, true, 3))
	w, board, logs := writeBoard(t, "todo", 3, []json.RawMessage{todo}, nil)
	closedRoot := *readIssue(t, w.pool, writeRoot)
	closedRoot.Status, closedRoot.DispatchStatus, closedRoot.Phase = record.DoneStatus, record.DoneStatus, phase.Done
	closedRoot.LastDispatchSeq, closedRoot.LingerUntil = 2, new(time.Now().Add(time.Hour))
	putOutboxIssue(t, w.pool, w.records, closedRoot)
	child := closedWriteChild()
	child.Generation, child.LastDispatchSeq, child.DispatchStatus, child.HandedOver = 1, 2, record.DoneStatus, true
	putOutboxIssue(t, w.pool, w.records, child)
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.ReleaseSlot(ctx, tx, writeRoot)
	})

	rootRow := shownUnder(writeRoot, "in_progress", "", true)
	childRow := shownUnder(writeChild, "todo", writeRoot, true)
	rootRow.Project, rootRow.LastSeq = "CAPTURE", 5
	childRow.Project, childRow.LastSeq = "CAPTURE", 3
	board.issues = map[string]dispatch.Issue{writeRoot: rootRow, writeChild: childRow}
	board.logs[writeRoot] = []json.RawMessage{
		reopenEvent(1013, writeRoot, 3, "child.status", person, map[string]any{"child_key": writeChild, "from": record.DoneStatus, "to": "todo"}),
		reopenEvent(1014, writeRoot, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(writeRoot, "in_progress", "", true, 4)),
		reopenEvent(1015, writeRoot, 5, "comment.created", parentStatusRuleActor, map[string]any{"body": "The child reopened."}),
	}
	rootRequested, releaseRoot := make(chan struct{}), make(chan struct{})
	w.dispatch = heldReopenListing{heldChildLog{board}, rootRequested, releaseRoot}
	snapshot := dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Status: "todo", Open: true, Revision: 3, Labeled: true,
		Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}
	queue, err := newTaskIssueQueue(w, &heldChildSnapshots{snapshot: snapshot}, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = t.Context(), admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.bootStore = openOutboxStore(t, w.pool)
	w.taskIssues, w.life = queue, t.Context()

	eventRequested, releaseEvent := make(chan struct{}), make(chan struct{})
	eventDone := make(chan error, 1)
	go func() {
		_, err := queue.applyLifecycle(t.Context(), snapshot, nativeLifecycleHint(writeChild, 3),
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
	case <-testwait.Context(t).Done():
		t.Fatal("the child event did not reach its Dispatch read")
	}
	rootDone := make(chan issueReconcileOwed, 1)
	go func() {
		ctx := context.WithValue(t.Context(), ownReopenListing{}, true)
		rootDone <- w.reconcileIssues(ctx, issueReconcileOnGiveUp, []string{writeRoot})
	}()
	select {
	case <-rootRequested:
	case <-testwait.Context(t).Done():
		t.Fatal("the root's keyed listing did not reach its Dispatch read")
	}
	type result struct {
		issueReconcileOwed
		err error
	}
	childDone := make(chan result, 1)
	go func() {
		left := w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{writeChild})
		_, err := w.applyOwedAdmissionPass(t.Context(), "C9-keyed-child", intake.OwedPass{Since: time.Now()})
		childDone <- result{left, err}
	}()
	deadline := testwait.Context(t)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if got := readIssue(t, w.pool, writeChild); got.Tree == writeChild {
			t.Fatalf("child became a separate tree while the root's own listing was held\n%s", logs.String())
		}
		select {
		case left := <-childDone:
			if got := readIssue(t, w.pool, writeChild); got.Tree == writeChild {
				t.Fatalf("child became a separate tree while the root's own listing was held\n%s", logs.String())
			}
			if left.all || len(left.issues) != 0 || left.err != nil {
				t.Fatalf("the child's listing did not commit: %+v\n%s", left, logs.String())
			}
			close(releaseEvent)
			close(releaseRoot)
			if left := <-rootDone; left.all || len(left.issues) != 0 {
				t.Fatalf("the root's own listing did not commit: %+v\n%s", left, logs.String())
			}
			if err := <-eventDone; err != nil {
				t.Fatal(err)
			}
			root, child := readIssue(t, w.pool, writeRoot), readIssue(t, w.pool, writeChild)
			if root.Generation != 2 || root.ReadmittedSeq != 4 || child.Generation != 2 || child.Tree != writeRoot || child.Phase != phase.Admitted {
				t.Fatalf("after the keyed child listing root = %+v, child = %+v\n%s", root, child, logs.String())
			}
			return
		case <-tick.C:
		case <-deadline.Done():
			t.Fatalf("the child's keyed listing did not finish while the root's own listing was held\n%s", logs.String())
		}
	}
}

// TestAChildsTodoWaitsForNoReopenedRootTheDaemonDoesNotReadmit: as in
// TestAPersonsReopenOfADoneChildReadmitsTheRootDispatchReopensWithItAndTheChild, a person moves a done labelled child
// back to todo, and in that write Dispatch's parent-status rule moves the closed root to in_progress (INFRA-3570 R41).
// Then a person takes the root out of the daemon's admission: removes its legion label, or moves it under another
// issue. The bus delivers the child's todo before any event of the root. On the rule's reopen the daemon re-admits only
// a root Dispatch shows with the legion label and no parent, the roots it re-admits on a person's todo
// (admit.NativeOrdinaryRootAdmission). So the child's todo waits for no root: as any handed-over child's todo under a
// tree that is not live, it re-admits the child as a tree of its own (admit.Admission.orphan).
//
// In the "late" cases the person's edit lands just after the daemon's first read of the root's row, which still
// shows the reopened root with the label and no parent. The child's todo then waits for the root, and the daemon's
// next reads find the edit: the root is not re-admitted, so the child must not stay behind its todo.
func TestAChildsTodoWaitsForNoReopenedRootTheDaemonDoesNotReadmit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		labelled bool
		moved    bool
		late     bool
	}{
		{name: "a person removed the root's legion label after the reopen"},
		{name: "a person moved the root under another issue after the reopen", labelled: true, moved: true},
		{name: "a person removed the root's legion label after the daemon read the reopened root", late: true},
		{name: "a person moved the root under another issue after the daemon read the reopened root", labelled: true, moved: true, late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			root, child, other := r.key(1), r.key(2), r.key(3)
			lingers := time.Now().UTC().Add(24 * time.Hour)
			closedRoot := r.rootAt(root, phase.Done)
			closedRoot.Status, closedRoot.DispatchStatus, closedRoot.LastDispatchSeq, closedRoot.LingerUntil = record.DoneStatus, record.DoneStatus, 2, &lingers
			r.seedRoot(closedRoot)
			parent := root
			closedChild := record.Issue{Key: child, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &parent,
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
			var armed, edited atomic.Bool
			var commitEdit func()
			cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
				if tc.late && armed.Load() && req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+root &&
					req.URL.RawQuery == "exclude=artifacts" && edited.CompareAndSwap(false, true) {
					// The daemon's first read of the root's row after the child's todo: it answers the row as it stands, and
					// the person's edit commits before the daemon can read the root again.
					r.board.ServeHTTP(w, req)
					commitEdit()
					return true
				}
				r.board.mu.Lock()
				var snapshot dispatch.WorkflowSnapshot
				switch {
				case cutoverSnapshot(req, root):
					status, childStatus := r.board.issues[root].status, r.board.issues[child].status
					delegation := dispatch.WorkflowIssueState{Issue: child, Open: childStatus != record.DoneStatus, Status: childStatus}
					open := status != record.DoneStatus
					snapshot = dispatch.WorkflowSnapshot{Issue: root, Project: r.cfg.Project, Revision: r.board.lastSeq(root), Open: open, Status: status,
						Labeled: r.board.issues[root].handed, Admission: dispatch.WorkflowAdmission{Eligible: open && r.board.issues[root].handed, Rank: new("A1"), BlockedBy: []string{}},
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
					snapshot = dispatch.WorkflowSnapshot{Issue: child, Project: r.cfg.Project, Revision: r.board.lastSeq(child), Open: open, Status: status, Labeled: true,
						Parent:    &dispatch.WorkflowTaskReference{Issue: root, TaskKey: childTaskKey},
						Admission: dispatch.WorkflowAdmission{Eligible: open, Rank: new("B1"), BlockedBy: []string{}}}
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

			// The person's write as Dispatch commits it (the child's move at 3, then on the root the child's child.status
			// at 3, the rule's issue.updated at 4 and its comment at 5), and the person's later edit of the root at 6.
			actor := map[string]any{"kind": "user", "id": "a-person"}
			under := ""
			edit := reopenIssuePayload(root, "in_progress", "", false, 6)
			edit["changed"] = []string{"labels"}
			if tc.moved {
				under = other
				edit = reopenIssuePayload(root, "in_progress", other, true, 6)
				edit["changed"] = []string{"parent"}
			}
			childMove := reopenEvent(r.freshID(), child, 3, "issue.updated", actor, reopenIssuePayload(child, "todo", root, true, 3))
			stored := []struct {
				key   string
				event json.RawMessage
			}{
				{child, childMove},
				{root, reopenEvent(r.freshID(), root, 3, "child.status", actor, map[string]any{"child_key": child, "from": record.DoneStatus, "to": "todo"})},
				{root, reopenEvent(r.freshID(), root, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(root, "in_progress", "", true, 4))},
				{root, reopenEvent(r.freshID(), root, 5, "comment.created", parentStatusRuleActor, map[string]any{
					"body": "Dispatch moved this issue from `done` to `in_progress` in the write that reopened " + child + " below it.", "anchor": nil})},
				{root, reopenEvent(r.freshID(), root, 6, "issue.updated", actor, edit)},
			}
			r.boot()
			testwait.Eventually(t, "the boot's first task roster pass", func() bool {
				return strings.Contains(r.logs.String(), bootPassLine)
			})
			header := func(event json.RawMessage) (id, seq int64) {
				var fields struct {
					ID  int64 `json:"id"`
					Seq int64 `json:"seq"`
				}
				if err := json.Unmarshal(event, &fields); err != nil {
					t.Fatal(err)
				}
				return fields.ID, fields.Seq
			}
			r.board.place(child, "todo", root, true)
			if tc.late {
				// Dispatch shows the rule's reopen, and the person's edit waits for the daemon's first read of the root's row.
				r.board.place(root, "in_progress", "", true)
				last := stored[len(stored)-1]
				stored = stored[:len(stored)-1]
				lastID, lastSeq := header(last.event)
				commitEdit = func() {
					r.board.place(root, "in_progress", under, tc.labelled)
					r.board.storeEvent(last.key, lastID, last.event)
					r.board.feed(last.key, lastSeq)
				}
			} else {
				r.board.place(root, "in_progress", under, tc.labelled)
			}
			for _, move := range stored {
				id, seq := header(move.event)
				r.board.storeEvent(move.key, id, move.event)
				r.board.feed(move.key, seq)
			}
			childMoveID, _ := header(childMove)
			armed.Store(true)
			subject := dispatchSubject(child, "issue.updated")
			r.publishEnvelope(subject, dispatchEnvelope(subject, childMoveID, childMove))

			ownTree := func() bool {
				got := readIssue(t, r.st.Pool(), child)
				return got.Tree == child && got.Generation == closedChild.Generation+1
			}
			if !testwait.Holds(30*time.Second, 100*time.Millisecond, ownTree) {
				got := readIssue(t, r.st.Pool(), child)
				t.Fatalf("after the child's todo: child %s/%s (Dispatch %s) generation %d at %d in tree %s; want it re-admitted at generation %d as a tree of its own, "+
					"since the daemon re-admits no root Dispatch shows without the legion label or under a parent (edit after the daemon's read of the root: %t)\nlog:\n%s",
					got.Phase, got.Status, got.DispatchStatus, got.Generation, got.LastDispatchSeq, got.Tree, closedChild.Generation+1, edited.Load(), r.logs.String())
			}
			if tc.late {
				t.Logf("the person's edit landed after the daemon's first read of the root's row: %t", edited.Load())
			}
		})
	}
}
