package hnswfreeze

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/internal/pgmigrate"
)

const (
	Interval                = time.Hour
	Margin            int64 = 50_000_000
	Lease                   = "hnsw-freeze"
	ApplicationName         = "dispatch-hnsw-freeze"
	connectionTimeout       = 5 * time.Second
	// LockTimeout is the lock_timeout of the freeze's VACUUM: how long it waits behind another
	// session's lock on a heap, such as a wraparound autovacuum's, before it logs lock_not_taken
	// and leaves the heap to a later pass.
	LockTimeout = 30 * time.Second
)

type Worker struct {
	Pool      *store.Pool
	Threshold int64
	Every     time.Duration
	// LockWait, when positive, is the VACUUM's lock_timeout in place of LockTimeout, in whole
	// milliseconds. Production leaves it zero; only a test process sets it, shorter than
	// LockTimeout (DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT).
	LockWait    time.Duration
	Logger      *slog.Logger
	inventoried bool
	// ahead is how far a test of this package puts the meaning graph vacuums' clock forward.
	ahead time.Duration
}

// lockTimeout is the VACUUM's lock_timeout: LockWait when a test set it, else LockTimeout.
func (w *Worker) lockTimeout() time.Duration {
	return cmp.Or(w.LockWait, LockTimeout)
}

func (w *Worker) log() *slog.Logger {
	if w.Logger != nil {
		return w.Logger
	}
	return slog.Default()
}

func (w *Worker) Run(ctx context.Context, leases duty.Leases) {
	every := w.Every
	if every == 0 {
		every = Interval
	}
	duty.RunLeasedTo(ctx, w.log(), leases, Lease, every, duty.TickAtStart, w.Pass)
}

type table struct {
	Table  string `json:"table"`
	Age    int64  `json:"age"`
	OID    uint32 `json:"-"`
	Schema string `json:"-"`
	Name   string `json:"-"`
	// meaning is whether the heap is a partition of meaning_vectors, which cleanMeaningGraphs freezes.
	meaning bool
}

const Population = `c.relkind in ('r', 'm') and c.relpersistence <> 't' and exists (
		select 1 from pg_catalog.pg_index i
		join pg_catalog.pg_class idx on idx.oid = i.indexrelid
		join pg_catalog.pg_am am on am.oid = idx.relam
		where i.indrelid = c.oid and am.amname = 'hnsw'
	)`

const catalog = `select c.oid, n.nspname, c.relname,
	pg_catalog.format('%I.%I', n.nspname, c.relname), pg_catalog.age(c.relfrozenxid)::bigint,
	exists (select 1 from pg_catalog.pg_inherits h
		where h.inhrelid = c.oid and h.inhparent = pg_catalog.to_regclass('public.meaning_vectors'))
	from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where ` + Population + ` order by n.nspname, c.relname`

func (w *Worker) Pass(ctx context.Context) {
	var report string
	var target string
	var locked bool
	config := w.Pool.ConfigNamed("HNSW freeze").ConnConfig
	config.RuntimeParams["application_name"] = w.Pool.SessionName(ApplicationName)
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if target != "" && strings.HasPrefix(notice.Message, "finished vacuuming \""+target+"\": index scans: ") {
			report = notice.Message
		}
		locked = locked || notice.Code == pgerrcode.LockNotAvailable
	}
	dial, cancel := context.WithTimeout(ctx, connectionTimeout)
	conn, err := pgx.ConnectConfig(dial, config)
	cancel()
	if err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	ordinary := false
	work := advisorystore.LockHNSWFreezeWork(advisorystore.Tried)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), connectionTimeout)
		defer cancel()
		if ordinary && ctx.Err() == nil {
			if unlocked, err := work.Unlock().Try(cleanup, conn); err != nil {
				w.log().Error("dispatch: HNSW freeze work unlock", "error", err)
			} else if !unlocked {
				w.log().Error("dispatch: HNSW freeze work unlock", "error", errors.New("the unlock reports this session did not hold the work lock"))
			}
		}
		if err := conn.Close(cleanup); err != nil {
			w.log().Error("dispatch: HNSW freeze connection close", "error", err)
		}
		advisorystore.ReportClosed(conn)
	}()
	held, err := work.Try(ctx, conn)
	if err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	if !held {
		w.log().Info("dispatch: HNSW freeze work lock held; skipping pass")
		return
	}
	var database string
	var threshold int64
	if err := conn.QueryRow(ctx, `select current_database(), current_setting('autovacuum_freeze_max_age')::bigint - $1`, Margin).Scan(&database, &threshold); err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	if w.Threshold > 0 {
		threshold = w.Threshold
	}
	rows, err := conn.Query(ctx, catalog)
	if err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	tables := make([]table, 0)
	for rows.Next() {
		var t table
		if err = rows.Scan(&t.OID, &t.Schema, &t.Name, &t.Table, &t.Age, &t.meaning); err != nil {
			break
		}
		tables = append(tables, t)
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		w.log().Error("dispatch: HNSW freeze pass", "error", err)
		return
	}
	ordinary = true
	var due []uint32
	for _, t := range tables {
		if t.Age <= threshold {
			continue
		}
		if t.meaning {
			due = append(due, t.OID)
			continue
		}
		target, report = database+"."+t.Schema+"."+t.Name, ""
		started := time.Now()
		result, err := vacuum(ctx, conn, t, w.lockTimeout())
		fields := []any{"table", t.Table, "age_before", t.Age, "duration", time.Since(started),
			"lock_timeout", result.lockTimeout, "verbose", report}
		if err != nil {
			ordinary = false
			w.log().Warn("dispatch: HNSW freeze", append(fields, "outcome", unfinished(err), "error", err)...)
			continue
		}
		heap, err := parseReport(report)
		if err != nil {
			ordinary = false
			w.log().Error("dispatch: HNSW freeze", append(fields, "outcome", "error", "error", err)...)
			continue
		}
		fields = append(fields, "outcome", "done", "age_after", result.age,
			"relfrozenxid", result.xid, "cutoff", heap.cutoff, "cutoff_age", heap.cutoffAge,
			"index_scans", heap.scans)
		if heap.reported != "" {
			fields = append(fields, "reported_new_relfrozenxid", heap.reported)
		}
		w.log().Info("dispatch: HNSW freeze", fields...)
	}
	if !w.inventoried {
		encoded, err := json.Marshal(tables)
		if err != nil {
			panic(err)
		}
		w.log().Info("dispatch: HNSW freeze inventory", "threshold", threshold, "tables", string(encoded))
		w.inventoried = true
	}
	if ctx.Err() != nil || conn.IsClosed() {
		return
	}
	cleaned := w.cleanMeaningGraphs(ctx, conn, due, func(command string, t table) (string, bool, error) {
		target, report, locked = database+"."+t.Schema+"."+t.Name, "", false
		_, err := runVacuum(ctx, conn, command, t, w.lockTimeout())
		return report, locked, err
	})
	ordinary = ordinary && cleaned
}

type frozen struct {
	xid string
	age int64
	// lockTimeout is the lock_timeout the freeze's own session reported when it set it, just before
	// the VACUUM: set_config's own result, in the server's own rendering ("30s" for a deployment). It
	// is logged, so a test of a running Dispatch reads the wait that deployment's wiring gave this
	// pass without waiting it out. A failure before or at the set_config leaves it empty.
	lockTimeout string
}

func vacuum(ctx context.Context, conn *pgx.Conn, t table, wait time.Duration) (result frozen, err error) {
	return runVacuum(ctx, conn, `VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE) `, t, wait)
}

// runVacuum sends command for t's heap. For that statement the session has the name of a background
// index build and, for the whole pass, the key of the work guard, so a migration run that waits for a
// lock of the VACUUM cancels it (store.IndexBuildApplication).
func runVacuum(ctx context.Context, conn *pgx.Conn, command string, t table, wait time.Duration) (result frozen, err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	var application, lock, statement string
	var transaction *string
	if err = conn.QueryRow(ctx, `select current_setting('application_name'), current_setting('lock_timeout'), current_setting('statement_timeout'),
		current_setting('transaction_timeout', true)`).Scan(&application, &lock, &statement, &transaction); err != nil {
		return
	}
	// set_config returns the value it set, so this one statement both changes the session's settings
	// and reports its lock_timeout: no statement runs between that change and the VACUUM.
	if err = conn.QueryRow(ctx, "select set_config('lock_timeout', $1, false), set_config('application_name', $2, false), "+pgmigrate.ClearTimeoutsSQL,
		lockTimeoutSetting(wait), store.IndexBuildApplication).Scan(&result.lockTimeout, nil, nil, nil); err != nil {
		return
	}
	_, err = conn.Exec(ctx, command+pgx.Identifier{t.Schema, t.Name}.Sanitize())
	if ctx.Err() != nil || conn.IsClosed() {
		if err == nil {
			if err = ctx.Err(); err == nil {
				err = net.ErrClosed
			}
		}
		return
	}
	restore, cancel := context.WithTimeout(ctx, connectionTimeout)
	_, restored := conn.Exec(restore, `select set_config('lock_timeout', $1, false), set_config('statement_timeout', $2, false),
		case when $3::text is null then null else set_config('transaction_timeout', $3, false) end,
		set_config('application_name', $4, false)`, lock, statement, transaction, application)
	cancel()
	if restored != nil {
		err = errors.Join(err, fmt.Errorf("restore the settings before the VACUUM: %w", restored))
		cleanup, cancel := context.WithTimeout(context.Background(), connectionTimeout)
		err = errors.Join(err, conn.Close(cleanup))
		cancel()
		return
	}
	if err != nil {
		return
	}
	err = conn.QueryRow(ctx, `select relfrozenxid::text, age(relfrozenxid)::bigint from pg_catalog.pg_class where oid = $1`, t.OID).Scan(&result.xid, &result.age)
	return
}

// unfinished is the outcome of a VACUUM that ended with err. No timeout bounds the VACUUM itself, so
// another session cancelled one that gave way: a migration run, or an operator. The next pass takes the
// heap again, unless the cancel came just after the VACUUM had ended, on the statement behind it.
func unfinished(err error) string {
	switch state := store.ReadSQLState(err); {
	case state.Is(pgerrcode.LockNotAvailable):
		return "lock_not_taken"
	case state.Is(pgerrcode.QueryCanceled):
		return "gave_way"
	default:
		return "error"
	}
}

// lockTimeoutSetting is wait as a lock_timeout value, in whole milliseconds.
func lockTimeoutSetting(wait time.Duration) string {
	return strconv.FormatInt(wait.Milliseconds(), 10) + "ms"
}

var (
	cutoffPattern   = regexp.MustCompile(`(?m)^removable cutoff: ([0-9]+), which was ([0-9]+) XIDs old`)
	reportedPattern = regexp.MustCompile(`(?m)^new relfrozenxid: ([0-9]+),`)
	scansPattern    = regexp.MustCompile(`^finished vacuuming .*: index scans: ([0-9]+)`)
)

type heapReport struct {
	cutoff, reported string
	cutoffAge, scans int64
}

func parseReport(raw string) (heapReport, error) {
	var report heapReport
	cutoff, scans := cutoffPattern.FindStringSubmatch(raw), scansPattern.FindStringSubmatch(raw)
	if cutoff == nil || scans == nil {
		return report, fmt.Errorf("the heap VACUUM VERBOSE summary has no removable cutoff or index scans")
	}
	report.cutoff = cutoff[1]
	report.cutoffAge, _ = strconv.ParseInt(cutoff[2], 10, 64)
	report.scans, _ = strconv.ParseInt(scans[1], 10, 64)
	if value := reportedPattern.FindStringSubmatch(raw); value != nil {
		report.reported = value[1]
	}
	return report, nil
}
