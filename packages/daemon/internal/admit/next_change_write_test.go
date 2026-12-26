package admit

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	ncwRoot  = "LEGION-870"
	ncwChild = "LEGION-871"
)

type ncwRig struct {
	t         *testing.T
	pool      *pgxpool.Pool
	admission *Admission
	identity  bool
	write     string
	facts     int
}

func newNCWRig(t *testing.T, identity bool) *ncwRig {
	t.Helper()
	return &ncwRig{t: t, pool: migratedPool(t), admission: quiet(t, 2), identity: identity}
}

func (r *ncwRig) apply(source string, fact intake.Fact) intake.Result {
	r.t.Helper()
	r.facts++
	result, err := applyRankedFact(r.t, context.Background(), r.pool, source, "ncw-"+strconv.Itoa(r.facts), fact, r.admission.engine, r.admission)
	if err != nil {
		r.t.Fatalf("apply fact %d (%T): %v", r.facts, fact, err)
	}
	return result
}

func (r *ncwRig) approveGate(key string) {
	r.t.Helper()
	approved := 1
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: key, ArtifactID: "artifact-" + key, LatestVersion: 1,
			ApprovedVersion: &approved}); err != nil {
			r.t.Fatalf("approve the gate of %s: %v", key, err)
		}
	})
}

func (r *ncwRig) childOnChange() {
	r.t.Helper()
	seedSlottedInPhase(r.t, r.pool, testProject, ncwRoot, "B", phase.Implementing, func(root *record.Issue) {
		root.DispatchStatus, root.LastDispatchSeq = "in_progress", 1
	})
	parent := ncwRoot
	putIssue(r.t, r.pool, record.Issue{Key: ncwChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: ncwChild, Tree: ncwRoot, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "B1",
		LastDispatchSeq: 1})
	r.approveGate(ncwRoot)
	r.approveGate(ncwChild)
	rcPullRequest(r.t, r.pool, ncwChild, 31)
	rcMerge(r.t, r.pool, r.admission, ncwChild, 31)
	rcRead(r.t, r.pool, r.admission, ncwChild, 1, time.Second, rcCheck(ncwChild, 31, "result-1"))
	r.changed(ncwChild)
}

func (r *ncwRig) rootOnChange() {
	r.t.Helper()
	seedSlottedInPhase(r.t, r.pool, testProject, ncwRoot, "B", phase.Merging, func(root *record.Issue) {
		root.Status, root.DispatchStatus, root.LastDispatchSeq = "retro", "retro", 1
	})
	r.approveGate(ncwRoot)
	rcPullRequest(r.t, r.pool, ncwRoot, 21)
	rcMerge(r.t, r.pool, r.admission, ncwRoot, 21)
	rcRead(r.t, r.pool, r.admission, ncwRoot, 1, time.Second, rcCheck(ncwRoot, 21, "result-1"))
	r.changed(ncwRoot)
}

func (r *ncwRig) changed(key string) {
	r.t.Helper()
	rcChanged(r.t, r.pool, key, 2, 1)
	if got := issue(r.t, r.pool, key); got.Phase != phase.Admitted || got.Status != "todo" {
		r.t.Fatalf("%s on its change stands in %s with %s, want admitted with todo", key, got.Phase, got.Status)
	}
	if r.identity {
		r.write = r.keepWrite(key)
	}
}

func (r *ncwRig) promote(key string) {
	r.t.Helper()
	tick(r.t, r.pool, r.admission, "tick-"+strconv.Itoa(r.facts))
	if got := issue(r.t, r.pool, key); got.Phase != phase.Planning || got.Status != "in_progress" || got.Generation != 2 {
		r.t.Fatalf("%s after the pass stands at generation %d in %s with %s, want its change promoted into planning with in_progress", key, got.Generation,
			got.Phase, got.Status)
	}
}

func (r *ncwRig) keepWrite(key string) string {
	r.t.Helper()
	var row *int64
	if err := r.pool.QueryRow(context.Background(), `select max(id) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = $2`,
		key, string(record.NextChangeStatusRow)).Scan(&row); err != nil || row == nil {
		r.t.Fatalf("read %s's next change todo row = %v, %v; want the one its change queued", key, row, err)
	}
	writeID := uuid.NewString()
	if _, err := r.pool.Exec(context.Background(), `insert into status_write_ids (write_id, issue, outbox_row, read_seq) values ($1, $2, $3, $4)`,
		writeID, key, *row, issue(r.t, r.pool, key).LastDispatchSeq); err != nil {
		r.t.Fatalf("keep the identity of %s's next change todo row %d: %v", key, *row, err)
	}
	return writeID
}

func (r *ncwRig) matchedAt(writeID string) int64 {
	r.t.Helper()
	var matched int64
	err := r.pool.QueryRow(context.Background(), `select coalesce(matched_seq, 0) from status_write_ids where write_id = $1`, writeID).Scan(&matched)
	if err == pgx.ErrNoRows {
		return -1
	}
	if err != nil {
		r.t.Fatalf("read the identity %s: %v", writeID, err)
	}
	return matched
}

func (r *ncwRig) lastRow() int64 {
	r.t.Helper()
	var id *int64
	if err := r.pool.QueryRow(context.Background(), `select max(id) from outbox`).Scan(&id); err != nil {
		r.t.Fatalf("read the newest outbox row: %v", err)
	}
	if id == nil {
		return 0
	}
	return *id
}

func (r *ncwRig) queuedSince(mark int64) []string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select id, kind, issue, payload from outbox where `+notStateRows+` and kind <> $2 and id > $1 order by id`,
		mark, string(record.OutboxKindCorePoint))
	if err != nil {
		r.t.Fatalf("read the outbox after row %d: %v", mark, err)
	}
	defer rows.Close()
	queued := []string{}
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			r.t.Fatalf("scan an outbox row: %v", err)
		}
		if row.Kind == record.OutboxKindStepRecord {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode outbox row %d: %v", row.ID, err)
		}
		switch p := payload.(type) {
		case record.StatusWrite:
			queued = append(queued, statusRow(row.Issue, p))
		case record.Notice:
			queued = append(queued, noticeRow(row.Issue, p))
		case record.SuperviseRequest:
			if p.Op == "start" && p.Task == "" && p.Phase != "" {
				continue
			}
			queued = append(queued, superviseRow(row.Issue, p.Op, p.Role, p.Phase, p.Generation, p.Task != ""))
		default:
			queued = append(queued, row.Issue+" "+string(row.Kind))
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox after row %d: %v", mark, err)
	}
	return queued
}

func statusRow(key string, write record.StatusWrite) string {
	return fmt.Sprintf("%s status %s %s over %s", key, write.Kind, write.Status, write.ObservedStatus)
}

func noticeRow(key string, notice record.Notice) string {
	var listed []string
	for line := range strings.SplitSeq(notice.Reason, "\n") {
		if strings.HasPrefix(line, "- ") {
			listed = append(listed, line)
		}
	}
	named := notice.Reason
	if len(listed) > 0 {
		named = strings.Join(listed, "\n")
	}
	return fmt.Sprintf("%s notice %s to %s: %s", key, notice.Kind, notice.Role, named)
}

func superviseRow(key string, op record.SuperviseOp, role claim.Role, at phase.Phase, generation uint64, tasked bool) string {
	text := fmt.Sprintf("%s %s %s %s generation %d", key, op, role, at, generation)
	if tasked {
		text += " with its task"
	}
	return text
}

type ncwStanding struct {
	generation, nextChange uint64
	changes                int
	phase                  phase.Phase
	status                 string
	hold                   *record.Hold
	gates                  map[record.DesignStep]record.DesignGate
}

func (r *ncwRig) standing(key string) ncwStanding {
	r.t.Helper()
	got := issue(r.t, r.pool, key)
	var gates map[record.DesignStep]record.DesignGate
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		var err error
		if gates, err = record.NewStore().GatesOf(context.Background(), tx, key); err != nil {
			r.t.Fatalf("read the gates of %s: %v", key, err)
		}
	})
	return ncwStanding{generation: got.Generation, nextChange: got.NextChange, changes: got.NextChanges, phase: got.Phase, status: got.Status,
		hold: got.Hold, gates: gates}
}

func (r *ncwRig) movedNothing(key string, before ncwStanding, seq, matched, mark int64) {
	r.t.Helper()
	if after := r.standing(key); !reflect.DeepEqual(after, before) {
		r.t.Fatalf("%s after its change's own todo = %+v, want it as it stood, %+v", key, after, before)
	}
	if queued := r.queuedSince(mark); len(queued) != 0 {
		r.t.Fatalf("its change's own todo queued %q, want nothing", queued)
	}
	if got := issue(r.t, r.pool, key); got.DispatchStatus != "todo" || got.LastDispatchSeq != seq {
		r.t.Fatalf("%s records Dispatch's %s at sequence %d, want todo at %d", key, got.DispatchStatus, got.LastDispatchSeq, seq)
	}
	if got := r.matchedAt(r.write); got != matched {
		r.t.Fatalf("the identity %s is matched at %d, want %d", r.write, got, matched)
	}
}

func markedEvent(key, writeID string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: "todo", Title: key, Rank: "B", HandedOver: true,
		ResolvedRepo: "acme/widgets", DaemonActor: true, ClaimKnown: true, WriteID: writeID, WriteSeq: seq}
	if key == ncwChild {
		fact.Parent, fact.Rank, fact.HandedOver = ncwRoot, "B1", false
	}
	return fact
}

func TestTheMarkedEventOfANextChangesTodoAfterPromotionMovesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key string
		number    int
		onChange  func(r *ncwRig)
	}{
		{name: "child", key: ncwChild, number: 31, onChange: (*ncwRig).childOnChange},
		{name: "root", key: ncwRoot, number: 21, onChange: (*ncwRig).rootOnChange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNCWRig(t, true)
			tc.onChange(r)
			r.promote(tc.key)
			before, mark := r.standing(tc.key), r.lastRow()

			r.apply("dispatch", markedEvent(tc.key, r.write, 2))

			r.movedNothing(tc.key, before, 2, 2, mark)
			rcRead(t, r.pool, r.admission, tc.key, 2, 2*time.Second, rcCheck(tc.key, tc.number, ""))
			if got := issue(t, r.pool, tc.key); got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 2 || got.NextChange != 0 {
				t.Fatalf("%s after a passing read of its change's checks stands at generation %d in %s with %s and change %d open, want its change 2 ended in verifying with testing",
					tc.key, got.Generation, got.Phase, got.Status, got.NextChange)
			}
		})
	}
}

type changeMoveOutcome struct {
	generation, nextChange uint64
	changes                int
	phase                  phase.Phase
	status, shown          string
	seq                    int64
	tree, readmitted       string
	queued                 []string
}

func (r *ncwRig) outcome(key string, mark int64) changeMoveOutcome {
	r.t.Helper()
	got := issue(r.t, r.pool, key)
	return changeMoveOutcome{generation: got.Generation, nextChange: got.NextChange, changes: got.NextChanges, phase: got.Phase, status: got.Status,
		shown: got.DispatchStatus, seq: got.LastDispatchSeq, tree: got.Tree, readmitted: fmt.Sprintf("%d@%d", got.ReadmittedGeneration, got.ReadmittedSeq),
		queued: r.queuedSince(mark)}
}

func childTodo(seq int64, daemon bool) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: ncwChild, Seq: seq, Type: "issue.updated", Status: "todo", Title: ncwChild, Parent: ncwRoot, Rank: "B1",
		ResolvedRepo: "acme/widgets", ClaimKnown: true}
	if daemon {
		fact.DaemonActor = true
	} else {
		fact.PersonActor = "a-person"
	}
	return fact
}

func routeTodo(seq int64, requester claim.Role) intake.DispatchIssue {
	parent := ncwRoot
	written := dispatch.Issue{Key: ncwChild, Project: testProject, Title: ncwChild, Status: "todo", Parent: &parent, Rank: "B1", LastSeq: seq,
		ResolvedRepo: "acme/widgets"}
	event := intake.OwnStatusWrite(written, requester, "")
	fact := intake.ObservedIssue(written)
	fact.Delivered = &event
	return fact
}

func readmittedRoot(key string, seq int64, suspended ...string) changeMoveOutcome {
	return changeMoveOutcome{generation: 3, changes: 1, phase: phase.Admitted, status: "in_progress", shown: "todo", seq: seq, tree: key,
		readmitted: fmt.Sprintf("3@%d", seq), queued: append(suspended,
			key+" design_gates_publish",
			statusRow(key, record.OrdinaryStatusWrite("in_progress", "todo", "")),
			superviseRow(key, "start", claim.RoleArchitect, "", 3, true),
		)}
}

func keptChange(key string, before changeMoveOutcome, seq int64) changeMoveOutcome {
	kept := before
	kept.shown, kept.seq = "todo", seq
	kept.queued = []string{statusRow(key, record.ReassertStatusWrite(before.status, "todo", seq))}
	return kept
}

// requestedChange is the outcome of a move to todo that reopens the root for its next change. who
// is the person the move names, which the architect's notice repeats back.
func requestedChange(key, who string, seq, request int64) changeMoveOutcome {
	reason := fmt.Sprintf("- %d (request) person %sset %s to todo (issue.updated, Dispatch sequence %d)", request, who, key, seq)
	return changeMoveOutcome{generation: 3, nextChange: 3, changes: 2, phase: phase.Planning, status: "in_progress", shown: "todo", seq: seq, tree: key,
		readmitted: "0@0", queued: []string{
			noticeRow(key, record.Notice{Kind: "next-change", Role: claim.RoleArchitect, Reason: reason}),
			statusRow(key, record.OrdinaryStatusWrite("in_progress", "todo", "")),
			superviseRow(key, "start", claim.RoleArchitect, "", 1, true),
			key + " plan_record",
			noticeRow(key, record.Notice{Kind: "phase-finished"}),
			superviseRow(key, "start", claim.RolePlanner, phase.Planning, 3, true),
		}}
}

func (r *ncwRig) phases(key string) []record.PhaseRow {
	r.t.Helper()
	var rows []record.PhaseRow
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		var err error
		if rows, err = record.NewStore().Phases(context.Background(), tx, key); err != nil {
			r.t.Fatalf("read the phase rows of %s: %v", key, err)
		}
	})
	return rows
}

func TestTodoFactsWithoutWriteIDsKeepOrStartWorkWithoutMatchingTheNextChangeWrite(t *testing.T) {
	t.Parallel()
	stoppedRoot := func(r *ncwRig) int64 {
		r.rootOnChange()
		apply(r.t, r.pool, r.admission, "root-backlog", mnwMove(ncwRoot, "", "backlog", 2, "person"), r.admission.engine)
		if rows := r.nextChangeRows(ncwRoot); rows != 0 {
			r.t.Fatalf("%s holds %d next change todo rows after its stop, want none", ncwRoot, rows)
		}
		if got := issue(r.t, r.pool, ncwRoot); got.StoppedBy != ncwRoot {
			r.t.Fatalf("%s after the person's backlog is stopped by %q, want its own key", ncwRoot, got.StoppedBy)
		}
		return r.lastRow()
	}
	for _, tc := range []struct {
		name       string
		key        string
		setup      func(r *ncwRig) int64
		move       func(r *ncwRig)
		want       changeMoveOutcome
		kept       bool
		refusedSeq int64
	}{
		{name: "person-todo", key: ncwChild, setup: promotedChild,
			move: func(r *ncwRig) { r.apply("dispatch", childTodo(4, false)) }, kept: true},
		{name: "set-status fact then event", key: ncwChild, setup: promotedChild,
			move: func(r *ncwRig) {
				r.apply("api", routeTodo(4, claim.RoleController))
				r.apply("dispatch", childTodo(4, true))
			}, kept: true},
		{name: "set-status event then fact", key: ncwChild, setup: promotedChild,
			move: func(r *ncwRig) {
				r.apply("dispatch", childTodo(4, true))
				r.apply("api", routeTodo(4, claim.RoleController))
			}, kept: true},
		{name: "rerun-child fact then event", key: ncwChild, setup: promotedChild,
			move: func(r *ncwRig) {
				r.apply("api", routeTodo(4, claim.RoleArchitect))
				r.apply("dispatch", childTodo(4, true))
			}, kept: true},
		{name: "rerun-child event then fact", key: ncwChild, setup: promotedChild,
			move: func(r *ncwRig) {
				r.apply("dispatch", childTodo(4, true))
				r.apply("api", routeTodo(4, claim.RoleArchitect))
			}, kept: true},
		// R36: a person's stop of the root holds this member until its own move, so the done
		// root's linger hands it over to nobody and the daemon's own todo of it starts nothing.
		{name: "hand-over", key: ncwChild, setup: func(r *ncwRig) int64 {
			r.childOnChange()
			apply(r.t, r.pool, r.admission, "root-backlog", mnwMove(ncwRoot, "", "backlog", 2, "person"), r.admission.engine)
			apply(r.t, r.pool, r.admission, "root-done", mnwMove(ncwRoot, "", record.DoneStatus, 3, "person"), r.admission.engine)
			rcApply(r.t, r.pool, r.admission, "linger", intake.LingerExpired{Issue: ncwRoot, Generation: 1})
			r.noHandOver()
			return r.lastRow()
		}, move: func(r *ncwRig) {
			handover := mnwMove(ncwChild, ncwRoot, "todo", 10, "")
			handover.DaemonActor = true
			apply(r.t, r.pool, r.admission, "child-handed-over", handover, r.admission.engine)
		}, refusedSeq: 10},
		{name: "person-handover", key: ncwRoot, setup: stoppedRoot, move: func(r *ncwRig) {
			move := mnwMove(ncwRoot, "", "todo", 3, "person")
			move.StatusChanged = true
			apply(r.t, r.pool, r.admission, "root-handed-over", move, r.admission.engine)
		}, want: requestedChange(ncwRoot, "a-person ", 3, 2)},
		{name: "daemon-todo-of-stopped-root", key: ncwRoot, setup: stoppedRoot, move: func(r *ncwRig) {
			move := mnwMove(ncwRoot, "", "todo", 3, "")
			move.DaemonActor, move.StatusChanged = true, true
			apply(r.t, r.pool, r.admission, "root-daemon-todo", move, r.admission.engine)
		}, refusedSeq: 3},
	} {
		for _, identity := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s", tc.name, map[bool]string{false: "no identity", true: "an open identity"}[identity]), func(t *testing.T) {
				t.Parallel()
				r := newNCWRig(t, identity)
				mark := tc.setup(r)
				want, standing, phases := tc.want, r.standing(tc.key), r.phases(tc.key)
				if tc.kept {
					want = keptChange(tc.key, r.outcome(tc.key, mark), 4)
				}
				var priorSlots []record.Slot
				var stopBy string
				if tc.refusedSeq != 0 {
					want = r.outcome(tc.key, mark)
					want.shown, want.seq = "todo", tc.refusedSeq
					priorSlots = slots(t, r.pool)
					stopBy = issue(t, r.pool, tc.key).StoppedBy
				}

				tc.move(r)

				if got := r.outcome(tc.key, mark); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s after the move = %+v\nwant %+v", tc.key, got, want)
				}
				if tc.kept || tc.refusedSeq != 0 {
					if after := r.standing(tc.key); !reflect.DeepEqual(after, standing) {
						t.Fatalf("%s after the move = %+v, want it on its change as it stood, %+v", tc.key, after, standing)
					}
					if after := r.phases(tc.key); !reflect.DeepEqual(after, phases) {
						t.Fatalf("the phase rows of %s after the move = %+v, want them as they stood, %+v", tc.key, after, phases)
					}
				}
				if tc.refusedSeq != 0 {
					if got := issue(t, r.pool, tc.key); stopBy == "" || got.StoppedBy != stopBy {
						t.Fatalf("%s after a daemon todo is stopped by %q, want the original stop %q", tc.key, got.StoppedBy, stopBy)
					}
					if after := slots(t, r.pool); !reflect.DeepEqual(after, priorSlots) {
						t.Fatalf("a daemon todo changed slots from %+v to %+v", priorSlots, after)
					}
					var starts int
					if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where id > $1 and issue = $2
						and kind = 'supervise' and payload->>'op' = 'start'`, mark, tc.key).Scan(&starts); err != nil || starts != 0 {
						t.Fatalf("%s after a refused daemon todo queued %d starts (%v), want none", tc.key, starts, err)
					}
				}
				if identity && r.matchedAt(r.write) != 0 {
					t.Fatalf("the identity %s is matched at %d after the move, want it open: the move is not its write", r.write, r.matchedAt(r.write))
				}
			})
		}
	}
}

func promotedChild(r *ncwRig) int64 {
	r.t.Helper()
	r.childOnChange()
	r.promote(ncwChild)
	return r.lastRow()
}

func (r *ncwRig) nextChangeRows(key string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = $2`,
		key, string(record.NextChangeStatusRow)).Scan(&count); err != nil {
		r.t.Fatalf("count %s's next change todo rows: %v", key, err)
	}
	return count
}

func (r *ncwRig) handOverWaits() {
	r.t.Helper()
	var fence *record.Handover
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		var err error
		if fence, err = record.NewStore().Handover(context.Background(), tx, ncwChild); err != nil {
			r.t.Fatalf("read the hand-over fence of %s: %v", ncwChild, err)
		}
	})
	if fence == nil || fence.Tree != ncwRoot || fence.Cancelled {
		r.t.Fatalf("the hand-over fence of %s = %+v, want one of %s's closed tree", ncwChild, fence, ncwRoot)
	}
	if rows := r.nextChangeRows(ncwChild); rows != 1 {
		r.t.Fatalf("%s holds %d next change todo rows, want its change's own unfinished", ncwChild, rows)
	}
}

// noHandOver is handOverWaits' negative: the stop that holds this member decides when it runs
// again, so its root's linger end gives it no tree of its own.
func (r *ncwRig) noHandOver() {
	r.t.Helper()
	var fence *record.Handover
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		var err error
		if fence, err = record.NewStore().Handover(context.Background(), tx, ncwChild); err != nil {
			r.t.Fatalf("read the hand-over fence of %s: %v", ncwChild, err)
		}
	})
	if fence != nil && !fence.Cancelled {
		r.t.Fatalf("the hand-over fence of %s = %+v, want none: %s's stop holds it", ncwChild, fence, ncwRoot)
	}
	if got := issue(r.t, r.pool, ncwChild); got.StoppedBy != ncwRoot {
		r.t.Fatalf("%s is stopped by %q, want %s's stop holding it", ncwChild, got.StoppedBy, ncwRoot)
	}
}

func (r *ncwRig) reconcile(listed ...intake.DispatchIssue) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(r.pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, r.admission)
		if _, err := r.admission.Reconcile(ctx, tx, listed, 1, intake.DispatchConsumerPosition{Idle: true}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		r.t.Fatalf("Reconcile: %v", err)
	}
	drainRank(r.t, r.pool, r.admission)
}

func listedChild(status string, seq int64, rank, writeID string, writeSeq int64) intake.DispatchIssue {
	parent := ncwRoot
	fact := intake.ListedIssue(dispatch.IssueSummary{Key: ncwChild, Title: ncwChild, Status: status, Parent: &parent, Rank: rank, LastSeq: seq,
		ResolvedRepo: "acme/widgets"})
	fact.WriteID, fact.WriteSeq = writeID, writeSeq
	return fact
}

func listedRoot(status string, seq int64, writeID string, writeSeq int64) intake.DispatchIssue {
	fact := intake.ListedIssue(dispatch.IssueSummary{Key: ncwRoot, Title: ncwRoot, Status: status, Rank: "B", HandedOver: true, LastSeq: seq,
		ResolvedRepo: "acme/widgets"})
	fact.WriteID, fact.WriteSeq = writeID, writeSeq
	return fact
}

func TestABootListingWhoseNewestStatusChangeIsTheMarkedWriteMovesNothing(t *testing.T) {
	t.Parallel()
	r := newNCWRig(t, true)
	r.childOnChange()
	r.promote(ncwChild)
	before, mark := r.standing(ncwChild), r.lastRow()

	r.reconcile(listedChild("todo", 3, "B1", r.write, 2))

	r.movedNothing(ncwChild, before, 3, 2, mark)
	mark = r.lastRow()
	r.reconcile(listedChild("todo", 5, "B0", "", 0))
	if after := r.standing(ncwChild); !reflect.DeepEqual(after, before) {
		t.Fatalf("%s after a later listing that still shows todo = %+v, want it as it stood, %+v", ncwChild, after, before)
	}
	if queued := r.queuedSince(mark); len(queued) != 0 {
		t.Fatalf("the later listing queued %q, want nothing", queued)
	}
	if got := issue(t, r.pool, ncwChild); got.Rank != "B0" || got.DispatchStatus != "todo" || got.LastDispatchSeq != 5 {
		t.Fatalf("%s after the later listing has rank %s and Dispatch's %s at %d, want the listing's rank B0 and todo at 5", ncwChild, got.Rank,
			got.DispatchStatus, got.LastDispatchSeq)
	}
	if got := r.matchedAt(r.write); got != 2 {
		t.Fatalf("the identity %s is matched at %d after the later listing, want the marked write's 2, where the first listing matched it", r.write, got)
	}
}

func TestTheMarkedEventAfterTheBootListingMatchedItMovesNothing(t *testing.T) {
	t.Parallel()
	r := newNCWRig(t, true)
	r.childOnChange()
	r.promote(ncwChild)
	r.reconcile(listedChild("todo", 3, "B1", r.write, 2))
	recorded, mark := withoutMovement(issue(t, r.pool, ncwChild)), r.lastRow()

	r.apply("dispatch", markedEvent(ncwChild, r.write, 2))

	if got := withoutMovement(issue(t, r.pool, ncwChild)); !reflect.DeepEqual(got, recorded) {
		t.Fatalf("%s after the write's event = %+v, want the record the listing left, %+v", ncwChild, got, recorded)
	}
	if queued := r.queuedSince(mark); len(queued) != 0 {
		t.Fatalf("the write's event queued %q, want nothing", queued)
	}
	if got := r.matchedAt(r.write); got != 2 {
		t.Fatalf("the identity %s is matched at %d after the write's event, want the marked write's 2, where the listing matched it", r.write, got)
	}
}

func TestAListedSummaryPastItsMatchedTodoRecordsTheObservationWithTheStatusKept(t *testing.T) {
	t.Parallel()
	r := newNCWRig(t, true)
	r.rootOnChange()
	rcRead(t, r.pool, r.admission, ncwRoot, 2, 2*time.Second, rcCheck(ncwRoot, 21, ""))
	if got := issue(t, r.pool, ncwRoot); got.Phase != phase.Verifying || got.Status != "testing" || got.NextChange != 0 || got.LastDispatchSeq >= 20 {
		t.Fatalf("%s after a passing read of its change's checks stands in %s with %s, change %d open, at sequence %d; want its change ended in verifying with testing, below 20",
			ncwRoot, got.Phase, got.Status, got.NextChange, got.LastDispatchSeq)
	}
	r.apply("dispatch", markedEvent(ncwRoot, r.write, 20))
	if got := r.matchedAt(r.write); got != 20 {
		t.Fatalf("the identity %s is matched at %d after the write's event, want 20", r.write, got)
	}
	before, mark := r.standing(ncwRoot), r.lastRow()

	r.reconcile(listedRoot("todo", 30, r.write, 20))

	r.movedNothing(ncwRoot, before, 30, 20, mark)
	if got := issue(t, r.pool, ncwRoot); got.Phase != phase.Verifying || got.Status != "testing" {
		t.Fatalf("%s after the listing stands in %s with %s, want verifying with testing", ncwRoot, got.Phase, got.Status)
	}
}

func suspendsOf(key string, generation uint64) []string {
	var rows []string
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		rows = append(rows, superviseRow(key, "end_session", role, "", generation, false))
	}
	return rows
}

func childParked(seq int64) changeMoveOutcome {
	return changeMoveOutcome{generation: 2, nextChange: 2, changes: 1, phase: phase.Done, status: "backlog", shown: "backlog", seq: seq, tree: ncwRoot,
		readmitted: "0@0", queued: append(suspendsOf(ncwChild, 2),
			ncwChild+" claim_release",
			ncwChild+" issue_suspend",
			noticeRow(ncwChild, record.Notice{Kind: "child-status", Role: claim.RoleArchitect, Reason: ncwChild + " is backlog"}),
		)}
}

func TestBootListingsWithoutWriteIDsApplyStatusWithoutMatchingTheNextChangeWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		listed intake.DispatchIssue
		want   changeMoveOutcome
		kept   bool
	}{
		{name: "a person's todo", listed: listedChild("todo", 4, "B1", "", 0), kept: true},
		{name: "a person's backlog", listed: listedChild("backlog", 4, "B1", "", 0), want: childParked(4)},
		{name: "the write never landed", listed: listedChild("in_progress", 2, "B1", "", 0), want: changeMoveOutcome{generation: 2, nextChange: 2, changes: 1,
			phase: phase.Planning, status: "in_progress", shown: "in_progress", seq: 2, tree: ncwRoot, readmitted: "0@0", queued: []string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNCWRig(t, true)
			r.childOnChange()
			r.promote(ncwChild)
			mark := r.lastRow()
			want, standing, phases := tc.want, r.standing(ncwChild), r.phases(ncwChild)
			if tc.kept {
				want = keptChange(ncwChild, r.outcome(ncwChild, mark), 4)
			}

			r.reconcile(tc.listed)

			if got := r.outcome(ncwChild, mark); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s after the listing = %+v\nwant %+v", ncwChild, got, want)
			}
			if tc.kept {
				if after := r.standing(ncwChild); !reflect.DeepEqual(after, standing) {
					t.Fatalf("%s after the listing = %+v, want it on its change as it stood, %+v", ncwChild, after, standing)
				}
				if after := r.phases(ncwChild); !reflect.DeepEqual(after, phases) {
					t.Fatalf("the phase rows of %s after the listing = %+v, want them as they stood, %+v", ncwChild, after, phases)
				}
			}
			if got := r.matchedAt(r.write); got != 0 {
				t.Fatalf("the identity %s is matched at %d after the listing, want it open", r.write, got)
			}
		})
	}
}
