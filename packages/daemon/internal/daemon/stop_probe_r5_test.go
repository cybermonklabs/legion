package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	probeMember = "LEGION-561"
	probeRoot   = "LEGION-562"
)

func (r *gcRig) probeMove(key, status string, actor dispatch.Actor, role string) intake.IssueHint {
	r.board.setStatus(key, status)
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": "Y",
		"labels": r.board.labelsOf(key), "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcParent}
	if role != "" {
		payload["status_role"] = role
	}
	return r.board.store(key, "issue.updated", actor, payload)
}

func (r *gcRig) probeRecords(key string, move intake.IssueHint, status string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `update issues set status = $2, dispatch_status = $2, last_dispatch_seq = $3 where key = $1`,
		key, status, move.Revision); err != nil {
		r.t.Fatalf("record the move of %s to %s: %v", key, status, err)
	}
}

func TestReviewProbeWhoseTodoPassesALateStopFromAbove(t *testing.T) {
	t.Parallel()
	session := dispatch.Actor{Kind: "session", ID: "ses-some-session"}
	for _, row := range []struct {
		name         string
		actor        dispatch.Actor
		role         string
		member, root string
	}{
		{"a person's todo", gcPerson, "", "", ""},
		{"the controller's todo", gcController, "controller", "", gcParent},
		{"a session's todo", session, "", gcParent, gcParent},
	} {
		for _, order := range []string{"each notice and todo first in order", "the stop late, each record past its todo"} {
			t.Run(row.name+"/"+order, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
				r.queue.work.dispatch = sjsBoard{r.board}
				r.runningMember(probeMember, gcParent, "Y9")
				r.runningRoot(probeRoot, gcParent, "Y8")
				r.board.setStatus(gcParent, "backlog")
				move := r.board.store(gcParent, "issue.updated", gcPerson, map[string]any{"key": gcParent, "title": gcParent, "status": "backlog",
					"rank": "T", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}})
				notices := r.notices(gcPerson, "backlog", move.Revision, gcSibling, probeMember, probeRoot)
				late := order != "each notice and todo first in order"
				if !late {
					for _, notice := range notices {
						r.readWithAdmission(notice)
					}
				}
				for _, key := range []string{probeMember, probeRoot} {
					todo := r.probeMove(key, "todo", row.actor, row.role)
					if late {
						r.probeRecords(key, todo, "todo")
					} else {
						r.readWithAdmission(todo)
					}
				}
				r.readWithAdmission(move)
				r.requireStoppedBy("the member", probeMember, row.member)
				r.requireStoppedBy("the root of its own", probeRoot, row.root)
				r.requireStoppedBy("the sibling", gcSibling, gcParent)
			})
		}
	}
}

func TestReviewProbeAnOpenChildBeneathAParkedChildKeepsALateStop(t *testing.T) {
	t.Parallel()
	for _, root := range []bool{false, true} {
		name := "a member"
		if root {
			name = "a root of its own"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
			r.queue.work.dispatch = sjsBoard{r.board}
			if root {
				r.runningRoot(probeRoot, gcParent, "Y8")
			} else {
				r.runningMember(probeRoot, gcParent, "Y8")
			}
			r.runningRoot(probeMember, probeRoot, "Y9")
			r.probeMove(probeRoot, "backlog", gcPerson, "")
			r.board.setStatus(gcParent, "backlog")
			move := r.board.store(gcParent, "issue.updated", gcPerson, map[string]any{"key": gcParent, "title": gcParent, "status": "backlog",
				"rank": "T", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}})
			r.notices(gcPerson, "backlog", move.Revision, gcSibling, probeRoot, probeMember)
			todo := r.probeMove(probeRoot, "todo", gcPerson, "")
			r.probeRecords(probeRoot, todo, "todo")
			r.readWithAdmission(move)
			r.requireStoppedBy("the child that came back", probeRoot, "")
			r.requireStoppedBy("the open child beneath it, with no todo of its own", probeMember, gcParent)
			if got := readIssue(t, r.pool, probeMember); got != nil && record.OutOfWorkflow(got.Status) {
				t.Errorf("premise: %+v", got)
			}
		})
	}
}
