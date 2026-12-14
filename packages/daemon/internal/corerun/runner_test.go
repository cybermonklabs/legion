package corerun_test

import (
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
)

// An event applied a second time under its key changes nothing and is answered the first apply's
// time and effects, even from a runner started after the first apply and at a later time. An event
// the core leaves unspent is applied again.
func TestADuplicateEventAppliesOnce(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	first := apply(t, newTally(pool, c), "s", "add-5", tallyEvent{Kind: "add", N: 5})
	c.Advance(time.Minute)
	again := apply(t, newTally(pool, c), "s", "add-5", tallyEvent{Kind: "add", N: 5})
	if got := total(t, pool, "s"); got != 5 {
		t.Fatalf("the tally after the event twice = %d, want 5: the repeat applied", got)
	}
	if !again.Repeat || first.Repeat {
		t.Fatalf("Repeat of the first apply = %v and of the second = %v, want false then true", first.Repeat, again.Repeat)
	}
	if again.At != first.At || !reflect.DeepEqual(again.Effects, first.Effects) {
		t.Fatalf("the repeat answered %+v, want the first apply's %+v", again, first)
	}
	want := []tallyEffect{{ID: 1, Kind: "answer", Total: 5}}
	if !reflect.DeepEqual(first.Effects, want) || first.At != ms(epoch) {
		t.Fatalf("the first apply answered %+v at %d, want %+v at %d", first.Effects, first.At, want, ms(epoch))
	}

	r := newTally(pool, c)
	refused := apply(t, r, "s", "refused", tallyEvent{Kind: "refuse"})
	again = apply(t, r, "s", "refused", tallyEvent{Kind: "refuse"})
	if refused.Repeat || again.Repeat || again.Effects[0].ID != refused.Effects[0].ID+1 {
		t.Fatalf("an unspent event answered %+v then %+v, want each applied, the second minting the next id", refused, again)
	}
}

// The runner's subjects are each subject its core applied an event to, once and by subject, and no
// subject of another core.
func TestTheSubjectsAreEverySubjectOfTheRunnersCore(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	r := newTally(pool, clocktest.New(epoch))
	if subjects, err := r.Subjects(t.Context()); err != nil || len(subjects) != 0 {
		t.Fatalf("the subjects before any apply = %q, %v; want none", subjects, err)
	}
	apply(t, r, "b", "add-1", tallyEvent{Kind: "add", N: 1})
	apply(t, r, "a", "add-1", tallyEvent{Kind: "add", N: 1})
	apply(t, r, "b", "add-2", tallyEvent{Kind: "add", N: 2})
	if _, err := pool.Exec(t.Context(), `insert into core_subjects (core, subject, now, minted) values ('another', 'c', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	subjects, err := r.Subjects(t.Context())
	if err != nil || !reflect.DeepEqual(subjects, []string{"a", "b"}) {
		t.Fatalf("the subjects = %q, %v; want [a b]", subjects, err)
	}
}

// A write that fails after the step rolls back the whole apply: the core's state, the carried
// effect's queue row, the kept effects, the subject's time and minted id, and the key. The same
// event applied again without the fault applies as if the first never ran, minting the same ids.
func TestACrashBetweenTheStepAndTheCommitLeavesNothing(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	r := newTally(pool, c)
	apply(t, r, "s", "add-1", tallyEvent{Kind: "add", N: 1})
	c.Advance(time.Minute)
	if _, err := r.Apply(t.Context(), "s", "add-2", tallyEvent{Kind: "add", N: 2, Ask: true, Fail: true, Timer: ms(epoch) + 1}); !errors.Is(err, errCarry) {
		t.Fatalf("the apply whose carrier fails answered %v, want the carrier's error", err)
	}
	if got := total(t, pool, "s"); got != 1 {
		t.Fatalf("the tally after the failed apply = %d, want 1", got)
	}
	for what, query := range map[string]string{
		"queue rows":    `select count(*) from corerun_queue`,
		"kept effects":  `select count(*) from core_effects`,
		"spent add-2":   `select count(*) from core_events where key = 'add-2'`,
		"later subject": `select count(*) from core_subjects where now <> ` + itoa(ms(epoch)) + ` or minted <> 1`,
	} {
		if n := count(t, pool, query); n != 0 {
			t.Errorf("%s after the failed apply = %d, want 0", what, n)
		}
	}
	retried := apply(t, r, "s", "add-2", tallyEvent{Kind: "add", N: 2, Ask: true, Timer: ms(epoch) + 1})
	want := []tallyEffect{{ID: 2, Kind: "answer", Total: 3}, {ID: 3, Kind: "ask"}, {ID: 4, Kind: "timer", Due: ms(epoch) + 1}}
	if retried.Repeat || !reflect.DeepEqual(retried.Effects, want) {
		t.Fatalf("the event applied again answered %+v, want %+v applied", retried, want)
	}
}

// The ids a step mints are kept across a restart: a runner started after the first apply loads the
// last id minted, so the next effect takes the id after it, and a kept effect is read back with the
// id it was stored under.
func TestEffectIDsSurviveAReload(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	apply(t, newTally(pool, c), "s", "ask", tallyEvent{Kind: "add", N: 1, Ask: true})
	reloaded := apply(t, newTally(pool, c), "s", "ask-again", tallyEvent{Kind: "add", N: 1, Ask: true})
	want := []tallyEffect{{ID: 3, Kind: "answer", Total: 2}, {ID: 4, Kind: "ask"}}
	if !reflect.DeepEqual(reloaded.Effects, want) {
		t.Fatalf("after a reload the step emitted %+v, want %+v", reloaded.Effects, want)
	}
	if n := count(t, pool, `select count(*) from core_effects where subject = 's' and id in (2, 4) and kind = 'ask'`); n != 2 {
		t.Fatalf("kept asks under ids 2 and 4 = %d, want both", n)
	}
	if n := count(t, pool, `select count(*) from corerun_queue where subject = 's' and id in (2, 4)`); n != 2 {
		t.Fatalf("queued asks under ids 2 and 4 = %d, want both", n)
	}
}

// A deadline that fell due while no runner ran is delivered at the next runner's boot sweep, once,
// carrying the time it was due at, at the runner time of the delivery; a second sweep delivers
// nothing, and a deadline not yet due waits.
func TestADeadlineThatFellDueDuringDowntimeIsDeliveredOnceAtBoot(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	due := ms(epoch.Add(10 * time.Second))
	later := ms(epoch.Add(time.Hour))
	apply(t, newTally(pool, c), "s", "timer", tallyEvent{Kind: "add", N: 1, Timer: due})
	apply(t, newTally(pool, c), "s", "later", tallyEvent{Kind: "add", N: 1, Timer: later})

	c.Advance(time.Minute)
	booted := newTally(pool, c)
	delivered, err := booted.Sweep(t.Context())
	if err != nil || delivered != 1 {
		t.Fatalf("the boot sweep delivered %d, %v; want the one deadline due", delivered, err)
	}
	if delivered, err := booted.Sweep(t.Context()); err != nil || delivered != 0 {
		t.Fatalf("a second sweep delivered %d, %v; want none", delivered, err)
	}
	rows, err := pool.Query(t.Context(), `select id, due, at from corerun_fired where subject = 's' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []fired
	for rows.Next() {
		var f fired
		if err := rows.Scan(&f.ID, &f.Due, &f.At); err != nil {
			t.Fatal(err)
		}
		got = append(got, f)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []fired{{ID: 2, Due: due, At: ms(epoch.Add(time.Minute))}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("deadlines delivered = %+v, want %+v", got, want)
	}
	if n := count(t, pool, `select count(*) from core_effects where subject = 's' and kind = 'timer'`); n != 1 {
		t.Fatalf("timers kept after the sweep = %d, want the one not due", n)
	}
}

// An effect's result comes back as an event naming the id the effect was stored under, read from
// the queue the effect was carried into; applying it ends the kept effect.
func TestAnEffectsResultEventNamesItsID(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	r := newTally(pool, c)
	apply(t, r, "s", "ask", tallyEvent{Kind: "add", N: 1, Ask: true})
	var id core.EffectID
	if err := pool.QueryRow(t.Context(), `select id from corerun_queue where subject = 's'`).Scan(&id); err != nil {
		t.Fatalf("read the queued ask: %v", err)
	}
	apply(t, r, "s", "result:"+itoa(core.Time(id)), tallyEvent{Kind: "result", Effect: id})
	if n := count(t, pool, `select count(*) from core_effects where subject = 's'`); n != 0 {
		t.Fatalf("kept effects after the result = %d, want the ask ended", n)
	}
	next := apply(t, r, "s", "after", tallyEvent{Kind: "add", N: 1})
	if next.Effects[0].ID != id+1 {
		t.Fatalf("the effect after the result took id %d, want %d", next.Effects[0].ID, id+1)
	}
}

// An effect that settles a kept effect ends it in the same apply, as an event naming it would, and
// leaves every other kept effect kept; a carried effect's queue row is written at the apply's
// runner time.
func TestAnEffectThatSettlesAKeptEffectEndsIt(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	c := clocktest.New(epoch)
	r := newTally(pool, c)
	apply(t, r, "s", "asks", tallyEvent{Kind: "add", N: 1, Ask: true})
	c.Advance(time.Minute)
	apply(t, r, "s", "ask-again", tallyEvent{Kind: "add", N: 1, Ask: true})
	if n := count(t, pool, `select count(*) from corerun_queue where subject = 's' and (id, at) in ((2, $1), (4, $2))`,
		ms(epoch), ms(epoch.Add(time.Minute))); n != 2 {
		t.Fatalf("queued asks at their applies' times = %d, want both", n)
	}
	withdrawn := apply(t, r, "s", "withdraw-2", tallyEvent{Kind: "withdraw", Effect: 2})
	if want := []tallyEffect{{ID: 5, Kind: "withdrawn", Ends: 2}}; !reflect.DeepEqual(withdrawn.Effects, want) {
		t.Fatalf("the withdrawal emitted %+v, want %+v", withdrawn.Effects, want)
	}
	rows, err := pool.Query(t.Context(), `select id from core_effects where subject = 's' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var kept []core.EffectID
	for rows.Next() {
		var id core.EffectID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []core.EffectID{4}; !reflect.DeepEqual(kept, want) {
		t.Fatalf("kept effects after the withdrawal = %v, want %v: the settled ask ended and the other kept", kept, want)
	}
}

func itoa(n core.Time) string { return strconv.FormatInt(int64(n), 10) }
