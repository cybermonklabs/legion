package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	sotMember = "LEGION-551"
	sotRoot   = "LEGION-552"
)

func (r *gcRig) ownMove(key, status string) intake.IssueHint {
	r.board.setStatus(key, status)
	return r.board.store(key, "issue.updated", gcPerson, map[string]any{"key": key, "title": key, "status": status, "rank": "Y",
		"labels": r.board.labelsOf(key), "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcParent})
}

func (r *gcRig) recordsMove(key string, move intake.IssueHint, status string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `update issues set status = $2, dispatch_status = $2, last_dispatch_seq = $3 where key = $1`,
		key, status, move.Revision); err != nil {
		r.t.Fatalf("record the move of %s to %s: %v", key, status, err)
	}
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
					if atStop == "in_progress" {
						recipients = append(recipients, key)
					} else {
						r.ownMove(key, atStop)
					}
				}
				r.board.setStatus(gcParent, "backlog")
				move := r.board.store(gcParent, "issue.updated", gcPerson, map[string]any{"key": gcParent, "title": gcParent, "status": "backlog",
					"rank": "T", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}})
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
