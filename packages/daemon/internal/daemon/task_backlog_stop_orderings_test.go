package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	backlogStopChild      = "CAPTURE-973"
	backlogStopGrandchild = "CAPTURE-974"
)

// Every production ordering of a child's park and its root's backlog leaves no stopped issue at work:
// an issue a stop marks leaves the workflow in the same step (R36, spec.md:305-307).
func TestBacklogStopNoOrderingLeavesAStoppedIssueAtWork(t *testing.T) {
	t.Parallel()
	rootBacklog := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		return rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
	}
	childPark := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		return rig.client.move(t, backlogStopChild, "status", backlogStopSession, backlogStopTo("backlog"))
	}
	listing := func(t *testing.T, rig *backlogStopRig, key string) {
		t.Helper()
		row, err := rig.client.IssueRow(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.w.applyUnseenListedStatus(t.Context(), intake.ListedIssue(summaryOf(row))); err != nil {
			t.Fatal(err)
		}
		rig.settle(t)
	}
	for _, tc := range []struct {
		name  string
		steps []func(t *testing.T, rig *backlogStopRig)
	}{
		{name: "a session's park of the child, then the root's backlog, both delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) { rig.receive(t, childPark(t, rig)) },
			func(t *testing.T, rig *backlogStopRig) { rig.receive(t, rootBacklog(t, rig)) },
		}},
		{name: "a session's park of the child taken by the give-up's read, then the root's backlog delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) { childPark(t, rig); rig.giveUp(t, backlogStopChild) },
			func(t *testing.T, rig *backlogStopRig) { rig.receive(t, rootBacklog(t, rig)) },
		}},
		{name: "the root's backlog taken by the give-up's read, then delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) {
				moved := rootBacklog(t, rig)
				rig.giveUp(t, backlogStopRoot)
				rig.receive(t, moved)
			},
		}},
		{name: "the root's backlog taken by the listing pass, then delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) {
				moved := rootBacklog(t, rig)
				listing(t, rig, backlogStopRoot)
				rig.receive(t, moved)
			},
		}},
		{name: "the root's backlog taken by the give-up's read, then a later root fact delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) { rootBacklog(t, rig); rig.giveUp(t, backlogStopRoot) },
			func(t *testing.T, rig *backlogStopRig) {
				rig.receive(t, rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Title = "retitled" }))
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, true)
			withBacklogStopChild(t, rig, 1)
			withBacklogStopGrandchild(t, rig)
			stopped := false
			for i, step := range tc.steps {
				step(t, rig)
				for _, key := range []string{backlogStopChild, backlogStopGrandchild} {
					view := backlogStopViewOf(t, rig.w.pool, key)
					if view.StoppedBy != "" && view.Phase != phase.Done {
						t.Fatalf("after step %d, %s stands at %+v: stopped by %s and still at work", i+1, key, view, view.StoppedBy)
					}
					stopped = stopped || view.StoppedBy != ""
				}
			}
			if !stopped {
				t.Fatal("no ordering step stopped the child or the grandchild: the check saw nothing it could fail on")
			}
		})
	}
}

func TestBacklogStopAReadTakesTheControllersTodoOfAChild(t *testing.T) {
	t.Parallel()
	controller := dispatch.Actor{Kind: "session", ID: "ses_controller"}
	for _, target := range []struct {
		name, key string
		resumes   bool
	}{
		{name: "child", key: backlogStopChild, resumes: true},
		{name: "root", key: backlogStopRoot},
	} {
		t.Run(target.name, func(t *testing.T) {
			var delivered backlogStopView
			for _, laterFirst := range []bool{false, true} {
				name := "both events delivered in order"
				if laterFirst {
					name = "reconcile sees in_progress first"
				}
				if !t.Run(name, func(t *testing.T) {
					rig := newBacklogStopRig(t, true)
					if target.resumes {
						// Event IDs in the stand-in are derived from sequence numbers.
						withBacklogStopChild(t, rig, 10)
					}
					backlog := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
					rig.receive(t, backlog)
					if target.resumes {
						rig.receiveBacklogStopNotice(t, target.key, backlog)
						rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo")))
						if root := readIssue(t, rig.w.pool, backlogStopRoot); root.StoppedBy != "" || root.Generation != 2 {
							t.Fatalf("after the person's todo, root is stopped by %q at generation %d, want resumed at generation 2", root.StoppedBy, root.Generation)
						}
					}
					stopped := readIssue(t, rig.w.pool, target.key)
					if stopped.StoppedBy != backlogStopRoot || stopped.StopSeq == 0 || stopped.Generation != 1 {
						t.Fatalf("%s after the root's backlog is stopped by %q at sequence %d and generation %d, want a recorded hold by %s at generation 1",
							target.key, stopped.StoppedBy, stopped.StopSeq, stopped.Generation, backlogStopRoot)
					}
					todo := rig.client.moveWithStatusRole(t, target.key, "status", controller, string(claim.RoleController), backlogStopTo("todo"))
					later := rig.client.move(t, target.key, "status", backlogStopPerson, backlogStopTo("in_progress"))
					wantStop, wantGeneration := backlogStopRoot, stopped.Generation
					if target.resumes {
						wantStop, wantGeneration = "", stopped.Generation+1
					}
					check := func(when string) {
						t.Helper()
						if got := readIssue(t, rig.w.pool, target.key); got.StoppedBy != wantStop || got.Generation != wantGeneration {
							t.Errorf("%s, %s is stopped by %q at generation %d, want stopped by %q at generation %d",
								when, target.key, got.StoppedBy, got.Generation, wantStop, wantGeneration)
						}
					}
					if laterFirst {
						rig.receive(t, later)
						check("after the reconcile of in_progress")
					}
					rig.receive(t, todo)
					rig.receive(t, later)
					check("after delivery of both events")
					got := backlogStopViewOf(t, rig.w.pool, target.key)
					if !laterFirst {
						delivered = got
					} else if got != delivered {
						t.Errorf("after both deliveries %s is %+v, want the in-order result %+v", target.key, got, delivered)
					}
				}) {
					return
				}
			}
		})
	}
}

func (r *backlogStopRig) receiveBacklogStopNotice(t *testing.T, key string, stop intake.DispatchIssue) {
	t.Helper()
	r.client.mu.Lock()
	var seq int64
	for i := range r.client.listed {
		if r.client.listed[i].Key == key {
			r.client.listed[i].LastSeq++
			seq = r.client.listed[i].LastSeq
			break
		}
	}
	if seq > 0 {
		raw := issueEvent(key, seq, intake.StopReachedEventType, backlogStopPerson,
			map[string]any{"by": stop.Key, "by_seq": stop.Seq, "cause": "backlog"})
		r.client.logs[key] = append(r.client.logs[key], raw)
	}
	r.client.mu.Unlock()
	if seq == 0 {
		t.Fatalf("the stand-in Dispatch shows no %s to notify of the stop", key)
	}
	hint := intake.IssueHint{Issue: key, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq}
	if err := r.w.taskIssues.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("the issue worker's reconcile of the stop notice: %v", err)
	}
	r.settle(t)
}

func withBacklogStopGrandchild(t *testing.T, rig *backlogStopRig) {
	t.Helper()
	parent := backlogStopChild
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: backlogStopGrandchild, Tree: backlogStopRoot, Parent: &parent, Project: "CAPTURE",
		Title: backlogStopGrandchild, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "D",
		HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	rig.client.mu.Lock()
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: backlogStopGrandchild, Parent: &parent, ResolvedRepo: "acme/widgets",
		Title: backlogStopGrandchild, Status: "in_progress", Rank: "D", HandedOver: true, LastSeq: 1})
	rig.client.mu.Unlock()
}

// withBacklogStopChild puts a child at work beneath the rig's running root, in the record and in the
// stand-in Dispatch, whose children list names it as Dispatch's does.
func withBacklogStopChild(t *testing.T, rig *backlogStopRig, seq int64) {
	t.Helper()
	parent := backlogStopRoot
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: backlogStopChild, Tree: backlogStopRoot, Parent: &parent, Project: "CAPTURE",
		Title: backlogStopChild, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C",
		HandedOver: true, LastDispatchSeq: seq, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	rig.client.mu.Lock()
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: backlogStopChild, Parent: &parent, ResolvedRepo: "acme/widgets",
		Title: backlogStopChild, Status: "in_progress", Rank: "C", HandedOver: true, LastSeq: seq})
	rig.client.mu.Unlock()
	rig.w.dispatch = backlogStopChildren{rig.client}
}

type backlogStopChildren struct {
	*backlogStopDispatch
}

func (d backlogStopChildren) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return childrenIn(d.listed, parent), nil
}
