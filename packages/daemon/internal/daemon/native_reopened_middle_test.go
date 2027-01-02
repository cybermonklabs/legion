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

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAPersonsReopenOfADoneGrandchildReentersTheMiddleIssueDispatchReopensWithIt: a tree of three levels finished,
// Dispatch closed the root, its child and the grandchild under that child, and the root's tree lingers. A person moves
// the grandchild back to todo. In that one write Dispatch's parent-status rule moves each closed ancestor to
// in_progress (INFRA-3570 R41, core.ParentStatusRule.AncestorsToReopen): the middle issue first, with its child.status
// on the root, then the root. R41: each reopened ancestor needs admission and reruns no completed work; R48: an active
// issue reserves its place without moving its status again. So the root takes a slot again at its next generation as
// in the two-level case, the middle issue re-enters the root's tree at its next generation, re-admitted on the rule's
// move and keeping the rule's in_progress, and the grandchild re-enters under it with the design gate shut. Once the
// architect registers the existing approved spec, the grandchild takes its slot and the middle issue starts as an
// admitted child does, with its architect and no status write. The daemon takes the write from the bus or from
// Dispatch at boot (R53). The bus can deliver the middle issue's move before the leaf's and the root's: the middle
// issue then waits while its root stands closed, and re-enters once the root is re-admitted.
func TestAPersonsReopenOfADoneGrandchildReentersTheMiddleIssueDispatchReopensWithIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		missed      bool
		middleFirst bool
		formerRoot  bool
	}{
		{name: "the bus delivers the write's events"},
		{name: "the daemon was down when Dispatch committed the write", missed: true},
		// The bus orders no event of one issue against an event of another: the daemon can take the middle issue's
		// move while the root still stands closed in its record, before the leaf's move reads the root from Dispatch,
		// and take the others' moves later.
		{name: "the bus delivers the middle issue's events before the leaf's and the root's", middleFirst: true},
		{name: "the bound middle rejoins after its former standalone run", formerRoot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
			if tc.missed {
				r.board.parkedListing = false
				r.board.listing()
			}
			root, middle, leaf := r.key(1), r.key(2), r.key(3)
			spec := docID("reopened-middle-spec")
			r.board.approvals.approve(spec, 1, 1)
			lingers := time.Now().UTC().Add(24 * time.Hour)
			closedRoot := r.rootAt(root, phase.Done)
			closedRoot.Status, closedRoot.DispatchStatus, closedRoot.LastDispatchSeq, closedRoot.LingerUntil = record.DoneStatus, record.DoneStatus, 2, &lingers
			r.seedRoot(closedRoot, record.DesignGate{Step: record.DesignStepSpec, ArtifactID: spec, LatestVersion: 1,
				ApprovedVersion: new(1), EverOpened: true})
			closedMember := func(key, parent, rank string) record.Issue {
				return record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &parent,
					Project: r.cfg.Project, Title: key, Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
					Rank: rank, LastDispatchSeq: 2, HandedOver: true}
			}
			closedMiddle, closedLeaf := closedMember(middle, root, "B1"), closedMember(leaf, middle, "C1")
			if tc.formerRoot {
				closedMiddle.Tree, closedLeaf.Tree = middle, middle
				closedMiddle.LingerUntil = new(time.Now().Add(-time.Hour))
			}
			for _, member := range []record.Issue{closedMiddle, closedLeaf} {
				r.seed("the done member "+member.Key, func(ctx context.Context, tx pgx.Tx) error {
					_, err := seedIssueAt(ctx, tx, r.records, member, phase.Done)
					return err
				})
			}
			if tc.formerRoot {
				seedFinishedReopenTree(t, &workflowRuntime{pool: r.st.Pool(), dispatchProject: r.cfg.Project}, middle)
			}
			r.board.place(middle, record.DoneStatus, root, true)
			r.board.place(leaf, record.DoneStatus, middle, true)
			for _, issue := range []record.Issue{closedRoot, closedMiddle, closedLeaf} {
				seedBusReopenHistory(r, issue)
			}

			// Each of the root and the middle issue ran a completed implementation and delegates one task to the issue
			// below it. A take of either completed task fails the test (R41).
			type level struct {
				issue, below, completedKey, childTaskKey, attempt, planID string
				// unfinishedKey names a task of the plan with no attempt yet, and unfinishedAttempt the attempt Dispatch
				// grants when the daemon takes it. Only the former standalone middle issue has one (plan U2).
				unfinishedKey, unfinishedAttempt string
			}
			levels := []level{
				{issue: root, below: middle, completedKey: "6f3e1c0a-5b7d-4f0e-9a51-2b8c1d7e4a10", childTaskKey: "0c4d2e61-8a3b-4b9f-b2d7-5e1f3a6c9d21",
					attempt: "9a2b7c4d-1e5f-4a3b-8c6d-7e0f1a2b3c41", planID: "b1d2e3f4-a5b6-4c7d-8e9f-0a1b2c3d4e51"},
				{issue: middle, below: leaf, completedKey: "7a4f2d1b-6c8e-4a1f-8b62-3c9d2e8f5b20", childTaskKey: "1d5e3f72-9b4c-4cae-83e8-6f2a4b7dae31",
					attempt: "ab3c8d5e-2f6a-4b4c-9d7e-8f1a2b3c4d52", planID: "c2e3f4a5-b6c7-4d8e-9fa0-1b2c3d4e5f62"},
			}
			// U2: the middle issue ran standalone and Dispatch keeps its accepted attempt of the completed task. Its plan
			// also holds a task it never finished. After it rejoins the root's tree it must take and start that task,
			// and never take or rerun the completed one. The unfinished task is a reviewer's, so the implementer check
			// at the end still names the completed task alone.
			if tc.formerRoot {
				levels[1].unfinishedKey, levels[1].unfinishedAttempt = "2e6f4a83-ac5d-4dbf-94f9-7a3b5c8ebf42", "bc4d9e6f-3a7b-4c5d-8e9f-a0b1c2d3e463"
			}
			var unfinishedTakes, unfinishedLaunches atomic.Int32
			var unfinishedTeam atomic.Pointer[string]
			var admittingMembers atomic.Bool
			snapshotOf := func(l level, parent *dispatch.WorkflowTaskReference) dispatch.WorkflowSnapshot {
				status, belowStatus := r.board.issues[l.issue].status, r.board.issues[l.below].status
				open := status != record.DoneStatus
				completed := dispatch.WorkflowTask{ID: "completed", BlockID: l.completedKey, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)}
				delegated := dispatch.WorkflowTask{ID: "child", BlockID: l.childTaskKey, Role: "implementer", ChildIssue: l.below, Needs: []string{}}
				plan := &dispatch.WorkflowPlan{ID: l.planID, Source: "owner", Generation: 1,
					ArtifactID: new(docID("reopened-middle-plan-" + l.issue)), Version: new(1), Tasks: []dispatch.WorkflowTask{completed, delegated}}
				delegation := dispatch.WorkflowIssueState{Issue: l.below, Open: belowStatus != record.DoneStatus, Status: belowStatus}
				snapshot := dispatch.WorkflowSnapshot{Issue: l.issue, Project: r.cfg.Project, Revision: r.board.lastSeq(l.issue), Open: open, Status: status,
					Labeled: true, Parent: parent, Admission: dispatch.WorkflowAdmission{Eligible: open && (parent == nil || admittingMembers.Load()), Rank: new("A1"), BlockedBy: []string{}},
					Plan: plan, Children: []dispatch.WorkflowChild{{WorkflowIssueState: delegation, TaskKey: l.childTaskKey, Labeled: true}},
					Tasks: []dispatch.WorkflowTaskSlot{
						{ID: completed.ID, Key: l.completedKey, Role: completed.Role, Attempt: l.attempt},
						{ID: delegated.ID, Key: l.childTaskKey, Role: delegated.Role, Child: &delegation},
					},
					Attempts: []dispatch.WorkflowAttempt{{ID: l.attempt, Task: completed.ID, TaskKey: l.completedKey,
						PlanID: plan.ID, PlanVersion: 1, Definition: completed, Current: true, PassStands: true, Decision: "pass"}}}
				if l.unfinishedKey == "" {
					return snapshot
				}
				// Before the take the unfinished task reads ready; after it, Dispatch shows the granted attempt ready to
				// launch under the team run the daemon named in its take.
				unfinished := dispatch.WorkflowTask{ID: "unfinished", BlockID: l.unfinishedKey, Role: "reviewer", Agent: "local-worker", Needs: []string{}}
				plan.Tasks = append(plan.Tasks, unfinished)
				slot := dispatch.WorkflowTaskSlot{ID: unfinished.ID, Key: l.unfinishedKey, Role: unfinished.Role, ReadinessRevision: snapshot.Revision, Ready: open && admittingMembers.Load()}
				if team := unfinishedTeam.Load(); team != nil {
					slot.Ready, slot.TeamRun, slot.Attempt, slot.LaunchReady = false, *team, l.unfinishedAttempt, open
					snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: l.unfinishedAttempt, Task: unfinished.ID,
						TaskKey: l.unfinishedKey, TeamRun: *team, PlanID: plan.ID, PlanVersion: 1, Definition: unfinished, Current: true})
				}
				snapshot.Tasks = append(snapshot.Tasks, slot)
				return snapshot
			}
			// The leaf's first phase writes its own plan once it holds its slot. The fake accepts that write and counts
			// it, so a count before the design gate opens shows the leaf started early. A reopened ancestor writes no
			// plan: its plan in force, with its completed task, stands (R41).
			var leafPlans atomic.Int32
			cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
				for _, l := range levels {
					if req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+l.issue+"/tasks/"+l.completedKey+"/take" {
						t.Errorf("the daemon tried to take completed task %s on reopened %s", l.completedKey, l.issue)
						w.WriteHeader(http.StatusConflict)
						return true
					}
					if req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/api/v2/issues/"+l.issue+"/plans/") {
						t.Errorf("the daemon wrote a plan %s for reopened %s; its plan in force stands", req.URL.Path, l.issue)
						w.WriteHeader(http.StatusConflict)
						return true
					}
				}
				if unfinished := levels[1]; unfinished.unfinishedKey != "" {
					switch {
					case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+middle+"/tasks/"+unfinished.unfinishedKey+"/take":
						var take dispatch.TaskTake
						if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.TeamRun == "" {
							t.Errorf("decode the take of %s task %s: %+v, %v", middle, unfinished.unfinishedKey, take, err)
						}
						unfinishedTakes.Add(1)
						unfinishedTeam.Store(&take.TeamRun)
						if err := json.NewEncoder(w).Encode(dispatch.TaskGrant{Task: unfinished.unfinishedKey, Attempt: unfinished.unfinishedAttempt,
							TeamRun: take.TeamRun}); err != nil && !clientGone(req, err) {
							t.Errorf("encode the grant of %s task %s: %v", middle, unfinished.unfinishedKey, err)
						}
						return true
					case req.Method == http.MethodPut && strings.HasPrefix(req.URL.Path, "/api/v2/issues/"+middle+"/runs/"+unfinished.unfinishedAttempt+"/launches/"):
						unfinishedLaunches.Add(1)
						if err := json.NewEncoder(w).Encode(report.Confirmation{ReportWriteRoute: report.DurableWriteRoute,
							Placement: &report.Placement{Workspace: "issue", PlaceKey: middle}}); err != nil && !clientGone(req, err) {
							t.Errorf("encode the launch confirmation of %s attempt %s: %v", middle, unfinished.unfinishedAttempt, err)
						}
						return true
					}
				}
				if id, planned := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"+leaf+"/plans/"); planned && req.Method == http.MethodPut {
					var written dispatch.TaskPlanWrite
					if err := json.NewDecoder(req.Body).Decode(&written); err != nil {
						t.Errorf("decode the plan write of %s: %v", leaf, err)
					}
					leafPlans.Add(1)
					if err := json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: id, Source: written.Source, Generation: int64(written.Generation)}); err != nil && !clientGone(req, err) {
						t.Errorf("encode the plan of %s: %v", leaf, err)
					}
					return true
				}
				r.board.mu.Lock()
				var snapshot dispatch.WorkflowSnapshot
				switch {
				case cutoverSnapshot(req, root):
					snapshot = snapshotOf(levels[0], nil)
				case cutoverSnapshot(req, middle):
					snapshot = snapshotOf(levels[1], &dispatch.WorkflowTaskReference{Issue: root, TaskKey: levels[0].childTaskKey})
				case cutoverSnapshot(req, leaf):
					status := r.board.issues[leaf].status
					open := status != record.DoneStatus
					snapshot = dispatch.WorkflowSnapshot{Issue: leaf, Project: r.cfg.Project, Revision: r.board.lastSeq(leaf), Open: open, Status: status,
						Labeled: true, Parent: &dispatch.WorkflowTaskReference{Issue: middle, TaskKey: levels[1].childTaskKey},
						Admission: dispatch.WorkflowAdmission{Eligible: open && admittingMembers.Load(), Rank: new("C1"), BlockedBy: []string{}}}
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

			// The person's write, as Dispatch commits it: the leaf's issue.updated at its 3 and its child.status on the
			// middle issue at 3; then for each closed ancestor, nearest first, the rule's issue.updated, its child.status on
			// that ancestor's parent, and its comment (core's issue write: queueChildStatusEvent, then
			// queueReopenAboveEvents). The middle issue takes 4 and 5, the root 3, 4 and 5.
			actor := map[string]any{"kind": "user", "id": "a-person"}
			leafPayload := reopenIssuePayload(leaf, "todo", middle, true, 3)
			leafPayload["ancestors"] = []string{middle, root}
			reopenedBy := func(key string) map[string]any {
				return map[string]any{"body": "Dispatch moved this issue from `done` to `in_progress` in the write that reopened " + leaf + " below it.", "anchor": nil}
			}
			moves := []struct {
				key   string
				event json.RawMessage
			}{
				{leaf, reopenEvent(r.freshID(), leaf, 3, "issue.updated", actor, leafPayload)},
				{middle, reopenEvent(r.freshID(), middle, 3, "child.status", actor, map[string]any{"child_key": leaf, "from": record.DoneStatus, "to": "todo"})},
				{middle, reopenEvent(r.freshID(), middle, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(middle, "in_progress", root, true, 4))},
				{root, reopenEvent(r.freshID(), root, 3, "child.status", parentStatusRuleActor, map[string]any{"child_key": middle, "from": record.DoneStatus, "to": "in_progress"})},
				{middle, reopenEvent(r.freshID(), middle, 5, "comment.created", parentStatusRuleActor, reopenedBy(middle))},
				{root, reopenEvent(r.freshID(), root, 4, "issue.updated", parentStatusRuleActor, reopenIssuePayload(root, "in_progress", "", true, 4))},
				{root, reopenEvent(r.freshID(), root, 5, "comment.created", parentStatusRuleActor, reopenedBy(root))},
			}
			commit := func() {
				r.board.place(leaf, "todo", middle, true)
				r.board.place(middle, "in_progress", root, true)
				r.board.place(root, "in_progress", "", true)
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
			if !tc.missed {
				commit()
				publish := func(ofMiddle bool) uint64 {
					var last uint64
					for _, move := range moves {
						if tc.middleFirst && (move.key == middle) != ofMiddle {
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
						last = r.publishEnvelope(subject, dispatchEnvelope(subject, header.ID, move.event))
					}
					return last
				}
				middleThrough := publish(true)
				if tc.middleFirst {
					// The daemon takes every event of the middle issue, the rule's move of it included, while the root stands
					// closed in its record; only then does the bus deliver the leaf's and the root's events. The Dispatch
					// consumer acknowledges an event once the daemon has applied it (TestTaskIssueQueueAcknowledgesCoalescedHintsAfterApplication),
					// so its acknowledgement floor past the middle issue's last event marks that the daemon took them.
					r.handled(middleThrough)
					publish(false)
				}
			}

			reentered := func() bool {
				gotRoot, gotMiddle, gotLeaf := readIssue(t, r.st.Pool(), root), readIssue(t, r.st.Pool(), middle), readIssue(t, r.st.Pool(), leaf)
				if tc.formerRoot {
					return gotRoot.Generation == closedRoot.Generation+1 && gotMiddle.Generation > closedMiddle.Generation &&
						gotLeaf.Generation > closedLeaf.Generation && gotMiddle.Tree == root && gotLeaf.Tree == root &&
						gotLeaf.Status == "todo" && taskAdmissionSlot(t.Context(), t, r, root)
				}
				return gotRoot.Generation == closedRoot.Generation+1 && gotMiddle.Generation == closedMiddle.Generation+1 &&
					gotLeaf.Generation == closedLeaf.Generation+1 && taskAdmissionSlot(t.Context(), t, r, root)
			}
			held := testwait.Holds(45*time.Second, 100*time.Millisecond, reentered)
			gotRoot, gotMiddle, gotLeaf := readIssue(t, r.st.Pool(), root), readIssue(t, r.st.Pool(), middle), readIssue(t, r.st.Pool(), leaf)
			if !held || gotRoot.Status != "in_progress" || gotRoot.ReadmittedSeq != 4 ||
				gotMiddle.Tree != root || gotMiddle.Phase == phase.Done || gotMiddle.Status != "in_progress" || gotMiddle.ReadmittedSeq != 4 ||
				gotLeaf.Tree != root || gotLeaf.Phase != phase.Admitted || gotLeaf.Status != "todo" {
				t.Fatalf("after the reopen: root %s/%s (Dispatch %s) generation %d at %d, re-admitted at %d; middle %s/%s (Dispatch %s) generation %d at %d in tree %s, re-admitted at %d; "+
					"leaf %s/%s (Dispatch %s) generation %d at %d in tree %s; slots %v; want the root at generation %d, in_progress, re-admitted at 4 and holding a slot, "+
					"the middle issue at generation %d, in_progress, not done, in tree %s, re-admitted on the rule's move at 4, and the leaf re-entered at generation %d\nlog:\n%s",
					gotRoot.Phase, gotRoot.Status, gotRoot.DispatchStatus, gotRoot.Generation, gotRoot.LastDispatchSeq, gotRoot.ReadmittedSeq,
					gotMiddle.Phase, gotMiddle.Status, gotMiddle.DispatchStatus, gotMiddle.Generation, gotMiddle.LastDispatchSeq, gotMiddle.Tree, gotMiddle.ReadmittedSeq,
					gotLeaf.Phase, gotLeaf.Status, gotLeaf.DispatchStatus, gotLeaf.Generation, gotLeaf.LastDispatchSeq, gotLeaf.Tree,
					slotHolders(t, r.st.Pool()), closedRoot.Generation+1, closedMiddle.Generation+1, root, closedLeaf.Generation+1, r.logs.String())
			}
			for _, key := range []string{root, middle} {
				if queued := outboxWrites(t, r.st.Pool(), key, record.OutboxKindDispatchStatus); queued != 0 {
					t.Fatalf("the daemon queued %d status writes of %s; an active issue keeps its place without moving its status again (R48)", queued, key)
				}
			}
			// With the gate open, the leaf and the middle issue each take a slot, the leaf writes its plan, and both start,
			// within the first passes after the root's re-admission; the shut gate must hold both through this window.
			startedEarly := func() bool {
				return taskAdmissionSlot(t.Context(), t, r, leaf) || taskAdmissionSlot(t.Context(), t, r, middle) || r.board.wrote(leaf, "in_progress") || leafPlans.Load() != 0 ||
					unfinishedTakes.Load() != 0 ||
					slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
						return call.Method == "Spawn" && (call.Spec.Issue == leaf || call.Spec.Issue == middle)
					})
			}
			if testwait.Holds(5*time.Second, 100*time.Millisecond, startedEarly) {
				t.Fatalf("leaf %s or middle issue %s took a slot, wrote a plan or started before the design gate of %s opened; slots %v\nlog:\n%s",
					leaf, middle, root, slotHolders(t, r.st.Pool()), r.logs.String())
			}
			admittingMembers.Store(true)
			register(root, spec)
			testwait.WithinPolling(t, testwait.Bounded(t, 45*time.Second, time.Second), testwait.Poll,
				"the reopened leaf to receive its slot after the design gate opens", func() bool {
					return taskAdmissionSlot(t.Context(), t, r, leaf)
				})
			testwait.WithinPolling(t, testwait.Bounded(t, 45*time.Second, time.Second), testwait.Poll,
				"the reopened middle issue to receive its slot after the design gate opens", func() bool {
					return taskAdmissionSlot(t.Context(), t, r, middle)
				})
			// R41: the reopened middle issue needs admission, as an admitted child does: once the gate opens its start
			// runs its architect, with no status write (checked above), and no implementer for its completed task.
			testwait.WithinPolling(t, testwait.Bounded(t, 45*time.Second, time.Second), testwait.Poll,
				"the reopened middle issue's architect to start after the design gate opens", func() bool {
					return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
						return call.Method == "Spawn" && call.Spec.Issue == middle && call.Spec.Role == claim.RoleArchitect
					})
				})
			if queued := outboxWrites(t, r.st.Pool(), middle, record.OutboxKindDispatchStatus); queued != 0 {
				t.Fatalf("the daemon queued %d status writes of %s at its start; an active issue keeps its place without moving its status again (R48)", queued, middle)
			}
			if slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
				return call.Method == "Spawn" && (call.Spec.Issue == root || call.Spec.Issue == middle) && call.Spec.Role == claim.RoleImplementer
			}) {
				t.Fatalf("a reopened ancestor spawned an implementer for its completed task")
			}
			if !tc.formerRoot {
				return
			}
			// U2 positive control: the middle issue's unfinished task starts. Dispatch receives the take of that task,
			// then the launch confirmation of the attempt it granted, and the daemon spawns the task's reviewer for
			// the middle issue. Without this, a run in which no task of the middle issue starts would pass the checks
			// above that no completed task reran.
			testwait.WithinPolling(t, testwait.Bounded(t, 45*time.Second, time.Second), testwait.Poll,
				"the former middle issue's unfinished task to be taken from Dispatch", func() bool {
					return unfinishedTakes.Load() != 0
				})
			testwait.WithinPolling(t, testwait.Bounded(t, 45*time.Second, time.Second), testwait.Poll,
				"the former middle issue's unfinished task to start its reviewer", func() bool {
					return unfinishedLaunches.Load() != 0 && slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
						return call.Method == "Spawn" && call.Spec.Issue == middle && call.Spec.Role == claim.RoleReviewer
					})
				})
		})
	}
}
