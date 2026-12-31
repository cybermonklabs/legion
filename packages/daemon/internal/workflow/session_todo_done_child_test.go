package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func doneChildTodoBy(by string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: "todo", Title: waitChild, Parent: waitRoot,
		Rank: "V", ResolvedRepo: waitRepo, ClaimKnown: true, StatusChanged: true}
	if by == "person" {
		fact.PersonActor = "a-person"
	} else {
		fact.ActorSession = by
	}
	return fact
}

func sessionTodoRig(t *testing.T, taskSync bool, at phase.Phase, status string) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, at, status)
	seedArchitectClaim(t, rig.pool, waitRoot)
	return rig
}

var sessionTodoRoutes = map[bool]string{false: "workflow_route", true: "task_synchronize"}

// TestATreeArchitectSessionsTodoOfAChildInPhaseDoneTakesThePathOfAPersonsTodo: Dispatch alone
// commits the status and checks the writer's right to it (R35), so the todo it committed on a child
// that does not run re-enters the child, whether a person, the session of the tree's architect or a
// session with no claim in the tree wrote it. A child parked in backlog and a closed child both
// re-enter at the next generation.
func TestATreeArchitectSessionsTodoOfAChildInPhaseDoneTakesThePathOfAPersonsTodo(t *testing.T) {
	t.Parallel()
	for _, taskSync := range []bool{false, true} {
		for _, status := range []string{"backlog", record.DoneStatus} {
			for _, by := range []string{"person", "session-architect", "session-outside"} {
				t.Run(sessionTodoRoutes[taskSync]+"/"+status+"/"+by, func(t *testing.T) {
					t.Parallel()
					rig := sessionTodoRig(t, taskSync, phase.Done, status)
					before := rig.issue(waitChild)
					if record.InWorkflow(before) {
						t.Fatalf("the seeded %s stands in the workflow at %s with status %s, want a child that does not run", waitChild, before.Phase, before.Status)
					}
					rig.fact(doneChildTodoBy(by, before.LastDispatchSeq+1))
					got := rig.issue(waitChild)
					if got.Generation != waitGeneration+1 || got.Phase != phase.Admitted || got.Status != "todo" {
						t.Fatalf("%s's todo left the %s %s at generation %d, phase %s, status %s; want its re-entry at generation %d, admitted, todo",
							by, status, waitChild, got.Generation, got.Phase, got.Status, waitGeneration+1)
					}
				})
			}
		}
	}
}

// TestATreeArchitectSessionsStatusThatNeedsNoReentryIsKept: the session's todo undoes no stop that
// holds the child (a person's or the controller's park marks it); a running child keeps its run;
// a done root does not re-enter as a child does; and a status other than todo on a done child
// re-enters nothing. Each keeps Dispatch's status as written.
func TestATreeArchitectSessionsStatusThatNeedsNoReentryIsKept(t *testing.T) {
	t.Parallel()
	for _, taskSync := range []bool{false, true} {
		for _, tc := range []struct {
			name, key, wrote string
			at               phase.Phase
			status           string
			held             bool
		}{
			{name: "a child held by its own park", key: waitChild, wrote: "todo", at: phase.Done, status: "backlog", held: true},
			{name: "a running child", key: waitChild, wrote: "todo", at: phase.Implementing, status: "in_progress"},
			{name: "a done root", key: waitRoot, wrote: "todo", at: phase.Done, status: record.DoneStatus},
			{name: "in_progress on a parked child", key: waitChild, wrote: "in_progress", at: phase.Done, status: "backlog"},
		} {
			t.Run(sessionTodoRoutes[taskSync]+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				if tc.key == waitRoot {
					rig.seedRoot(tc.at, tc.status)
				} else {
					rig.seedRoot(phase.Implementing, "in_progress")
					rig.seedChild(waitChild, tc.at, tc.status)
				}
				seedArchitectClaim(t, rig.pool, waitRoot)
				if tc.held {
					seedRecord(t, rig.pool, func(tx pgx.Tx) error {
						_, err := tx.Exec(t.Context(), "update issues set stopped_by = key where key = $1", tc.key)
						return err
					})
				}
				before := rig.issue(tc.key)
				fact := doneChildTodoBy("session-architect", before.LastDispatchSeq+1)
				fact.Status = tc.wrote
				if tc.key == waitRoot {
					fact.Key, fact.Title, fact.Parent, fact.Rank = waitRoot, "root", "", "U"
				}
				rig.fact(fact)
				got := rig.issue(tc.key)
				if got.Generation != before.Generation || got.Phase != before.Phase || got.Status != before.Status || got.StoppedBy != before.StoppedBy {
					t.Fatalf("the session's %s moved %s from %s/%s at generation %d stopped by %q to %s/%s at generation %d stopped by %q; want it kept",
						tc.wrote, tc.name, before.Phase, before.Status, before.Generation, before.StoppedBy, got.Phase, got.Status, got.Generation, got.StoppedBy)
				}
				if got.DispatchStatus != tc.wrote {
					t.Fatalf("the session's %s left Dispatch's status of %s recorded as %q, want %s", tc.wrote, tc.name, got.DispatchStatus, tc.wrote)
				}
			})
		}
	}
}

// TestAStatusOfAWorkerStillInTheTreeItsIssueLeftKeepsTheIssueInTheLine: an issue that became the root of its own tree
// waits in the line at todo while its worker, whose claim names the old tree until its turn ends, writes another
// status on it. The worker is an agent of the issue, so the issue stays in the line; a session with no claim of it
// moves it out.
func TestAStatusOfAWorkerStillInTheTreeItsIssueLeftKeepsTheIssueInTheLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session, left string
	}{
		{name: "its worker", session: "session-worker", left: "todo"},
		{name: "a session with no claim of it", session: "session-outside", left: "needs_review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Admitted, "todo")
			token, err := claim.NewToken("legion", waitRoot, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', 'LEGION-900', $2, 'implementer', 1, 'session-worker', '', 'working', 0, 0, 0, 0)`, string(token), waitRoot); err != nil {
				t.Fatal(err)
			}
			fact := doneChildTodoBy(tc.session, rig.issue(waitRoot).LastDispatchSeq+1)
			fact.Key, fact.Title, fact.Parent, fact.Rank, fact.Status = waitRoot, "root", "", "U", "needs_review"
			rig.fact(fact)
			if got := rig.issue(waitRoot); got.Status != tc.left || got.DispatchStatus != "needs_review" {
				t.Fatalf("after needs_review by %s the issue is at %s, with Dispatch's status %s; want %s and needs_review",
					tc.name, got.Status, got.DispatchStatus, tc.left)
			}
		})
	}
}
