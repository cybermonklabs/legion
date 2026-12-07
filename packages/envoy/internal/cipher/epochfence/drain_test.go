package epochfence_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// drainStart is the moment each drain row's fake clock stands at when its first raise is made:
// every cut_by a row writes is a moment of that fake, which the drain judges each cut by.
var drainStart = time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)

// The raise route's bound on its drain, 25 s on the clock the drain waits on (api's
// legionEpochRaiseBound), and how often a drain reads its writes again.
const (
	raiseBound = 25 * time.Second
	drainPoll  = 250 * time.Millisecond
)

// write inserts one airlock write of grant, of account at epoch, whose cut_by is cutBy, answered
// or not, as the airlock's registration and renewals leave one, and answers its id.
func (r *raiseRig) write(t *testing.T, account string, epoch epochfence.Epoch, grant string, cutBy time.Time, answered bool) string {
	t.Helper()
	var id string
	if err := r.st.Pool.QueryRow(context.Background(), `insert into legion_epoch_writes (id, account, project, epoch, grant_id, cut_by, answered)
		values (gen_random_uuid(), $1, $2, $3, $4, $5, $6) returning id::text`, account, epoch.Project, epoch.Value, grant, cutBy, answered).Scan(&id); err != nil {
		t.Fatalf("insert a write of grant %s at %s: %v", grant, epoch, err)
	}
	return id
}

// writes is the id of every write the table holds, in id order.
func (r *raiseRig) writes(t *testing.T) []string {
	t.Helper()
	rows, err := r.st.Pool.Query(context.Background(), `select id::text from legion_epoch_writes order by id`)
	if err != nil {
		t.Fatalf("read the writes: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the writes: %v", err)
	}
	return ids
}

// drained is what one drain answered.
type drained struct {
	waited []string
	err    error
}

// drainRun is one drain, running on fake, which the row moves a poll at a time.
type drainRun struct {
	fake *clocktest.Fake
	// deadline is the moment the raise route's bound ends the drain, on fake.
	deadline time.Time
	done     chan drained
	// answer and answeredAt are what the drain answered and the moment fake stood at then, once
	// it has.
	answer     *drained
	answeredAt time.Time
}

// raiseAndDrain raises the daemon's fence for fencedProject to epoch and starts its drain as the
// raise route makes them: the raise, then the drain under the route's bound, taken on fake, which
// the drain also sleeps on and reads each cut by. It fails t unless the raise answers.
func (r *raiseRig) raiseAndDrain(t *testing.T, fake *clocktest.Fake, epoch int64) (epochfence.Raised, *drainRun) {
	t.Helper()
	raised, err := r.raise(context.Background(), epoch)
	if err != nil {
		t.Fatalf("the raise to %d: %v", epoch, err)
	}
	ctx, cancel := fake.WithTimeout(context.Background(), raiseBound)
	t.Cleanup(cancel)
	run := &drainRun{fake: fake, deadline: fake.Now().Add(raiseBound), done: make(chan drained, 1)}
	go func() {
		waited, err := epochfence.Drain(ctx, r.st.Pool, daemonAccount, at(epoch), epochfence.Clock{Waits: fake, Now: fake.Now})
		run.done <- drained{waited: waited, err: err}
	}()
	return raised, run
}

// until moves the fake on one poll at a time, each move once the drain has armed its next poll,
// until the drain answers or the fake stands at stop. It answers whether the drain has answered.
func (d *drainRun) until(t *testing.T, stop time.Time) bool {
	t.Helper()
	for {
		next := d.fake.Now().Add(drainPoll)
		// The route's bound is armed at its own moment, which one poll of the drain falls on.
		armedThen := 1
		if next.Equal(d.deadline) {
			armedThen = 2
		}
		testwait.Until(t, fmt.Sprintf("the drain to answer, or to arm its next read at %s", next), func() (string, bool) {
			select {
			case answer := <-d.done:
				d.answer, d.answeredAt = &answer, d.fake.Now()
				return "answered", true
			default:
			}
			armed := d.fake.Armed()
			armedAtNext := 0
			for _, deadline := range armed {
				if deadline.Equal(next) {
					armedAtNext++
				}
			}
			return fmt.Sprint(armed), d.answer != nil || armedAtNext >= armedThen
		})
		if d.answer != nil {
			return true
		}
		if !d.fake.Now().Before(stop) {
			return false
		}
		d.fake.Advance(drainPoll)
	}
}

// TestTheRaiseWaitsForEachOlderWriteAndAnswersWithin21Seconds: a raise's drain waits for each
// airlock write of a lower epoch of its account and project, on a fake clock that drives both its
// reads of each cut and its sleeps. A write answered 3 s after the raise ends the wait at 3 s; an
// unanswered one ends it at its cut_by + 10 s; a write of the new epoch, of another account and of
// another project is not waited for; the drain answers the older writes there at its start, and
// deletes them; no case passes 21 s from the registration of the write it waited for. A drain held
// past the route's 25 s bound, by a write whose cut_by the row moves on, answers
// *epochfence.DrainIncomplete naming that write, which the route answers 503
// EPOCH_DRAIN_INCOMPLETE, with the fence row moved; and a raise of the same epoch then waits for
// that write again.
//
// The named control: make epochfence.Drain return at once, and the row answered at 3 s fails, since
// the drain answers at the raise.
func TestTheRaiseWaitsForEachOlderWriteAndAnswersWithin21Seconds(t *testing.T) {
	t.Parallel()
	// registeredAt is the moment the airlock registered a write of cut_by cutBy: its cut is
	// CutAfter past its registration.
	registeredAt := func(cutBy time.Time) time.Time { return cutBy.Add(-epochfence.CutAfter) }
	within21 := func(t *testing.T, answeredAt, registered time.Time) {
		t.Helper()
		if waited := answeredAt.Sub(registered); waited > 21*time.Second {
			t.Errorf("the drain answered %s after the registration of the write it waited for; want within 21 s", waited)
		}
	}

	t.Run("a write answered 3 s after the raise ends the wait at 3 s", func(t *testing.T) {
		t.Parallel()
		r, fake := newRaiseRig(t), clocktest.New(drainStart)
		older := r.granted(t, daemonSubject, at(4))
		cutBy := drainStart.Add(epochfence.CutAfter)
		id := r.write(t, daemonAccount, at(4), older.grant, cutBy, false)
		_, run := r.raiseAndDrain(t, fake, 5)
		if run.until(t, drainStart.Add(3*time.Second-drainPoll)) {
			t.Fatalf("the drain answered %+v at %s, before the write it waits for was answered at %s", *run.answer, run.answeredAt, drainStart.Add(3*time.Second))
		}
		if err := epochfence.End(context.Background(), r.st.Pool, id); err != nil {
			t.Fatalf("answer write %s: %v", id, err)
		}
		if !run.until(t, drainStart.Add(3*time.Second)) {
			t.Fatalf("the drain had not answered at %s, a poll after its write was answered", fake.Now())
		}
		if run.answer.err != nil || !slices.Equal(run.answer.waited, []string{id}) || !run.answeredAt.Equal(drainStart.Add(3*time.Second)) {
			t.Errorf("the drain answered %v, %v at %s; want write %s waited for, at %s", run.answer.waited, run.answer.err, run.answeredAt, id, drainStart.Add(3*time.Second))
		}
		within21(t, run.answeredAt, registeredAt(cutBy))
		if left := r.writes(t); len(left) != 0 {
			t.Errorf("the drain left the writes %v; want the one it waited for deleted", left)
		}
	})

	t.Run("an unanswered write ends the wait at its cut_by + 10 s", func(t *testing.T) {
		t.Parallel()
		r, fake := newRaiseRig(t), clocktest.New(drainStart)
		older := r.granted(t, daemonSubject, at(4))
		// Registered 4 s before the raise.
		cutBy := drainStart.Add(epochfence.CutAfter - 4*time.Second)
		id := r.write(t, daemonAccount, at(4), older.grant, cutBy, false)
		_, run := r.raiseAndDrain(t, fake, 5)
		ends := cutBy.Add(10 * time.Second)
		if run.until(t, ends.Add(-drainPoll)) {
			t.Fatalf("the drain answered %+v at %s, before its unanswered write's cut_by + 10 s, %s", *run.answer, run.answeredAt, ends)
		}
		if !run.until(t, ends) {
			t.Fatalf("the drain had not answered at %s, its unanswered write's cut_by + 10 s", fake.Now())
		}
		if run.answer.err != nil || !slices.Equal(run.answer.waited, []string{id}) || !run.answeredAt.Equal(ends) {
			t.Errorf("the drain answered %v, %v at %s; want write %s waited for, at %s", run.answer.waited, run.answer.err, run.answeredAt, id, ends)
		}
		within21(t, run.answeredAt, registeredAt(cutBy))
		if left := r.writes(t); len(left) != 0 {
			t.Errorf("the drain left the writes %v; want the one past its cut deleted", left)
		}
	})

	t.Run("the drain names exactly the older writes and waits for no write of the new epoch, of another account or of another project", func(t *testing.T) {
		t.Parallel()
		r, fake := newRaiseRig(t), clocktest.New(drainStart)
		older, oldest := r.granted(t, daemonSubject, at(4)), r.granted(t, daemonSubject, at(3))
		newer := r.granted(t, daemonSubject, at(5))
		another := r.granted(t, otherSubject, at(4))
		elsewhere := r.granted(t, daemonSubject, epochfence.Epoch{Project: "OPS", Value: 4})
		openCut := drainStart.Add(time.Second)
		waitedFor := []string{
			r.write(t, daemonAccount, at(4), older.grant, drainStart.Add(epochfence.CutAfter), true),
			r.write(t, daemonAccount, at(3), oldest.grant, drainStart.Add(-20*time.Second), false),
			r.write(t, daemonAccount, at(4), older.grant, openCut, false),
		}
		slices.Sort(waitedFor)
		// Each open past the route's bound, so a drain that waited for any of them would not
		// answer before it.
		farCut := drainStart.Add(20 * time.Second)
		kept := []string{
			r.write(t, daemonAccount, at(5), newer.grant, farCut, false),
			r.write(t, otherAccount, at(4), another.grant, farCut, false),
			r.write(t, daemonAccount, epochfence.Epoch{Project: "OPS", Value: 4}, elsewhere.grant, farCut, false),
		}
		slices.Sort(kept)
		_, run := r.raiseAndDrain(t, fake, 5)
		ends := openCut.Add(10 * time.Second)
		if run.until(t, ends.Add(-drainPoll)) {
			t.Fatalf("the drain answered %+v at %s, before its open write's cut_by + 10 s, %s", *run.answer, run.answeredAt, ends)
		}
		if !run.until(t, ends) {
			t.Fatalf("the drain had not answered at %s, its open write's cut_by + 10 s: it waits for a write of the new epoch, of another account or of another project", fake.Now())
		}
		if run.answer.err != nil || !slices.Equal(run.answer.waited, waitedFor) || !run.answeredAt.Equal(ends) {
			t.Errorf("the drain answered %v, %v at %s; want the older writes %v, at %s", run.answer.waited, run.answer.err, run.answeredAt, waitedFor, ends)
		}
		within21(t, run.answeredAt, registeredAt(openCut))
		if left := r.writes(t); !slices.Equal(left, kept) {
			t.Errorf("after the drain the table holds the writes %v; want %v, the ones of the new epoch, of another account and of another project, and none it waited for", left, kept)
		}
	})

	t.Run("a drain held past the route's bound is incomplete, and the same epoch waits again", func(t *testing.T) {
		t.Parallel()
		r, fake := newRaiseRig(t), clocktest.New(drainStart)
		older := r.granted(t, daemonSubject, at(4))
		id := r.write(t, daemonAccount, at(4), older.grant, drainStart.Add(epochfence.CutAfter), false)
		_, run := r.raiseAndDrain(t, fake, 5)
		if run.until(t, drainStart.Add(15*time.Second)) {
			t.Fatalf("the drain answered %+v at %s, before its write's cut_by + 10 s", *run.answer, run.answeredAt)
		}
		// The write's cut moves on past the route's bound, as a renewal that never read the raise
		// would move it.
		movedCut := drainStart.Add(30 * time.Second)
		if _, err := r.st.Pool.Exec(context.Background(), `update legion_epoch_writes set cut_by = $2 where id = $1`, id, movedCut); err != nil {
			t.Fatalf("move write %s's cut on: %v", id, err)
		}
		if !run.until(t, run.deadline) {
			t.Fatalf("the drain had not answered at %s, the route's bound", fake.Now())
		}
		var incomplete *epochfence.DrainIncomplete
		if !errors.As(run.answer.err, &incomplete) || !slices.Equal(incomplete.Open, []string{id}) || incomplete.Project != fencedProject || incomplete.Epoch != 5 {
			t.Fatalf("the drain held past the route's bound answered %v, %v; want *DrainIncomplete naming write %s", run.answer.waited, run.answer.err, id)
		}
		if !run.answeredAt.Equal(run.deadline) {
			t.Errorf("the incomplete drain answered at %s; want at the route's bound, %s", run.answeredAt, run.deadline)
		}
		if epoch, ok := r.fence(t, daemonAccount); !ok || epoch != 5 {
			t.Errorf("the fence of %s is %d (row %t) after the incomplete drain; want 5, moved by the raise", daemonAccount, epoch, ok)
		}
		if left := r.writes(t); !slices.Equal(left, []string{id}) {
			t.Errorf("the incomplete drain left the writes %v; want %s, still open", left, id)
		}

		retry, again := r.raiseAndDrain(t, fake, 5)
		if !retry.Retry {
			t.Errorf("the second raise to 5 = %+v; want the retry", retry)
		}
		ends := movedCut.Add(10 * time.Second)
		if again.until(t, ends.Add(-drainPoll)) {
			t.Fatalf("the retry's drain answered %+v at %s, before the write's cut_by + 10 s, %s: it did not wait again", *again.answer, again.answeredAt, ends)
		}
		if !again.until(t, ends) {
			t.Fatalf("the retry's drain had not answered at %s, the write's cut_by + 10 s", fake.Now())
		}
		if again.answer.err != nil || !slices.Equal(again.answer.waited, []string{id}) || !again.answeredAt.Equal(ends) {
			t.Errorf("the retry's drain answered %v, %v at %s; want write %s waited for, at %s", again.answer.waited, again.answer.err, again.answeredAt, id, ends)
		}
		if left := r.writes(t); len(left) != 0 {
			t.Errorf("the retry's drain left the writes %v; want the one past its cut deleted", left)
		}
	})
}
