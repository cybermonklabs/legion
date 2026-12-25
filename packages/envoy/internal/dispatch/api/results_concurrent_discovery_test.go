package api

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestLearnReadsTheAnsweredRecordsBeforeTheHeads: k1 holds a pass at unheadedCommit, for which
// GitHub names pull request 61 of the issue, open and headed past it at pastHeadCommit. At the
// read's first read of the issue's heads, another process begins to store pull request 61 and
// record GitHub's answer for the commit as stored for every process (storeBesideTheHeadsRead),
// which commits once a statement of the read waits on it, or once the read has ended. A read that
// read the answered records after the heads would wait on that store and take the record without
// pull request 61 among its bases. The read then either compares k1 with pull request 61 or asks
// GitHub for the commit: it never holds the commit off GitHub while pull request 61 is missing from
// its bases. The other process's store lands in both cases.
func TestLearnReadsTheAnsweredRecordsBeforeTheHeads(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	learned := fmt.Sprintf("pull request 61 at %.7s", pastHeadCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, _ := newDiscoveryIssue(t, appKey, false)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, pastHeadCommit, rig.issue)))
		end := storeBesideTheHeadsRead(t, rig, 61, pastHeadCommit, unheadedCommit)
		read, asked := rig.read(t, caller, "the read beside another process's store")
		if !end() {
			t.Error("the other process's store of pull request 61 and its record did not land: the read's first read of the heads began none")
		}
		bases := parityBases(checkOf(t, read, "k1"))
		if asked[pullsKey(parityRepo, unheadedCommit)] == 0 && !slices.Contains(bases, learned) {
			t.Errorf("the read held %s off GitHub while k1 compares with %v, without %s", unheadedCommit, bases, learned)
		}
	})
}

func storeBesideTheHeadsRead(t *testing.T, rig *discoveryRig, number int, head, sha string) (end func() bool) {
	t.Helper()
	pool := rig.stack.rig.database.Pool
	notBefore, learnedAt := rig.clock.now().Add(delivery.CommitPullSettledFor), rig.clock.now().Add(-time.Minute)
	done, ended := make(chan struct{}), make(chan struct{})
	var begun, stopped sync.Once
	var committed atomic.Bool
	hold := func() {
		ctx := context.Background()
		conn, err := pool.Dedicated(ctx, "the other process")
		if err != nil {
			t.Errorf("open the other process's connection: %v", err)
			close(ended)
			return
		}
		finish := func() {
			_ = conn.Close(ctx)
			close(ended)
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Errorf("begin the other process's transaction: %v", err)
			finish()
			return
		}
		var pid int64
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Errorf("read the other process's backend: %v", err)
			_ = tx.Rollback(ctx)
			finish()
			return
		}
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`lock table commit_pull_reads in access exclusive mode`, nil},
			{`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
				attribution_whole_read_at)
			values ($1, $2, $3, 'legion/x', 'main', 'open', $4, $5, $5, clock_timestamp())`,
				[]any{parityRepo, number, head, rig.issue, learnedAt}},
		} {
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				t.Errorf("the other process's write %q: %v", statement.sql, err)
				_ = tx.Rollback(ctx)
				finish()
				return
			}
		}
		go func() {
			defer finish()
			for waiting := false; !waiting; {
				if err := tx.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
					where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
					t.Errorf("read what waits on the other process's transaction: %v", err)
					_ = tx.Rollback(ctx)
					return
				}
				if waiting {
					break
				}
				select {
				case <-done:
					waiting = true
				case <-time.After(10 * time.Millisecond):
				}
			}
			if _, err := tx.Exec(ctx, `insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at)
				values ($1, $2, $3, true, clock_timestamp())`, parityRepo, sha, notBefore); err != nil {
				t.Errorf("record the other process's answer: %v", err)
				_ = tx.Rollback(ctx)
				return
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit the other process's store: %v", err)
				return
			}
			committed.Store(true)
		}()
	}
	rig.served.resultsReadContext = func(ctx context.Context, dependency string) context.Context {
		if dependency == dependencyIssueHeads {
			begun.Do(hold)
		}
		return ctx
	}
	end = func() bool {
		begun.Do(func() { close(ended) })
		stopped.Do(func() { close(done) })
		<-ended
		return committed.Load()
	}
	testcleanup.Add(t, func() { end() })
	return end
}
