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
	rows, err := conn.Query(ctx, `with waiting as materialized (
		select l.* from pg_catalog.pg_locks l join pg_catalog.pg_stat_activity a on a.pid = l.pid
		where not l.granted and a.datid = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())
			and a.backend_type = 'client backend' and not (l.pid = any($1::int[]))
			and not (l.pid = any(coalesce($3::int[], '{}'::int[])))
	)
	select distinct w.pid,w.virtualtransaction,w.locktype,coalesce(w.relation,0),w.mode,h.pid
	from waiting w join pg_catalog.pg_locks h on h.pid = any($2::int[]) and h.granted
		and h.pid = any(pg_catalog.pg_blocking_pids(w.pid)) and h.locktype = w.locktype
		and h.database is not distinct from w.database and h.relation is not distinct from w.relation
		and h.page is not distinct from w.page and h.tuple is not distinct from w.tuple
		and h.virtualxid is not distinct from w.virtualxid and h.transactionid is not distinct from w.transactionid
		and h.classid is not distinct from w.classid and h.objid is not distinct from w.objid
		and h.objsubid is not distinct from w.objsubid
	where w.mode = any(case h.mode
		when 'AccessShareLock' then array['AccessExclusiveLock']
		when 'RowShareLock' then array['ExclusiveLock','AccessExclusiveLock']
		when 'RowExclusiveLock' then array['ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock']
		when 'ShareUpdateExclusiveLock' then array['ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock']
		when 'ShareLock' then array['RowExclusiveLock','ShareUpdateExclusiveLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock']
		when 'ShareRowExclusiveLock' then array['RowExclusiveLock','ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock']
		when 'ExclusiveLock' then array['RowShareLock','RowExclusiveLock','ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock']
		when 'AccessExclusiveLock' then array['AccessShareLock','RowShareLock','RowExclusiveLock','ShareUpdateExclusiveLock','ShareLock','ShareRowExclusiveLock','ExclusiveLock','AccessExclusiveLock']
		else array[]::text[] end)`, scope.Excluded, pids, probes)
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
	type waitKey struct {
		locktype string
		relation uint32
		mode     string
	}
	used := map[contentionKey]bool{}
	var previous time.Time
	for _, attempt := range attempts {
		if attempt.At.IsZero() || !attempt.At.After(previous) {
			continue
		}
		txs := map[contentionKey]bool{}
		shapes := map[waitKey]bool{}
		var candidates []retryContention
		for _, wait := range waits {
			key := contentionKey{wait.Incarnation, wait.PID, wait.Transaction}
			if wait.PID == 0 || clearedTransaction(wait.Transaction) || used[key] || !slices.Contains(holders, wait.Holder) ||
				!wait.At.After(previous) || wait.End.Before(wait.At) || wait.End.After(attempt.At) {
				continue
			}
			txs[key] = true
			shape := waitKey{wait.LockType, wait.Relation, wait.Mode}
			if !shapes[shape] {
				shapes[shape] = true
				candidates = append(candidates, wait)
			}
		}
		previous = attempt.At
		for key := range txs {
			used[key] = true
		}
		if len(txs) == 1 {
			for _, wait := range candidates {
				result = append(result, attemptContention{Attempt: attempt.Attempt, retryContention: wait})
			}
		}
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
