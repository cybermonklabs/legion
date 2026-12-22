package daemon

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// heldAttestations is Dispatch's attestation store as #11138's workflowstore.PutAttestation keeps
// it: by key, a write whose (attempt, entry) is not below the held one replaces the fact, and a
// write below it changes nothing. fail answers the PUT numbered n (from 0) with a transient error,
// as a Dispatch restart or a 503 answers it.
type heldAttestations struct {
	*stepRecordDispatch
	mu   sync.Mutex
	n    int
	fail func(n int) bool
	held map[dispatch.AttestationKey]dispatch.AttestationWrite
}

func (d *heldAttestations) PutAttestation(_ context.Context, _ string, key dispatch.AttestationKey, write dispatch.AttestationWrite) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := d.n
	d.n++
	if d.fail != nil && d.fail(n) {
		return errors.New("Dispatch answered 503 Service Unavailable")
	}
	if was, ok := d.held[key]; ok && cmp.Or(cmp.Compare(write.Attempt, was.Attempt), cmp.Compare(write.Entry, was.Entry)) < 0 {
		return nil
	}
	d.held[key] = write
	return nil
}

// Two writes of one attestation at one (attempt, entry), the second a different verdict, as the
// core writes a reviewer's "read" at its completion and its "pass" (approveAttestation) or "fail"
// (rejectedAttestation) at the round, each queue a row. Dispatch replaces the fact on an equal
// (attempt, entry), so the outbox sends one key's rows in the order they were made: where the first
// row's PUT fails and backs off, the second waits for it, and Dispatch ends holding the verdict the
// daemon's task_attestations holds. The control, where no PUT fails, holds it too.
func TestTheLaterVerdictOfOneAttemptIsTheOneDispatchHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		first, second string
		failFirst     bool
	}{
		{"control read then pass, no PUT fails", "read", "pass", false},
		{"read then pass, the read's first PUT fails", "read", "pass", true},
		{"pass then fail, the pass's first PUT fails", "pass", "fail", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			putOutboxIssue(t, pool, records, attestationIssue)
			var first record.Attestation
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				run, err := recordtest.SeedEntry(ctx, tx, records, attestationIssue.Key, claim.RoleReviewer, record.RunEntry{Entry: 3, Task: "Review it."}, time.Time{})
				if err != nil {
					return err
				}
				first = testerAttestation(run, 3)
				first.Verdict = tc.first
				return records.PutAttestation(ctx, tx, first)
			}); err != nil {
				t.Fatalf("write the first verdict: %v", err)
			}
			second := first
			second.Verdict = tc.second
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutAttestation(ctx, tx, second)
			}); err != nil {
				t.Fatalf("write the second verdict: %v", err)
			}
			if queued := queuedAttestations(t, pool); len(queued) != 2 {
				t.Fatalf("attestation rows queued = %d, want the first verdict's and the second's", len(queued))
			}
			var daemonHolds string
			if err := pool.QueryRow(ctx, `select verdict from task_attestations where issue = $1 and generation = $2 and task = $3 and attester = $4 and position = $5`,
				first.Issue, int64(first.Generation), first.Task, first.Attester, first.Position).Scan(&daemonHolds); err != nil {
				t.Fatalf("read the daemon's verdict: %v", err)
			}
			if daemonHolds != tc.second {
				t.Fatalf("the daemon holds %q, want %q: the probe's premise fails", daemonHolds, tc.second)
			}

			client := &heldAttestations{stepRecordDispatch: &stepRecordDispatch{outboxDispatch: &outboxDispatch{}},
				held: map[dispatch.AttestationKey]dispatch.AttestationWrite{}}
			if tc.failFirst {
				client.fail = func(n int) bool { return n == 0 }
			}
			clock := time.Now().Add(2 * time.Second)
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, log: quietLogger(), dispatch: client,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
				coreNow: func() time.Time { return clock }, now: func() time.Time { return clock }}
			for range 6 {
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("drain the outbox: %v", err)
				}
				clock = clock.Add(10 * time.Minute)
			}
			if left := queuedAttestations(t, pool); len(left) != 0 {
				t.Fatalf("attestation rows left after the drain = %d, want none", len(left))
			}
			key := dispatch.AttestationKey{Generation: first.Generation, Task: first.Task, Attester: first.Attester, Place: first.Position}
			got, ok := client.held[key]
			if !ok {
				t.Fatalf("Dispatch holds no attestation of %+v", key)
			}
			if got.Verdict != daemonHolds {
				t.Fatalf("Dispatch holds verdict %q for %+v after every row ran (PUTs: %d); the daemon's task_attestations holds %q",
					got.Verdict, key, client.n, daemonHolds)
			}
		})
	}
}
