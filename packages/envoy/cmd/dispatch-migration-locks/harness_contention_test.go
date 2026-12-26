package main

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type retryContention struct {
	At, End     time.Time
	PID         int32
	Transaction string
	Holder      uint32
	Relation    uint32
	LockType    string
	Mode        string
	Incarnation incarnationKey
}

type attemptContention struct {
	Attempt int
	retryContention
}

func observeContention(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []int32, holders []uint32) ([]retryContention, error) {
	pids := make([]int32, len(holders))
	for i, pid := range holders {
		pids[i] = int32(pid)
	}
	at := time.Now()
	rows, err := conn.Query(ctx, `with recursive waiting as materialized (
		select l.pid, l.virtualtransaction, l.locktype, coalesce(l.relation, 0) as relation, l.mode
		from pg_catalog.pg_locks l join pg_catalog.pg_stat_activity a on a.pid = l.pid
		where not l.granted and a.datid = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())
			and a.backend_type = 'client backend' and not (l.pid = any($1::int[]))
			and not (l.pid = any(coalesce($3::int[], '{}'::int[])))
	), blockers(waiter, pid, path) as (
		select w.pid, b.pid, array[w.pid, b.pid] from waiting w
			cross join lateral pg_catalog.unnest(pg_catalog.pg_blocking_pids(w.pid)) b(pid)
		union all
		select b.waiter, n.pid, pg_catalog.array_append(b.path, n.pid) from blockers b
			cross join lateral pg_catalog.unnest(pg_catalog.pg_blocking_pids(b.pid)) n(pid)
		where not (n.pid = any(b.path))
	)
	select distinct w.pid, w.virtualtransaction, w.locktype, w.relation, w.mode, b.pid
	from waiting w join blockers b on b.waiter = w.pid where b.pid = any($2::int[])`, scope.Excluded, pids, probes)
	if err != nil {
		return nil, fmt.Errorf("observe holder-induced contention: %w", err)
	}
	waits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (retryContention, error) {
		var wait retryContention
		err := row.Scan(&wait.PID, &wait.Transaction, &wait.LockType, &wait.Relation, &wait.Mode, &wait.Holder)
		return wait, err
	})
	if err != nil {
		return nil, fmt.Errorf("read holder-induced contention: %w", err)
	}
	end := time.Now()
	for i := range waits {
		waits[i].At, waits[i].End = at, end
	}
	return waits, nil
}

func contentionAttempts(attempts []childAttempt, waits []retryContention, holders []uint32) []attemptContention {
	var result []attemptContention
	type contentionKey struct {
		incarnation incarnationKey
		pid         int32
		transaction string
	}
	used := map[contentionKey]bool{}
	var previous time.Time
	for _, attempt := range attempts {
		if attempt.At.IsZero() || !attempt.At.After(previous) {
			continue
		}
		for _, wait := range waits {
			key := contentionKey{wait.Incarnation, wait.PID, wait.Transaction}
			if wait.PID == 0 || clearedTransaction(wait.Transaction) || used[key] || !slices.Contains(holders, wait.Holder) ||
				!wait.At.After(previous) || wait.End.Before(wait.At) || wait.End.After(attempt.At) {
				continue
			}
			result = append(result, attemptContention{Attempt: attempt.Attempt, retryContention: wait})
			used[key] = true
			break
		}
		previous = attempt.At
	}
	return result
}

func retryPollInterval(t *target, o runOptions) time.Duration {
	interval := proofPollInterval
	for _, statement := range t.Statements {
		for _, request := range statement.Requests {
			if request.Timeout.Known && request.Timeout.Duration > 0 && requestConflictsWithHolders(request.Mode, o.Holders) {
				interval = min(interval, max(time.Millisecond, request.Timeout.Duration/10))
			}
		}
	}
	return interval
}
