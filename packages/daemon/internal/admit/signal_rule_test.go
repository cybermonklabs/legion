package admit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Admission by signals: a pass admits a new run that takes a slot of the cap by the rule's own
// half (record.SlotRule.SignalsLet) from the snapshot its caller supplied (Admission.UseSignals)
// and the kind of the fact it runs for. The rows below are the table of the slot rule's readers
// (slotRuleReaders) for the choice Signals and the tests of what holds whatever the snapshot says:
// no slot is taken back for a signal, a run that continues takes its row back, a tick's releases
// stand, a signal with no record or no limit holds nothing, and a pass with no snapshot admits
// under the cap.

// killsSnapshot is the snapshot a pass reads where the kills read kills against a limit, and no
// other signal has a reading.
func killsSnapshot(kills, limit float64) signals.Snapshot {
	return signals.Snapshot{Readings: map[string]signals.Reading{
		signals.Kills: {Value: signals.Value{Recorded: true, Value: kills}, Limit: new(limit)},
	}}
}

// killsReader is what the reader useKillsReader registers gives each pass: the kills against their
// limit, with the cap as a ceiling (signals.Ceiling), and whether admission by signals is on. A
// test may change any of them between passes.
type killsReader struct {
	kills, limit float64
	bySignals    bool
}

// useKillsReader registers as a's reader of the signals (Admission.UseSignals) one whose every pass
// reads the snapshot of kills against limit (killsSnapshot) with the cap as a ceiling, with
// admission by signals on where bySignals is. It answers what that reader reads.
func useKillsReader(a *Admission, kills, limit float64, bySignals bool) *killsReader {
	reader := &killsReader{kills: kills, limit: limit, bySignals: bySignals}
	a.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) {
		snapshot := killsSnapshot(reader.kills, reader.limit)
		snapshot.Mode = signals.Ceiling
		return snapshot, reader.bySignals, nil
	})
	return reader
}

// signalsRule is record.MainRule admitting new runs by signals with the cap as a ceiling
// (signals.Ceiling): the rule the rows below name signals.
func signalsRule() record.SlotRule {
	return ruleWith("signals", func(rule *record.SlotRule) { rule.Signals = signals.Ceiling })
}

// signalAdmission is an admission of cap over acmeProject judging by rule, which reads each issue's
// priority as priorities names it (prioritized), and whose every pass reads snapshot, with
// admission by signals on.
func signalAdmission(t *testing.T, cap int, rule record.SlotRule, priorities map[string]record.Priority, snapshot signals.Snapshot) *Admission {
	t.Helper()
	admission := prioritizedAdmission(t, cap, rule, priorities)
	admission.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) { return snapshot, true, nil })
	return admission
}

// aPass is one kind of admission pass, applied through the daemon's own chain of handlers: the pass
// of an event (the resume's fact, which promotes as every fact but the tick does), of a signal's
// deadline (intake.SignalDeadline) and of the controller's tick.
type aPass struct {
	name  string
	apply func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
}

// passesOfEveryKind is the three kinds of pass (signals.PassKind), each under an event id of its
// own, so each applies once to a pool.
func passesOfEveryKind() []aPass {
	return []aPass{
		{"an event", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			t.Helper()
			applyThrough(t, pool, admission, "pause", "project-resumed", intake.ProjectResumed{})
		}},
		{"a deadline", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			t.Helper()
			applyThrough(t, pool, admission, "signals", "signal-deadline", intake.SignalDeadline{At: fixedNow})
		}},
		{"a tick", func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			t.Helper()
			tickThrough(t, pool, admission, "tick")
		}},
	}
}

// signalRuleReaders is the rows of the table of the slot rule's readers (slotRuleReaders) for
// admission by signals, under the main rule and under signals: a snapshot with one signal over its
// limit starts no new run, whatever its priority; and a snapshot under every limit starts the next
// issue at an event's pass and at a deadline's pass and none at a tick's pass. Each row's main run
// gives the cap its answer, the snapshot's mode being off.
func signalRuleReaders() []slotRuleReader {
	return []slotRuleReader{
		{
			reader:  "admit's capHold under signals: a signal at its limit holds every new run, a P0 issue among them",
			changes: []string{"Signals"},
			rule:    signalsRule(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				pool := migratedPool(t)
				const ranked, urgent = "ACME-260", "ACME-261"
				acmeQueuedRoot(t, pool, ranked, "b")
				acmeQueuedRoot(t, pool, urgent, "c")
				admission := signalAdmission(t, 3, rule, map[string]record.Priority{ranked: record.P1, urgent: record.P0}, killsSnapshot(2, 2))
				applyThrough(t, pool, admission, "pause", "project-resumed", intake.ProjectResumed{})
				return openedWord(t, pool, ranked, urgent)
			},
			main:    "the trees open of [ACME-260 ACME-261] are [ACME-260 ACME-261]",
			changed: "the trees open of [ACME-260 ACME-261] are []",
			why: "the cap of 3 lets both start; under a rule that admits by signals, the kills at their limit of 2 hold every new run, " +
				"the one at P0 as the one at P1",
		},
		{
			reader:  "admit's capHold under signals: a snapshot under every limit starts at an event's and a deadline's pass and not at a tick's",
			changes: []string{"Signals"},
			rule:    signalsRule(),
			outcome: func(t *testing.T, rule record.SlotRule) string {
				t.Helper()
				const queued = "ACME-262"
				var words []string
				for _, pass := range passesOfEveryKind() {
					pool := migratedPool(t)
					acmeQueuedRoot(t, pool, queued, "b")
					pass.apply(t, pool, signalAdmission(t, 3, rule, nil, killsSnapshot(1, 2)))
					words = append(words, pass.name+": "+openedWord(t, pool, queued))
				}
				return strings.Join(words, "; ")
			},
			main: "an event: the trees open of [ACME-262] are [ACME-262]; a deadline: the trees open of [ACME-262] are [ACME-262]; " +
				"a tick: the trees open of [ACME-262] are [ACME-262]",
			changed: "an event: the trees open of [ACME-262] are [ACME-262]; a deadline: the trees open of [ACME-262] are [ACME-262]; " +
				"a tick: the trees open of [ACME-262] are []",
			why: "the daemon's own rule starts the next issue at a tick as at any pass; under a rule that admits by signals the tick " +
				"starts no new run, which an event or a signal's deadline starts",
		},
	}
}

// The handler chain applies an intake.SignalDeadline and runs the admission pass of it and nothing
// else: the mirror writes no row of Dispatch's copy and the engine moves no issue, and the pass
// promotes as at any event, so the waiting root takes the free slot, with no tick notice queued
// although a controller is registered.
func TestASignalDeadlineFactRunsOnlyThePass(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const holder, queued = "ACME-270", "ACME-271"
	registerControllerFor(t, pool, acmeProject)
	acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "a", nil, nil)
	takeSlot(t, pool, holder)
	acmeQueuedRoot(t, pool, queued, "b")
	count := func(query string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", query, err)
		}
		return n
	}
	mirrored := count(`select count(*) from dispatch_issues`)
	applyThrough(t, pool, ruledAdmission(t, 2, record.MainRule, silent()), "signals", "signal-deadline", intake.SignalDeadline{At: fixedNow})
	if got := openedWord(t, pool, queued); got != "the trees open of [ACME-271] are [ACME-271]" {
		t.Errorf("after the deadline's pass: %s, want the waiting root started, as at any event", got)
	}
	if got := phaseWord(t, pool, holder) + "; " + slotWord(t, pool, holder); got != "ACME-270 stands in implementing; ACME-270 holds a slot" {
		t.Errorf("after the deadline's pass: %s, want the holder left as it stood", got)
	}
	if got := count(`select count(*) from dispatch_issues`); got != mirrored {
		t.Errorf("the mirror holds %d rows of Dispatch's issues after the deadline, want the %d it held: it writes none for the fact", got, mirrored)
	}
	if ticks := count(`select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'tick'`); ticks != 0 {
		t.Errorf("tick notices after the deadline's pass = %d, want none: it is no controller tick", ticks)
	}
}

// A signal that goes over its limit takes no slot back from a holder at any kind of pass, whether the
// signal is over its limit or every one is under it: three holders fill the ceiling of 3, and none
// leaves, and the root waiting for a slot starts at none.
func TestASignalOverItsLimitTakesNoSlotBack(t *testing.T) {
	t.Parallel()
	holders := []string{"ACME-275", "ACME-276", "ACME-277"}
	const queued = "ACME-278"
	for _, snapshot := range []struct {
		name string
		s    signals.Snapshot
	}{{"a signal at its limit", killsSnapshot(2, 2)}, {"every signal under its limit", killsSnapshot(1, 2)}} {
		pool := migratedPool(t)
		for i, key := range holders {
			acmeRoot(t, pool, key, phase.Implementing, "in_progress", fmt.Sprintf("a%d", i), nil, nil)
			takeSlot(t, pool, key)
		}
		acmeQueuedRoot(t, pool, queued, "d")
		admission := signalAdmission(t, 3, signalsRule(), nil, snapshot.s)
		for _, pass := range passesOfEveryKind() {
			pass.apply(t, pool, admission)
			var words []string
			for _, key := range holders {
				words = append(words, slotWord(t, pool, key))
			}
			got := strings.Join(words, "; ") + "; " + openedWord(t, pool, queued)
			want := "ACME-275 holds a slot; ACME-276 holds a slot; ACME-277 holds a slot; the trees open of [ACME-278] are []"
			if got != want {
				t.Errorf("%s, after %s: %s\nwant %s", snapshot.name, pass.name, got, want)
			}
		}
	}
}

// A tick under a signal rule gives back a slot held by an issue waiting on a Dispatch link.
// That release changes the line, so no new run starts until the daemon has a current decision.
// With that decision, a tick still starts no new run, the P0 issue as the P1 issue. The signal
// deadline's pass then starts both.
func TestASignalTickReleasesWaitersAndADeadlineAdmitsNewRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const waiter, blocker, ranked, urgent = "ACME-280", "ACME-281", "ACME-282", "ACME-283"
	acmeRoot(t, pool, waiter, phase.Implementing, "in_progress", "a", []string{blocker}, nil)
	takeSlot(t, pool, waiter)
	seedMirrorIn(t, pool, acmeProject, blocker, "in_progress")
	acmeQueuedRoot(t, pool, ranked, "b")
	acmeQueuedRoot(t, pool, urgent, "c")
	admission := signalAdmission(t, 3, signalsRule(), map[string]record.Priority{ranked: record.P1, urgent: record.P0}, killsSnapshot(1, 2))
	tickThrough(t, pool, admission, "tick-releases-slot")
	if got, want := slotWord(t, pool, waiter)+"; "+openedWord(t, pool, ranked, urgent),
		"ACME-280 holds no slot; the trees open of [ACME-282 ACME-283] are []"; got != want {
		t.Errorf("after the release changed the line: %s\nwant %s", got, want)
	}
	tickThrough(t, pool, admission, "tick-with-current-rank")
	if got, want := slotWord(t, pool, waiter)+"; "+openedWord(t, pool, ranked, urgent),
		"ACME-280 holds no slot; the trees open of [ACME-282 ACME-283] are []"; got != want {
		t.Errorf("after the tick: %s\nwant %s", got, want)
	}
	applyThrough(t, pool, admission, "signals", "signal-deadline", intake.SignalDeadline{At: fixedNow})
	if got, want := openedWord(t, pool, ranked, urgent), "the trees open of [ACME-282 ACME-283] are [ACME-282 ACME-283]"; got != want {
		t.Errorf("after the deadline's pass: %s, want %s", got, want)
	}
}

// TestTheCeilingAndSignalsStopOnlyNewRuns: the ceiling and the signals stop new runs only. A run
// the daemon started takes its permission at its first pass on this release (the cutover), gives
// its row back for a wait on a Dispatch link, and takes it back in the pass its link finishes,
// though the other holder fills the ceiling of one and, under signals, a signal stands at its
// limit, at the pass of an event, of a signal's deadline and of the controller's tick alike. The
// root that never ran waits through all of them, so the count stands above the ceiling and no new
// run joins it. Old behaviour, a return that waits for a free row, fails each case.
func TestTheCeilingAndSignalsStopOnlyNewRuns(t *testing.T) {
	t.Parallel()
	const waiter, blocker, holder, queued = "ACME-290", "ACME-291", "ACME-292", "ACME-293"
	for _, admitting := range []struct {
		name      string
		admission func(t *testing.T) *Admission
	}{
		{"the ceiling alone", func(t *testing.T) *Admission { return ruledAdmission(t, 1, record.MainRule, silent()) }},
		{"the ceiling and a signal at its limit", func(t *testing.T) *Admission {
			return signalAdmission(t, 1, signalsRule(), nil, killsSnapshot(2, 2))
		}},
	} {
		for _, pass := range passesOfEveryKind() {
			t.Run(admitting.name+"/"+pass.name, func(t *testing.T) {
				pool := migratedPool(t)
				acmeRoot(t, pool, waiter, phase.Implementing, "in_progress", "a", []string{blocker}, nil)
				takeSlot(t, pool, waiter)
				seedMirrorIn(t, pool, acmeProject, blocker, "in_progress")
				acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "b", nil, nil)
				takeSlot(t, pool, holder)
				acmeQueuedRoot(t, pool, queued, "c")
				admission := admitting.admission(t)
				tickThrough(t, pool, admission, "the-wait-begins")
				if got := issue(t, pool, waiter); !record.Continues(got) || holdsSlot(t, pool, waiter) {
					t.Fatalf("%s after its wait began holds a slot %t with permit %+v: want its row given back and its permission kept",
						waiter, holdsSlot(t, pool, waiter), got.RunPermit)
				}
				// The blocker finishes, as a later reading of Dispatch records it, past the seed's
				// sequence so the mirror's fence takes it.
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: blocker,
						Project: acmeProject, Seq: 2, Status: record.Carry("done"), Parent: record.Carry(""), Blockers: record.Carry([]string{})}); err != nil {
						t.Fatalf("finish %s in the mirror: %v", blocker, err)
					}
				})

				pass.apply(t, pool, admission)

				got := slotWord(t, pool, waiter) + "; " + slotWord(t, pool, holder) + "; " + openedWord(t, pool, queued)
				want := "ACME-290 holds a slot; ACME-292 holds a slot; the trees open of [ACME-293] are []"
				if got != want {
					t.Errorf("after %s: %s\nwant %s", pass.name, got, want)
				}
			})
		}
	}
	t.Run("a slotless carried phase still checks signals on first admission", func(t *testing.T) {
		pool := migratedPool(t)
		const carried = "ACME-294"
		acmeQueuedRoot(t, pool, carried, "a")
		root := issue(t, pool, carried)
		root.Phase, root.HandedOverFrom = phase.Held, "ACME-OLD"
		root.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
		putIssue(t, pool, root)
		admission := signalAdmission(t, 2, signalsRule(), nil, killsSnapshot(2, 2))
		applyThrough(t, pool, admission, "pause", "carried-first-admission", intake.ProjectResumed{})
		if record.Continues(issue(t, pool, carried)) || holdsSlot(t, pool, carried) {
			t.Fatal("a slotless carried phase bypassed the signal on its first admission")
		}
	})
	t.Run("recovery admits new runs in the shared decision's order", func(t *testing.T) {
		pool := migratedPool(t)
		const holder, later, first = "ACME-295", "ACME-296", "ACME-297"
		acmeRoot(t, pool, holder, phase.Implementing, "in_progress", "h", nil, nil)
		takeSlot(t, pool, holder)
		// The shared board-only decision puts P3 first, against priority-first order and key
		// order. Neither the admission pass nor recovery may substitute a local ordering.
		acmeQueuedRoot(t, pool, later, "z")
		acmeQueuedRoot(t, pool, first, "a")
		snapshot := killsSnapshot(2, 2)
		admission := signalAdmission(t, 1, signalsRule(), map[string]record.Priority{later: record.P0, first: record.P3}, snapshot)
		admission.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) {
			return snapshot, true, nil
		})
		apply := func(id string, fact intake.Fact) {
			t.Helper()
			result, err := intake.ApplyFact(t.Context(), pool, "test-recovery", id, fact,
				Handlers(record.NewStore(), acmeProject, admission.engine, admission)...)
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
			}
		}
		readRank := func() {
			t.Helper()
			ask := rankAsk(t, admission)
			answer := buildTestRank(t, pool, admission, ask, record.BoardRankAlone)
			applyTestRank(t, pool, admission, intake.RankDecisionRead{Ask: ask, Answer: &answer})
			if accepted, _ := admission.RankDecision(); accepted != ask.ID {
				t.Fatalf("the recovery decision was discarded: %+v", readTestRank(t, pool, admission).Unread)
			}
		}
		apply("both-gates-hold", intake.ProjectResumed{})
		readRank()
		assertRowHolders(t, pool, holder)
		for _, key := range []string{first, later} {
			if record.Continues(issue(t, pool, key)) {
				t.Fatalf("%s received first admission while the signal and ceiling held", key)
			}
		}
		apply("holder-ends", intake.DispatchIssue{Key: holder, ResolvedRepo: "acme/widgets", Seq: 2,
			Type: "issue.updated", Status: "done", Title: holder, Rank: "h"})
		readRank()
		assertSlots(t, pool, nil)
		// Capacity is free, but the signal alone still holds every new run.
		for _, key := range []string{first, later} {
			if record.Continues(issue(t, pool, key)) {
				t.Fatalf("%s received a permit before the signal recovered", key)
			}
		}
		snapshot = killsSnapshot(1, 2)
		apply("signal-recovers", intake.SignalDeadline{At: fixedNow})
		assertRowHolders(t, pool, first)
		if !record.Continues(issue(t, pool, first)) || record.Continues(issue(t, pool, later)) {
			t.Fatal("recovery did not admit only the first run of the shared board-only decision")
		}
		runBranchRows(t, pool, first)
		if starts := startsOfForProject(t, pool, acmeProject, first); len(starts) != 1 || !starts[0].claimable || starts[0].task == "" {
			t.Fatalf("the first ranked run's starts = %+v, want its architect's task claimable", starts)
		}
		apply("first-ranked-run-ends", intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets", Seq: 2,
			Type: "issue.updated", Status: "done", Title: first, Rank: "a", HandedOver: true})
		readRank()
		assertRowHolders(t, pool, later)
		if !record.Continues(issue(t, pool, later)) {
			t.Fatal("the next ranked run did not start after capacity recovered again")
		}
	})
}

// A signal with no record in the span, a signal with a record and no limit, and a snapshot with no
// reading hold no start, and a signal at its limit holds it: the pass of an event starts the waiting
// root in the first three cases and not in the last.
func TestAnUnrecordedSignalOrAnUnsetLimitHoldsNoStart(t *testing.T) {
	t.Parallel()
	for _, name := range signals.Names() {
		for _, tc := range []struct {
			name    string
			reading signals.Reading
			starts  bool
		}{
			{"at limit", signals.Reading{Value: signals.Value{Recorded: true, Value: 2}, Limit: new(2.0)}, false},
			{"below limit", signals.Reading{Value: signals.Value{Recorded: true, Value: 1}, Limit: new(2.0)}, true},
			{"missing input", signals.Reading{Value: signals.Value{Value: 9}, Limit: new(2.0)}, true},
			{"unset limit", signals.Reading{Value: signals.Value{Recorded: true, Value: 9}}, true},
			{"missing reading", signals.Reading{}, true},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				const queued = "ACME-285"
				acmeQueuedRoot(t, pool, queued, "a")
				snapshot := signals.Snapshot{Readings: map[string]signals.Reading{name: tc.reading}}
				applyThrough(t, pool, signalAdmission(t, 3, signalsRule(), map[string]record.Priority{queued: record.P0}, snapshot),
					"pause", "project-resumed", intake.ProjectResumed{})
				if got := record.Continues(issue(t, pool, queued)); got != tc.starts {
					t.Errorf("new P0 run has permission %t, want %t", got, tc.starts)
				}
			})
		}
	}
}

// Admission by signals is opt-in: a pass whose admission was given no signals, or whose signals say
// they are off, admits under the cap whatever rule it judges by, so a tick starts the waiting root
// under signals as under the daemon's own rule.
func TestAPassWithNoSignalsOrSignalsOffAdmitsUnderTheCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		configure func(*Admission)
	}{
		{"no signals registered", func(*Admission) {}},
		{"signals registered and off", func(a *Admission) {
			a.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) {
				return killsSnapshot(2, 2), false, nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const queued = "ACME-296"
			acmeQueuedRoot(t, pool, queued, "a")
			admission := ruledAdmission(t, 3, signalsRule(), silent())
			tc.configure(admission)
			tickThrough(t, pool, admission, "tick")
			if !treeOpenForProject(t, pool, acmeProject, queued) {
				t.Errorf("the waiting root's tree is not open after a tick: the cap lets it start, and no signal is on")
			}
		})
	}
}

// A reader of the signals that fails ends the pass with its error, wrapped with what the pass was
// reading, and the fact's transaction rolls back: the resume is not marked applied, so it applies
// again on its next delivery, and the root waiting for a free slot of the cap does not start.
func TestASignalReaderErrorEndsThePassAndChangesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const queued = "ACME-297"
	acmeQueuedRoot(t, pool, queued, "a")
	admission := ruledAdmission(t, 3, signalsRule(), silent())
	unread := errors.New("the signal facts are unreadable")
	admission.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) {
		return signals.Snapshot{}, false, unread
	})
	_, err := intake.ApplyFact(context.Background(), pool, "pause", "project-resumed", intake.ProjectResumed{},
		Handlers(record.NewStore(), acmeProject, admission.engine, admission)...)
	if !errors.Is(err, unread) || !strings.Contains(err.Error(), "read the signals") {
		t.Errorf("the resume's pass ended with %v, want the reader's error, wrapped with what the pass was reading", err)
	}
	var marked int
	if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'pause' and event_id = 'project-resumed'`).Scan(&marked); err != nil {
		t.Fatalf("read the resume's mark: %v", err)
	}
	if marked != 0 {
		t.Errorf("the resume is marked applied %d times, want its transaction rolled back", marked)
	}
	if treeOpenForProject(t, pool, acmeProject, queued) {
		t.Errorf("the waiting root's tree is open after a pass whose signals could not be read, want nothing changed")
	}
}

// A reader of the signals reads through the pass's own transaction, so it sees what the fact whose
// pass it is wrote before the pass: the row intake.ApplyFact writes to mark the fact applied, which
// no other transaction sees until the fact commits.
func TestTheSignalReaderReadsThroughThePassTransaction(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := ruledAdmission(t, 3, signalsRule(), silent())
	var read []string
	admission.UseSignals(func(ctx context.Context, tx pgx.Tx, _ time.Time) (signals.Snapshot, bool, error) {
		if tx == nil {
			read = append(read, "no transaction")
			return signals.Snapshot{}, false, nil
		}
		var marked int
		if err := tx.QueryRow(ctx, `select count(*) from processed_events where source = 'signals' and event_id = 'signal-deadline'`).Scan(&marked); err != nil {
			return signals.Snapshot{}, false, err
		}
		read = append(read, fmt.Sprintf("%d mark of the deadline", marked))
		return signals.Snapshot{}, false, nil
	})
	applyThrough(t, pool, admission, "signals", "signal-deadline", intake.SignalDeadline{At: fixedNow})
	if want := []string{"1 mark of the deadline"}; !slices.Equal(read, want) {
		t.Errorf("the reader read %q, want %q: the mark the deadline's fact wrote before its pass, through the pass's transaction", read, want)
	}
}

// A reader registered over the live signals (UseSignals after UseLiveSignals, as a whole-daemon
// proof's reader replaces the one openWorkflow registers) owns the pass whole, though the live
// signals' switch is on with a limit: the pass of an event it holds at its limit commits and logs
// the hold, the firing of a deadline the store never committed runs its pass, as every firing does
// where admission keeps no live signals, and starts the root once the reader is under its limit,
// and neither pass keeps a record of changes or a deadline, nor arms one.
func TestAControlledSignalReaderReplacesLivePassBookkeeping(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	lt := newLiveTest(t, 2, nil, on(map[string]float64{signals.Kills: 1}))
	reader := useKillsReader(lt.admission, 1, 1, true)
	acmeQueuedRoot(t, pool, gateQueued, "b")

	lt.resume(t, pool, "held-by-the-controlled-reader")
	if record.Continues(issue(t, pool, gateQueued)) || holdsSlot(t, pool, gateQueued) {
		t.Fatalf("after the event's pass %s has permission or a slot, want it held by the reader's kills at their limit", gateQueued)
	}
	if got, want := lt.heldLines(t), []string{gateQueued + " " + signals.Kills + "/ 1 at 1"}; !slices.Equal(got, want) {
		t.Errorf("held lines = %q, want %q: the reader's own value and limit", got, want)
	}

	reader.kills = 0
	applyThrough(t, pool, lt.admission, "signals", "uncommitted-deadline", intake.SignalDeadline{At: fixedNow, Fence: 1})
	if got, want := lt.passesFrom(0), []signals.PassKind{signals.PassEvent, signals.PassDeadline}; !slices.Equal(got, want) {
		t.Errorf("committed passes = %v, want %v: the firing runs its pass where admission keeps no live signals", got, want)
	}
	if !record.Continues(issue(t, pool, gateQueued)) || !holdsSlot(t, pool, gateQueued) {
		t.Errorf("after the deadline's pass %s has no permission or no slot, want it started under the reader's limit", gateQueued)
	}

	if got := committedDeadline(t, pool); got != (record.SignalDeadline{}) {
		t.Errorf("the committed deadline is %+v, want none: no pass under the reader keeps the live signals' deadline", got)
	}
	if armed, ok := lt.lastArmed(); ok {
		t.Errorf("the deadline %+v was armed, want none", armed)
	}
	if entries := recordOf(t, pool); len(entries) != 0 {
		t.Errorf("the record of changes holds %d entries, want none: no pass under the reader keeps a live reading", len(entries))
	}
}

func TestNewRunSignalsEveryClassificationAndLimit(t *testing.T) {
	t.Parallel()
	for _, priority := range p0Priorities {
		for _, name := range signals.Names() {
			rows := seriesRows()
			at := slices.IndexFunc(rows, func(r seriesRow) bool { return r.name == name })
			if at < 0 {
				t.Fatalf("no live input fixture for %s", name)
			}
			row := rows[at]
			for _, tc := range []struct {
				name   string
				limit  float64
				starts bool
			}{{"below", row.under, true}, {"equal", row.value, false}, {"above", row.value / 2, false}} {
				t.Run(priority.String()+"/"+name+"/"+tc.name, func(t *testing.T) {
					pool := migratedPool(t)
					// Classification and permission are the real persisted record, not a phase/slot seam.
					lt := newPersistedLiveTest(t, 4, on(map[string]float64{name: tc.limit}))
					row.arrange(t, pool, lt)
					acmeQueuedRoot(t, pool, gateQueued, "z")
					queued := issue(t, pool, gateQueued)
					queued.Priority = priority
					putIssue(t, pool, queued)
					lt.resume(t, pool, "ordinary-new-run")
					if got := issue(t, pool, gateQueued); record.Continues(got) != tc.starts || holdsSlot(t, pool, gateQueued) != tc.starts {
						t.Fatalf("new run = permit %+v, slot %t; want starts %t", got.RunPermit, holdsSlot(t, pool, gateQueued), tc.starts)
					}
					signal, part := store.SignalPart(name)
					var want []string
					if !tc.starts {
						want = []string{fmt.Sprintf("%s %s/%s %v at %v", gateQueued, signal, part, row.value, tc.limit)}
					}
					if got := lt.heldLines(t); !slices.Equal(got, want) {
						t.Fatalf("held log = %v, want exact issue/signal/value/limit %v", got, want)
					}
				})
			}
		}
	}
}

// newRunFact deliberately performs no fixture rank read. Rank-barrier tests must observe
// exactly the stored decision, including its unread/expired/membership fences.
func newRunFact(t *testing.T, pool *pgxpool.Pool, a *Admission, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), pool, "new-run-signals", id, fact,
		Handlers(record.NewStore(), a.project, a.engine, a)...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
	}
}

func TestNewRunSignalsUseTheJudgedLine(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"current inherited order", "unread", "expired", "membership mismatch"} {
		t.Run(state, func(t *testing.T) {
			pool := migratedPool(t)
			a := ruledAdmission(t, 1, record.MainRule, silent())
			firstAdmissionProject(t, pool, acmeProject)
			const first, later = "ACME-860", "ACME-861"
			acmeQueuedRoot(t, pool, first, "z")
			acmeQueuedRoot(t, pool, later, "a")
			// A Dispatch-only dependent donates effective rank to this prerequisite.
			seedMirrorIn(t, pool, acmeProject, "ACME-862", "todo", first)
			for key, priority := range map[string]record.Priority{first: record.P3, later: record.P0} {
				i := issue(t, pool, key)
				i.Priority = priority
				putIssue(t, pool, i)
			}
			useKillsReader(a, 1, 2, true)
			seedFixtureRank(t, pool, a)
			rank := readTestRank(t, pool, a)
			rank.Decision.ReadSet.Issues["ACME-862"] = 1
			// Dispatch's effective P0 band places the prerequisite first despite its own P3/z.
			// Consume that answer verbatim; this test supplies no rank comparator.
			rank.Decision.Bands = []record.RankBand{{Band: record.P0.String(), Starting: []string{first, later}, Returned: []string{}}}
			rank.Decision.First = first
			switch state {
			case "unread":
				rank.Unread = &record.RankUnread{Reason: "Dispatch read failed", Since: fixedNow}
			case "expired":
				rank.Decision.HiddenInputs = true
				rank.Decision.RequestedAt = fixedNow.Add(-record.HiddenRankTTL)
			case "membership mismatch":
				rank.Decision.Bands[0].Starting = []string{first}
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := a.store.PutRankState(t.Context(), tx, acmeProject, rank); err != nil {
					t.Fatal(err)
				}
				read, err := a.readPass(t.Context(), tx)
				if err != nil {
					t.Fatal(err)
				}
				judged, err := a.judge(t.Context(), tx, read)
				if err != nil {
					t.Fatal(err)
				}
				if current := state == "current inherited order"; judged.judgedFacts.RankCurrent != current {
					t.Fatalf("RankCurrent = %t, want %t (%s)", judged.judgedFacts.RankCurrent, current, judged.judgedFacts.RankReason)
				}
				if state == "current inherited order" && (len(judged.line) != 2 || judged.line[0].Issue.Key != first) {
					t.Fatalf("stored effective decision produced line %+v, want %s first", judged.line, first)
				}
			})
			newRunFact(t, pool, a, state, intake.ProjectResumed{})
			if state == "current inherited order" {
				if !record.Continues(issue(t, pool, first)) || record.Continues(issue(t, pool, later)) {
					t.Fatal("signal admission did not preserve the judged effective order")
				}
			} else if len(slots(t, pool)) != 0 || record.Continues(issue(t, pool, first)) || record.Continues(issue(t, pool, later)) {
				t.Fatal("a non-current rank decision started new work")
			}
		})
	}
}

func TestNewRunSignalsCeilingAndSwitch(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		for _, held := range []int{0, 1, 2} {
			for _, priority := range p0Priorities {
				t.Run(fmt.Sprintf("on=%t/held=%d/%s", enabled, held, priority), func(t *testing.T) {
					pool := migratedPool(t)
					a := ruledAdmission(t, 1, record.MainRule, silent())
					for i := range held {
						key := fmt.Sprintf("ACME-87%d", i)
						acmeRoot(t, pool, key, phase.Implementing, "in_progress", key, nil, nil)
						takeSlot(t, pool, key)
					}
					const queued = "ACME-879"
					acmeQueuedRoot(t, pool, queued, "z")
					i := issue(t, pool, queued)
					i.Priority = priority
					putIssue(t, pool, i)
					reader := useKillsReader(a, 2, 2, enabled)
					applyThrough(t, pool, a, "test", "binding-signal", intake.ProjectResumed{})
					want := held == 0 && !enabled
					if got := record.Continues(issue(t, pool, queued)); got != want {
						t.Fatalf("new run has permit %t, want %t", got, want)
					}
					// Turning off removes only the signal restriction; it cannot enlarge the ceiling.
					reader.bySignals = false
					applyThrough(t, pool, a, "test", "switch-off", intake.ProjectResumed{})
					if got := record.Continues(issue(t, pool, queued)); got != (held == 0) {
						t.Fatalf("after off: permit %t at count %d, want %t", got, held, held == 0)
					}
				})
			}
		}
	}
}

func TestNewRunSignalsKeepEligibilityHolds(t *testing.T) {
	t.Parallel()
	for _, row := range lineRows() {
		if row.held == "" || row.hold == "priority" || row.hold == "full cap" {
			continue
		}
		for _, enabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/on=%t", row.hold, enabled), func(t *testing.T) {
				pool := migratedPool(t)
				a := ruledAdmission(t, row.cap, record.MainRule, silent())
				row.arrange(t, pool, a)
				useKillsReader(a, 1, 2, enabled)
				applyThrough(t, pool, a, "test", "eligibility", intake.ProjectResumed{})
				if got := issue(t, pool, row.held); record.Continues(got) || holdsSlot(t, pool, row.held) || len(startedOf(t, pool, []string{row.held})) != 0 {
					t.Fatalf("%s admitted held new run %s: permit %+v", row.hold, row.held, got.RunPermit)
				}
			})
		}
	}
}

func TestNewRunSignalsUseSharedPermission(t *testing.T) {
	t.Parallel()
	bind := func(a *Admission) { useKillsReader(a, 2, 2, true) }
	t.Run("resolved waits and send-back", func(t *testing.T) {
		testContinuationNeedsNoFreeSlot(t, bind)
	})
	t.Run("architect design, idle release, restart, person wait and workflow exit", func(t *testing.T) {
		pool := migratedPool(t)
		firstAdmissionProject(t, pool, testProject)
		a := quiet(t, 1)
		const root, holder = "LEGION-880", "LEGION-881"
		p0Queued(t, pool, root, "a", record.P0, nil)
		seedFixtureRank(t, pool, a)
		newRunFact(t, pool, a, "first-design-task", intake.ProjectResumed{})
		before := issue(t, pool, root)
		if before.Phase != phase.Admitted || !record.Continues(before) || before.RunPermit.Source != record.RunPermitAdmission {
			t.Fatalf("architect design did not begin a real admitted run: %+v", before)
		}
		runBranchRows(t, pool, root)
		if starts := startsOf(t, pool, root); len(starts) != 1 || starts[0].role != claim.RoleArchitect || !starts[0].claimable {
			t.Fatalf("design's first task = %+v, want a claimable architect task before any phase worker", starts)
		}
		seedArchitectClaim(t, pool, root, true)
		takeArchitectTask(t, pool, root)
		pnReleasePod(t, pool, root)
		seedSlottedInPhase(t, pool, testProject, holder, "z", phase.Implementing, nil)
		// Rebuild both admission and its store, as a restarted daemon does. The stored permit
		// is the authority; no phase, live process or free row supplies permission.
		a = quiet(t, 1)
		bind(a)
		newRunFact(t, pool, a, "restart-after-idle-release", intake.ControllerTick{})
		if got := issue(t, pool, root); got.RunPermit == nil || *got.RunPermit != *before.RunPermit || !holdsSlot(t, pool, root) {
			t.Fatalf("restart/idle release changed permission or slot: %+v", got)
		}
		takeArchitectTask(t, pool, root)
		seedHandBack(t, pool, root, "design-question", 5)
		newRunFact(t, pool, a, "design-waits-for-person", intake.ControllerTick{})
		if got := issue(t, pool, root); !got.AwaitingPerson() || !record.Continues(got) || holdsSlot(t, pool, root) {
			t.Fatalf("design wait must retain permission and release capacity: %+v", got)
		}
		answerWait(t, pool, root, record.AnsweredByAsk, "design-question")
		newRunFact(t, pool, a, "person-answer-at-full-ceiling", intake.ControllerTick{})
		if got := issue(t, pool, root); got.Awaiting != nil || got.RunPermit == nil || *got.RunPermit != *before.RunPermit {
			t.Fatalf("person's answer did not continue the same design run: %+v", got)
		}
		assertRowHolders(t, pool, root, holder)
		if !runQueuedArchitectStarts(t, pool, root) {
			t.Fatal("the answered architect had no resumable task")
		}
		seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "design-880", LatestVersion: 1})
		newRunFact(t, pool, a, "design-approval-starts-first-worker", intake.DispatchArtifact{Key: root, ArtifactID: "design-880",
			Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 8, At: reviewedAt}})
		if got := issue(t, pool, root); got.Phase != phase.Planning || got.RunPermit == nil || *got.RunPermit != *before.RunPermit {
			t.Fatalf("design approval failed to continue into planning: %+v", got)
		}
		runBranchRows(t, pool, root)
		onItsSlot(t, pool, root, claim.RolePlanner, "design approval continues at the exceeded ceiling under binding signals")
		newRunFact(t, pool, a, "workflow-exit", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
			Seq: 10, Type: "issue.updated", Status: "backlog", Title: root, Rank: "a", HandedOver: true})
		if got := issue(t, pool, root); got.RunPermit != nil || record.Continues(got) {
			t.Fatalf("workflow exit kept permission: %+v", got.RunPermit)
		}
		newRunFact(t, pool, a, "reopen", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
			Seq: 11, Type: "issue.updated", Status: "todo", Title: root, Rank: "a", HandedOver: true})
		seedFixtureRank(t, pool, a)
		newRunFact(t, pool, a, "new-generation-is-not-continuation", intake.ProjectResumed{})
		if got := issue(t, pool, root); got.RunPermit != nil || holdsSlot(t, pool, root) || got.Generation <= before.Generation {
			t.Fatalf("reopened run reused previous permission: %+v", got)
		}
	})
	t.Run("authorized Force start and unauthorized control", func(t *testing.T) {
		for _, authorized := range []bool{false, true} {
			t.Run(fmt.Sprintf("authorized=%t", authorized), func(t *testing.T) {
				// This drives the provider's actual preparation, authorization, admission,
				// permit and task path. The Dispatch reader supplies a persisted request;
				// credential issuance and real Dispatch delivery belong to the live proof.
				pool, a, d := forceRig(t, false)
				bind(a)
				before := issue(t, pool, forceTarget)
				if !authorized {
					d.request.Scopes = nil
				}
				fact := prepareForce(t, pool, a, d)
				result := applyForce(t, pool, a, "force", fact)
				if !authorized {
					if result.Refusal == nil || result.Refusal.Code != "FORCE_START_UNAUTHORIZED" {
						t.Fatalf("unscoped Force start = %+v, want unauthorized", result.Refusal)
					}
					assertForceUntouched(t, pool, before)
					return
				}
				got := issue(t, pool, forceTarget)
				if result.Refusal != nil || !record.Continues(got) || got.RunPermit.Source != record.RunPermitForce ||
					got.RunPermit.Owner != d.request.Actor.ID || forceStartCount(t, pool, forceTarget) != 1 {
					t.Fatalf("authorized Force start = %+v, permit %+v; want one real force task", result.Refusal, got.RunPermit)
				}
				if got.Rank != before.Rank || got.Priority != before.Priority || len(slots(t, pool)) != 2 {
					t.Fatal("Force start changed rank or failed to add exactly one run above the full ceiling")
				}
			})
		}
	})
}
