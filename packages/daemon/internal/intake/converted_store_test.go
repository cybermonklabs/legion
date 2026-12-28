package intake

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type failingReads struct {
	Pool
	err    error
	fails  int64
	passAt int64
	pass   func(cause error)
	reads  atomic.Int64
}

func (f *failingReads) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := f.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return failingTx{Tx: tx, reads: f}, nil
}

type failingTx struct {
	pgx.Tx
	reads *failingReads
}

func (t failingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	read := t.reads.reads.Add(1)
	row := pgx.Row(failedRow{t.reads.err})
	if read > t.reads.fails {
		row = t.Tx.QueryRow(ctx, sql, args...)
	}
	if read == t.reads.passAt {
		return lastRow{Row: row, pass: t.reads.pass}
	}
	return row
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }

type lastRow struct {
	pgx.Row
	pass func(cause error)
}

func (r lastRow) Scan(dest ...any) error {
	defer r.pass(nil)
	return r.Row.Scan(dest...)
}

func TestFixedNamesNeverStartOnACutoverMarkerTheyDidNotRead(t *testing.T) {
	t.Parallel()
	unreachable := errors.New("failed to connect to `host=127.0.0.1 user=legion database=legion`: dial error (dial tcp 127.0.0.1:5432: connect: connection refused)")
	refused := &pgconn.PgError{Code: "42501", Message: "permission denied for table intake_consumers"}
	for _, tc := range []struct {
		name   string
		err    error
		fails  int64
		passAt int64
		marker string
		want   string
	}{
		{name: "no table", err: &pgconn.PgError{Code: "42P01", Message: `relation "intake_consumers" does not exist`}, fails: 1 << 30, passAt: 2},
		{name: "a refused read", err: refused, fails: 1 << 30, passAt: 2, want: "read the cutover marker"},
		{name: "a read that answers on its third try, a marker done", err: unreachable, fails: 2, passAt: 4, marker: consumernames.CutoverDone, want: "consumer_names"},
		{name: "a read that answers on its third try, no marker", err: unreachable, fails: 2, passAt: 4},
		{name: "a read that never answers", err: context.DeadlineExceeded, fails: 1 << 30, passAt: 2, want: "read the cutover marker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			if tc.marker != "" {
				cutover(t, pool, tc.marker)
			}
			ctx, pass, cancel := testwait.StandInDeadline(testwait.Context(t))
			defer cancel()
			reads := &failingReads{Pool: pool, err: tc.err, fails: tc.fails, passAt: tc.passAt, pass: pass}
			err := refuseConvertedStore(ctx, reads, consumerSpec(&lockedBuffer{}).Project)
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

func TestFixedNamesNeverOpenOverAMalformedSentinel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		malformed bool
	}{
		{name: "a sentinel naming another family", malformed: true},
		{name: "control: no sentinel row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			if tc.malformed {
				plantSentinel(t, pool, consumernames.StoreState{Family: familyOf(t, "OTHER"), Cutover: consumernames.CutoverRolledBack})
			}
			ctx, pass, cancel := testwait.StandInDeadline(testwait.Context(t))
			defer cancel()
			reads := &failingReads{Pool: pool, passAt: 2, pass: pass}
			err := refuseConvertedStore(ctx, reads, consumerSpec(&lockedBuffer{}).Project)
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
