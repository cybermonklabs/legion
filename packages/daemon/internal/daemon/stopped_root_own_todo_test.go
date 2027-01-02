package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stopped root resumes only on a person's todo after the stop that holds it, and a later stop holds
// it again (INFRA-3570 R36). On the task route only the issue worker's custody write clears that stop
// (applyTaskLifecycle), so these tests hold both halves of the rule to the custody write: a todo whose
// event never arrives reaches it from the read that shows it, and it folds the root's own log from that
// todo.

// TestAStoppedRootsTodoWhoseEventNeverArrivesReachesTheCustodyWrite: a person's backlog stops the
// running root, the person moves it back to todo and then edits it, and the stream never delivers the
// todo. The read that first shows the todo must hand it to the custody write as its own event: the
// snapshot reload that the edit's notification runs (recoverMissedTaskStop), also where the stop holds
// with no recorded sequence, and the task admission's listing where it shows the root under a new
// parent, which is no stop, also for a root with a Dispatch parent outside its tree, or at a later
// in_progress. Else the edit's sequence passes the todo, or a listing applies the todo with the stop kept,
// and the root stays stopped at its old generation for ever. The root resumes once, at that todo, and
// the late notifications change nothing. The control delivers the todo's notification.
func TestAStoppedRootsTodoWhoseEventNeverArrivesReachesTheCustodyWrite(t *testing.T) {
	t.Parallel()
	retitle := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		return rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" })
	}
	reparent := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		parent := backlogStopWaiting
		return rig.client.move(t, backlogStopRoot, "parent", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Parent = &parent })
	}
	inProgress := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		return rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("in_progress"))
	}
	exec := func(sql string, args ...any) func(*testing.T, *backlogStopRig) {
		return func(t *testing.T, rig *backlogStopRig) {
			if _, err := rig.w.pool.Exec(t.Context(), sql, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A stop applied before stop_seq holds the root at sequence 0, which the custody write proves from
	// the root's own log; a root whose Dispatch parent is outside its Legion tree records that parent.
	noStopSeq := exec(`update issues set stop_seq = 0 where key = $1`, backlogStopRoot)
	dispatchParent := exec(`update issues set parent = $2 where key = $1`, backlogStopRoot, "CAPTURE-969")
	// A root that began has its handout recorded, so its todo asks for its history (TaskRootNeedsHistory).
	began := exec(`update issues set handout_seq = 1 where key = $1`, backlogStopRoot)
	pass := func(t *testing.T, rig *backlogStopRig, _, _ intake.DispatchIssue) { rig.pass(t) }
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *backlogStopRig)
		later func(*testing.T, *backlogStopRig) intake.DispatchIssue
		read  func(t *testing.T, rig *backlogStopRig, todo, later intake.DispatchIssue)
	}{
		{name: "control: the todo's notification arrives", later: retitle, read: func(t *testing.T, rig *backlogStopRig, todo, _ intake.DispatchIssue) {
			rig.receive(t, todo)
		}},
		{name: "the retitle's notification alone arrives", later: retitle, read: func(t *testing.T, rig *backlogStopRig, _, later intake.DispatchIssue) {
			rig.receive(t, later)
		}},
		{name: "the task admission's listing under a new parent", later: reparent, read: pass},
		{name: "the task admission's listing under a new parent of a root with a Dispatch parent", setup: dispatchParent, later: reparent, read: pass},
		{name: "the task admission's listing at a later in_progress", later: inProgress, read: pass},
		{name: "the retitle's notification alone arrives at a stop with no recorded sequence", setup: noStopSeq, later: retitle,
			read: func(t *testing.T, rig *backlogStopRig, _, later intake.DispatchIssue) { rig.receive(t, later) }},
		{name: "the retitle's notification alone arrives for a root that began", setup: began, later: retitle,
			read: func(t *testing.T, rig *backlogStopRig, _, later intake.DispatchIssue) { rig.receive(t, later) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot || stopped.StopSeq == 0 {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself at that event's sequence", backlogStopRoot, stopped)
			}
			if tc.setup != nil {
				tc.setup(t, rig)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			later := tc.later(t, rig)
			tc.read(t, rig, todo, later)
			got := readIssue(t, rig.w.pool, backlogStopRoot)
			if got.StoppedBy != "" || got.Generation != stopped.Generation+1 || got.ReadmittedSeq != todo.Seq {
				t.Fatalf("%s after its person's todo at %d and an edit at %d stands at %s/%s, sequence %d, generation %d, re-admitted at %d, stopped by %q; "+
					"want it resumed once by that todo at generation %d with no stop", backlogStopRoot, todo.Seq, later.Seq, got.Phase, got.Status,
					got.LastDispatchSeq, got.Generation, got.ReadmittedSeq, got.StoppedBy, stopped.Generation+1)
			}
			rig.receive(t, todo)
			rig.receive(t, later)
			if late := readIssue(t, rig.w.pool, backlogStopRoot); late.StoppedBy != "" || late.Generation != stopped.Generation+1 {
				t.Fatalf("%s after the late notifications stands at generation %d, stopped by %q; want generation %d with no stop",
					backlogStopRoot, late.Generation, late.StoppedBy, stopped.Generation+1)
			}
		})
	}
}

// TestAStopAfterAStoppedRootsTodoInItsOwnLogHoldsItAgain: a person's backlog stops the running root,
// and the person then moves it back to todo and stops it again, by a backlog or by removing the Legion
// label (INFRA-3570 R36). Dispatch already holds those later moves when the todo reaches the custody
// write, by its notification or from a listing, so the custody write must fold the root's own log from
// that todo (ownStopAfterTodo): a todo that a later stop follows resumes nothing, and the root runs
// again once, on a todo after the last stop, or not at all. A resume on the first todo would start the
// root that the person stopped again, and would let a run begin at a sequence that the later stop's
// notices to its descendants no longer outdate. The control has an in_progress after the todo, which
// is no stop: the todo resumes the root.
func TestAStopAfterAStoppedRootsTodoInItsOwnLogHoldsItAgain(t *testing.T) {
	t.Parallel()
	const unlabel = "remove the Legion label"
	for _, tc := range []struct {
		name string
		// later are the person's moves after the todo, in order: a status, or unlabel.
		later []string
		// listed says the task admission's listing reads them first, and no notification arrives.
		listed bool
		// resumes is the todo the root resumes at, counted from 1; zero says it stays stopped.
		resumes int
	}{
		{name: "control: an in_progress after the todo is no stop", later: []string{"in_progress"}, resumes: 1},
		{name: "a backlog after the todo, then a todo", later: []string{"backlog", "todo"}, resumes: 2},
		{name: "a backlog after the todo, then a todo, which the task admission's listing reads first", later: []string{"backlog", "todo"}, listed: true, resumes: 2},
		{name: "a removal of the Legion label after the todo", later: []string{unlabel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot || stopped.StopSeq == 0 {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself at that event's sequence", backlogStopRoot, stopped)
			}
			moves := []intake.DispatchIssue{rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))}
			for _, later := range tc.later {
				if later == unlabel {
					moves = append(moves, rig.client.move(t, backlogStopRoot, "labels", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.HandedOver = false }))
					continue
				}
				moves = append(moves, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(later)))
			}
			var todos []int64
			for _, move := range moves {
				if move.Status == "todo" && move.StatusChanged {
					todos = append(todos, move.Seq)
				}
			}
			if tc.listed {
				rig.pass(t)
			} else {
				for _, move := range moves {
					rig.receive(t, move)
				}
			}
			got := readIssue(t, rig.w.pool, backlogStopRoot)
			if tc.resumes == 0 {
				if got.StoppedBy != backlogStopRoot || got.Generation != stopped.Generation {
					t.Fatalf("%s after its person's todo at %d and a later stop stands at %s/%s, generation %d, stopped by %q; "+
						"want it never resumed: stopped by itself at generation %d", backlogStopRoot, todos[0], got.Phase, got.Status, got.Generation,
						got.StoppedBy, stopped.Generation)
				}
				return
			}
			if want := todos[tc.resumes-1]; got.StoppedBy != "" || got.Generation != stopped.Generation+1 || got.ReadmittedSeq != want {
				t.Fatalf("%s after its person's moves %v (todos at %v) stands at %s/%s, generation %d, re-admitted at %d, stopped by %q; "+
					"want it resumed once, by the todo at %d after the last stop, at generation %d with no stop", backlogStopRoot, tc.later, todos,
					got.Phase, got.Status, got.Generation, got.ReadmittedSeq, got.StoppedBy, want, stopped.Generation+1)
			}
		})
	}
}

// TestOnlyAPersonsMissedTodoResumesAStoppedRootPastALaterMove: a person's backlog stops the root, and
// the person moves it back to todo and then on: closed, to in_progress, or under a parent. No
// notification arrives in time. A close after the todo leaves the root closed. The other moves are no
// stop, so the todo resumes the root once, whichever read shows it: the task admission's listing, the
// reload a later retitle runs, or the todo's delivered notification. In the controls no person set todo
// after the backlog: an in_progress or a parent alone, or a todo the daemon wrote on its own account,
// leaves the root stopped.
func TestOnlyAPersonsMissedTodoResumesAStoppedRootPastALaterMove(t *testing.T) {
	t.Parallel()
	person := backlogStopPerson
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(backlogStopRoot)}
	reparent := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		parent := backlogStopWaiting
		return rig.client.move(t, backlogStopRoot, "parent", person, func(summary *dispatch.IssueSummary) { summary.Parent = &parent })
	}
	to := func(status string) func(*testing.T, *backlogStopRig) intake.DispatchIssue {
		return func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
			return rig.client.move(t, backlogStopRoot, "status", person, backlogStopTo(status))
		}
	}
	for _, tc := range []struct {
		name  string
		begun bool
		// todo is who moves the root back to todo before the later move; nil says nobody does.
		todo  *dispatch.Actor
		later func(*testing.T, *backlogStopRig) intake.DispatchIssue
		// retitle adds a later retitle whose notification alone arrives; delivered delivers the todo's
		// and the later move's notifications in place of the listings.
		retitle, delivered bool
		resumes            bool
	}{
		{name: "a close after the todo", todo: &person, later: to(record.DoneStatus)},
		{name: "a begun root's in_progress after the todo", begun: true, todo: &person, later: to("in_progress"), resumes: true},
		{name: "a begun root's reparent after the todo", begun: true, todo: &person, later: reparent, resumes: true},
		{name: "a begun root's reparent after the todo, then the retitle's notification alone", begun: true, todo: &person, later: reparent, retitle: true, resumes: true},
		{name: "a begun root's reparent after the todo, both notifications delivered", begun: true, todo: &person, later: reparent, delivered: true, resumes: true},
		{name: "control: a begun root's in_progress alone", begun: true, later: to("in_progress")},
		{name: "control: a begun root's reparent alone", begun: true, later: reparent},
		{name: "control: a begun root's reparent after the daemon's own todo", begun: true, todo: &daemon, later: reparent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", person, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot || stopped.StopSeq == 0 {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself at that event's sequence", backlogStopRoot, stopped)
			}
			if tc.begun {
				if _, err := rig.w.pool.Exec(t.Context(), `update issues set handout_seq = 1 where key = $1`, backlogStopRoot); err != nil {
					t.Fatal(err)
				}
			}
			var todo intake.DispatchIssue
			if tc.todo != nil {
				todo = rig.client.move(t, backlogStopRoot, "status", *tc.todo, backlogStopTo("todo"))
			}
			later := tc.later(t, rig)
			switch {
			case tc.retitle:
				rig.receive(t, rig.client.move(t, backlogStopRoot, "title", person, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" }))
			case tc.delivered:
				rig.receive(t, todo)
				rig.receive(t, later)
			default:
				rig.pass(t)
				rig.pass(t)
			}
			got := readIssue(t, rig.w.pool, backlogStopRoot)
			if tc.resumes {
				if got.StoppedBy != "" || got.Generation != stopped.Generation+1 || got.ReadmittedSeq != todo.Seq {
					t.Fatalf("%s after its person's todo at %d and a later move at %d stands at %s/%s, generation %d, re-admitted at %d, stopped by %q; "+
						"want it resumed once by that todo at generation %d with no stop", backlogStopRoot, todo.Seq, later.Seq, got.Phase, got.Status,
						got.Generation, got.ReadmittedSeq, got.StoppedBy, stopped.Generation+1)
				}
				return
			}
			if got.Generation != stopped.Generation || tc.begun && got.StoppedBy != backlogStopRoot || !tc.begun && got.Status != record.DoneStatus {
				t.Fatalf("%s after a todo at %d and a later move at %d stands at %s/%s, generation %d, stopped by %q; "+
					"want generation %d, closed or still stopped by itself", backlogStopRoot, todo.Seq, later.Seq, got.Phase, got.Status,
					got.Generation, got.StoppedBy, stopped.Generation)
			}
		})
	}
}
