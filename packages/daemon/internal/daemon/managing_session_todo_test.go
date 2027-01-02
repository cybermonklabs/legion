package daemon

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const managingSession = "ses-root-architect"

var (
	managingActor   = map[string]any{"kind": "session", "id": managingSession, "proven": true}
	personActor     = map[string]any{"kind": "user", "id": "a-person"}
	controllerActor = map[string]any{"kind": "session", "id": "ses-controller", "proven": true}
)

func decodedChildMove(t *testing.T, actor map[string]any, status, statusRole string, seq int64) intake.DispatchIssue {
	t.Helper()
	now := time.Now().UTC()
	payload := map[string]any{"key": doorChild, "status": status, "title": doorChild, "parent": doorRoot, "rank": "V",
		"resolved_repo": "acme/widgets", "created_at": now, "changed": []string{"status"}, "ancestors": []string{doorRoot},
		"status_rights": true}
	if statusRole != "" {
		payload["status_role"] = statusRole
	}
	raw, err := json.Marshal(map[string]any{"id": seq, "seq": seq, "issue_key": doorChild, "notify": true,
		"type": "issue.updated", "created_at": now, "actor": actor, "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", doorChild, raw)
	issue, ok := fact.(intake.DispatchIssue)
	if err != nil || !ok || issue.DaemonActor || !issue.StatusChanged {
		t.Fatalf("decode the %s move of %s: %+v, %v", status, doorChild, fact, err)
	}
	return issue
}

// nextChildSeq is the revision Dispatch gives the child's next move: the one after every event on
// its log, the daemon's own status writes among them.
func nextChildSeq(rig *childArchitectRig) int64 { return rig.board.revision(doorChild) + 1 }

func runningChild(t *testing.T, taskSync bool) *childArchitectRig {
	t.Helper()
	rig := newChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	if got := readIssue(t, rig.pool, doorChild); got == nil || !record.InWorkflow(*got) {
		t.Fatalf("premise: the released child stands %+v, want it in the workflow", got)
	}
	return rig
}

func (r *childArchitectRig) move(id string, fact intake.DispatchIssue) {
	r.t.Helper()
	r.dispatch.issue = childAt(fact.Status, fact.Seq)
	r.apply(id, fact)
	r.drain()
}

var managingRoutes = map[bool]string{false: "workflow_route", true: "task_synchronize"}

// TestAManagingSessionsTodoReentersTheChildItParkedOnce: R35 lets the managing architect move its
// child from backlog to todo after its own park. Dispatch commits that todo with the session as its
// actor and no status_role, and the daemon follows it: the child re-enters at its next generation,
// and the daemon writes no backlog back. A redelivered, listed or later replayed todo re-enters
// nothing more, also after the child has been parked again.
func TestAManagingSessionsTodoReentersTheChildItParkedOnce(t *testing.T) {
	t.Parallel()
	for _, taskSync := range []bool{false, true} {
		t.Run(managingRoutes[taskSync], func(t *testing.T) {
			t.Parallel()
			rig := runningChild(t, taskSync)

			rig.move("managing-park", decodedChildMove(t, managingActor, "backlog", "managing_parent", nextChildSeq(rig)))
			parked := readIssue(t, rig.pool, doorChild)
			if parked.Phase != phase.Done || parked.Status != "backlog" || parked.StoppedBy != "" {
				t.Fatalf("premise: the managing park left the child %s/%s stopped by %q, want done/backlog with no mark", parked.Phase, parked.Status, parked.StoppedBy)
			}

			writes := len(rig.dispatch.statuses)
			todo := decodedChildMove(t, managingActor, "todo", "", nextChildSeq(rig))
			rig.move("managing-todo", todo)
			child := readIssue(t, rig.pool, doorChild)
			if !record.InWorkflow(*child) || child.Generation != parked.Generation+1 {
				t.Fatalf("the managing session's todo left the child %s/%s at generation %d; want it re-entered at generation %d",
					child.Phase, child.Status, child.Generation, parked.Generation+1)
			}
			if back := rig.dispatch.statuses[writes:]; slices.Contains(back, "backlog") {
				t.Fatalf("after the managing session's todo the daemon wrote statuses %v, want no backlog", back)
			}

			rig.move("managing-todo-redelivered", todo)
			rig.move("managing-todo-listed", intake.ObservedIssue(childAt("todo", todo.Seq)))
			if got := readIssue(t, rig.pool, doorChild); got.Generation != child.Generation || !record.InWorkflow(*got) {
				t.Fatalf("a redelivered and a listed todo left the child %s/%s at generation %d, want generation %d kept", got.Phase, got.Status, got.Generation, child.Generation)
			}

			parkAgain := decodedChildMove(t, managingActor, "backlog", "managing_parent", nextChildSeq(rig))
			rig.move("managing-park-again", parkAgain)
			again := readIssue(t, rig.pool, doorChild)
			if again.Phase != phase.Done || again.Status != "backlog" {
				t.Fatalf("premise: the second managing park left the child %s/%s, want done/backlog", again.Phase, again.Status)
			}
			rig.move("managing-todo-replayed", todo)
			if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Done || got.Status != "backlog" || got.Generation != again.Generation {
				t.Fatalf("the replayed todo at %d moved the child parked again at %d to %s/%s at generation %d, want it parked at generation %d",
					todo.Seq, parkAgain.Seq, got.Phase, got.Status, got.Generation, again.Generation)
			}
		})
	}
}

// TestAManagingSessionsTodoNeitherUndoesAnotherStopNorRestartsARunningChild: R35's managing
// architect cannot undo a stop that a person or the controller made, so the child they parked stays
// held on its todo; and the todo of a running child is kept as Dispatch's status while the run goes on.
func TestAManagingSessionsTodoNeitherUndoesAnotherStopNorRestartsARunningChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		park func(*testing.T, *childArchitectRig) intake.DispatchIssue
	}{
		{name: "a person's park", park: func(t *testing.T, rig *childArchitectRig) intake.DispatchIssue {
			return decodedChildMove(t, personActor, "backlog", "", nextChildSeq(rig))
		}},
		{name: "the controller's park", park: func(t *testing.T, rig *childArchitectRig) intake.DispatchIssue {
			return decodedChildMove(t, controllerActor, "backlog", string(claim.RoleController), nextChildSeq(rig))
		}},
		{name: "a running child"},
	} {
		for _, taskSync := range []bool{false, true} {
			t.Run(tc.name+"/"+managingRoutes[taskSync], func(t *testing.T) {
				t.Parallel()
				rig := runningChild(t, taskSync)
				if tc.park != nil {
					rig.move("park", tc.park(t, rig))
					if held := readIssue(t, rig.pool, doorChild); held.StoppedBy != doorChild || held.Phase != phase.Done {
						t.Fatalf("premise: %s left the child %s/%s stopped by %q, want done and held by its own stop", tc.name, held.Phase, held.Status, held.StoppedBy)
					}
				}
				before := readIssue(t, rig.pool, doorChild)
				rig.move("managing-todo", decodedChildMove(t, managingActor, "todo", "", nextChildSeq(rig)))
				got := readIssue(t, rig.pool, doorChild)
				if got.Generation != before.Generation || got.Phase != before.Phase || got.StoppedBy != before.StoppedBy {
					t.Fatalf("after %s the managing session's todo moved the child from %s at generation %d stopped by %q to %s at generation %d stopped by %q; want it kept",
						tc.name, before.Phase, before.Generation, before.StoppedBy, got.Phase, got.Generation, got.StoppedBy)
				}
			})
		}
	}
}

// TestR35ManagingSessionTodoReachesChildReentry is FEATURE-TREE's real-decoder probe of R35 gap 3
// (Dispatch artifact feature-tree-e6-probes-r35-gap3-8b, r35_daemon_probe_test.go). The probe checks
// the child's re-entry and the daemon's status writes, not a resume of the architect's session.
func TestR35ManagingSessionTodoReachesChildReentry(t *testing.T) {
	rig := newChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	if readIssue(t, rig.pool, doorChild).Status == "backlog" {
		t.Fatal("the initial child must run")
	}

	const manager = "ses-root-architect"
	apply := func(id, status, parkRole string, seq int64) {
		t.Helper()
		rig.dispatch.issue = childAt(status, seq)
		now := time.Now().UTC()
		raw, err := json.Marshal(map[string]any{
			"id": seq, "seq": seq, "issue_key": doorChild, "notify": true, "type": "issue.updated", "created_at": now,
			"actor": map[string]any{"kind": "session", "id": manager, "proven": true},
			"payload": map[string]any{
				"key": doorChild, "status": status, "title": doorChild, "parent": doorRoot,
				"rank": "V", "resolved_repo": "acme/widgets", "created_at": now,
				"changed": []string{"status"}, "ancestors": []string{doorRoot}, "status_rights": true,
				"status_role": parkRole,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		fact, _, err := intake.DecodeDispatchEvent("LEGION", doorChild, raw)
		issue, ok := fact.(intake.DispatchIssue)
		if err != nil || !ok || issue.ActorSession != manager || issue.DaemonActor || !issue.StatusChanged {
			t.Fatalf("decode the managing session's %s event: %+v, %v", status, fact, err)
		}
		rig.apply(id, issue)
	}

	apply("managing-parent-park", "backlog", "managing_parent", nextChildSeq(rig))
	rig.drain()
	parked := readIssue(t, rig.pool, doorChild)
	if parked.Status != "backlog" || parked.Phase != phase.Done {
		t.Fatalf("the managing-session park did not stop the child: status %s, phase %s", parked.Status, parked.Phase)
	}

	writes := len(rig.dispatch.statuses)
	apply("managing-parent-todo", "todo", "", nextChildSeq(rig))
	rig.drain()
	child := readIssue(t, rig.pool, doorChild)
	if !record.InWorkflow(*child) || child.Generation != parked.Generation+1 || slices.Contains(rig.dispatch.statuses[writes:], "backlog") {
		t.Fatalf("managing-session Todo: child %s in %s at generation %d (parked at %d), daemon status writes %v",
			child.Status, child.Phase, child.Generation, parked.Generation, rig.dispatch.statuses[writes:])
	}
}
