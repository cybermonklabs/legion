package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func explicitBacklog(r *gcRig) intake.IssueHint {
	return r.board.store(gcStopped, "issue.updated", gcPerson, map[string]any{"key": gcStopped, "title": gcStopped, "status": "backlog", "rank": "V",
		"labels": r.board.labelsOf(gcStopped), "resolved_repo": gcRepo, "changed": []string{}, "parent": gcParent, "status_rights": true})
}

func titleEdit(r *gcRig) intake.IssueHint {
	return r.board.store(gcStopped, "issue.updated", gcPerson, map[string]any{"key": gcStopped, "title": gcStopped, "status": "backlog", "rank": "V",
		"labels": r.board.labelsOf(gcStopped), "resolved_repo": gcRepo, "changed": []string{"title"}, "parent": gcParent})
}

func readBy(r *gcRig, route string) {
	switch route {
	case "listing":
		r.applyListed(gcStopped)
		r.settle()
	case "reload":
		r.read(intake.IssueHint{Issue: gcStopped, Reload: true, Revision: r.board.revision(gcStopped)})
	default:
		r.walk()
	}
}

func TestAHeldChildAfterAMissedTodoAndTheParentsPark(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"explicit stop after the parent's park", "person's backlog"} {
		for _, route := range []string{"delivered", "walk", "listing", "reload"} {
			t.Run(stop+"/"+route, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
				r.queue.lifecycleHandlers = r.admitted
				if stop == "person's backlog" {
					r.read(r.localMove("backlog", gcPerson, ""))
				} else {
					move, notices := r.localStop(gcLocalPark)
					r.read(move)
					r.readAll(notices)
					r.read(explicitBacklog(r))
				}
				before := readIssue(t, r.pool, gcStopped)
				t.Logf("after the stop: stopped by %q at %d as %q", before.StoppedBy, before.StopSeq, backlogStopActor(t, r.pool, gcStopped))
				for _, step := range []func() intake.IssueHint{
					func() intake.IssueHint { return r.localMove("todo", gcPerson, "") },
					func() intake.IssueHint { return r.localMove("in_progress", gcPerson, "") },
					func() intake.IssueHint { return r.localMove("backlog", gcManager, "managing_parent") },
				} {
					hint := step()
					if route == "delivered" {
						r.read(hint)
					}
				}
				if route != "delivered" {
					readBy(r, route)
				}
				got := readIssue(t, r.pool, gcStopped)
				if got.StoppedBy != "" {
					t.Errorf("after the person's todo and the parent's park: stopped by %q at %d as %q, want no mark", got.StoppedBy, got.StopSeq, backlogStopActor(t, r.pool, gcStopped))
				}
				r.read(r.localMove("todo", gcManager, ""))
				if got = readIssue(t, r.pool, gcStopped); got.StoppedBy != "" {
					t.Errorf("after the parent's own todo: still stopped by %q as %q", got.StoppedBy, backlogStopActor(t, r.pool, gcStopped))
				}
			})
		}
	}
}

func TestAReadTakesAFieldChangedAfterAMissedPark(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"walk", "listing", "reload"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			r.queue.lifecycleHandlers = r.admitted
			r.localStop(gcLocalPark)
			titleEdit(r)
			readBy(r, route)
			if got := readIssue(t, r.pool, gcStopped); got.LastDispatchSeq != r.board.revision(gcStopped) {
				t.Errorf("the record stands at %d, want %d", got.LastDispatchSeq, r.board.revision(gcStopped))
			}
		})
	}
}
