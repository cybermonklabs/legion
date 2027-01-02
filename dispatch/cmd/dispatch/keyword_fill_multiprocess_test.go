//go:build multiprocess && testhooks

package main

import (
	"context"
	"fmt"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/textversions"
	"github.com/cybermonklabs/legion/dispatch/internal/textversions/textversionstest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

var keywordFillLostHoldLine = logLine("dispatch: the keyword fill's hold is lost; it writes nothing more and stands by")

const keywordFillTakeOverWithin = 30 * time.Second

func keywordFillFailoverOptions(t *testing.T) dispatchOptions {
	t.Helper()
	_, natsURL := multiprocessNATS(t)
	return dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey,
		Env: map[string]string{
			"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD":    "1",
			"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": "1s",
		},
	}
}

// If this test fails because it is brittle, delete it.
func TestTheKeywordFillMovesToTheOtherProcessWhenItsHolderIsKilled(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writes := recordKeywordFillWrites(t, database)
	url := databaseURLOf(t, database)
	options := keywordFillFailoverOptions(t)
	first := startDispatchProcessWith(t, url, options)
	first.waitHealthy(t)
	firstHolder := keywordFillHolder(t, first)
	second := startDispatchProcessWith(t, url, options)
	second.waitHealthy(t)
	second.waitForLoggedLine(t, 30*time.Second, keywordFillStandbyLine)

	before := writeKeywordFillComments(t, database, 50)
	textversionstest.AwaitRowsUntil(t, database, before, nil)
	killed := time.Now()
	first.kill(t)
	after := writeKeywordFillComments(t, database, 50)
	secondHolder := keywordFillHolderAfter(t, second, killed)
	textversionstest.AwaitRowsUntil(t, database, after, nil)
	t.Logf("the second process wrote the events written after the kill %v after it", time.Since(killed).Round(time.Millisecond))

	requireKeywordFillWritersInTurn(t, writes(), firstHolder, secondHolder)
	textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(slices.Concat(before, after)...))
}

func TestTheKeywordFillContinuesFromItsCursorInANewProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writes := recordKeywordFillWrites(t, database)
	const checkpoint = 2000
	ids := writeKeywordFillComments(t, database, 2*checkpoint)
	last := ids[len(ids)-1]
	url := databaseURLOf(t, database)

	step := keywordFillStepper(t, database, keywordFillFirstApplication)
	options := keywordFillFailoverOptions(t)
	options.Env = namedApplication(options.Env, keywordFillFirstApplication)
	first := startDispatchProcessWith(t, url, options)
	firstHolder := keywordFillHolder(t, first)
	left := step.through(t, ids[checkpoint-1])
	first.kill(t)
	step.release(t)
	if left >= last {
		t.Fatalf("the first process was killed at cursor %d, past the last event %d: it had caught up already", left, last)
	}
	kept := keywordRowsThrough(t, database, left)

	second := startDispatchProcessWith(t, url, options)
	secondHolder := keywordFillHolder(t, second)
	reading := testwait.ReadingContext(t)
	testwait.UntilPolling(t, 200*time.Millisecond, "the new process to write every event's rows", func() (string, bool) {
		cursor, err := textversionstest.ReadCursor(reading, database)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("the cursor at event %d", cursor), cursor == last
	})

	recorded := writes()
	requireKeywordFillContinuedFrom(t, database, recorded, firstHolder, secondHolder, left, kept)
	if i := slices.IndexFunc(recorded, func(write keywordFillWrite) bool { return write.holder == secondHolder }); i >= 0 && recorded[i].eventID <= left {
		t.Errorf("the new process's first batch left the cursor at %d, want it past %d, since every event stood before the process started: %+v",
			recorded[i].eventID, left, recorded)
	}
	textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(ids...))
}

// If this test fails because it is brittle, delete it.
func TestAFrozenKeywordFillHolderIsTakenOverAndWritesNothingOnceResumed(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writes := recordKeywordFillWrites(t, database)
	url := databaseURLOf(t, database)
	options := keywordFillFailoverOptions(t)
	frozenOptions := options
	frozenOptions.OwnProcessGroup = true
	frozen := startDispatchProcessWith(t, url, frozenOptions)
	frozen.waitHealthy(t)
	frozenHolder := keywordFillHolder(t, frozen)
	standby := startDispatchProcessWith(t, url, options)
	standby.waitHealthy(t)
	standby.waitForLoggedLine(t, 30*time.Second, keywordFillStandbyLine)

	before := writeKeywordFillComments(t, database, 20)
	textversionstest.AwaitRowsUntil(t, database, before, nil)
	frozenAt := frozen.signal(t, syscall.SIGSTOP)
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			_ = frozen.Cmd.Process.Signal(syscall.SIGCONT)
		}
	})
	waitFrozen(t, frozen, 10*time.Second)

	whileFrozen := writeKeywordFillComments(t, database, 20)
	standbyHolder := keywordFillHolderAfter(t, standby, frozenAt)
	textversionstest.AwaitRowsUntil(t, database, whileFrozen, nil)
	t.Logf("the standby took the hold and wrote the events written meanwhile %v after the holder was frozen",
		time.Since(frozenAt).Round(time.Millisecond))

	resumedAt := frozen.signal(t, syscall.SIGCONT)
	resumed = true
	frozen.waitForLoggedLine(t, 30*time.Second, keywordFillLostHoldLine)
	frozen.waitForLoggedLine(t, 30*time.Second, keywordFillStandbyLine)
	t.Logf("the resumed process reported its hold lost and stood by %v after it resumed", time.Since(resumedAt).Round(time.Millisecond))
	const hold = textversions.HoldName
	tries := recordHoldTries(t, database, hold)
	var afterResume []int64
	for range 6 {
		afterResume = append(afterResume, writeKeywordFillComments(t, database, 5)...)
		before := tries(frozenHolder)
		if _, err := database.Pool.Exec(t.Context(), `select pg_notify($1, $2)`, duty.HoldReleasedChannel, hold); err != nil {
			t.Fatalf("wake the processes that stand by for the hold: %v", err)
		}
		testwait.Until(t, "the resumed process to try for the hold after the comments", func() (int, bool) {
			made := tries(frozenHolder)
			return made, made > before
		})
	}
	textversionstest.AwaitRowsUntil(t, database, afterResume, nil)

	requireKeywordFillWritersInTurn(t, writes(), frozenHolder, standbyHolder)
	textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(slices.Concat(before, whileFrozen, afterResume)...))
	select {
	case <-frozen.Exited:
		t.Fatalf("the resumed process exited; it should stand by for the hold:\n%s", frozen.Output.String())
	default:
	}
}

type keywordFillWrite struct {
	holder  string
	eventID int64
}

func recordKeywordFillWrites(t *testing.T, database *store.Store) func() []keywordFillWrite {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table keyword_fill_writes (n bigserial primary key, holder text not null, event_id bigint not null);
		create function keyword_fill_write() returns trigger language plpgsql as $$
		begin
			insert into keyword_fill_writes (holder, event_id) values (coalesce(new.holder::text, ''), new.event_id);
			return new;
		end $$;
		create trigger keyword_fill_write after insert or update on search_text_versions_fill
			for each row execute function keyword_fill_write();
	`); err != nil {
		t.Fatalf("record the keyword fill's writes: %v", err)
	}
	return func() []keywordFillWrite {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select holder, event_id from keyword_fill_writes order by n`)
		if err != nil {
			t.Fatalf("read the keyword fill's writes: %v", err)
		}
		recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (keywordFillWrite, error) {
			var write keywordFillWrite
			err := row.Scan(&write.holder, &write.eventID)
			return write, err
		})
		if err != nil {
			t.Fatalf("read the keyword fill's writes: %v", err)
		}
		return recorded
	}
}

func recordHoldTries(t *testing.T, database *store.Store, hold string) func(holder string) int {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table hold_tries (holder uuid not null);
		create function hold_try() returns trigger language plpgsql as $$
		begin
			insert into hold_tries (holder) values (new.holder);
			return new;
		end $$;
		create trigger hold_try before insert on duty_holds
			for each row when (new.name = `+store.QuoteLiteral(hold)+`) execute function hold_try();
	`); err != nil {
		t.Fatalf("record the tries for the hold %s: %v", hold, err)
	}
	reading := testwait.ReadingContext(t)
	return func(holder string) int {
		t.Helper()
		var made int
		if err := database.Pool.QueryRow(reading, `select count(*) from hold_tries where holder = $1::uuid`, holder).Scan(&made); err != nil {
			t.Fatalf("read the tries for the hold %s: %v", hold, err)
		}
		return made
	}
}

func keywordFillHolder(t *testing.T, p *dispatchProcess) string {
	t.Helper()
	p.awaitLoggedLine(t, keywordFillTookLine)
	return keywordFillHolderLogged(t, p)
}

func keywordFillHolderAfter(t *testing.T, p *dispatchProcess, signalled time.Time) string {
	t.Helper()
	deadline := signalled.Add(keywordFillTakeOverWithin)
	within := time.Until(deadline)
	if within <= 0 {
		t.Fatalf("no time remains for the process to take the keyword fill's hold: %v", within)
	}
	p.waitForLoggedLine(t, within, keywordFillTookLine)
	if !time.Now().Before(deadline) {
		t.Fatalf("the process did not take the keyword fill's hold within %v:\n%s", keywordFillTakeOverWithin, p.Output.String())
	}
	if took := p.loggedLineAt(t, keywordFillTookLine); took.Before(signalled.Truncate(time.Millisecond)) {
		t.Fatalf("the process took the keyword fill's hold at %v, before its holder was signalled at %v:\n%s", took, signalled, p.Output.String())
	}
	return keywordFillHolderLogged(t, p)
}

func keywordFillHolderLogged(t *testing.T, p *dispatchProcess) string {
	t.Helper()
	line := p.linesMatching(keywordFillTookLine)[0]
	holder, found := line.Field("holder")
	if !found {
		t.Fatalf("the line that took the keyword fill's hold names no holder: %s", line.Raw)
	}
	return holder
}

func requireKeywordFillWritersInTurn(t *testing.T, recorded []keywordFillWrite, first, second string) {
	t.Helper()
	turn := first
	for i, write := range recorded {
		if write.holder == second {
			turn = second
		}
		if write.holder != turn {
			t.Fatalf("write %d of the cursor row is %+v, in %s's turn; want every write %s's until %s's first, and %s's from then on: %+v",
				i, write, turn, first, second, second, recorded)
		}
	}
	if turn != second {
		t.Fatalf("the cursor row was never written by %s, which took the hold: %+v", second, recorded)
	}
}

func requireKeywordFillContinuedFrom(t *testing.T, database *store.Store, recorded []keywordFillWrite, first, second string, left int64, kept string) {
	t.Helper()
	requireKeywordFillWritersInTurn(t, recorded, first, second)
	previous, advanced := left, false
	for i, write := range recorded {
		if write.holder != second {
			continue
		}
		if write.eventID < previous {
			t.Errorf("the new process moved the keyword cursor back from %d to %d: %+v", previous, write.eventID, recorded)
		}
		if !advanced && write.eventID != left {
			if i == 0 || recorded[i-1].eventID != left || write.eventID <= left {
				t.Errorf("the new process's first batch moved the cursor to %d after %v; want a batch past the cursor %d the killed process left",
					write.eventID, recorded[max(i-1, 0)], left)
			}
			advanced = write.eventID > left
		}
		previous = write.eventID
	}
	if !advanced {
		t.Errorf("the new process never advanced the keyword cursor beyond %d: %+v", left, recorded)
	}
	if got := keywordRowsThrough(t, database, left); got != kept {
		t.Errorf("the rows of the events through the cursor %d were %s when the first process was killed and are %s now: the new process wrote them again",
			left, kept, got)
	}
}

type keywordFillSteps struct {
	database    *store.Store
	held        pgx.Tx
	application string
}

func keywordFillStepper(t *testing.T, database *store.Store, application string) *keywordFillSteps {
	t.Helper()
	return &keywordFillSteps{database: database, held: keywordFillLockCursorTable(t, database), application: application}
}

const keywordFillFirstApplication = "dispatch-keyword-fill-first"

func keywordFillLockCursorTable(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin a lock of the keyword fill's cursor: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), `lock table search_text_versions_fill in exclusive mode`); err != nil {
		t.Fatalf("lock the keyword fill's cursor: %v", err)
	}
	return tx
}

func (s *keywordFillSteps) through(t *testing.T, target int64) int64 {
	t.Helper()
	ctx := context.Background()
	reading := testwait.ReadingContext(t)
	for {
		var cursor int64
		if err := s.held.QueryRow(ctx,
			`select coalesce((select event_id from search_text_versions_fill where id = 1), 0)`).Scan(&cursor); err != nil {
			t.Fatalf("read the keyword fill's cursor under its lock: %v", err)
		}
		if cursor >= target {
			return cursor
		}
		storetest.WaitForSessionBehind(t, s.database, s.held, s.application, textversions.LockCursorStatement)
		next, err := s.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the next lock of the keyword fill's cursor: %v", err)
		}
		prev, locked, asked := s.held, make(chan error, 1), false
		t.Cleanup(func() {
			if asked {
				_ = prev.Rollback(context.Background())
				<-locked
			}
			_ = next.Rollback(context.Background())
		})
		var pid uint32
		if err := next.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatalf("read the next lock's backend: %v", err)
		}
		asked = true
		go func() {
			_, err := next.Exec(ctx, `lock table search_text_versions_fill in exclusive mode`)
			locked <- err
		}()
		testwait.Until(t, "the next lock of the keyword fill's cursor to queue behind the batch", func() (string, bool) {
			queued, err := storetest.QueuedBehind(reading, s.held, pid)
			if err != nil {
				return fmt.Sprintf("read the lock queue of the keyword fill's cursor: %v", err), false
			}
			return fmt.Sprintf("queued behind the batch: %t", queued), queued
		})
		if err := s.held.Rollback(ctx); err != nil {
			t.Fatalf("let a batch of the keyword fill through: %v", err)
		}
		err = testwait.Receive(t, "the next lock of the keyword fill's cursor once the batch ended", locked)
		asked = false
		if err != nil {
			t.Fatalf("lock the keyword fill's cursor after the batch: %v", err)
		}
		s.held = next
	}
}

func (s *keywordFillSteps) release(t *testing.T) {
	t.Helper()
	if err := s.held.Rollback(context.Background()); err != nil {
		t.Fatalf("release the keyword fill's cursor: %v", err)
	}
}

func keywordRowsThrough(t *testing.T, database *store.Store, cursor int64) string {
	t.Helper()
	var count int
	var writers string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(string_agg(distinct xmin::text, ',' order by xmin::text), '')
		  from search_text_versions where event_id <= $1
	`, cursor).Scan(&count, &writers); err != nil {
		t.Fatalf("read the keyword rows through event %d: %v", cursor, err)
	}
	return fmt.Sprintf("%d rows written by transactions [%s]", count, writers)
}
