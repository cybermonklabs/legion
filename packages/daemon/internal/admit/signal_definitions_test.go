package admit

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// definitionFact is one fact of a signal's row: its moment, and how the daemon is told of it,
// through the fact the daemon applies for it, or, for a slot holder, through the seed of a slot
// taken and a turn ended that the live signals' tests use (holderAt).
type definitionFact struct {
	at    time.Time
	apply func(t *testing.T, pool *pgxpool.Pool, lt *liveTest)
}

// definitionRow is one signal of signals.Names() as c-one-definition holds it: its facts in the
// order of their moments, the limit whose next crossing both sides compute, the moment after the
// last fact the row reads, and define, the signal's definition in internal/signals over the first
// n facts given to it directly at at: its value, its next crossing of limit and whether one is due.
type definitionRow struct {
	name   string
	limit  float64
	facts  []definitionFact
	after  time.Time
	define func(n int, at time.Time) (signals.Value, time.Time, bool)
}

// definitionRows is one row for each signal of signals.Names(). Every moment is at least six
// hours after the boot the test runs first, so each signal that counts over a span reads it
// whole, and its definition is given the coverage of a record with no gap.
func definitionRows() []definitionRow {
	whole := signals.Coverage{}

	idleAt := []time.Time{fixedNow, fixedNow.Add(10 * time.Minute)}
	idle := definitionRow{name: signals.Idle, limit: 0.5, after: fixedNow.Add(80 * time.Minute),
		define: func(n int, at time.Time) (signals.Value, time.Time, bool) {
			next, due := signals.IdleNext(whole, n, idleAt[:n], at, signals.DefaultIdleAfter, 0.5)
			return signals.IdleAt(whole, n, idleAt[:n], at, signals.DefaultIdleAfter), next, due
		}}
	for i, key := range []string{"ACME-303", gateHolder} {
		idle.facts = append(idle.facts, definitionFact{at: idleAt[i], apply: func(t *testing.T, pool *pgxpool.Pool, _ *liveTest) {
			t.Helper()
			holderAt(t, pool, key, idleAt[i].Add(-2*time.Hour), idleAt[i], false)
		}})
	}

	events := []signals.QueueEvent{
		{ID: 70, Repo: "acme/widgets", PullRequest: 7, At: fixedNow, Enters: true},
		{ID: 80, Repo: "acme/widgets", PullRequest: 8, At: fixedNow.Add(10 * time.Minute), Enters: true},
		{ID: 71, Repo: "acme/widgets", PullRequest: 7, At: fixedNow.Add(20 * time.Minute)},
	}
	queue := definitionRow{name: signals.Queue, limit: 0.5, after: fixedNow.Add(time.Hour),
		define: func(n int, at time.Time) (signals.Value, time.Time, bool) {
			waits := signals.WaitsOf(slices.Clone(events[:n]))
			next, due := signals.QueueNext(whole, waits, at, 0.5)
			return signals.QueueAt(whole, waits, at), next, due
		}}
	for i, event := range events {
		// GitHub's timeline of the pull request as a read of it after this event answers it.
		var timeline []signals.QueueEvent
		for _, earlier := range events[:i+1] {
			if earlier.PullRequest == event.PullRequest {
				timeline = append(timeline, earlier)
			}
		}
		queue.facts = append(queue.facts, definitionFact{at: event.At, apply: func(t *testing.T, pool *pgxpool.Pool, lt *liveTest) {
			t.Helper()
			applyThrough(t, pool, lt.admission, "outbox", fmt.Sprintf("queue-timeline:%d", i),
				intake.QueueTimeline{Repo: "acme/widgets", Number: event.PullRequest, Events: timeline})
		}})
	}

	type request struct {
		id     string
		ended  time.Time
		tokens int64
	}
	requests := []request{{"d1", fixedNow.Add(20 * time.Second), 3000}, {"d2", fixedNow.Add(70 * time.Second), 1500},
		{"d3", fixedNow.Add(100 * time.Second), 2000}}
	provider := definitionRow{name: signals.Provider, limit: 0.4, after: fixedNow.Add(5 * time.Minute),
		define: func(n int, at time.Time) (signals.Value, time.Time, bool) {
			// The minutes as the requests given leave them, each under newLiveTest's token limit
			// of 6,000 a minute: a minute the given requests did not reach holds no token.
			series := func(start time.Time) (signals.Minute, bool) {
				minute := signals.Minute{Limit: 6000}
				for _, r := range requests[:n] {
					if r.ended.Truncate(time.Minute).Equal(start) {
						minute.Uncached += r.tokens
					}
				}
				return minute, true
			}
			next, due := signals.ProviderNext(series, at, at.Truncate(time.Minute).Add(2*time.Minute), 0.4)
			return signals.ProviderAt(series, at), next, due
		}}
	for _, r := range requests {
		provider.facts = append(provider.facts, definitionFact{at: r.ended, apply: func(t *testing.T, pool *pgxpool.Pool, lt *liveTest) {
			t.Helper()
			lt.request(t, pool, r.id, r.ended, r.tokens)
		}})
	}

	killsAt := []time.Time{fixedNow, fixedNow.Add(10 * time.Minute), fixedNow.Add(20 * time.Minute)}
	kills := definitionRow{name: signals.Kills, limit: 2, after: fixedNow.Add(65 * time.Minute),
		define: func(n int, at time.Time) (signals.Value, time.Time, bool) {
			next, due := signals.KillsNext(whole, killsAt[:n], at, 2)
			return signals.KillsAt(whole, killsAt[:n], at), next, due
		}}
	for i, at := range killsAt {
		kills.facts = append(kills.facts, definitionFact{at: at, apply: func(t *testing.T, pool *pgxpool.Pool, lt *liveTest) {
			t.Helper()
			lt.kill(t, pool, uint64(i+1), at)
		}})
	}

	turns := []intake.DispatchAskTurn{
		{Key: "ACME-901", Mark: record.EventMark{Seq: 1}, Turn: signals.AskEvent{Kind: signals.AskOpened, Ask: "D1", Issue: "ACME-901"}},
		{Key: "ACME-902", Mark: record.EventMark{Seq: 1}, Turn: signals.AskEvent{Kind: signals.AskOpened, Ask: "D2", Issue: "ACME-902"}},
		{Key: "ACME-901", Mark: record.EventMark{Seq: 2}, Turn: signals.AskEvent{Kind: signals.AskAnswered, Ask: "D1", Issue: "ACME-901",
			State: signals.ReportsClosed}},
	}
	approvals := definitionRow{name: signals.Approvals, limit: 2, after: fixedNow.Add(30 * time.Minute),
		define: func(n int, _ time.Time) (signals.Value, time.Time, bool) {
			// The boot's read gave the project's default assignee, so the record holds the signal;
			// the approvals move only at an event, so no crossing is due without one.
			var state signals.ApprovalState
			state.SetDefaultAssignee("acme-owner@example.invalid")
			for _, turn := range turns[:n] {
				state.ApplyAsk(turn.Turn)
			}
			return signals.Value{Recorded: true, Value: float64(len(state.Waiting()))}, time.Time{}, false
		}}
	for i, turn := range turns {
		approvals.facts = append(approvals.facts, definitionFact{at: fixedNow.Add(time.Duration(i) * 10 * time.Minute),
			apply: func(t *testing.T, pool *pgxpool.Pool, lt *liveTest) {
				t.Helper()
				applyThrough(t, pool, lt.admission, "dispatch", fmt.Sprintf("dispatch:%s:%d", turn.Key, turn.Mark.Seq), turn)
			}})
	}

	return []definitionRow{idle, queue, provider, kills, approvals}
}

// liveSeries is the series name of the live signals' reading at at, through a transaction of pool.
func liveSeries(t *testing.T, pool *pgxpool.Pool, lt *liveTest, name string, at time.Time) SeriesReading {
	t.Helper()
	var reading LiveReading
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if reading, err = lt.live.Reading(context.Background(), tx, at); err != nil {
			t.Fatalf("read the live signals at %s: %v", at.Format(time.TimeOnly), err)
		}
	})
	for _, series := range reading.Series {
		if series.Name == name {
			return series
		}
	}
	t.Fatalf("the live signals read no %s series: %+v", name, reading.Series)
	return SeriesReading{}
}

// c-one-definition (dispatch://INFRA-5899's Verification): each of the five signals the daemon
// computes is its definition in internal/signals, taken as data from signals.Names(). For each
// signal the daemon is told its row's facts one by one, as it is told them in production (the
// fact path of each input, through the daemon's own chain of handlers), and the value the live
// signals compute from what the daemon keeps (LiveSignals.Reading) is held to the value the
// signal's definition computes from the same facts given to it directly: at a moment before the
// first fact, at each fact, and after the last one. The daemon's next crossing of the row's limit
// is held to the definition's in the same way. A signal of signals.Names() with no row fails, and
// so does a row whose definition reads one value at every moment, which would hold nothing.
//
// The state half of c-one-definition, that the state shows each signal's value, its limit,
// whether it holds admission and since when, and no value and no hold for a signal whose input is
// missing, is api's TestAdmissionSignalState.
func TestEachSignalTheDaemonComputesIsItsDefinitionOverTheSameFacts(t *testing.T) {
	rows := definitionRows()
	named := map[string]bool{}
	for _, row := range rows {
		named[row.name] = true
	}
	for _, name := range signals.Names() {
		if !named[name] {
			t.Errorf("the signal %s has no row of definitionRows", name)
		}
		delete(named, name)
	}
	for name := range named {
		t.Errorf("the row %s is of no signal of signals.Names()", name)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			lt := newLiveTest(t, 4, nil, SignalSwitch{Limits: map[string]float64{row.name: row.limit}})
			lt.boot(t, pool, fixedNow.Add(-7*time.Hour), "acme-owner@example.invalid")
			values := map[signals.Value]bool{}
			compare := func(n int, at time.Time, moment string) {
				t.Helper()
				got := liveSeries(t, pool, lt, row.name, at)
				value, next, due := row.define(n, at)
				values[value] = true
				if got.Value != value {
					t.Errorf("%s (%s): the daemon computes %+v, the definition %+v", moment, at.Format(time.TimeOnly), got.Value, value)
				}
				if got.Due != due || due && !got.Next.Equal(next) {
					t.Errorf("%s (%s): the daemon's next crossing of %v is %s (due %t), the definition's %s (due %t)",
						moment, at.Format(time.TimeOnly), row.limit, got.Next.Format(time.TimeOnly), got.Due, next.Format(time.TimeOnly), due)
				}
			}
			compare(0, row.facts[0].at.Add(-5*time.Minute), "before the first fact")
			for i, fact := range row.facts {
				lt.at(fact.at)
				fact.apply(t, pool, lt)
				compare(i+1, fact.at, fmt.Sprintf("at fact %d", i+1))
			}
			compare(len(row.facts), row.after, "after the last fact")
			if len(values) < 2 {
				t.Errorf("the definition reads %v at every moment of the row, so the row holds nothing of it", values)
			}
		})
	}
}
