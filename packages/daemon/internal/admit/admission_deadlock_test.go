package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// Admission locks the rows of its listing in key order. An engine write under the barrier
// locks each row as it reads it, here in the other order. The two wait on each other's
// rows, Postgres ends one with 40P01, and store.TransactAdmission runs admission again.
// Both transactions complete, and both writes survive.
func TestAnAdmissionPassAndAnEngineWriteThatLockTwoRowsInOppositeOrdersBothComplete(t *testing.T) {
	const first, second = "LEGION-100", "LEGION-101"
	pool := migratedPool(t)
	awaitingRoot(t, pool, record.Awaiting{Ask: "ask-old", Since: seqMark(10)})
	seedNoRankRoute(t, pool)
	other := issue(t, pool, first)
	other.Key, other.Tree, other.Title = second, second, "second"
	putIssue(t, pool, other)
	admission := quiet(t, 2)
	ctx := t.Context()

	engineDone := make(chan error, 1)
	holding := make(chan int32, 1)
	go func() {
		engineDone <- store.TransactScoped(ctx, testpg.ForProject(pool), "the test's engine write", treelock.Exclusive(),
			func(ctx context.Context, tx pgx.Tx) error {
				var pid int32
				if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
					return err
				}
				records := record.NewStore()
				later, err := records.Issue(ctx, tx, second)
				if err != nil {
					return err
				}
				holding <- pid
				blocked := testwait.Holds(10*time.Second, testwait.Poll, func() bool {
					var waits bool
					_ = pool.QueryRow(context.Background(), `select exists (select from pg_locks where not granted and $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&waits)
					return waits
				})
				if !blocked {
					t.Log("admission did not wait on the engine's row")
				}
				earlier, err := records.Issue(ctx, tx, first)
				if err != nil {
					return err
				}
				for _, row := range []*record.Issue{earlier, later} {
					answered := *row
					if row.Awaiting != nil {
						waiting := *row.Awaiting
						waiting.AnsweredAt, waiting.AnsweredBy, waiting.AnsweredDetail = new(fixedNow), record.AnsweredByAsk, waiting.Ask
						answered.Awaiting = &waiting
					}
					if err := admission.engine.WriteIssue(ctx, tx, answered); err != nil {
						return err
					}
				}
				return nil
			})
	}()
	t.Logf("the engine locked %s (pid %d)", second, <-holding)

	attempts := 0
	var summaries []intake.DispatchIssue
	for _, key := range []string{first, second} {
		stored := issue(t, pool, key)
		summaries = append(summaries, intake.DispatchIssue{Key: key, Title: "renamed " + key, Status: stored.Status,
			HandedOver: true, Rank: stored.Rank, Seq: stored.LastDispatchSeq + 1})
	}
	admissionErr := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		attempts++
		_, err := admission.Recover(ctx, tx, summaries, 0, intake.DispatchConsumerPosition{})
		return err
	})
	select {
	case err := <-engineDone:
		if err != nil {
			t.Fatalf("the engine write: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the engine write did not finish")
	}
	if admissionErr != nil {
		t.Fatalf("the admission transaction: %v", admissionErr)
	}
	t.Logf("admission ran %d time(s)", attempts)
	if attempts < 2 {
		t.Errorf("admission ran %d time(s), want a second run after Postgres ended the first as a deadlock victim", attempts)
	}
	for _, key := range []string{first, second} {
		got := issue(t, pool, key)
		if got.Title != "renamed "+key {
			t.Errorf("%s: admission's title is lost: title=%q", key, got.Title)
		}
		if got.Awaiting != nil && !got.Answered() {
			t.Errorf("%s: the engine's answer is lost: awaiting=%+v", key, got.Awaiting)
		}
	}
}

// store.TransactAdmission runs again only on 40P01, at most five times in its own
// transaction, and not at all when it joins an open transaction.
func TestAnAdmissionTransactionThatPostgresEndsAsADeadlockVictimRunsAtMostFiveTimes(t *testing.T) {
	pool := migratedPool(t)
	deadlock := `do $$ begin raise exception 'the test''s deadlock' using errcode = '40P01'; end $$`
	for _, tc := range []struct {
		name     string
		code     string
		joined   bool
		attempts int
	}{
		{name: "own transaction, 40P01", code: "40P01", attempts: 5},
		{name: "own transaction, another error", code: "40001", attempts: 1},
		{name: "joined transaction, 40P01", code: "40P01", joined: true, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			admission := func(ctx context.Context) error {
				return store.TransactAdmission(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
					attempts++
					_, err := tx.Exec(ctx, strings.Replace(deadlock, "40P01", tc.code, 1))
					return err
				})
			}
			var err error
			if tc.joined {
				err = store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's outer write", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
					return admission(ctx)
				})
			} else {
				err = admission(t.Context())
			}
			t.Logf("%d attempt(s); error: %v", attempts, err)
			if attempts != tc.attempts {
				t.Errorf("admission ran %d time(s), want %d", attempts, tc.attempts)
			}
			if err == nil || !strings.Contains(err.Error(), tc.code) {
				t.Errorf("the error %v does not name SQLSTATE %s", err, tc.code)
			}
			if exhausted := strings.Contains(fmt.Sprint(err), "all 5 attempts"); exhausted != (tc.attempts == 5) {
				t.Errorf("the error %v names the 5 attempts: %t, want %t", err, exhausted, tc.attempts == 5)
			}
		})
	}
}
