package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of this file pin ci-purge's part of the CI lane evidence model (INFRA-3663 PR-α, the
// design's 4.2 A.1 and A.1-v and 4.4). The copy lane's watch and its counting statement are the
// delivery package's (watchCIPositionAs, countCIGaps) and cannot be called from here: where the
// design reads the copies counter, these tests read the model it counts, ci_copy_count of
// ci_lane_lost, the union of the copies the epoch's measured rows name.

// purgeLaneTime names a time a test wrote, so a row prints the name.
type purgeLaneTime struct {
	name string
	at   time.Time
}

func purgeLaneName(at time.Time, names []purgeLaneTime) string {
	for _, n := range names {
		if n.at.Equal(at) {
			return n.name
		}
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// purgeLaneBroker is a ciPurgeBroker that answers each inspection with plan, answers each check
// with refuse (nil: the live copy stream and dispatch-ci match the plan) and records every call.
type purgeLaneBroker struct {
	plan   bus.CIPurgePlan
	refuse error
	mu     sync.Mutex
	calls  []string
}

var _ ciPurgeBroker = (*purgeLaneBroker)(nil)

func (b *purgeLaneBroker) record(call string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, call)
}

func (b *purgeLaneBroker) called() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.calls, ", ")
}

func (b *purgeLaneBroker) InspectCIPurge(_ context.Context, cutoff uint64) (bus.CIPurgePlan, error) {
	b.record(fmt.Sprintf("inspect %d", cutoff))
	return b.plan, nil
}

func (b *purgeLaneBroker) CheckCIPurgePlan(context.Context, bus.CIPurgePlan) error {
	b.record("check")
	return b.refuse
}

func (b *purgeLaneBroker) PurgeCIThrough(_ context.Context, cutoff uint64) error {
	b.record(fmt.Sprintf("purge %d", cutoff))
	return nil
}

type purgeLaneRun struct {
	code        int
	out, errOut string
}

// purgeLaneRunCIPurge runs ci-purge against broker with --seq 15.
func purgeLaneRunCIPurge(t *testing.T, pool *store.Pool, broker *purgeLaneBroker) purgeLaneRun {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runCIPurge(t.Context(), pool, broker, 15, &out, &errOut)
	return purgeLaneRun{code, out.String(), errOut.String()}
}

const (
	purgeLanePlanChanged = "ci-purge: the copy stream or its consumer changed since inspection; run ci-purge again to inspect and retry\n"
	purgeLanePurged      = "ci-purge: purged stream messages before sequence 15\n"
	purgeLaneCommitted   = "ci-purge: committed the gap 11..14; messages in it may already be acknowledged out of order\n"
	purgeLaneNoGap       = "ci-purge: no pending CI messages found in the inspected range\n"
	purgeLaneRanThrough  = "inspect 15, check, check, purge 15"
)

func purgeLanePlan(epoch int64, first, last uint64, from, at, consumer time.Time) bus.CIPurgePlan {
	return bus.CIPurgePlan{Epoch: epoch, Cutoff: last + 1, At: at, ConsumerCreated: consumer,
		Gap: &bus.CIPurgeGap{First: first, Last: last, From: from}}
}

func purgeLaneMatch(context.Context, bus.CIPurgePlan) error { return nil }

// purgeLaneRecord records plan's gap in tx under a broker check that matches.
func purgeLaneRecord(plan bus.CIPurgePlan) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordCIPurgeGap(ctx, tx, plan, purgeLaneMatch)
		return err
	}
}

// purgeLaneOpenHead writes one open head, PURGE-1, and no owed check state, so a gap row ci-purge
// writes marks PURGE-1 owed (cievents.MarkOpenHeadsOwed) and a refused one does not.
func purgeLaneOpenHead(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('PURGE', 'PURGE', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('PURGE-1', 'PURGE', 1, 'PURGE-1', 'todo', '{"kind":"system","id":"test"}', 'PURGE-1');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key)
			values ('o/r', 1, repeat('ab', 20), 'open', 'PURGE-1');
		delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
}

func purgeLaneMarks(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var marks int
	if err := pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = 'PURGE-1'`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return marks
}

// purgeLanePosition writes the copy lane's position on epoch with the consumer created at consumer.
func purgeLanePosition(t *testing.T, pool *store.Pool, epoch int64, consumer time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_event_positions
			(durable, worker, stream_epoch, consumer_created, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, $3, 10, $4, $4)`, bus.DispatchCICopiesPosition, epoch, consumer.UnixMicro(), consumer); err != nil {
		t.Fatal(err)
	}
}

func purgeLaneGapCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_event_gaps`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// purgeLaneRows reads epoch's gap rows in id order as first..last, "?" for an unmeasured row, "o"
// for an operator row, then (gap_from..gap_to).
func purgeLaneRows(t *testing.T, pool *store.Pool, epoch int64, names ...purgeLaneTime) string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select first_seq, last_seq, unmeasured, operator_purge, gap_from, gap_to
		from ci_event_gaps where stream_epoch = $1 order by id`, epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var first, last int64
		var unmeasured, operator bool
		var from, to time.Time
		if err := rows.Scan(&first, &last, &unmeasured, &operator, &from, &to); err != nil {
			t.Fatal(err)
		}
		row := fmt.Sprintf("%d..%d", first, last)
		if unmeasured {
			row += "?"
		}
		if operator {
			row += "o"
		}
		read = append(read, row+"("+purgeLaneName(from, names)+".."+purgeLaneName(to, names)+")")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(read, " ")
}

// purgeLaneWork reads epoch's work rows (ci_loss_recovery) in extent order as first..last phase,
// "/reason" for an unknown one, then (earliest_at..observed_at).
func purgeLaneWork(t *testing.T, pool *store.Pool, epoch int64, names ...purgeLaneTime) string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select first_seq, last_seq, phase, unknown_reason, earliest_at, observed_at
		from ci_loss_recovery where stream_epoch = $1 order by first_seq, last_seq`, epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var first, last int64
		var phase, reason string
		var earliest, observed time.Time
		if err := rows.Scan(&first, &last, &phase, &reason, &earliest, &observed); err != nil {
			t.Fatal(err)
		}
		if reason != "" {
			phase += "/" + reason
		}
		read = append(read, fmt.Sprintf("%d..%d %s(%s..%s)", first, last, phase,
			purgeLaneName(earliest, names), purgeLaneName(observed, names)))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(read, " ")
}

// purgeLaneWantCopies checks the copies of possible loss of epoch: the union of the copies its
// measured rows name (ci_copy_count of ci_lane_lost), which the copies counter adds up to.
func purgeLaneWantCopies(t *testing.T, pool *store.Pool, epoch, want int64, why string) {
	t.Helper()
	var copies int64
	if err := pool.QueryRow(t.Context(), `select ci_copy_count(ci_lane_lost($1))`, epoch).Scan(&copies); err != nil {
		t.Errorf("read the copies of possible loss of epoch %d: %v", epoch, err)
	} else if copies != want {
		t.Errorf("epoch %d names %d copies of possible loss, want %d: %s", epoch, copies, want, why)
	}
}

// purgeLaneWantHold checks the lane hold (ci_lane_gap_to).
func purgeLaneWantHold(t *testing.T, pool *store.Pool, want time.Time, why string, names ...purgeLaneTime) {
	t.Helper()
	var hold *time.Time
	switch err := pool.QueryRow(t.Context(), `select ci_lane_gap_to()`).Scan(&hold); {
	case err != nil:
		t.Errorf("read the lane hold: %v", err)
	case hold == nil:
		t.Errorf("the lane hold is NULL, want %s: %s", purgeLaneName(want, names), why)
	case !hold.Equal(want):
		t.Errorf("the lane hold is %s, want %s: %s", purgeLaneName(*hold, names), purgeLaneName(want, names), why)
	}
}

// purgeLaneRace runs first in a transaction it holds open, then second in another transaction on
// a goroutine, and commits first only once Postgres shows second's backend waiting for a lock with
// first's backend among its blockers (pg_locks, pg_blocking_pids), as
// store/ci_lane_gap_cover_lock_order_test.go qualifies its waiter. A second that commits without
// that wait, or waits on a lock other than an advisory one (such as first's uncommitted
// ci_lane_writers row when the lane lock let both through), fails the test with t.Errorf and the
// race goes on, so the caller's later assertions still run. It returns once both committed.
func purgeLaneRace(t *testing.T, pool *store.Pool, first, second func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := t.Context()
	tx1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx1.Rollback(context.Background()) }()
	var p1 int32
	if err := tx1.QueryRow(ctx, `select pg_backend_pid()`).Scan(&p1); err != nil {
		t.Fatal(err)
	}
	if err := first(ctx, tx1); err != nil {
		t.Fatalf("the first transaction: %v", err)
	}
	pids, done := make(chan int32, 1), make(chan error, 1)
	go func() {
		done <- func() error {
			tx2, err := pool.Begin(ctx)
			if err != nil {
				pids <- 0
				return err
			}
			defer func() { _ = tx2.Rollback(context.Background()) }()
			var p2 int32
			if err := tx2.QueryRow(ctx, `select pg_backend_pid()`).Scan(&p2); err != nil {
				pids <- 0
				return err
			}
			pids <- p2
			if err := second(ctx, tx2); err != nil {
				return err
			}
			return tx2.Commit(ctx)
		}()
	}()
	p2 := testwait.Receive(t, "the second transaction's backend", pids)
	if p2 == 0 {
		t.Fatalf("the second transaction did not start: %v", testwait.Receive(t, "the second transaction's error", done))
	}
	var readErr error
	var lock string
	early := false
	testwait.Until(t, fmt.Sprintf("the second transaction's backend %d to wait for a lock behind the first's backend %d", p2, p1), func() (string, bool) {
		if readErr = tx1.QueryRow(ctx, `select coalesce(max(w.locktype), '') from pg_locks w
			where w.pid = $1 and not w.granted and $2 = any(pg_blocking_pids($1))`, p2, p1).Scan(&lock); readErr != nil {
			return readErr.Error(), true
		}
		if lock == "" && len(done) > 0 {
			early = true
			return "the second transaction ended", true
		}
		return "waiting on a lock of type " + lock, lock != ""
	})
	if readErr != nil {
		t.Fatalf("read the second transaction's lock wait: %v", readErr)
	}
	switch {
	case early:
		t.Errorf("the second transaction ended without waiting for the CI copy lane's lock behind the first transaction's backend %d", p1)
	case lock != "advisory":
		t.Errorf("the second transaction waits behind the first transaction's backend %d on a lock of type %s, want the CI copy lane's advisory lock", p1, lock)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("commit the first transaction: %v", err)
	}
	if err := testwait.Receive(t, "the second transaction to commit", done); err != nil {
		t.Fatalf("the second transaction: %v", err)
	}
}

// purgeLaneRepairRig is a copy stream whose first retained sequence is 15 (1..14 purged), a
// receipt stream that began before f, and the repair step of the copy lane over them.
type purgeLaneRepairRig struct {
	epoch int64
	f     time.Time
	log   *logtest.Buffer
	pool  *store.Pool
	step  *cievents.RepairStep
}

// newPurgeLaneRepairRig provisions the CI evidence streams on a server of its own. With
// receiptsFromAfterF the receipt stream retains only from a receipt published within a minute
// before f, after f − receiptLead; else it holds no receipt.
func newPurgeLaneRepairRig(t *testing.T, pool *store.Pool, receiptsFromAfterF bool) *purgeLaneRepairRig {
	t.Helper()
	ctx := t.Context()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= 15; seq++ {
		if ack, err := js.Publish(cievidence.CopiesSubjectPrefix+"o.r.check_run.completed", []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &nats.StreamPurgeRequest{Sequence: 15}); err != nil {
		t.Fatal(err)
	}
	copies, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != 15 || copies.LastSeq != 15 || copies.Epoch <= 0 {
		t.Fatalf("the copy stream after its purge: %+v, %v; want sequence 15 alone retained", copies, err)
	}
	if receiptsFromAfterF {
		for range 2 {
			if _, err := js.Publish(cievidence.ReceiptsSubjectPrefix+"o.r.check_run.completed", []byte("receipt")); err != nil {
				t.Fatal(err)
			}
		}
		if err := js.PurgeStream(cievidence.ReceiptsStream, &nats.StreamPurgeRequest{Sequence: 2}); err != nil {
			t.Fatal(err)
		}
	}
	receipts, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil || receipts.Now.IsZero() || receipts.Epoch <= 0 {
		t.Fatalf("read the receipt stream: %+v, %v", receipts, err)
	}
	f := receipts.Now.UTC().Truncate(time.Microsecond)
	// Controls: the receipt stream began at or before f, so only its retained window can leave a
	// work row from f with an incomplete receipt window, and that window is the one asked for.
	if time.UnixMicro(receipts.Epoch).After(f) {
		t.Fatalf("the receipt stream began at %s, after f %s", time.UnixMicro(receipts.Epoch), f)
	}
	if receiptsFromAfterF {
		if receipts.FirstSeq != 2 || receipts.FirstTime.IsZero() || !receipts.FirstTime.After(f.Add(-time.Minute)) {
			t.Fatalf("the receipt stream retains from %d at %s; want 2, within a minute before f %s", receipts.FirstSeq, receipts.FirstTime, f)
		}
	} else if receipts.FirstSeq > 1 {
		t.Fatalf("the receipt stream retains from %d; want no receipt", receipts.FirstSeq)
	}
	logged := &logtest.Buffer{}
	return &purgeLaneRepairRig{
		epoch: copies.Epoch, f: f, log: logged, pool: pool,
		step: cievents.NewRepairStep(pool, &lanerepair.Publisher{Bus: client, RawStream: cievidence.CopiesStream},
			slog.New(slog.NewJSONHandler(logged, nil))),
	}
}

// bind writes the copy lane's position on the rig's epoch, which the repair reads its purges from.
func (r *purgeLaneRepairRig) bind(t *testing.T, at time.Time) {
	t.Helper()
	purgeLanePosition(t, r.pool, r.epoch, at)
}

// pass runs one repair pass (captureRecordedPurges, then the pass's judgment of each pending
// range) and fails the test if it logged a failure.
func (r *purgeLaneRepairRig) pass(t *testing.T) {
	t.Helper()
	deadline, bounded := testwait.GiveUpAt(t)
	if !bounded {
		deadline = time.Now().Add(time.Hour)
	}
	r.step.Run(t.Context(), deadline)
	if failed := r.log.Lines("dispatch ci loss recovery: pass failed"); failed != "" {
		t.Fatalf("the repair pass failed: %s", failed)
	}
}

// alarms counts the ERROR lines the repair logged for an incomplete receipt window of first..last.
func (r *purgeLaneRepairRig) alarms(first, last uint64) int {
	count := 0
	for line := range strings.Lines(r.log.String()) {
		if strings.Contains(line, `"msg":"`+cievents.CIIntakeGapAlertMessage+`"`) &&
			strings.Contains(line, `"reason":"`+cievents.CIReceiptWindowIncomplete+`"`) &&
			strings.Contains(line, fmt.Sprintf(`"first_seq":%d,`, first)) && strings.Contains(line, fmt.Sprintf(`"last_seq":%d`, last)) {
			count++
		}
	}
	return count
}

// purgeLaneA1 writes steps 1 and 2 of A.1 in epoch: a #13897 measured prefix 10..14 counted at t1
// and its work row, unknown with an incomplete receipt window.
func purgeLaneA1(t *testing.T, pool *store.Pool, epoch int64, t0, t1 time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, counted_at, unmeasured)
		values ($1, 10, 14, $2, $3, $3, false)`, epoch, t0, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into ci_loss_recovery
			(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
		values ($1, 10, 14, 14, $2, $3, 'unknown', 'receipt_window_incomplete')`, epoch, t0, t1); err != nil {
		t.Fatal(err)
	}
}

// purgeLaneA1Purge runs step 4 of A.1: recordCIPurgeGap of the purge 11..14 from f at a, under a
// broker check that matches, committed. It fails the test unless the check ran once.
func purgeLaneA1Purge(t *testing.T, pool *store.Pool, epoch int64, f, a time.Time) bool {
	t.Helper()
	ctx := t.Context()
	plan := purgeLanePlan(epoch, 11, 14, f, a, f.Add(-2*time.Hour))
	checks := 0
	var inserted bool
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		inserted, err = recordCIPurgeGap(ctx, tx, plan, func(context.Context, bus.CIPurgePlan) error {
			checks++
			return nil
		})
		return err
	}); err != nil {
		t.Fatalf("record the purge's gap: %v", err)
	}
	if checks != 1 {
		t.Errorf("the purge asked the broker %d times before its record committed, want once", checks)
	}
	return inserted
}

// TestAPurgeInsideACountedMeasuredPrefixRecordsItsWholeRangeAndItsBound pins A.1 of the design's
// 4.2. A #13897 measured prefix 10..14 is counted and its work row is unknown (its receipt window
// incomplete); ci-purge then purges 11..14 from F, with T0 < F <= T1 < A. The purge writes its own
// row of its whole range, 11..14o from F to A, closed at A, though the prefix names every copy of
// it: F is the bound a later repair needs. The purge adds no copy to the epoch's union, so the next
// watch counts none and logs no count ERROR line (the watch is the delivery package's; this test
// reads the union it counts). The hold stays T1, each copy's tightest bound. A repair pass with the
// copy stream at 15 captures the purge as work row 11..14 waiting from F, observed A, and leaves
// 10..14 unknown.
// Mutants: the purge suppressed when a stored measured row covers its range (no 11..14o row, no
// 11..14 work row; fails); captureRecordedPurges skipping an operator row a counted measured row
// covers (no 11..14 work row; fails); the purge's row written unmeasured (it reads 11..14?o and
// holds the lane at A as an opaque row; fails); the hold counting a row whose copies a tighter row
// names (hold A; fails).
func TestAPurgeInsideACountedMeasuredPrefixRecordsItsWholeRangeAndItsBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	rig := newPurgeLaneRepairRig(t, db.Pool, false)
	f := rig.f
	t0, t1, a := f.Add(-time.Hour), f.Add(time.Minute), f.Add(2*time.Minute)
	names := []purgeLaneTime{{"T0", t0}, {"F", f}, {"T1", t1}, {"A", a}}
	rig.bind(t, t0)
	purgeLaneA1(t, db.Pool, rig.epoch, t0, t1)
	purgeLaneWantCopies(t, db.Pool, rig.epoch, 5, "the fixture's prefix 10..14")

	if inserted := purgeLaneA1Purge(t, db.Pool, rig.epoch, f, a); !inserted {
		t.Errorf("the purge 11..14 inside the counted prefix 10..14 reported no new row, want its own row: its bound F is stored nowhere else")
	}
	if rows, want := purgeLaneRows(t, db.Pool, rig.epoch, names...), "10..14(T0..T1) 11..14o(F..A)"; rows != want {
		t.Errorf("gap rows %q, want %q: the purge records its whole range beside the measured prefix", rows, want)
	}
	var closed *time.Time
	if err := db.Pool.QueryRow(ctx, `select closed_at from ci_event_gaps where operator_purge`).Scan(&closed); err != nil {
		t.Errorf("read the purge's row: %v", err)
	} else if closed == nil || !closed.Equal(a) {
		t.Errorf("the purge's row closed at %v, want A %s", closed, a)
	}
	purgeLaneWantCopies(t, db.Pool, rig.epoch, 5, "11..14 is inside the counted 10..14, so the purge adds no copy and the next watch counts none")
	purgeLaneWantHold(t, db.Pool, t1, "each copy of 10..14 holds at its tightest bound, T1 of the prefix", names...)

	rig.pass(t)
	if work, want := purgeLaneWork(t, db.Pool, rig.epoch, names...), "10..14 unknown/receipt_window_incomplete(T0..T1) 11..14 waiting(F..A)"; work != want {
		t.Errorf("work rows after the repair pass %q, want %q: the purge's row is captured from its own bound F", work, want)
	}
}

// TestAPurgesFresherBoundAddsNoCopyButMovesItsRecoveryWindow pins A.1-v of the design's 4.2 (N10):
// numeric deduplication and the recovery-window alarm are separate decisions. The rows of A.1, with
// a receipt stream that retains only from after F − receiptLead: the purge adds no copy (11..14 is
// inside the counted 10..14) and is no unknown extent, so the next watch counts nothing; the repair
// pass still captures work row 11..14 from F, finds its receipt window incomplete, marks it unknown
// and logs that ERROR line once; a second pass logs none.
// Mutants: the purge suppressed when a stored measured row covers its range (no work row 11..14 and
// no ERROR line; fails); captureRecordedPurges skipping an operator row a counted measured row
// covers (the same; fails).
func TestAPurgesFresherBoundAddsNoCopyButMovesItsRecoveryWindow(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	rig := newPurgeLaneRepairRig(t, db.Pool, true)
	f := rig.f
	t0, t1, a := f.Add(-time.Hour), f.Add(time.Minute), f.Add(2*time.Minute)
	names := []purgeLaneTime{{"T0", t0}, {"F", f}, {"T1", t1}, {"A", a}}
	rig.bind(t, t0)
	purgeLaneA1(t, db.Pool, rig.epoch, t0, t1)
	purgeLaneA1Purge(t, db.Pool, rig.epoch, f, a)
	if rows, want := purgeLaneRows(t, db.Pool, rig.epoch, names...), "10..14(T0..T1) 11..14o(F..A)"; rows != want {
		t.Errorf("gap rows %q, want %q: a measured purge row, no unknown extent", rows, want)
	}
	purgeLaneWantCopies(t, db.Pool, rig.epoch, 5, "11..14 is inside the counted 10..14, so the purge adds no copy and the next watch counts none")

	rig.pass(t)
	want := "10..14 unknown/receipt_window_incomplete(T0..T1) 11..14 unknown/receipt_window_incomplete(F..A)"
	if work := purgeLaneWork(t, db.Pool, rig.epoch, names...); work != want {
		t.Errorf("work rows after the first repair pass %q, want %q: the purge's bound F starts a window the receipt stream no longer holds", work, want)
	}
	if alarms := rig.alarms(11, 14); alarms != 1 {
		t.Errorf("the first repair pass logged %d incomplete receipt window ERROR lines for 11..14, want 1; log:\n%s", alarms, rig.log.String())
	}
	rig.pass(t)
	if alarms := rig.alarms(11, 14); alarms != 1 {
		t.Errorf("after the second repair pass %d incomplete receipt window ERROR lines for 11..14, want still 1; log:\n%s", alarms, rig.log.String())
	}
	if work := purgeLaneWork(t, db.Pool, rig.epoch, names...); work != want {
		t.Errorf("work rows after the second repair pass %q, want %q unchanged", work, want)
	}
}

// TestTwoPurgesBeforeTheFirstWatchWaitOnTheLaneLockAndCountEachCopyOnce pins C of the design's 4.4.
// With no position row, a purge of 11..14 from F at A1 holds its transaction open; a second purge
// of the same plan at A2 > A1 waits on an advisory lock with the first's backend among its blockers
// (the lane lock: a row lock on a missing position row locks nothing). Once the first commits, the
// second's check reads the first's row, at least as tight, and writes nothing: one row 11..14o at
// A1. The epoch names 4 copies, and the hold is A1. After the first watch binds the position, a
// repair pass captures one work row 11..14 from F, observed A1. The row count, the copies and the
// hold are each checked on their own (N6).
// Mutants: recordCIPurgeGap takes no lane (no wait; two rows 11..14o at A1 and A2, while the copies
// and the hold still pass; fails); the lane lock never waits (the same; fails); the purge's row
// written unmeasured (no copies; fails).
func TestTwoPurgesBeforeTheFirstWatchWaitOnTheLaneLockAndCountEachCopyOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	rig := newPurgeLaneRepairRig(t, db.Pool, false)
	f := rig.f
	k, a1, a2 := f.Add(-time.Hour), f.Add(time.Minute), f.Add(2*time.Minute)
	names := []purgeLaneTime{{"F", f}, {"A1", a1}, {"A2", a2}}
	var positions int
	if err := db.Pool.QueryRow(ctx, `select count(*) from ci_event_positions`).Scan(&positions); err != nil || positions != 0 {
		t.Fatalf("the store holds %d positions, %v; want none, as before the first watch", positions, err)
	}
	purgeLaneRace(t, db.Pool, purgeLaneRecord(purgeLanePlan(rig.epoch, 11, 14, f, a1, k)),
		purgeLaneRecord(purgeLanePlan(rig.epoch, 11, 14, f, a2, k)))
	if rows, want := purgeLaneRows(t, db.Pool, rig.epoch, names...), "11..14o(F..A1)"; rows != want {
		t.Errorf("gap rows %q, want %q: the second purge reads the first's row under the lane lock and writes nothing", rows, want)
	}
	purgeLaneWantCopies(t, db.Pool, rig.epoch, 4, "each copy of 11..14 counts once")
	purgeLaneWantHold(t, db.Pool, a1, "each copy holds at its tightest bound", names...)

	rig.bind(t, k)
	rig.pass(t)
	if work, want := purgeLaneWork(t, db.Pool, rig.epoch, names...), "11..14 waiting(F..A1)"; work != want {
		t.Errorf("work rows after the repair pass %q, want %q", work, want)
	}
}

// TestALooserPurgeHeldOpenDoesNotSuppressATighterOne pins C-r of the design's 4.4, the reverse
// order of C: the purge at A2 holds the lane, the purge at A1 waits on the lane lock, then finds the
// stored row looser (gap_to A2 > A1) and writes its own. Rows 11..14o at A2 and at A1, 4 copies,
// hold A1.
// Mutants: recordCIPurgeGap takes no lane (no wait; fails); the lane lock never waits (the same;
// fails); InsertCIGap's check ignoring bounds (the A1 row is not written and the hold is A2; fails);
// the hold counting a row whose copies a tighter row names (hold A2; fails).
func TestALooserPurgeHeldOpenDoesNotSuppressATighterOne(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	f := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	k, a1, a2 := f.Add(-time.Hour), f.Add(time.Minute), f.Add(2*time.Minute)
	names := []purgeLaneTime{{"F", f}, {"A1", a1}, {"A2", a2}}
	purgeLaneRace(t, db.Pool, purgeLaneRecord(purgeLanePlan(1, 11, 14, f, a2, k)), purgeLaneRecord(purgeLanePlan(1, 11, 14, f, a1, k)))
	if rows, want := purgeLaneRows(t, db.Pool, 1, names...), "11..14o(F..A2) 11..14o(F..A1)"; rows != want {
		t.Errorf("gap rows %q, want %q: a looser stored row does not record the tighter purge", rows, want)
	}
	purgeLaneWantCopies(t, db.Pool, 1, 4, "the two rows name the same 4 copies")
	purgeLaneWantHold(t, db.Pool, a1, "each copy holds at its tightest bound", names...)
}

// TestOverlappingPurgesWaitOnTheLaneLockAndKeepBothExtents pins C-b of the design's 4.4: a purge of
// 11..14 from F at A1 holds the lane, a purge of 13..16 from F' at A2 waits on the lane lock and
// writes its whole range. Two rows, 6 copies (the union 11..16), hold A2 (copies 15..16 have only
// A2). The design's m2, a count by the sum of row lengths, is in the counting statement of the
// delivery package and is pinned there.
// Mutants: recordCIPurgeGap takes no lane (no wait; fails); the lane lock never waits (the same;
// fails).
func TestOverlappingPurgesWaitOnTheLaneLockAndKeepBothExtents(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	f := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	k, f2, a1, a2 := f.Add(-time.Hour), f.Add(30*time.Second), f.Add(time.Minute), f.Add(2*time.Minute)
	names := []purgeLaneTime{{"F", f}, {"F'", f2}, {"A1", a1}, {"A2", a2}}
	purgeLaneRace(t, db.Pool, purgeLaneRecord(purgeLanePlan(1, 11, 14, f, a1, k)), purgeLaneRecord(purgeLanePlan(1, 13, 16, f2, a2, k)))
	if rows, want := purgeLaneRows(t, db.Pool, 1, names...), "11..14o(F..A1) 13..16o(F'..A2)"; rows != want {
		t.Errorf("gap rows %q, want %q: each purge records its whole range", rows, want)
	}
	purgeLaneWantCopies(t, db.Pool, 1, 6, "the union 11..16")
	purgeLaneWantHold(t, db.Pool, a2, "copies 15..16 are named by the A2 row alone", names...)
}

// TestTheLaneLockMakesTheSecondCountReadTheFirst pins C-n of the design's 4.4: the lane lock is
// necessary for counting. Two transactions each take cievents.LockCILane, insert 11..14 with
// bounds neither suppresses ((F1, A1), then (F2, A2), F2 > F1, A2 > A1), and read the copies their
// rows add to the epoch's union as they see it (ci_copy_count of ci_lane_lost after the insert less
// before it; the counting statement itself, countCIGaps, is the delivery package's). The second
// waits behind the first's backend, so it reads the first's committed row: +4, then +0.
// Mutants: the lane lock never waits (both read before either commits: +4 and +4; fails);
// InsertCIGap's check ignoring bounds (the second row is not written; fails).
func TestTheLaneLockMakesTheSecondCountReadTheFirst(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	f1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f2, a1, a2 := f1.Add(30*time.Second), f1.Add(time.Minute), f1.Add(2*time.Minute)
	type counted struct {
		added    int64
		inserted bool
	}
	count := func(from, to time.Time, into *counted) func(context.Context, pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			if err := cievents.LockCILane(ctx, tx); err != nil {
				return err
			}
			var before, after int64
			if err := tx.QueryRow(ctx, `select ci_copy_count(ci_lane_lost(1))`).Scan(&before); err != nil {
				return err
			}
			_, inserted, err := cievents.InsertCIGap(ctx, tx, cievents.CIGapRow{Epoch: 1, First: 11, Last: 14, From: from, To: to,
				ClosedAt: &to, OperatorPurge: true, Reason: cievents.CIGapOperatorPurge})
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select ci_copy_count(ci_lane_lost(1))`).Scan(&after); err != nil {
				return err
			}
			*into = counted{after - before, inserted}
			return nil
		}
	}
	var first, second counted
	purgeLaneRace(t, db.Pool, count(f1, a1, &first), count(f2, a2, &second))
	if !first.inserted || !second.inserted {
		t.Errorf("inserted %t and %t, want both rows: neither bound suppresses the other", first.inserted, second.inserted)
	}
	if first.added != 4 {
		t.Errorf("the first transaction's row added %d copies, want 4", first.added)
	}
	if second.added != 0 {
		t.Errorf("the second transaction's row added %d copies, want 0: under the lane lock it reads the first's committed row", second.added)
	}
}

// TestCIPurgeRefusesAPlanTheBrokerNoLongerMatchesThoughThePositionDoes pins E-a1 of the design's
// 4.4 (N5): the stored position (epoch 1, consumer K1) matches the plan {1, K1}, but the broker's
// check answers that dispatch-ci is now K2. ci-purge writes no gap row and marks no head owed,
// exits 1 with the retry text of the design's 2.6.3, and never purges.
// Mutant: recordCIPurgeGap ignoring the check (the row is written and committed, and only the check
// after the commit refuses; fails).
func TestCIPurgeRefusesAPlanTheBrokerNoLongerMatchesThoughThePositionDoes(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	purgeLaneOpenHead(t, db.Pool)
	k1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f, a := k1.Add(time.Hour), k1.Add(time.Hour+time.Minute)
	purgeLanePosition(t, db.Pool, 1, k1)
	broker := &purgeLaneBroker{plan: purgeLanePlan(1, 11, 14, f, a, k1), refuse: errors.New("dispatch-ci was replaced: created at K2, the plan names K1")}
	run := purgeLaneRunCIPurge(t, db.Pool, broker)
	if run.code != 1 || run.errOut != purgeLanePlanChanged {
		t.Errorf("code %d, stderr %q; want 1 and %q", run.code, run.errOut, purgeLanePlanChanged)
	}
	if calls, want := broker.called(), "inspect 15, check"; calls != want {
		t.Errorf("broker calls %q, want %q: no purge", calls, want)
	}
	if gaps := purgeLaneGapCount(t, db.Pool); gaps != 0 {
		t.Errorf("%d gap rows after the refusal, want none", gaps)
	}
	if marks := purgeLaneMarks(t, db.Pool); marks != 0 {
		t.Errorf("PURGE-1 holds %d owed marks after the refusal, want none", marks)
	}
}

// TestCIPurgeTrustsTheBrokerOverAStalePosition pins E-a2 of the design's 4.4: the stored position is
// stale (epoch 1, consumer K1), the plan is {2, K2} and the broker's check matches it. ci-purge
// writes the epoch-2 row, marks the open head owed and purges; it leaves the position to the watch,
// which then sees the stream recreated (that watch is the delivery package's).
// Mutant: r7's rule, a stored position of another epoch refuses the plan (exit 1, no row; fails).
func TestCIPurgeTrustsTheBrokerOverAStalePosition(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	purgeLaneOpenHead(t, db.Pool)
	k1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	k2, f, a := k1.Add(time.Hour), k1.Add(2*time.Hour), k1.Add(2*time.Hour+time.Minute)
	names := []purgeLaneTime{{"F", f}, {"A", a}}
	purgeLanePosition(t, db.Pool, 1, k1)
	broker := &purgeLaneBroker{plan: purgeLanePlan(2, 11, 14, f, a, k2)}
	run := purgeLaneRunCIPurge(t, db.Pool, broker)
	if run.code != 0 || run.out != purgeLaneCommitted+purgeLanePurged {
		t.Errorf("code %d, stdout %q, stderr %q; want 0 and %q", run.code, run.out, run.errOut, purgeLaneCommitted+purgeLanePurged)
	}
	if calls := broker.called(); calls != purgeLaneRanThrough {
		t.Errorf("broker calls %q, want %q", calls, purgeLaneRanThrough)
	}
	if rows, want := purgeLaneRows(t, db.Pool, 2, names...), "11..14o(F..A)"; rows != want {
		t.Errorf("epoch 2 gap rows %q, want %q", rows, want)
	}
	if marks := purgeLaneMarks(t, db.Pool); marks == 0 {
		t.Errorf("PURGE-1 holds no owed mark after the purge's row, want it marked")
	}
	var epoch, consumer int64
	if err := db.Pool.QueryRow(ctx, `select stream_epoch, consumer_created from ci_event_positions where durable = $1 and worker = 0`,
		bus.DispatchCICopiesPosition).Scan(&epoch, &consumer); err != nil {
		t.Fatal(err)
	}
	if epoch != 1 || consumer != k1.UnixMicro() {
		t.Errorf("the position reads epoch %d, consumer %d after the purge; want 1 and %d unchanged", epoch, consumer, k1.UnixMicro())
	}
}

// TestCIPurgeWithNoPositionRefusesABrokerMismatch pins E-a3 of the design's 4.4: with no position
// row and a broker check that fails, ci-purge writes no row and exits 1. Control: the same plan with
// a matching broker writes the row and purges.
// Mutant: recordCIPurgeGap ignoring the check (the row is written; fails).
func TestCIPurgeWithNoPositionRefusesABrokerMismatch(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	purgeLaneOpenHead(t, db.Pool)
	k := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f, a := k.Add(time.Hour), k.Add(time.Hour+time.Minute)
	names := []purgeLaneTime{{"F", f}, {"A", a}}
	plan := purgeLanePlan(1, 11, 14, f, a, k)
	refused := &purgeLaneBroker{plan: plan, refuse: errors.New("the CI copy stream was replaced")}
	run := purgeLaneRunCIPurge(t, db.Pool, refused)
	if run.code != 1 || run.errOut != purgeLanePlanChanged {
		t.Errorf("code %d, stderr %q; want 1 and %q", run.code, run.errOut, purgeLanePlanChanged)
	}
	if calls, want := refused.called(), "inspect 15, check"; calls != want {
		t.Errorf("broker calls %q, want %q: no purge", calls, want)
	}
	if gaps := purgeLaneGapCount(t, db.Pool); gaps != 0 {
		t.Errorf("%d gap rows after the refusal, want none", gaps)
	}
	if marks := purgeLaneMarks(t, db.Pool); marks != 0 {
		t.Errorf("PURGE-1 holds %d owed marks after the refusal, want none", marks)
	}

	matched := &purgeLaneBroker{plan: plan}
	if run := purgeLaneRunCIPurge(t, db.Pool, matched); run.code != 0 || run.out != purgeLaneCommitted+purgeLanePurged {
		t.Errorf("control with a matching broker: code %d, stdout %q, stderr %q; want 0 and %q", run.code, run.out, run.errOut, purgeLaneCommitted+purgeLanePurged)
	}
	if calls := matched.called(); calls != purgeLaneRanThrough {
		t.Errorf("control broker calls %q, want %q", calls, purgeLaneRanThrough)
	}
	if rows, want := purgeLaneRows(t, db.Pool, 1, names...), "11..14o(F..A)"; rows != want {
		t.Errorf("control gap rows %q, want %q", rows, want)
	}
}

// TestCIPurgeWithNoGapStillChecksTheBrokerBeforeItPurges pins E-a4 of the design's 4.4: a plan with
// no gap records nothing (recordCIPurgeGap is not reached), and the final broker check still runs
// before PurgeCIThrough; a refusal of that check purges nothing.
// Mutant: the no-gap path skipping the final check (the refused case purges; fails).
func TestCIPurgeWithNoGapStillChecksTheBrokerBeforeItPurges(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	purgeLaneOpenHead(t, db.Pool)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	plan := bus.CIPurgePlan{Epoch: 1, Cutoff: 15, At: at, ConsumerCreated: at.Add(-time.Hour)}
	matched := &purgeLaneBroker{plan: plan}
	if run := purgeLaneRunCIPurge(t, db.Pool, matched); run.code != 0 || run.out != purgeLaneNoGap+purgeLanePurged {
		t.Errorf("code %d, stdout %q, stderr %q; want 0 and %q", run.code, run.out, run.errOut, purgeLaneNoGap+purgeLanePurged)
	}
	if calls, want := matched.called(), "inspect 15, check, purge 15"; calls != want {
		t.Errorf("broker calls %q, want %q: one check, before the purge", calls, want)
	}
	refused := &purgeLaneBroker{plan: plan, refuse: errors.New("the CI copy stream was replaced")}
	run := purgeLaneRunCIPurge(t, db.Pool, refused)
	if want := "ci-purge: gap rows retained; the CI copy stream was replaced\n"; run.code != 1 || run.out != purgeLaneNoGap || run.errOut != want {
		t.Errorf("refused check: code %d, stdout %q, stderr %q; want 1, %q and %q", run.code, run.out, run.errOut, purgeLaneNoGap, want)
	}
	if calls, want := refused.called(), "inspect 15, check"; calls != want {
		t.Errorf("refused check: broker calls %q, want %q: no purge", calls, want)
	}
	if gaps := purgeLaneGapCount(t, db.Pool); gaps != 0 {
		t.Errorf("%d gap rows after two purges with no gap, want none", gaps)
	}
	if marks := purgeLaneMarks(t, db.Pool); marks != 0 {
		t.Errorf("PURGE-1 holds %d owed marks after two purges with no gap, want none", marks)
	}
}

// TestAPurgeRowHoldsAtItsBoundBeforeTheWatchCountsIt pins ci-purge's part of E-b and E-c of the
// design's 4.4. E-b: no position row, then a purge of epoch 1, 11..14 at A1; E-c: the position on
// epoch 1, then the same purge, which leaves the position as it was. In both the row is measured,
// closed and not yet counted (the first watch counts it, on epoch 2 in E-b and through the stored
// epoch in E-c; that watch is the delivery package's), names 4 copies, has no work row, and with no
// tighter evidence holds the lane at A1.
// Mutant: the purge's row written unmeasured (no copies; fails).
func TestAPurgeRowHoldsAtItsBoundBeforeTheWatchCountsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		position bool
	}{
		{"E-b the purge before the first watch", false},
		{"E-c the purge after the position's bind", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := storetest.Open(t)
			k := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			f, a1 := k.Add(time.Hour), k.Add(time.Hour+time.Minute)
			names := []purgeLaneTime{{"F", f}, {"A1", a1}}
			if tc.position {
				purgeLanePosition(t, db.Pool, 1, k)
			}
			broker := &purgeLaneBroker{plan: purgeLanePlan(1, 11, 14, f, a1, k)}
			if run := purgeLaneRunCIPurge(t, db.Pool, broker); run.code != 0 {
				t.Fatalf("code %d, stdout %q, stderr %q; want 0", run.code, run.out, run.errOut)
			}
			if rows, want := purgeLaneRows(t, db.Pool, 1, names...), "11..14o(F..A1)"; rows != want {
				t.Errorf("epoch 1 gap rows %q, want %q", rows, want)
			}
			var counted, closed, work int
			if err := db.Pool.QueryRow(ctx, `select count(*) filter (where counted_at is not null), count(*) filter (where closed_at is not null),
				(select count(*) from ci_loss_recovery) from ci_event_gaps`).Scan(&counted, &closed, &work); err != nil {
				t.Fatal(err)
			}
			if counted != 0 || closed != 1 || work != 0 {
				t.Errorf("%d counted and %d closed gap rows, %d work rows; want 0, 1 and 0: the purge closes its row and leaves its count to the first watch", counted, closed, work)
			}
			purgeLaneWantCopies(t, db.Pool, 1, 4, "the purge's row names 11..14")
			purgeLaneWantHold(t, db.Pool, a1, "a known row with no work row and no tighter evidence holds at its own bound", names...)
			if tc.position {
				var epoch, consumer, applied int64
				if err := db.Pool.QueryRow(ctx, `select stream_epoch, consumer_created, last_applied_seq from ci_event_positions
					where durable = $1 and worker = 0`, bus.DispatchCICopiesPosition).Scan(&epoch, &consumer, &applied); err != nil {
					t.Fatal(err)
				}
				if epoch != 1 || consumer != k.UnixMicro() || applied != 10 {
					t.Errorf("the position reads epoch %d, consumer %d, applied %d after the purge; want 1, %d and 10 unchanged", epoch, consumer, applied, k.UnixMicro())
				}
			}
		})
	}
}

// purgeLaneWriter reads the copy lane's writer record (ci_lane_writers) as text, and its taken_at.
func purgeLaneWriter(t *testing.T, pool *store.Pool) (string, time.Time) {
	t.Helper()
	var generation int64
	var writer string
	var holder *uuid.UUID
	var holdName *string
	var taken time.Time
	if err := pool.QueryRow(t.Context(), `select generation, writer, holder, hold_name, taken_at from ci_lane_writers where lane = $1`,
		bus.DispatchCICopiesPosition).Scan(&generation, &writer, &holder, &holdName, &taken); err != nil {
		t.Fatal(err)
	}
	h, n := "none", "none"
	if holder != nil {
		h = holder.String()
	}
	if holdName != nil {
		n = *holdName
	}
	return fmt.Sprintf("generation %d, writer %s, holder %s, hold %s", generation, writer, h, n), taken
}

// TestCIPurgeRefusesTheLaneWhileANewerWritersHoldIsLive pins ci-purge's writer fence (POLL ruling
// F, cievents.TakeCILane). While an intake of a newer generation holds the copy lane on a live duty
// hold, ci-purge exits 1 with stderr naming the refusal, before it inspects anything: it writes no
// row, marks no head owed, purges nothing, and leaves the record as it was. Once that hold lapses it
// proceeds and records the lane as purge, at this release's generation, with no hold. A live intake
// record of that generation is kept as it is (a lock-only writer does not overwrite it), and the
// purge still runs.
// Mutants: TakeCILane ignoring a newer generation (the first run purges; fails); takeCIPurgeLane
// ignoring the refusal, so the fence comes only after the inspection (the broker is inspected;
// fails); a lock-only writer overwriting a live record of its generation (the intake record is
// replaced; fails).
func TestCIPurgeRefusesTheLaneWhileANewerWritersHoldIsLive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storetest.Open(t)
	purgeLaneOpenHead(t, db.Pool)
	holder := uuid.New()
	const holdName = "ci-purge-lane-test-intake"
	taken := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f, a := taken.Add(time.Hour), taken.Add(time.Hour+time.Minute)
	names := []purgeLaneTime{{"F", f}, {"A", a}}
	if _, err := db.Pool.Exec(ctx, `insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + interval '1 hour')`, holdName, holder); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into ci_lane_writers (lane, generation, writer, holder, hold_name, taken_at)
		values ($1, $5, 'intake', $2, $3, $4)`, bus.DispatchCICopiesPosition, holder, holdName, taken, cievents.CILaneGeneration+1); err != nil {
		t.Fatal(err)
	}
	newer := fmt.Sprintf("generation %d, writer intake, holder %s, hold %s", cievents.CILaneGeneration+1, holder, holdName)

	fenced := &purgeLaneBroker{plan: purgeLanePlan(1, 11, 14, f, a, taken)}
	run := purgeLaneRunCIPurge(t, db.Pool, fenced)
	if run.code != 1 || !strings.Contains(run.errOut, "ci-purge: "+cievents.ErrCILaneHeldByNewerWriter.Error()) ||
		!strings.Contains(run.errOut, "; run ci-purge from that release") {
		t.Errorf("code %d, stdout %q, stderr %q; want 1 and the refusal naming the newer release", run.code, run.out, run.errOut)
	}
	if calls := fenced.called(); calls != "" {
		t.Errorf("broker calls %q under the newer writer's hold, want none: ci-purge inspects nothing", calls)
	}
	if gaps := purgeLaneGapCount(t, db.Pool); gaps != 0 {
		t.Errorf("%d gap rows under the newer writer's hold, want none", gaps)
	}
	if marks := purgeLaneMarks(t, db.Pool); marks != 0 {
		t.Errorf("PURGE-1 holds %d owed marks under the newer writer's hold, want none", marks)
	}
	if record, at := purgeLaneWriter(t, db.Pool); record != newer || !at.Equal(taken) {
		t.Errorf("the lane's record reads %q taken %s, want %q taken %s unchanged", record, at, newer, taken)
	}

	if _, err := db.Pool.Exec(ctx, `update duty_holds set expires_at = now() - interval '1 minute' where name = $1`, holdName); err != nil {
		t.Fatal(err)
	}
	released := &purgeLaneBroker{plan: purgeLanePlan(1, 11, 14, f, a, taken)}
	if run := purgeLaneRunCIPurge(t, db.Pool, released); run.code != 0 || run.out != purgeLaneCommitted+purgeLanePurged {
		t.Errorf("after the hold lapsed: code %d, stdout %q, stderr %q; want 0 and %q", run.code, run.out, run.errOut, purgeLaneCommitted+purgeLanePurged)
	}
	if calls := released.called(); calls != purgeLaneRanThrough {
		t.Errorf("after the hold lapsed: broker calls %q, want %q", calls, purgeLaneRanThrough)
	}
	if rows, want := purgeLaneRows(t, db.Pool, 1, names...), "11..14o(F..A)"; rows != want {
		t.Errorf("after the hold lapsed: gap rows %q, want %q", rows, want)
	}
	if record, _ := purgeLaneWriter(t, db.Pool); record != fmt.Sprintf("generation %d, writer purge, holder none, hold none", cievents.CILaneGeneration) {
		t.Errorf("after the hold lapsed the lane's record reads %q, want ci-purge's, generation %d with no hold", record, cievents.CILaneGeneration)
	}

	if _, err := db.Pool.Exec(ctx, `update duty_holds set expires_at = now() + interval '1 hour' where name = $1`, holdName); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update ci_lane_writers set generation = $5, writer = 'intake', holder = $2, hold_name = $3, taken_at = $4
		where lane = $1`, bus.DispatchCICopiesPosition, holder, holdName, taken, cievents.CILaneGeneration); err != nil {
		t.Fatal(err)
	}
	live := fmt.Sprintf("generation %d, writer intake, holder %s, hold %s", cievents.CILaneGeneration, holder, holdName)
	f2, a2 := a.Add(time.Minute), a.Add(2*time.Minute)
	kept := &purgeLaneBroker{plan: purgeLanePlan(1, 15, 16, f2, a2, taken)}
	if run := purgeLaneRunCIPurge(t, db.Pool, kept); run.code != 0 {
		t.Errorf("beside a live intake of its generation: code %d, stdout %q, stderr %q; want 0", run.code, run.out, run.errOut)
	}
	if record, at := purgeLaneWriter(t, db.Pool); record != live || !at.Equal(taken) {
		t.Errorf("beside a live intake of its generation the lane's record reads %q taken %s, want %q taken %s kept", record, at, live, taken)
	}
	if rows, want := purgeLaneRows(t, db.Pool, 1, append(names, purgeLaneTime{"F2", f2}, purgeLaneTime{"A2", a2})...), "11..14o(F..A) 15..16o(F2..A2)"; rows != want {
		t.Errorf("beside a live intake of its generation: gap rows %q, want %q", rows, want)
	}
}
