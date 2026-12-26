package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestLateObservationKeepsTheStaticWriteBound(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "late_observation", "set local lock_timeout = '600ms';\ncreate index things_late_kind on things(kind);\n")
	var firstWait, firstConsumed time.Time
	var consumed observation
	readLate := func(ctx context.Context, conn *pgx.Conn, application string, probes []int32, droppedOID uint32) (observation, error) {
		for {
			sample, err := observe(ctx, conn, application, probes, droppedOID)
			if err != nil || !firstConsumed.IsZero() {
				return sample, err
			}
			for _, lock := range sample.Locks {
				if lock.Relation == target.Catalog.byName["things"].OID && lock.Mode == "ShareLock" && !lock.Granted && lock.WaitStart != nil {
					if firstWait.IsZero() {
						firstWait = *lock.WaitStart
					}
					if sample.Start.Sub(*lock.WaitStart) >= 200*time.Millisecond {
						firstConsumed, consumed = sample.Start, sample
						return sample, nil
					}
				}
			}
			select {
			case <-ctx.Done():
				return observation{}, ctx.Err()
			case <-time.After(pollInterval):
			}
		}
	}
	run := c.timedRun(judgingContext(t), target, runOptions{Kind: "late holder", Relation: target.Catalog.byName["things"],
		Holders: []string{holdRead, holdWrite}, Probes: true, Policy: releaseAfterWait, ReleaseAfter: 100 * time.Millisecond,
		ObserveForTest: readLate})
	r := runtimeReport(t, target, run)
	if firstWait.IsZero() || firstConsumed.IsZero() || firstConsumed.Sub(firstWait) < 200*time.Millisecond {
		t.Fatalf("the first consumed observation was not 200ms late: waitstart %s, sample %s", firstWait, firstConsumed)
	}
	tx, _, ok := waitedThenGranted(run, "things", "ShareLock")
	if !ok {
		t.Fatalf("the delayed observer did not consume a real wait then grant: %+v", run.Transactions)
	}
	writers := probesOf(run.Probes, tx.Transaction, holdWrite, "queued")
	if len(writers) != 1 || !writers[0].ObservedWaiting || writers[0].TimedOut || writers[0].Err != "" || writers[0].Took > 500*time.Millisecond ||
		writers[0].Started.Before(consumed.Client) || writers[0].Ended.Before(writers[0].Started) {
		t.Fatalf("the delayed queued writer did not return inside its own 500ms: %+v", writers)
	}
	if r.WriteBound.passed() || !slices.ContainsFunc(r.WriteBound.Failures, func(d diagnostic) bool {
		return d.Relation == "things" && d.Mode == "SHARE" && strings.Contains(d.Detail, "600ms")
	}) {
		t.Errorf("the late short probe hid the migration's unchanged 600ms bound: %+v", r.WriteBound)
	}
	probeOnly := judgement{Probes: writers}
	if !probeOnly.writeBound().passed() {
		t.Error("the queued writer alone detected the static-bound fault")
	}
	t.Logf("real late-observation evidence: PostgreSQL waitstart %s, first consumed statement_timestamp %s, database delay %s; client consumed %s; queued writer sent %s, returned %s, took %s, own lock_timeout %s; static600ms write-bound passed %t",
		firstWait.UTC().Format(time.RFC3339Nano), firstConsumed.UTC().Format(time.RFC3339Nano), firstConsumed.Sub(firstWait), consumed.Client.UTC().Format(time.RFC3339Nano),
		writers[0].Started.UTC().Format(time.RFC3339Nano), writers[0].Ended.UTC().Format(time.RFC3339Nano), writers[0].Took, writers[0].LockTimeout, r.WriteBound.passed())
}
