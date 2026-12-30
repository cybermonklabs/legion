package admit

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stopWalkRig drives one stop two ways: the local walk of a person's backlog of a root, and the
// notice Dispatch sends each open descendant of that root, which names the root and the sequence of
// its backlog event. stopOutside is the descendant: a running root of its own tree beneath
// ownerChild, with its own slot and claims.
type stopWalkRig struct {
	*ownerRig
	notices int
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

func (r *stopWalkRig) notice(key, by string, bySeq int64) {
	r.t.Helper()
	r.notices++
	if result, err := applyRankedFact(r.t, r.t.Context(), r.pool, "dispatch", fmt.Sprintf("notice-%d", r.notices),
		intake.StopReached{Issue: key, By: by, Cause: record.StopBacklog, BySeq: bySeq}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("deliver Dispatch's notice of the stop of %s by %s at %d: refusal %+v, error %v", key, by, bySeq, result.Refusal, err)
	}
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
		r.notice(stopOutside, ownerRoot, seq)
		r.unchanged("after Dispatch's late notice of the stop of "+ownerRoot, stopOutside, before)

		r.notice(stopOutside, "OTHER-1", seq)
		r.stoppedBy("after the notice of another source's stop at the same sequence", stopOutside, "OTHER-1", before)
	})
	t.Run("Dispatch's notice first, the descendant's own todo, then the walk of the same stop", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		seq := issue(t, r.pool, ownerRoot).LastDispatchSeq + 1
		r.notice(stopOutside, ownerRoot, seq)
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
		r.notice(ownerSibling, ownerRoot, seq)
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
	t.Run("control: Dispatch's notice first, the descendant's own todo, then the walk of another stop", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		r.notice(stopOutside, ownerRoot, issue(t, r.pool, ownerRoot).LastDispatchSeq+1)
		r.resume(stopOutside)
		before := r.stand(stopOutside)
		seq := r.backlog(ownerChild)
		// The descendant runs again on its own todo, so the walk passes over it (workflow walkReaches,
		// daemon stopNotTakenYet); Dispatch's notice of this other stop, written into its log after
		// that todo, reaches it.
		r.noticeAsTheIssueWorker(stopOutside, ownerChild, seq, issue(t, r.pool, stopOutside).LastDispatchSeq+1)
		r.stoppedBy("after the walk of the stop of "+ownerChild, stopOutside, ownerChild, before)
	})
	t.Run("a person's stop whose event does not show its own move applies with no claim", func(t *testing.T) {
		t.Parallel()
		r := newStopWalkRig(t)
		recorded := issue(t, r.pool, ownerRoot)
		r.applyEvent("backlog-unshown", intake.DispatchIssue{Key: ownerRoot, ResolvedRepo: recorded.Repo, Seq: recorded.LastDispatchSeq + 1,
			Type: "issue.updated", Status: "backlog", Title: recorded.Title, Rank: recorded.Rank, HandedOver: true, PersonActor: "smoke"})
		for _, key := range []string{ownerRoot, ownerChild, stopOutside} {
			if got := issue(t, r.pool, key); got.StoppedBy != ownerRoot {
				t.Fatalf("%s after a person's backlog of %s whose event does not show the move is stopped by %q; want %s", key, ownerRoot, got.StoppedBy, ownerRoot)
			}
			if got := r.seen(key); len(got) != 0 {
				t.Fatalf("the stops seen of %s after a stop with no known sequence = %v; want none", key, got)
			}
		}
	})
}
