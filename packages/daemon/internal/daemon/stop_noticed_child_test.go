package daemon

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAStopEndsTheWorkBeneathAChildThatReadItsOwnNoticeFirst(t *testing.T) {
	t.Parallel()
	const (
		working  = "LEGION-550"
		resumed  = "LEGION-551"
		held     = "LEGION-552"
		reopened = "LEGION-553"
	)
	inOrder := func(r *gcRig, notice, todo intake.IssueHint) {
		r.read(notice)
		r.read(todo)
	}
	for name, reading := range map[string]struct {
		parent string
		todo   func(r *gcRig, notice, todo intake.IssueHint)
	}{
		"the resumed member's notice and its todo are read in order": {parent: gcStopped, todo: inOrder},
		"the resumed member's todo is read before its notice": {parent: gcStopped, todo: func(r *gcRig, notice, todo intake.IssueHint) {
			r.read(todo)
			r.read(notice)
		}},
		"the resumed member is read from a listing": {parent: gcStopped, todo: func(r *gcRig, _, todo intake.IssueHint) {
			r.read(intake.IssueHint{Issue: resumed, Reload: true, Revision: todo.Revision})
		}},
		"an issue that is not recorded stands between the child and the stop": {parent: gcLink, todo: inOrder},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			putOutboxIssue(t, r.pool, r.records, r.running(gcMiddle, gcMiddle, reading.parent, "X"))
			gcClaim(t, r.pool, gcMiddle, gcMiddle)
			r.board.put(gcLink, "in_progress", gcStopped, false)
			r.board.put(gcMiddle, "in_progress", reading.parent, true)
			for key, rank := range map[string]string{working: "Y5", resumed: "Y6", held: "Y7", reopened: "Y8"} {
				r.runningMember(key, gcMiddle, rank)
				r.board.issues[key].taskParent = true
			}
			seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				_, err := records.MarkStopped(ctx, tx, []string{held}, gcEarlier)
				return err
			})
			status := func(key, status string) intake.IssueHint {
				r.board.setStatus(key, status)
				return r.board.store(key, "issue.updated", gcPerson, map[string]any{"key": key, "title": key, "status": status, "rank": "Y",
					"labels": []string{}, "resolved_repo": gcRepo, "changed": []string{"status", "closed_at"}, "parent": gcMiddle})
			}

			status(reopened, record.DoneStatus)
			park := r.localMove("backlog", gcPerson, "")
			notices := map[string]intake.IssueHint{}
			for _, notice := range r.notices(gcPerson, "backlog", park.Revision, gcMiddle, working, resumed, held) {
				notices[notice.Issue] = notice
			}
			status(reopened, "todo")
			status(reopened, "in_progress")
			later := r.running(reopened, gcMiddle, gcMiddle, "Y8")
			later.LastDispatchSeq = r.board.revision(reopened)
			putOutboxIssue(t, r.pool, r.records, later)

			reading.todo(r, notices[resumed], status(resumed, "todo"))
			before, requests := readIssue(t, r.pool, resumed), r.outbox(resumed)
			if before == nil || before.StoppedBy != "" {
				t.Fatalf("premise: %s after its own todo stands as %+v, want no stop on it", resumed, before)
			}
			read := make(chan error, 1)
			r.board.mu.Lock()
			r.board.onEventsOf, r.board.onEvents = working, func() {
				r.requireUntouched("while the child's own notice has the daemon read the work beneath it", working, "")
				if !r.queue.offer(t.Context(), park, func(err error) { read <- err }) {
					read <- errors.New("the issue worker refused the park")
				}
				err := <-read
				read <- err
			}
			r.board.mu.Unlock()
			r.read(notices[gcMiddle])
			select {
			case err := <-read:
				if err != nil {
					t.Fatalf("read the park while the daemon reads %s: %v", working, err)
				}
			default:
				t.Fatalf("premise: the child's own notice did not have the daemon read %s", working)
			}
			r.read(notices[working])
			r.read(notices[held])

			const stage = "after the child's own notice, the park read before the work beneath it, and the notices beneath it"
			r.requireRootStopped(stage, gcMiddle)
			r.requireRootStopped(stage, working)
			r.requireUntouched(stage, held, gcEarlier)
			r.requireJoinedUntouched(stage, reopened)
			after := readIssue(t, r.pool, resumed)
			if after == nil || after.StoppedBy != "" || after.Phase != before.Phase || after.Status != before.Status || after.Generation != before.Generation {
				t.Errorf("%s: %s, which a person set to todo after the park, stands as %+v; want it as its todo left it, %+v", stage, resumed, after, before)
			}
			if got := r.outbox(resumed); !maps.Equal(got, requests) {
				t.Errorf("%s: the outbox of %s holds %v, want %v as its todo left it", stage, resumed, got, requests)
			}
		})
	}
}
