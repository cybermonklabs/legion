package daemon

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// These cases take the local stop of stop_grandchild_causes_test.go (gcStopped's own move, with the
// issue.stopped notices TREE's producer sends every open row below it, by gcStopped at the move's
// sequence) across time: a daemon restart between and after its two deliveries, and the grandchild's
// own resume before the last of them arrives. One stop must end the grandchild's session once, with
// one release and the original attribution, and no delivery that arrives after the grandchild runs
// again may stop it or end its successor.
//
// The session-end request is an outbox supervise row (end_session, step_stop or issue_close) named
// by the claim token, which is the same for the original session and its successor. Its executor
// acts on whatever session holds the claim once the row's id is at or past the claim's last start
// row (outbox.go:3284, workflow.StopActs at role_run.go:16-17); it checks neither the session nor
// the generation. Only the row order keeps a late request off the successor, so a late stop must
// write no such row at all.

// TestALocalStopEndsTheGrandchildsSessionOnceAcrossARestart delivers the move and the notices in
// both orders, with a daemon restart and its walk between them and after them. The grandchild ends
// stopped by gcStopped with one release and one request to end its session; the intermediate keeps
// its state and any earlier stop; a person's move marks gcStopped itself and the park does not.
func TestALocalStopEndsTheGrandchildsSessionOnceAcrossARestart(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, shape := range gcShapes {
			for _, noticesFirst := range []bool{false, true} {
				t.Run(cause.name+"/"+shape.name+"/"+gcOrder(noticesFirst), func(t *testing.T) {
					t.Parallel()
					r := newGCRig(t, gcLocal, shape, gcStopped, "")
					move, notices := r.localStop(cause)
					first, second := []intake.IssueHint{move}, notices
					if noticesFirst {
						first, second = notices, first
					}
					r.readAll(first)
					r.restartAndWalk()
					r.readAll(second)
					const stopped = "after both deliveries with a restart between them"
					action := r.requireGrandchildStopped(stopped)
					cause.requireSourceMark(r)(stopped)
					r.requireIntermediateUnchanged(stopped)
					r.requireBystandersUntouched(stopped)
					r.restartAndWalk()
					r.requireStopKept("after another restart and the daemon's walk", action)
				})
			}
		}
	}
}

// TestARecoveryWalkAfterTheGrandchildResumesDoesNotStopItAgain delivers the whole stop in either
// order, lets the grandchild run again on its own todo with a successor session, and then restarts
// the daemon and runs its walk. The recovery pass must not stop the grandchild again, end its
// successor or write any request for it.
func TestARecoveryWalkAfterTheGrandchildResumesDoesNotStopItAgain(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, shape := range gcShapes {
			for _, noticesFirst := range []bool{false, true} {
				t.Run(cause.name+"/"+shape.name+"/"+gcOrder(noticesFirst), func(t *testing.T) {
					t.Parallel()
					r := newGCRig(t, gcLocal, shape, gcStopped, "")
					move, notices := r.localStop(cause)
					all := slices.Concat([]intake.IssueHint{move}, notices)
					if noticesFirst {
						all = slices.Concat(notices, []intake.IssueHint{move})
					}
					r.readAll(all)
					r.requireGrandchildStopped("after the stop")
					successor, before := r.resumeOnItsOwnTodo()
					r.restartAndWalk()
					r.requireResumedUntouched("after its own resume, a restart and the daemon's walk", successor, before)
				})
			}
		}
	}
}

// TestALateFirstMoveAfterTheGrandchildResumesDoesNotStopItAgain is case 2(a): the notices stop the
// grandchild, it runs again on its own todo with a successor session, and only then does gcStopped's
// own move arrive, for the first time. The move is an older stop than the grandchild's resume, so it
// must neither mark the grandchild nor end its successor; it still marks gcStopped after a person's
// move. Two writers stop the grandchild again here: the custody write marks what Dispatch shows below
// gcStopped (task_reconcile.go), and the workflow's walk marks and ends each tree root beneath it that
// stands in the workflow unmarked (linger.go ApplyStop). The custody write reads the grandchild's stop
// fence, which its notice claimed, and skips it; the walk needs E6's claim of the same fence on the
// local route (FixReview3 item 4), so this stays red until that lands.
func TestALateFirstMoveAfterTheGrandchildResumesDoesNotStopItAgain(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, shape := range gcShapes {
			t.Run(cause.name+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, shape, gcStopped, "")
				move, notices := r.localStop(cause)
				r.readAll(notices)
				r.requireGrandchildStopped("after the notices")
				successor, before := r.resumeOnItsOwnTodo()
				r.read(move)
				const late = "after the move's first delivery, which came after the grandchild's own resume"
				cause.requireSourceMark(r)(late)
				r.requireResumedUntouched(late, successor, before)
				r.restartAndWalk()
				r.requireResumedUntouched(late+", a restart and the daemon's walk", successor, before)
			})
		}
	}
}

// TestALateFirstNoticeAfterTheGrandchildResumesDoesNotStopItAgain is case 2(b): gcStopped's move
// stops the grandchild by its walk, the other notices arrive, the daemon restarts, the grandchild
// runs again on its own todo with a successor session, and only then is its own notice delivered for
// the first time: the event Dispatch stored with the stop, at the grandchild's sequence before the
// todo, with the original source sequence. While the walk's stop held it, that notice would have
// returned at linger.go:1100, before the fence claim at :1106; now stopReaches passes and the fence
// was never claimed, so it stops the grandchild again and ends its successor. It stays red until
// TREE's intake refusal of a StopReached older than the recipient's last applied status move lands,
// or E6's claim of the fence by the local walk (FixReview3 item 4); either one turns it green.
func TestALateFirstNoticeAfterTheGrandchildResumesDoesNotStopItAgain(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, shape := range gcShapes {
			t.Run(cause.name+"/"+shape.name, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, shape, gcStopped, "")
				move, notices := r.localStop(cause)
				own := slices.IndexFunc(notices, func(hint intake.IssueHint) bool { return hint.Issue == gcGrandchild })
				late := notices[own]
				r.read(move)
				r.readAll(slices.Delete(slices.Clone(notices), own, own+1))
				r.requireGrandchildStopped("after the move and the other notices")
				r.restartAndWalk()
				successor, before := r.resumeOnItsOwnTodo()
				if todo := r.board.revision(gcGrandchild); late.Revision >= todo {
					t.Fatalf("premise: the notice stands at %s's sequence %d, want it before the todo at %d", gcGrandchild, late.Revision, todo)
				}
				r.read(late)
				const stage = "after the grandchild's own notice arrived for the first time, after its own resume"
				r.requireResumedUntouched(stage, successor, before)
				r.restartAndWalk()
				r.requireResumedUntouched(stage+", a restart and the daemon's walk", successor, before)
			})
		}
	}
}

func gcOrder(noticesFirst bool) string {
	if noticesFirst {
		return "notices first"
	}
	return "move first"
}

// localStop stores gcStopped's move for cause and, committed with it, the notice TREE's producer
// writes on each open row below it, by gcStopped at the move's own sequence. Nothing is delivered.
func (r *gcRig) localStop(cause gcLocalCause) (intake.IssueHint, []intake.IssueHint) {
	move := r.localMove(cause.status, cause.actor, cause.statusRole)
	return move, r.notices(cause.actor, "backlog", move.Revision, r.openBelow()...)
}

func (r *gcRig) readAll(hints []intake.IssueHint) {
	r.t.Helper()
	for _, hint := range hints {
		r.read(hint)
	}
}

// restartAndWalk is a daemon restart and its recovery pass: the running issue worker settles and
// stops, a new one starts with nothing kept in memory, and it runs the daemon's walk (the roster read
// and a reload of every open issue).
func (r *gcRig) restartAndWalk() {
	r.t.Helper()
	r.settle()
	r.halt()
	r.start()
	r.walk()
}

// sessionEnds counts the requests that end a session of key's working implementer started at the
// outbox row from: each supervise row whose executor acts once its id is at or past the claim's last
// start row (workflow.StopActs; end_session, step_stop and issue_close). from 0 counts them all.
func (r *gcRig) sessionEnds(key string, from int64) int {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, payload from outbox where issue = $1 and kind = $2
		and payload->>'role' = $3 order by id`, key, string(record.OutboxKindSupervise), string(claim.RoleImplementer))
	if err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	defer rows.Close()
	ends := 0
	for rows.Next() {
		row := record.OutboxRow{Kind: record.OutboxKindSupervise, Issue: key}
		var payload []byte
		if err := rows.Scan(&row.ID, &payload); err != nil {
			r.t.Fatalf("read a supervise row of %s: %v", key, err)
		}
		row.Payload = payload
		decoded, err := record.DecodeOutboxPayload(row)
		request, ok := decoded.(record.SuperviseRequest)
		if err != nil || !ok {
			r.t.Fatalf("decode supervise row %d of %s: %T, %v", row.ID, key, decoded, err)
		}
		if workflow.StopActs(row.ID, request, from, nil) {
			ends++
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	return ends
}

// resumeOnItsOwnTodo is the grandchild's own authorized move back to work after its stop: a
// person's todo, which Dispatch stores at the grandchild's next sequence and the issue worker reads
// (applyLifecycle; its custody write clears the stop with ResumeStopped). The rig runs the workflow
// engine alone, without the blockers mirror and the admission of production's admit.Handlers, so this
// then writes what those write for that todo: the Dispatch copy at the todo's sequence, and the
// readmitted run with its successor's start on the same claim. It answers the start's outbox row and
// the grandchild's outbox as the resume left it.
func (r *gcRig) resumeOnItsOwnTodo() (int64, map[string]int) {
	t := r.t
	t.Helper()
	parent, labels := r.shape.grandchildParent(), []string{dispatch.LegionLabel}
	r.board.setStatus(gcGrandchild, "todo")
	todo := r.board.store(gcGrandchild, "issue.updated", gcPerson, map[string]any{"key": gcGrandchild, "title": gcGrandchild,
		"status": "todo", "rank": "Y", "labels": labels, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": parent})
	r.read(todo)
	if got := readIssue(t, r.pool, gcGrandchild); got == nil || got.StoppedBy != "" {
		t.Fatalf("premise: %s after its own todo stands as %+v, want the issue worker to have cleared its stop", gcGrandchild, got)
	}
	var start int64
	seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: gcGrandchild, Project: "LEGION", Seq: todo.Revision,
			Status: record.Carry("todo"), Parent: record.Carry(parent), Labels: record.Carry(labels), Rank: record.Carry("Y"),
			Applied: true}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set status = 'in_progress', dispatch_status = 'in_progress', phase = $2,
			linger_until = null, last_dispatch_seq = $3 where key = $1`, gcGrandchild, string(phase.Implementing), todo.Revision); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(gcGrandchild, record.SuperviseRequest{Op: "start", Tree: gcGrandchild, Role: claim.RoleImplementer,
			Generation: 1, Phase: phase.Implementing, Task: "Continue " + gcGrandchild + " after its own resume.", Entry: 1}, time.Now())
		if err != nil {
			return err
		}
		if start, err = records.EnqueueID(ctx, tx, row); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update claims set last_start_row = $2, session = $3, state = 'working' where issue = $1 and role = $4`,
			gcGrandchild, start, "ses-"+gcGrandchild+"-successor", string(claim.RoleImplementer))
		return err
	})
	if got := readIssue(t, r.pool, gcGrandchild); got == nil || !record.InWorkflow(*got) || got.StoppedBy != "" {
		t.Fatalf("premise: %s after its readmission stands as %+v, want it running with no stop", gcGrandchild, got)
	}
	return start, r.outbox(gcGrandchild)
}

// requireStopKept holds the grandchild's stop as the stop left it: stopped by r.by, its outbox
// unchanged from action, one release and one request to end its session, and nothing else moved.
func (r *gcRig) requireStopKept(stage string, action map[string]int) {
	r.t.Helper()
	if got := readIssue(r.t, r.pool, gcGrandchild); got == nil || got.StoppedBy != r.by {
		r.t.Errorf("%s: %s stands as %+v, want it kept stopped by %s", stage, gcGrandchild, got, r.by)
	}
	if got := r.outbox(gcGrandchild); !maps.Equal(got, action) {
		r.t.Errorf("%s: the outbox of %s holds %v, want %v from the stop alone", stage, gcGrandchild, got, action)
	}
	if releases := releasesOf(r.t, r.pool, gcGrandchild, claim.RoleImplementer); len(releases) != 1 {
		r.t.Errorf("%s: the working implementer of %s has release rows %+v, want exactly one", stage, gcGrandchild, releases)
	}
	if ends := r.sessionEnds(gcGrandchild, 0); ends != 1 {
		r.t.Errorf("%s: %d requests end the session of %s's working implementer, want exactly one", stage, ends, gcGrandchild)
	}
	r.requireIntermediateUnchanged(stage)
	r.requireBystandersUntouched(stage)
}

// requireResumedUntouched holds the grandchild as its own resume left it, whatever came after: no stop
// mark, still running, no request that ends the successor started at the outbox row successor, its
// outbox as the resume left it (before), the original stop's one release, and nothing else moved.
func (r *gcRig) requireResumedUntouched(stage string, successor int64, before map[string]int) {
	r.t.Helper()
	if got := readIssue(r.t, r.pool, gcGrandchild); got == nil || got.StoppedBy != "" || !record.InWorkflow(*got) {
		r.t.Errorf("%s: %s, which runs again on its own authorized move, stands as %+v; want it running with no stop: "+
			"a stop older than its resume stopped it again", stage, gcGrandchild, got)
	}
	if ends := r.sessionEnds(gcGrandchild, successor); ends != 0 {
		r.t.Errorf("%s: %d requests at or after the successor's start row %d end the session of %s's implementer; want none",
			stage, ends, successor, gcGrandchild)
	}
	if got := r.outbox(gcGrandchild); !maps.Equal(got, before) {
		r.t.Errorf("%s: the outbox of %s holds %v, want %v as its resume left it", stage, gcGrandchild, got, before)
	}
	if releases := releasesOf(r.t, r.pool, gcGrandchild, claim.RoleImplementer); len(releases) != 1 {
		r.t.Errorf("%s: the implementer of %s has release rows %+v, want the stop's one release alone", stage, gcGrandchild, releases)
	}
	r.requireIntermediateUnchanged(stage)
	r.requireBystandersUntouched(stage)
}
