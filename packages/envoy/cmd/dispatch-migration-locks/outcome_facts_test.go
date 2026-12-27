package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func at(milliseconds int) time.Time {
	return time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC).Add(time.Duration(milliseconds) * time.Millisecond)
}

func TestARefusalIsAtOnceOnlyBeforeAnyWaitCouldEnd(t *testing.T) {
	t.Parallel()
	within := []span{{at(101), at(102)}}
	for _, row := range []struct {
		name     string
		answered int
		readings []span
		bound    time.Duration
		atOnce   bool
	}{
		{"before_the_files_bound", 104, within, 500 * time.Millisecond, true},
		{"as_long_as_the_files_bound", 600, within, 500 * time.Millisecond, false},
		{"past_a_short_bound_that_a_poll_can_miss", 106, within, 5 * time.Millisecond, false},
		{"as_long_as_the_runners_first_lock_waits", 2100, within, 5 * time.Second, false},
		{"with_no_bound_of_the_files", 104, within, 0, true},
		{"with_no_reading_of_the_locks", 104, nil, 500 * time.Millisecond, false},
		{"with_a_reading_that_outlasts_the_attempt", 104, []span{{at(101), at(105)}}, 500 * time.Millisecond, false},
		{"with_a_reading_from_before_the_attempt", 104, []span{{at(99), at(102)}}, 500 * time.Millisecond, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refused := &lockRefusal{pid: 7, began: at(100), sent: at(103), answered: at(row.answered), err: &pgconn.PgError{Code: "55P03"}}
			fact, err := atOnce(refused, row.readings, row.bound)
			if (err == nil) != row.atOnce {
				t.Errorf("a refusal after %s under a bound of %s gives %v, want at once %t", fact.Took, row.bound, err, row.atOnce)
			}
		})
	}
	unseen := &lockRefusal{answered: at(104), err: &pgconn.PgError{Code: "55P03"}}
	if _, err := atOnce(unseen, within, 0); err == nil {
		t.Error("a refusal in a transaction that nothing saw begin counts as one at once")
	}
}

func TestOnlyARequestThatRanBesideTheRefusedStatementCounts(t *testing.T) {
	t.Parallel()
	refused := &lockRefusal{began: at(100), sent: at(103), answered: at(105)}
	for _, row := range []struct {
		name     string
		passages []span
		failed   error
		waited   time.Duration
	}{
		{"answered_before_the_statement_was_sent", []span{{at(100), at(102)}}, nil, 0},
		{"sent_before_the_attempt", []span{{at(99), at(104)}}, nil, 0},
		{"sent_after_begin_but_before_the_attempt", []span{{at(101), at(104)}}, nil, 0},
		{"sent_after_the_refusal", []span{{at(106), at(107)}}, nil, 0},
		{"the_longest_of_those_beside_it", []span{{at(101), at(102)}, {at(102), at(104)}, {at(104), at(108)}, {at(108), at(120)}}, nil, 4 * time.Millisecond},
		{"one_that_failed", []span{{at(102), at(104)}}, errors.New("canceled"), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			done := make(chan struct{})
			close(done)
			p := &passer{stop: func() {}, done: done, passages: row.passages, err: row.failed}
			fact, err := p.beside(refused)
			if (err == nil) != (row.waited > 0) || fact.Beside != (row.waited > 0) || fact.Waited != row.waited {
				t.Errorf("the session gives %+v and %v, want a request issued during the attempt that took %s", fact, err, row.waited)
			}
		})
	}
}

func TestARefusedRequestIsJudgedOnItsOwnPhases(t *testing.T) {
	t.Parallel()
	refuse := func(f *migrationFacts) {
		table := &f.Tables[0]
		table.Refusal = &refusalFact{PID: 7, Took: time.Millisecond, ShortestBound: 500 * time.Millisecond, Readings: 1}
		table.Readers[0] = probeFact{Phase: phaseRefused, Beside: true, Waited: time.Millisecond}
		table.Writers[0] = probeFact{Phase: phaseRefused, Beside: true, Waited: time.Millisecond}
	}
	for _, row := range []struct {
		name   string
		change func(*migrationFacts)
		want   string
	}{
		{"refused_at_once_and_then_granted", refuse, passing},
		{"beside_a_refusal_that_no_run_recorded", func(f *migrationFacts) { refuse(f); f.Tables[0].Refusal = nil }, "PASS PASS INCOMPLETE INCOMPLETE PASS"},
		{"with_no_writer_beside_it", func(f *migrationFacts) { refuse(f); f.Tables[0].Writers = f.Tables[0].Writers[1:] }, "PASS PASS PASS INCOMPLETE PASS"},
		{"with_no_requests_beside_it", func(f *migrationFacts) {
			refuse(f)
			f.Tables[0].Readers, f.Tables[0].Writers = nil, nil
		}, "PASS PASS INCOMPLETE INCOMPLETE PASS"},
		{"with_no_session_under_the_granted_lock", func(f *migrationFacts) {
			refuse(f)
			f.Tables[0].Readers, f.Tables[0].Writers = f.Tables[0].Readers[:1], f.Tables[0].Writers[:1]
		}, "PASS PASS INCOMPLETE INCOMPLETE PASS"},
		{"under_a_bound_of_five_seconds", func(f *migrationFacts) { refuse(f); f.LockTimeout = 5 * time.Second }, "PASS PASS PASS FAIL PASS"},
		{"held_past_500ms_once_granted", func(f *migrationFacts) { refuse(f); f.Tables[0].Holds[0].Upper = 501 * time.Millisecond }, "PASS PASS PASS PASS FAIL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			facts := safeFacts()
			row.change(&facts)
			got := judge(facts)
			text := reportText(got)
			if got.summary() != row.want {
				t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, want %s\n%s", got.summary(), row.want, text)
			}
			const issued = `probes="requests issued during the attempt"`
			switch row.name {
			case "refused_at_once_and_then_granted":
				if !strings.Contains(text, issued) {
					t.Errorf("complete refusal report omitted %s:\n%s", issued, text)
				}
			case "with_no_writer_beside_it", "with_no_requests_beside_it":
				if strings.Contains(text, issued) {
					t.Errorf("refusal report with missing witness falsely claimed %s:\n%s", issued, text)
				}
			}
		})
	}
}

func TestADeadlockFailsTheBoundOfTheSessionInIt(t *testing.T) {
	t.Parallel()
	cycle := func(killed string) *cycleFact {
		return &cycleFact{Migration: awaited{OID: 2, Kind: "v", Name: "public.dependent"}, Session: awaited{OID: 1, Kind: "r", Name: "public.source"}, Killed: killed}
	}
	for _, row := range []struct {
		name   string
		change func(*tableFact)
		want   string
	}{
		{"the_reader_is_killed", func(f *tableFact) { f.Readers[1].Cycle = cycle(killedSession) }, "PASS PASS FAIL PASS PASS"},
		{"the_migration_is_killed_and_the_reader_answered", func(f *tableFact) { f.Readers[1].Cycle = cycle(killedMigration) }, "PASS PASS FAIL PASS PASS"},
		{"the_writer_is_killed", func(f *tableFact) { f.Writers[1].Cycle = cycle(killedSession) }, "PASS PASS PASS FAIL PASS"},
		{"the_migration_is_killed_and_the_writer_answered", func(f *tableFact) { f.Writers[1].Cycle = cycle(killedMigration) }, "PASS PASS PASS FAIL PASS"},
		{"a_deadlock_that_no_reading_caught", func(f *tableFact) { f.Readers[1].Cycle = &cycleFact{Killed: killedSession} }, "PASS PASS FAIL PASS PASS"},
		{"a_lock_bound_ended_the_cycle", func(f *tableFact) { f.Readers[1].Cycle = cycle("") }, passing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			facts := safeFacts()
			row.change(&facts.Tables[0])
			got := judge(facts)
			if got.summary() != row.want {
				t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, want %s\n%s", got.summary(), row.want, reportText(got))
			}
			if lines := linesWith(reportText(got), splitView); len(lines) != 1 {
				t.Errorf("%d lines of the report give the remedy, want 1:\n%s", len(lines), reportText(got))
			}
		})
	}
}
