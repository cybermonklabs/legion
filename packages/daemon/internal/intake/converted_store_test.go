package intake

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/logtest"
)

// failingReads is a Pool whose first reads fail with err, then read the pool it wraps: a store
// whose cutover marker the boot cannot read yet. The fixed names read the marker in a read-only
// transaction (refuseConvertedStore, store.ReadOnly), so the reads that fail are those of each
// transaction it begins.
type failingReads struct {
	Pool
	err   error
	fails int64
	reads atomic.Int64
}

func (f *failingReads) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := f.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return failingTx{Tx: tx, reads: f}, nil
}

// failingTx is a transaction of failingReads, whose QueryRow counts each read against the pool's.
type failingTx struct {
	pgx.Tx
	reads *failingReads
}

func (t failingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if t.reads.reads.Add(1) <= t.reads.fails {
		return failedRow{t.reads.err}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

// On fixed names the boot reads the cutover marker before it opens anything, and only a marker it
// read as "done" refuses it. What says there is no marker opens the fixed names as main does: no
// table. What says nothing either way — no connection, a timeout, and a read the database refuses
// (insufficient_privilege, 42501), since a login that may not read the table says nothing of what
// the table holds — is read again until it answers, and the boot never runs the fixed names on a
// marker it did not read: it ends on the read's error once its deadline passes.
//
//nolint:paralleltest // its third-try rows need the marker's third read, 750 ms in, answered inside the row's 2 s context, a wall-clock bound the load of tests beside it can cross.
func TestFixedNamesNeverStartOnACutoverMarkerTheyDidNotRead(t *testing.T) {
	unreachable := errors.New("failed to connect to `host=127.0.0.1 user=legion database=legion`: dial error (dial tcp 127.0.0.1:5432: connect: connection refused)")
	refused := &pgconn.PgError{Code: "42501", Message: "permission denied for table intake_consumers"}
	for _, tc := range []struct {
		name   string
		err    error
		fails  int64
		marker string
		want   string
	}{
		{name: "no table", err: &pgconn.PgError{Code: "42P01", Message: `relation "intake_consumers" does not exist`}, fails: 1 << 30},
		{name: "a refused read", err: refused, fails: 1 << 30, want: "read the cutover marker"},
		{name: "a read that answers on its third try, a marker done", err: unreachable, fails: 2, marker: consumernames.CutoverDone, want: "consumer_names"},
		{name: "a read that answers on its third try, no marker", err: unreachable, fails: 2},
		{name: "a read that never answers", err: context.DeadlineExceeded, fails: 1 << 30, want: "read the cutover marker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.marker != "" {
				cutover(t, pool, tc.marker)
			}
			reads := &failingReads{Pool: pool, err: tc.err, fails: tc.fails}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := refuseConvertedStore(ctx, reads, consumerSpec(&logtest.Buffer{}).Project)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refuseConvertedStore = %v, want the fixed names opened", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("refuseConvertedStore = %v, want a refusal naming %q", err, tc.want)
			}
			if tc.fails == 2 && reads.reads.Load() != 3 {
				t.Fatalf("the boot read the marker %d times, want the two failed reads and the one that answered", reads.reads.Load())
			}
			if tc.want == "read the cutover marker" && !errors.Is(err, tc.err) {
				t.Fatalf("refuseConvertedStore = %v, want the last read's error in it", err)
			}
			if tc.err == refused && reads.reads.Load() < 2 {
				t.Fatalf("the boot read the marker %d times over a refused read, want it read again until its deadline", reads.reads.Load())
			}
		})
	}
}

// A sentinel row that is present but is not the daemon's own sentinel (ErrMalformedSentinel: here
// one naming another family, written raw, since the store's own write refuses it) is a failed read,
// never "no marker": the fixed boot reads it again until its deadline and ends on it, and never
// opens the fixed names over a marker it cannot read. The control is the row absent
// (ErrNoSentinel), on which the fixed names open.
//
//nolint:paralleltest // its control needs the marker's one read answered inside the row's 1 s context, a wall-clock bound the load of tests beside it can cross.
func TestFixedNamesNeverOpenOverAMalformedSentinel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		malformed bool
	}{
		{name: "a sentinel naming another family", malformed: true},
		{name: "control: no sentinel row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			if tc.malformed {
				plantSentinel(t, pool, consumernames.StoreState{Family: familyOf(t, "OTHER"), Cutover: consumernames.CutoverRolledBack})
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := refuseConvertedStore(ctx, pool, consumerSpec(&logtest.Buffer{}).Project)
			if !tc.malformed {
				if err != nil {
					t.Fatalf("refuseConvertedStore with no sentinel = %v, want the fixed names opened", err)
				}
				return
			}
			if !errors.Is(err, consumernames.ErrMalformedSentinel) || !strings.Contains(err.Error(), "read the cutover marker") {
				t.Fatalf("refuseConvertedStore over a malformed sentinel = %v, want the failed read's error once its deadline passed", err)
			}
		})
	}
}
