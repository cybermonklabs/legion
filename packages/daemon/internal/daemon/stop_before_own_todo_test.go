package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	sotMember = "LEGION-551"
	sotRoot   = "LEGION-552"
)

func (r *gcRig) ownMove(key, status string) intake.IssueHint {
	return r.ownMoveBy(key, status, gcPerson, "")
}

func (r *gcRig) ownMoveBy(key, status string, actor dispatch.Actor, role string) intake.IssueHint {
	r.board.setStatus(key, status)
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": "Y", "labels": r.board.labelsOf(key),
		"resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcParent}
	if role != "" {
		payload["status_role"] = role
	}
	return r.board.store(key, "issue.updated", actor, payload)
}

func (r *gcRig) recordsMove(key string, move intake.IssueHint, status string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `update issues set status = $2, dispatch_status = $2, last_dispatch_seq = $3 where key = $1`,
		key, status, move.Revision); err != nil {
		r.t.Fatalf("record the move of %s to %s: %v", key, status, err)
	}
}

func (r *gcRig) parentMove(status string) intake.IssueHint {
	r.board.setStatus(gcParent, status)
	return r.board.store(gcParent, "issue.updated", gcPerson, map[string]any{"key": gcParent, "title": gcParent, "status": status,
		"rank": "T", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}})
}

func TestAStopTakenLateLeavesADescendantThatCameBackOnItsOwnTodo(t *testing.T) {
	t.Parallel()
	for _, atStop := range []string{"in_progress", "backlog", record.DoneStatus} {
		for _, read := range []bool{true, false} {
			name := atStop + " at the stop/its record has read the todo"
			if !read {
				name = atStop + " at the stop/its record is behind the todo"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
				r.queue.work.dispatch = sjsBoard{r.board}
				r.runningMember(sotMember, gcParent, "Y9")
				r.runningRoot(sotRoot, gcParent, "Y8")
				recipients := []string{gcSibling}
				for _, key := range []string{sotMember, sotRoot} {
					if atStop != "in_progress" {
						r.ownMove(key, atStop)
					}
					if atStop != record.DoneStatus {
						recipients = append(recipients, key)
					}
				}
				move := r.parentMove("backlog")
				r.notices(gcPerson, "backlog", move.Revision, recipients...)
				todos := map[string]intake.IssueHint{}
				for _, key := range []string{sotMember, sotRoot} {
					todos[key] = r.ownMove(key, "todo")
					if read {
						r.recordsMove(key, todos[key], "todo")
					}
				}
				r.readWithAdmission(move)
				for _, key := range []string{sotMember, sotRoot} {
					if !read {
						r.readWithAdmission(todos[key])
					}
					got := readIssue(t, r.pool, key)
					if got == nil || got.StoppedBy != "" {
						t.Errorf("%s stands as %+v; want no stop after its own todo, which is later than the stop of %s", key, got, gcParent)
					}
					if ends := r.sessionEnds(key, 0); read && ends != 0 {
						t.Errorf("%d requests end the session of %s, which worked on its own later todo; want none", ends, key)
					}
				}
				r.requireStoppedBy("after the stop that the daemon takes late", gcSibling, gcParent)
			})
		}
	}
}

func TestAStopTakenLateStillHoldsWhatItReached(t *testing.T) {
	t.Parallel()
	late := func(t *testing.T, atStop string) (*gcRig, intake.IssueHint) {
		r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
		r.queue.work.dispatch = sjsBoard{r.board}
		r.runningMember(sotMember, gcParent, "Y9")
		r.runningRoot(sotRoot, sotMember, "Y8")
		if atStop != "in_progress" {
			r.ownMove(sotMember, atStop)
		}
		move := r.parentMove("backlog")
		r.notices(gcPerson, "backlog", move.Revision, gcSibling, sotRoot, sotMember)
		r.recordsMove(sotMember, r.ownMove(sotMember, "todo"), "todo")
		return r, move
	}
	t.Run("the open child of one that was parked at the stop", func(t *testing.T) {
		t.Parallel()
		r, move := late(t, "backlog")
		r.readWithAdmission(move)
		r.requireStoppedBy("beneath a child that came back after the stop", sotRoot, gcParent)
		r.requireStoppedBy("the child that came back after the stop", sotMember, "")
	})
	t.Run("a child whose only todo is older than the stop", func(t *testing.T) {
		t.Parallel()
		r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
		r.queue.work.dispatch = sjsBoard{r.board}
		r.runningMember(sotMember, gcParent, "Y9")
		r.runningRoot(sotRoot, gcParent, "Y8")
		for _, key := range []string{sotMember, sotRoot} {
			r.recordsMove(key, r.ownMove(key, "todo"), "todo")
		}
		move := r.parentMove("backlog")
		r.notices(gcPerson, "backlog", move.Revision, gcSibling, sotMember, sotRoot)
		r.readWithAdmission(move)
		r.requireStoppedBy("after a stop later than its todo", sotMember, gcParent)
		r.requireStoppedBy("after a stop later than its todo", sotRoot, gcParent)
	})
	t.Run("the root of a tree that only the controller moved to todo since", func(t *testing.T) {
		t.Parallel()
		r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
		r.queue.work.dispatch = sjsBoard{r.board}
		r.runningMember(sotMember, gcParent, "Y9")
		r.runningRoot(sotRoot, gcParent, "Y8")
		move := r.parentMove("backlog")
		r.notices(gcPerson, "backlog", move.Revision, gcSibling, sotMember, sotRoot)
		for _, key := range []string{sotMember, sotRoot} {
			r.recordsMove(key, r.ownMoveBy(key, "todo", gcController, "controller"), "todo")
		}
		r.readWithAdmission(move)
		r.requireStoppedBy("the root after the controller's todo", sotRoot, gcParent)
		r.requireStoppedBy("the child after the controller's todo", sotMember, "")
	})
	t.Run("a newer stop of the parent", func(t *testing.T) {
		t.Parallel()
		r, move := late(t, "in_progress")
		r.readWithAdmission(move)
		r.requireStoppedBy("after the earlier stop", sotMember, "")
		r.readWithAdmission(r.parentMove("todo"))
		r.readWithAdmission(r.parentMove("backlog"))
		r.requireStoppedBy("after the newer stop", sotMember, gcParent)
	})
	t.Run("a later park of the child itself", func(t *testing.T) {
		t.Parallel()
		r, move := late(t, "in_progress")
		park := r.ownMove(sotMember, "backlog")
		r.readWithAdmission(move)
		r.readWithAdmission(park)
		r.requireStoppedBy("after its own later park", sotMember, sotMember)
	})
}

func TestAStopNoticeTakenLateLeavesAChildThatWaitsAtItsOwnLaterTodo(t *testing.T) {
	t.Parallel()
	for _, later := range []bool{true, false} {
		name := "its todo is later than the notice"
		if !later {
			name = "its todo is older than the notice"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
			r.queue.work.dispatch = sjsBoard{r.board}
			move := r.parentMove("backlog")
			r.readWithAdmission(move)
			r.requireStoppedBy("premise", gcParent, gcParent)
			waiting := r.running(sotMember, gcParent, gcParent, "Y9")
			waiting.Phase = phase.Done
			putOutboxIssue(t, r.pool, r.records, waiting)
			r.board.put(sotMember, "in_progress", gcParent, false)
			if !later {
				r.ownMove(sotMember, "todo")
			}
			notice := r.notices(gcPerson, "backlog", move.Revision, sotMember)[0]
			last := r.ownMove(sotMember, "backlog")
			if later {
				last = r.ownMove(sotMember, "todo")
			}
			r.recordsMove(sotMember, last, "todo")
			r.readWithAdmission(notice)
			want := ""
			if !later {
				want = gcParent
			}
			r.requireStoppedBy("after the notice that the daemon takes late", sotMember, want)
		})
	}
}
