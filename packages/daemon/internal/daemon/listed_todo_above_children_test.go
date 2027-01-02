package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	ltcChild = "LEGION-561"
	ltcAbove = "LEGION-562"
)

func (r *gcRig) moveOf(key, parent, eventType string, more map[string]any) intake.IssueHint {
	r.board.mu.Lock()
	status := r.board.issues[key].status
	r.board.mu.Unlock()
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": "T", "labels": r.board.labelsOf(key), "resolved_repo": gcRepo}
	if parent != "" {
		payload["parent"] = parent
	}
	for name, value := range more {
		payload[name] = value
	}
	return r.board.store(key, eventType, gcPerson, payload)
}

func (r *gcRig) moves(key, parent, status string) intake.IssueHint {
	r.board.setStatus(key, status)
	return r.moveOf(key, parent, "issue.updated", map[string]any{"changed": []string{"status"}})
}

func (r *gcRig) labels(key, parent string, labeled bool) {
	change := "removed"
	if labeled {
		change = "added"
	}
	r.board.mu.Lock()
	r.board.issues[key].labeled = labeled
	r.board.mu.Unlock()
	r.moveOf(key, parent, "issue.updated", map[string]any{"changed": []string{"labels"}, "legion_label_change": change})
}

func (r *gcRig) readInAListing(key string) {
	r.t.Helper()
	rows, err := r.board.ListIssues(r.t.Context(), "LEGION", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	rows = slices.DeleteFunc(rows, func(row dispatch.IssueSummary) bool { return row.Key != key })
	if len(rows) != 1 {
		r.t.Fatalf("premise: the listing shows %s in %d rows, want one", key, len(rows))
	}
	w := r.queue.work
	w.admission = admit.New(r.records, r.engine, 1, "LEGION", quietLogger())
	if err := w.reconcileReadTaskAdmission(r.t.Context(), rows, nil, false, w.wakeIssueReconcile); err != nil {
		r.t.Fatalf("list %s: %v", key, err)
	}
	r.settle()
}

func TestAListedTodoOfARootLeavesAnIssueBeneathItAtItsOwnLaterTodo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, above string
		stop        func(r *gcRig, above string)
	}{
		{name: "after a missed park", stop: func(r *gcRig, above string) { r.moves(gcParent, above, "backlog") }},
		{name: "after a missed park of a root with a parent", above: ltcAbove, stop: func(r *gcRig, above string) { r.moves(gcParent, above, "backlog") }},
		{name: "after a missed removal of its label", stop: func(r *gcRig, above string) { r.labels(gcParent, above, false) }},
		{name: "after a missed park and close of a root with a parent", above: ltcAbove, stop: func(r *gcRig, above string) {
			r.moves(gcParent, above, "backlog")
			r.board.setStatus(gcParent, record.DoneStatus)
			r.moveOf(gcParent, above, "issue.closed", map[string]any{"changed": []string{"status", "closed_at"}})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
			r.queue.work.dispatch = sjsBoard{r.board}
			r.runningMember(ltcChild, gcParent, "Y9")
			if row.above != "" {
				r.runningRoot(row.above, "", "S")
				r.joinAfterStop(gcParent, row.above, true)
				r.read(intake.IssueHint{Issue: gcParent, Reload: true, Revision: r.board.revision(gcParent)})
			}
			row.stop(r, row.above)
			own := r.moves(ltcChild, gcParent, "todo")
			r.read(own)
			r.requireStoppedBy("premise: the child at its own todo", ltcChild, "")
			r.board.mu.Lock()
			labeled := r.board.issues[gcParent].labeled
			r.board.mu.Unlock()
			if !labeled {
				r.labels(gcParent, row.above, true)
			}
			r.moves(gcParent, row.above, "todo")
			r.readInAListing(gcParent)
			r.requireStoppedBy("after the listing that shows its parent at todo", ltcChild, "")
			r.requireStoppedBy("after the listing that shows it at todo", gcParent, "")
			if state := r.implementerState(ltcChild); state != "working" {
				t.Errorf("the implementer of %s stands %q after the listing, want it working", ltcChild, state)
			}
		})
	}
}

func TestAListedTodoOfARootStillTakesAMissedStop(t *testing.T) {
	t.Parallel()
	t.Run("a park where nothing stands beneath the root", func(t *testing.T) {
		t.Parallel()
		r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
		r.queue.work.dispatch = sjsBoard{r.board}
		r.moves(gcUnrelated, "", "backlog")
		r.moves(gcUnrelated, "", "todo")
		r.readInAListing(gcUnrelated)
		if got := readIssue(t, r.pool, gcUnrelated); got == nil || got.Generation == 1 && got.StoppedBy == "" {
			t.Errorf("%s stands as %+v; want its park taken, not its old run going on", gcUnrelated, got)
		}
	})
	t.Run("the stop of the issue above a root with issues beneath it", func(t *testing.T) {
		t.Parallel()
		r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
		r.queue.work.dispatch = sjsBoard{r.board}
		r.runningRoot(ltcAbove, "", "S")
		r.joinAfterStop(gcParent, ltcAbove, true)
		r.read(intake.IssueHint{Issue: gcParent, Reload: true, Revision: r.board.revision(gcParent)})
		move := r.moves(ltcAbove, "", "backlog")
		r.board.store(gcParent, intake.StopReachedEventType, gcPerson, map[string]any{"by": ltcAbove, "by_seq": move.Revision, "cause": "backlog"})
		r.moveOf(gcParent, ltcAbove, "issue.updated", map[string]any{"changed": []string{"title"}})
		r.readInAListing(gcParent)
		r.requireStoppedBy("after the listing of an edit that follows its parent's stop", gcParent, ltcAbove)
		r.requireStoppedBy("beneath a root that its parent's stop reached", gcSibling, ltcAbove)
	})
}
