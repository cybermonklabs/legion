package main

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// probeTable is the table the probe lifecycle's migrations lock.
const probeTable = "create table control_probe (id bigint primary key, kind text);\ninsert into control_probe (id) select generate_series(1, 10);\n"

// The probes' lifecycle, against the transactions of the real runner: queued probes start only
// once the observer sees a request of the migration's transaction waiting, one reader and one
// writer for that transaction, each waiting behind the queued request; once that transaction is
// granted a lock that blocks a release's reads or writes, reader and writer probes run back to
// back, each started as the one before returns, until it ends, by its commit or by the rollback
// of a failed attempt; and a writer probe gives up at its 500 ms, while a reader probe keeps a
// deadline of its own, its request's bound plus 1.5 s. TestTheHoldBracket covers the lock-state
// changes used to time grants and holds.
func TestProbeLifecycle(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	var out bytes.Buffer
	c := testChecker(t, "", &out)
	base := fstest.MapFS{"migrations/1_control_probe.up.sql": {Data: []byte(probeTable)}}
	migrations, err := pgmigrate.LoadBuilt(base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	template, err := c.buildBase(ctx, "the probes' table", base, migrations)
	if err != nil {
		t.Fatalf("build the probes' base: %v\n%s", err, out.String())
	}
	// These subtests share a checker and template, so they stay sequential.
	for i, row := range []struct {
		name  string
		sql   string
		runs  []controlRun
		check func(t *testing.T, got judged)
	}{
		{
			// ACCESS EXCLUSIVE waits 200 ms behind the release's reader and writer, then is held
			// 100 ms. The unheld run of the same migration waits for nothing.
			name: "queued_once_a_wait_is_observed",
			sql:  set500 + "alter table control_probe add column queued text;\nselect pg_sleep(0.1);\n",
			runs: []controlRun{releasedAfterWait("control_probe", 200*time.Millisecond, holdRead, holdWrite), unheldRun("control_probe")},
			check: func(t *testing.T, got judged) {
				held, unheld := got.runs[0], got.runs[1]
				tx, _, ok := waitedThenGranted(held, "control_probe", "AccessExclusiveLock")
				if !ok {
					t.Fatalf("the holder run read no ACCESS EXCLUSIVE on control_probe that waited and was then granted: %+v", held.Transactions)
				}
				for _, p := range held.Probes {
					if p.Trigger == "queued" && p.Transaction != tx.Transaction {
						t.Errorf("a queued probe ran against transaction %s, which no observation saw waiting; want only %s's: %+v", p.Transaction, tx.Transaction, p)
					}
				}
				for _, kind := range []string{holdRead, holdWrite} {
					queued := probesOf(held.Probes, tx.Transaction, kind, "queued")
					if len(queued) != 1 || !queued[0].ObservedWaiting || queued[0].TimedOut || queued[0].Err != "" {
						t.Errorf("the queued %s probes %+v; want one, seen waiting behind the queued request, that returned once its transaction committed", kind, queued)
					}
				}
				if slices.ContainsFunc(unheld.Probes, func(p probeResult) bool { return p.Trigger == "queued" }) {
					t.Errorf("the unheld run started queued probes, though none of its requests waited: %+v", unheld.Probes)
				}
				if !slices.ContainsFunc(unheld.Probes, func(p probeResult) bool { return p.Trigger == "granted" }) {
					t.Errorf("the unheld run ran no probe while its ACCESS EXCLUSIVE was held: %+v", unheld.Probes)
				}
			},
		},
		{
			// SHARE, which blocks writers and no reader, is held 1 s to the commit.
			name: "granted_repeated_until_commit",
			sql:  set500 + "lock table control_probe in share mode;\nselect pg_sleep(1);\n",
			runs: []controlRun{unheldRun("control_probe")},
			check: func(t *testing.T, got judged) {
				r := got.runs[0]
				tx, _, ok := committedHolding(r, "control_probe", "ShareLock")
				if !ok {
					t.Fatalf("the run read no committed SHARE on control_probe: %+v", r.Transactions)
				}
				writers := probesOf(r.Probes, tx.Transaction, holdWrite, "granted")
				if len(writers) < 2 || !writers[0].TimedOut || writers[len(writers)-1].TimedOut || writers[len(writers)-1].Err != "" {
					t.Errorf("the writer probes against the held SHARE %+v; want the first timed out at its 500 ms, and more after it, the last granted once the commit released the lock", writers)
				}
				readers := probesOf(r.Probes, tx.Transaction, holdRead, "granted")
				if len(readers) < 2 || slices.ContainsFunc(readers, func(p probeResult) bool { return p.TimedOut || p.Err != "" }) {
					t.Errorf("the reader probes against the held SHARE %+v; want them run again and again, none of them waiting out its lock_timeout", readers)
				}
				if slices.ContainsFunc(r.Probes, func(p probeResult) bool { return p.Trigger == "queued" }) {
					t.Errorf("queued probes started, though no request waited: %+v", r.Probes)
				}
			},
		},
		{
			// SHARE is granted and held 700 ms; then ACCESS EXCLUSIVE waits behind the release's
			// reader, held through every attempt, until its 500 ms run out and the attempt rolls
			// back. A fresh child completes once the reader ends.
			name: "granted_repeated_until_rollback",
			sql:  set500 + "lock table control_probe in share mode;\nselect pg_sleep(0.7);\nlock table control_probe in access exclusive mode;\n",
			runs: []controlRun{{kind: "holder", relation: "control_probe", holders: []string{holdRead}, policy: releaseAtExit}},
			check: func(t *testing.T, got judged) {
				r := got.runs[0]
				if r.Retry == nil || r.Retry.Attempts < 3 || !r.Retry.Exhausted || !r.Retried {
					t.Fatalf("the run's retry evidence %+v, retried %t; want distinct attempts through genuine production-budget refusal under the reader, then a fresh child that completed", r.Retry, r.Retried)
				}
				rolledBack := 0
				for _, tx := range r.Transactions {
					if tx.Committed || !slices.ContainsFunc(tx.Locks, func(l observedLock) bool {
						return l.Relation == "control_probe" && l.Mode == "ShareLock" && l.Granted
					}) {
						continue
					}
					rolledBack++
					writers := probesOf(r.Probes, tx.Transaction, holdWrite, "granted")
					if len(writers) < 2 || !writers[0].TimedOut || writers[len(writers)-1].TimedOut || writers[len(writers)-1].Err != "" {
						t.Errorf("the writer probes against attempt %s's held SHARE %+v; want the first timed out at its 500 ms, and more after it, the last granted once the rollback released the lock", tx.Transaction, writers)
					}
				}
				if rolledBack != r.Retry.Attempts {
					t.Errorf("%d rolled-back attempts held SHARE, want %d distinct timed-out attempts: %+v", rolledBack, r.Retry.Attempts, r.Transactions)
				}
			},
		},
		{
			// ACCESS EXCLUSIVE under 500 ms, held 2 s: it blocks readers and writers alike.
			name: "probe_timeouts",
			sql:  set500 + "alter table control_probe add column slept text;\nselect pg_sleep(2);\n",
			runs: []controlRun{unheldRun("control_probe")},
			check: func(t *testing.T, got judged) {
				r := got.runs[0]
				tx, _, ok := committedHolding(r, "control_probe", "AccessExclusiveLock")
				if !ok {
					t.Fatalf("the run read no committed ACCESS EXCLUSIVE on control_probe: %+v", r.Transactions)
				}
				writers := probesOf(r.Probes, tx.Transaction, holdWrite, "granted")
				if len(writers) == 0 || !writers[0].TimedOut || writers[0].LockTimeout != 500*time.Millisecond || writers[0].Took < 500*time.Millisecond {
					t.Errorf("the writer probes %+v; want the first to wait out its lock_timeout of 500 ms and time out", writers)
				}
				// The request's bound is 500 ms, so the reader's own deadline is 2 s: it waits past
				// the writer's 500 ms and past the read bound, 1 s, where the lock is held longer.
				readers := probesOf(r.Probes, tx.Transaction, holdRead, "granted")
				if len(readers) == 0 || readers[0].LockTimeout != 2*time.Second || readers[0].Err != "" || readers[0].Took <= time.Second {
					t.Errorf("the reader probes %+v; want the first under its own lock_timeout of 2 s, waiting past 1 s", readers)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := fmt.Sprintf("2026120722%04d_control_%s.up.sql", i+1, row.name)
			m, dir := addedSet(t, c, "probe-"+row.name, base, file, row.sql)
			got := judgeOn(t, c, template, dir, m, []string{"control_probe"}, row.runs)
			for _, failure := range got.report.Failures {
				t.Errorf("a run failed for another reason than a rule: %s", failure)
			}
			row.check(t, got)
		})
	}
}
