package admit

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// stopWalkRig drives one stop two ways: the local walk of a person's backlog of a root, and the
// notice Dispatch sends each open descendant of that root, which names the root and the sequence of
// its backlog event. stopOutside is the descendant: a running root of its own tree beneath
// ownerChild, with its own slot and claims.
type stopWalkRig struct {
	*ownerRig
}

func newStopWalkRig(t *testing.T) *stopWalkRig {
	t.Helper()
	return &stopWalkRig{ownerRig: seedStopTree(t, nil)}
}

// backlog is a person's backlog of key, and answers the sequence of that event: the by_seq of
// Dispatch's notice of the stop.
func (r *stopWalkRig) backlog(key string) int64 {
	r.t.Helper()
	r.personMove(key, "backlog", true)
	moved := issue(r.t, r.pool, key)
	if moved.DispatchStatus != "backlog" || moved.StoppedBy != key {
		r.t.Fatalf("premise: %s after its person's backlog shows %q in Dispatch at %d, stopped by %q; want backlog, stopped by itself",
			key, moved.DispatchStatus, moved.LastDispatchSeq, moved.StoppedBy)
	}
	return moved.LastDispatchSeq
}

func (r *stopWalkRig) seen(key string) map[string]int64 {
	r.t.Helper()
	seen := map[string]int64{}
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		stops, err := record.NewStore().StopsSeen(r.t.Context(), tx, key)
		if err != nil {
			r.t.Fatalf("read the stops seen of %s: %v", key, err)
		}
		for by, stop := range stops {
			seen[by] = stop.BySeq
		}
	})
	return seen
}

// resume is the descendant's own person todo: it clears the stop and readmits the root at its next
// generation, with a slot and new claims.
func (r *stopWalkRig) resume(key string) {
	r.t.Helper()
	before := issue(r.t, r.pool, key)
	r.personMove(key, "todo", true)
	settleOwedPasses(r.t, r.pool, r.admission)
	if got := issue(r.t, r.pool, key); got.StoppedBy != "" || got.Generation != before.Generation+1 || !r.slotted(key) {
		r.t.Fatalf("premise: %s after its own todo stands at %s, generation %d, stopped by %q, slotted %t; want it readmitted at generation %d",
			key, got.Phase, got.Generation, got.StoppedBy, r.slotted(key), before.Generation+1)
	}
}

func (r *stopWalkRig) resumeMember(key string) {
	r.t.Helper()
	before := issue(r.t, r.pool, key)
	r.personMove(key, "todo", false)
	settleOwedPasses(r.t, r.pool, r.admission)
	got := issue(r.t, r.pool, key)
	if got.StoppedBy != "" || got.Generation != before.Generation+1 || r.openRun(key) != 0 {
		r.t.Fatalf("premise: %s after its own todo stands at %s, generation %d, stopped by %q, open flow run %d; want it re-entered at generation %d, not started",
			key, got.Phase, got.Generation, got.StoppedBy, r.openRun(key), before.Generation+1)
	}
	if tag, err := r.pool.Exec(r.t.Context(), `update claims set generation = $2, session = session || '-relaunched', state = 'working'
		where issue = $1 and role = 'implementer'`, key, int64(got.Generation)); err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("launch the implementer of %s at generation %d: %d rows, %v", key, got.Generation, tag.RowsAffected(), err)
	}
	if _, err := r.pool.Exec(r.t.Context(), `insert into flow_runs (project, issue, began_at, began_by) values ($1, $2, $3, 'admission')`,
		testProject, key, fixedNow); err != nil {
		r.t.Fatalf("start the run of %s at generation %d: %v", key, got.Generation, err)
	}
}

func (r *stopWalkRig) openRun(key string) int64 {
	r.t.Helper()
	var id int64
	err := r.pool.QueryRow(r.t.Context(), `select coalesce(max(id), 0) from flow_runs where issue = $1 and ended_at is null`, key).Scan(&id)
	if err != nil {
		r.t.Fatalf("read the open flow run of %s: %v", key, err)
	}
	return id
}

func (r *stopWalkRig) slotted(key string) bool {
	return slices.ContainsFunc(slots(r.t, r.pool), func(slot record.Slot) bool { return slot.Issue == key })
}

type claimRow struct {
	role, state string
	generation  int64
	session     string
}

// walkStanding is what a stop would change of the descendant: its record, its slot, its claims, and the
// ends the outbox holds for its sessions.
type walkStanding struct {
	stoppedBy  string
	phase      string
	generation uint64
	slotted    bool
	claims     []claimRow
	ends       int
}

func (r *stopWalkRig) stand(key string) walkStanding {
	r.t.Helper()
	got := issue(r.t, r.pool, key)
	rows, err := r.pool.Query(r.t.Context(), `select role, state, generation, session from claims where issue = $1 order by role, generation, session`, key)
	if err != nil {
		r.t.Fatalf("read the claims of %s: %v", key, err)
	}
	claims, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (claimRow, error) {
		var c claimRow
		return c, row.Scan(&c.role, &c.state, &c.generation, &c.session)
	})
	if err != nil {
		r.t.Fatalf("read the claims of %s: %v", key, err)
	}
	return walkStanding{stoppedBy: got.StoppedBy, phase: string(got.Phase), generation: got.Generation, slotted: r.slotted(key),
		claims: claims, ends: len(endsOf(stopEnds(effects(r.t, r.pool)), key))}
}

func (r *stopWalkRig) unchanged(when, key string, before walkStanding) {
	r.t.Helper()
	if got := r.stand(key); !reflect.DeepEqual(got, before) {
		r.t.Fatalf("%s %s = %+v; want it as it stood, %+v: this stop already reached it, and it resumed after", key, when, got, before)
	}
}

func (r *stopWalkRig) stoppedBy(when, key, by string, before walkStanding) {
	r.t.Helper()
	got := r.stand(key)
	if got.stoppedBy != by || got.ends <= before.ends {
		r.t.Fatalf("%s %s = %+v, %d ends before; want it stopped by %s, with its sessions ended again", key, when, got, before.ends, by)
	}
}

// A person's stop of a root walks to each open descendant here, and Dispatch also sends each of them
// its own notice of that stop, naming the root and the sequence of its backlog event. Whichever comes
// second finds the claim the first took on the descendant and applies nothing there, also after the
// descendant resumed on its own todo; a stop of another source still applies.
func TestAStopReachesADescendantOnceWhetherItsWalkOrDispatchsNoticeComesFirst(t *testing.T) {
	t.Parallel()
	t.Run("the walk first records the sequence Dispatch's notice of the stop carries", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		seq := r.backlog(ownerRoot)
		for _, key := range []string{ownerChild, ownerGrandchild, stopOutside} {
			if got := issue(t, r.pool, key); got.StoppedBy != ownerRoot {
				t.Fatalf("premise: %s after the person's backlog of %s is stopped by %q; want %s", key, ownerRoot, got.StoppedBy, ownerRoot)
			}
			if got, want := r.seen(key), map[string]int64{ownerRoot: seq}; !maps.Equal(got, want) {
				t.Fatalf("the stops seen of %s after the person's backlog of %s at %d = %v; want %v: the root and its own event's sequence, "+
					"the pair Dispatch's notice of this stop carries", key, ownerRoot, seq, got, want)
			}
		}
	})
	t.Run("the walk first, the descendant's own todo, then Dispatch's notice of the same stop", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		seq := r.backlog(ownerRoot)
		r.resume(stopOutside)
		before := r.stand(stopOutside)
		r.deliverNotice(stopOutside, ownerRoot, seq)
		r.unchanged("after Dispatch's late notice of the stop of "+ownerRoot, stopOutside, before)

		r.deliverNotice(stopOutside, "OTHER-1", seq)
		r.stoppedBy("after the notice of another source's stop at the same sequence", stopOutside, "OTHER-1", before)
	})
	t.Run("Dispatch's notice first, the descendant's own todo, then the walk of the same stop", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		seq := issue(t, r.pool, ownerRoot).LastDispatchSeq + 1
		r.deliverNotice(stopOutside, ownerRoot, seq)
		if got, want := r.seen(stopOutside), map[string]int64{ownerRoot: seq}; issue(t, r.pool, stopOutside).StoppedBy != ownerRoot || !maps.Equal(got, want) {
			t.Fatalf("premise: %s after Dispatch's notice of the stop of %s at %d is stopped by %q, stops seen %v; want stopped by %s, %v",
				stopOutside, ownerRoot, seq, issue(t, r.pool, stopOutside).StoppedBy, got, ownerRoot, want)
		}
		r.resume(stopOutside)
		before := r.stand(stopOutside)
		if got := r.backlog(ownerRoot); got != seq {
			t.Fatalf("premise: the person's backlog of %s came at %d; want %d, the sequence the notice carried", ownerRoot, got, seq)
		}
		r.unchanged("after the walk of the stop whose notice it took first", stopOutside, before)
	})
	t.Run("Dispatch's notice first to a member of the root's own tree, its own todo, then the root's walk and leave of the same stop", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		seq := issue(t, r.pool, ownerRoot).LastDispatchSeq + 1
		r.deliverNotice(ownerSibling, ownerRoot, seq)
		if got, want := r.seen(ownerSibling), map[string]int64{ownerRoot: seq}; issue(t, r.pool, ownerSibling).StoppedBy != ownerRoot || !maps.Equal(got, want) {
			t.Fatalf("premise: %s after Dispatch's notice of the stop of %s at %d is stopped by %q, stops seen %v; want stopped by %s, %v",
				ownerSibling, ownerRoot, seq, issue(t, r.pool, ownerSibling).StoppedBy, got, ownerRoot, want)
		}
		r.resumeMember(ownerSibling)
		before, run := r.stand(ownerSibling), r.openRun(ownerSibling)
		if got := r.backlog(ownerRoot); got != seq {
			t.Fatalf("premise: the person's backlog of %s came at %d; want %d, the sequence the notice carried", ownerRoot, got, seq)
		}
		if got := r.openRun(ownerSibling); got != run {
			t.Errorf("the open flow run of %s after the root's leave = %d; want its run %d as it stood", ownerSibling, got, run)
		}
		r.unchanged("after the walk and the leave of the root whose stop's notice it took first", ownerSibling, before)
	})
	t.Run("control: Dispatch's notice first, the descendant's own todo, then the notice of another stop", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		r.deliverNotice(stopOutside, ownerRoot, issue(t, r.pool, ownerRoot).LastDispatchSeq+1)
		r.resume(stopOutside)
		before := r.stand(stopOutside)
		seq := r.backlog(ownerChild)
		if got := r.stand(stopOutside); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s after the walk of the stop of %s, before its notice = %+v; want it as it stood, %+v: the walk passes over a descendant "+
				"that runs again on its own todo, and only the notice stops it", stopOutside, ownerChild, got, before)
		}
		r.deliverNotice(stopOutside, ownerChild, seq)
		r.stoppedBy("after the notice of the stop of "+ownerChild, stopOutside, ownerChild, before)
	})
	t.Run("a person's edit that carries a backlog its event does not show moving stops nothing", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		recorded := issue(t, r.pool, ownerRoot)
		r.applyEvent("backlog-unshown", intake.DispatchIssue{Key: ownerRoot, ResolvedRepo: recorded.Repo, Seq: recorded.LastDispatchSeq + 1,
			Type: "issue.updated", Status: "backlog", Title: recorded.Title, Rank: recorded.Rank, HandedOver: true, PersonActor: "smoke"})
		for _, key := range []string{ownerRoot, ownerChild, stopOutside} {
			if got := issue(t, r.pool, key); got.StoppedBy != "" {
				t.Fatalf("%s after a person's edit of %s that carries a backlog its event does not show moving is stopped by %q; want no stop: "+
					"Dispatch stops work only at the move into the park, and this edit shows no move and no sequence of one", key, ownerRoot, got.StoppedBy)
			}
			if got := r.seen(key); len(got) != 0 {
				t.Fatalf("the stops seen of %s after an edit that carries a backlog = %v; want none", key, got)
			}
		}
	})
}

// A child's own log runs ahead of its root's, so a person's todo of the child carries a sequence above
// the root's later backlog event. The root's walk passes over the child, which runs again on that
// todo (workflow walkReaches); Dispatch's notice of the root's stop, written into the child's own log
// after the todo, stops it, and the notice's own sequence is the event that holds it (daemon
// applyStopNotice, record HoldStopSeq). The todo the issue worker already applied, delivered again,
// leaves that stop; the child's own backlog and todo after the notice end it.
func TestAnAlreadyAppliedTodoCannotClearALaterAncestorsStop(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, func(issues map[string]*record.Issue) {
		issues[ownerChild].LastDispatchSeq = 5
	})
	rig.mirrored = true
	child := issue(t, rig.pool, ownerChild)
	move := intake.DispatchIssue{Key: ownerChild, Seq: rig.nextSeq(ownerChild), Type: "issue.updated", Status: "todo",
		Title: child.Title, Rank: child.Rank, Parent: ownerRoot, HandedOver: child.HandedOver, ResolvedRepo: child.Repo,
		PersonActor: "smoke", StatusChanged: true}
	rig.applyEvent("the-childs-todo", move)
	if got := issue(t, rig.pool, ownerChild); got.LastDispatchSeq != move.Seq || got.DispatchStatus != move.Status {
		t.Fatalf("premise: the child's first todo left Dispatch showing %s at %d, want todo at %d", got.DispatchStatus, got.LastDispatchSeq, move.Seq)
	}
	rig.personMove(ownerRoot, "backlog", true)
	bySeq := issue(t, rig.pool, ownerRoot).LastDispatchSeq
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy != "" || move.Seq <= bySeq {
		t.Fatalf("premise: %s after its todo at %d and the backlog of %s at %d is stopped by %q; want it running on its todo, "+
			"which the walk passes over, at a sequence above the root's", ownerChild, move.Seq, ownerRoot, bySeq, got.StoppedBy)
	}
	notice := rig.deliverNotice(ownerChild, ownerRoot, bySeq)
	stopped := issue(t, rig.pool, ownerChild)
	if stopped.StoppedBy != ownerRoot || stopped.StopSeq != notice.Seq || notice.Seq <= move.Seq ||
		stopped.LastDispatchSeq != move.Seq || stopped.DispatchStatus != move.Status {
		t.Fatalf("premise: Dispatch's notice at %d of the stop of %s at %d left stopped_by=%q held at %d and Dispatch %s at %d; "+
			"want the ancestor stop held by the notice's own sequence, after the same todo at %d", notice.Seq, ownerRoot, bySeq,
			stopped.StoppedBy, stopped.StopSeq, stopped.DispatchStatus, stopped.LastDispatchSeq, move.Seq)
	}
	before := len(startsOf(t, rig.pool, ownerChild))
	rig.applyEvent("redelivery-with-a-different-envelope", move)
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy != ownerRoot || got.StopSeq != notice.Seq || got.Generation != stopped.Generation ||
		got.Phase != stopped.Phase || len(startsOf(t, rig.pool, ownerChild)) != before {
		t.Fatalf("redelivering the older todo left %s generation %d at %s stopped by %q held at %d, want the later ancestor stop held at %d and no new start",
			ownerChild, got.Generation, got.Phase, got.StoppedBy, got.StopSeq, notice.Seq)
	}
	rig.personMove(ownerChild, "backlog", false)
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy == "" {
		t.Fatalf("premise: %s after its own backlog is not stopped", ownerChild)
	}
	rig.personMove(ownerChild, "todo", false)
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy != "" {
		t.Fatalf("control: %s after its own backlog and todo, later than the notice at %d, is stopped by %q; want its stop ended",
			ownerChild, notice.Seq, got.StoppedBy)
	}
}

// A person moves a child back to todo, and the root's backlog then reaches the child before the
// issue worker reads that todo: the walk marks the child, and Dispatch writes its notice of the root's
// stop into the child's own log after the todo. The issue worker reads the child's log in order, so the
// todo reaches custody first, and it leaves the stop, because the notice that holds the child is later
// than the todo (record.Issue.TodoClearsHold). The notice, read next, records its own sequence as the
// event that holds the child; the child's own backlog and todo after it end the stop. The daemon side
// of this order is TestANativeChildTodoOlderThanItsHoldingStopDoesNotResume in package daemon.
func TestTheNoticeOfAStopHoldsAChildAgainstItsTodoOlderThanTheNotice(t *testing.T) {
	t.Parallel()
	rig := seedStopTree(t, nil)
	rig.mirrored = true
	todo := rig.unreadEvent(ownerChild)
	rig.personMove(ownerRoot, "backlog", true)
	bySeq := issue(t, rig.pool, ownerRoot).LastDispatchSeq
	walked := issue(t, rig.pool, ownerChild)
	notice := rig.writeNotice(ownerChild, ownerRoot, bySeq)
	if walked.StoppedBy != ownerRoot || walked.StopSeq != 0 || notice.Seq <= todo {
		t.Fatalf("premise: the backlog of %s at %d left %s stopped by %q held at %d, with Dispatch's notice at %d; "+
			"want the walk's stop, no event that holds it yet, and the notice after the todo at %d", ownerRoot, bySeq, ownerChild,
			walked.StoppedBy, walked.StopSeq, notice.Seq, todo)
	}
	starts := len(startsOf(t, rig.pool, ownerChild))
	rig.personMoveAt(ownerChild, "todo", walked.HandedOver, todo)
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy != ownerRoot || got.StopSeq != 0 || got.Generation != walked.Generation ||
		got.Phase != walked.Phase || len(startsOf(t, rig.pool, ownerChild)) != starts {
		t.Fatalf("its todo at %d, older than the notice at %d, left %s stopped by %q, held at %d, generation %d at %s, %d starts; "+
			"want the stop of %s as the walk left it, generation %d at %s, %d starts", todo, notice.Seq, ownerChild, got.StoppedBy,
			got.StopSeq, got.Generation, got.Phase, len(startsOf(t, rig.pool, ownerChild)), ownerRoot, walked.Generation, walked.Phase, starts)
	}
	delivered := rig.deliverNotice(ownerChild, ownerRoot, bySeq)
	if got := issue(t, rig.pool, ownerChild); delivered != notice || got.StoppedBy != ownerRoot || got.StopSeq != notice.Seq {
		t.Fatalf("Dispatch's notice %+v, read after the todo, left %s stopped by %q held at %d; want the stop of %s held at the notice's own sequence %d",
			delivered, ownerChild, got.StoppedBy, got.StopSeq, ownerRoot, notice.Seq)
	}
	rig.personMove(ownerChild, "backlog", false)
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy == "" {
		t.Fatalf("premise: %s after its own backlog is not stopped", ownerChild)
	}
	rig.personMove(ownerChild, "todo", false)
	if got := issue(t, rig.pool, ownerChild); got.StoppedBy != "" {
		t.Fatalf("control: %s after its own backlog and todo, later than the notice at %d, is stopped by %q; want its stop ended",
			ownerChild, notice.Seq, got.StoppedBy)
	}
}
