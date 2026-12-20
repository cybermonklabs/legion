package corerun_test

import (
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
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

// The runner keeps one core_subjects row under its core's name for each subject its core applied an
// event to, and leaves the row of another core under the same subject as it stood.
func TestTheRunnerKeepsOneSubjectRowForEachSubjectOfItsCore(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	r := newTally(pool, clocktest.New(epoch))
	if n := count(t, pool, `select count(*) from core_subjects where core = 'tally'`); n != 0 {
		t.Fatalf("the tally's subject rows before any apply = %d; want none", n)
	}
	if _, err := pool.Exec(t.Context(), `insert into core_subjects (core, subject, now, minted) values ('another', 'a', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	apply(t, r, "b", "add-1", tallyEvent{Kind: "add", N: 1})
	apply(t, r, "a", "add-1", tallyEvent{Kind: "add", N: 1})
	apply(t, r, "b", "add-2", tallyEvent{Kind: "add", N: 2})
	var subjects string
	if err := pool.QueryRow(t.Context(), `select string_agg(subject, ' ' order by subject) from core_subjects where core = 'tally'`).
		Scan(&subjects); err != nil || subjects != "a b" {
		t.Fatalf("the tally's subject rows = %q, %v; want a b", subjects, err)
	}
	if n := count(t, pool, `select count(*) from core_subjects where core = 'another' and subject = 'a' and now = 0 and minted = 0`); n != 1 {
		t.Fatalf("another core's row of subject a after the tally's applies = %d rows as it stood; want 1", n)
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
	if _, err := r.Apply(t.Context(), "s", "add-2", tallyEvent{Kind: "add", N: 2, Ask: true, Fail: true}); !errors.Is(err, errCarry) {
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
	retried := apply(t, r, "s", "add-2", tallyEvent{Kind: "add", N: 2, Ask: true})
	want := []tallyEffect{{ID: 2, Kind: "answer", Total: 3}, {ID: 3, Kind: "ask"}}
	if retried.Repeat || !reflect.DeepEqual(retried.Effects, want) {
		t.Fatalf("the event applied again answered %+v, want %+v applied", retried, want)
	}
}

// An apply under a judge (corerun.Judging) that keeps none of what its step emitted answers those
// effects as judged and leaves nothing: no state, no queue row, no kept effect, no subject row and
// no spent key, so the same event applied with no judge applies as if the judged apply never ran,
// minting the same ids. An apply under a judge that keeps its step's effects applies as one with
// no judge.
func TestAJudgeThatKeepsNothingLeavesNothing(t *testing.T) {
	t.Parallel()
	pool := tallyPool(t)
	r := newTally(pool, clocktest.New(epoch))
	var judged [][]tallyEffect
	none := corerun.Judging(t.Context(), func(effects []tallyEffect) bool {
		judged = append(judged, effects)
		return false
	})
	want := []tallyEffect{{ID: 1, Kind: "answer", Total: 2}, {ID: 2, Kind: "ask"}}
	result, err := r.Apply(none, "s", "add-2", tallyEvent{Kind: "add", N: 2, Ask: true})
	if err != nil || !result.Judged || result.Spent || result.Repeat || !reflect.DeepEqual(result.Effects, want) {
		t.Fatalf("the judged apply answered %+v, %v; want %+v judged, unspent", result, err, want)
	}
	if !reflect.DeepEqual(judged, [][]tallyEffect{want}) {
		t.Fatalf("the judge read %+v, want the step's effects once", judged)
	}
	for what, query := range map[string]string{
		"tallies":      `select count(*) from corerun_tallies`,
		"queue rows":   `select count(*) from corerun_queue`,
		"kept effects": `select count(*) from core_effects`,
		"spent keys":   `select count(*) from core_events`,
		"subject rows": `select count(*) from core_subjects`,
	} {
		if n := count(t, pool, query); n != 0 {
			t.Errorf("%s after the judged apply = %d, want 0", what, n)
		}
	}
	if applied := apply(t, r, "s", "add-2", tallyEvent{Kind: "add", N: 2, Ask: true}); applied.Judged || applied.Repeat || !reflect.DeepEqual(applied.Effects, want) {
		t.Fatalf("the same event with no judge answered %+v, want %+v applied", applied, want)
	}

	keeps := corerun.Judging(t.Context(), func([]tallyEffect) bool { return true })
	kept, err := r.Apply(keeps, "s", "add-3", tallyEvent{Kind: "add", N: 3})
	if err != nil || kept.Judged || !kept.Spent || total(t, pool, "s") != 5 {
		t.Fatalf("the apply its judge kept answered %+v, %v with the tally at %d; want it applied and spent at 5", kept, err, total(t, pool, "s"))
	}
	if again := apply(t, r, "s", "add-3", tallyEvent{Kind: "add", N: 3}); !again.Repeat {
		t.Fatalf("the kept apply's event again answered %+v, want the repeat of its spent key", again)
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
