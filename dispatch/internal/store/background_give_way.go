package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
)

// SearchBM25BuildApplication is the application_name the search build sets only for each bm25
// statement. No migration run cancels it; a run that meets one names it in its failure.
const SearchBM25BuildApplication = "dispatch-search-bm25-build"

// ErrIndexBuildGaveWay marks a background search, meaning-vector or retirement statement that a
// migration run cancelled, a plain statement of the meaning vector task's coordinator included. The
// next pass starts the work again.
var ErrIndexBuildGaveWay = errors.New("a migration run cancelled the background index work")

type gaveWayError struct{ err error }

func (e gaveWayError) Error() string { return ErrIndexBuildGaveWay.Error() + ": " + e.err.Error() }

func (e gaveWayError) Unwrap() []error { return []error{ErrIndexBuildGaveWay, e.err} }

func backgroundGiveWay(err error) error {
	if errors.Is(err, ErrIndexBuildGaveWay) || !pgmigrate.StatementCanceledBeforeBound(err) {
		return err
	}
	return gaveWayError{err}
}

func coordinatorStatement(ctx context.Context, conn *pgx.Conn, bound time.Duration, run func() error) error {
	started := time.Now()
	err := run()
	elapsed := time.Since(started)
	if ctx.Err() != nil || !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		return err
	}
	if bound == 0 {
		var milliseconds int64
		if readErr := conn.QueryRow(ctx, `select setting::bigint from pg_catalog.pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); readErr != nil {
			return err
		}
		bound = time.Duration(milliseconds) * time.Millisecond
	}
	if bound != 0 && elapsed >= bound {
		return err
	}
	return gaveWayError{err}
}

const indexAnalyzeBound = pgmigrate.MigrationStatementTimeout

func analyzeForIndexes(ctx context.Context, conn *pgx.Conn, table string) error {
	err := coordinatorStatement(ctx, conn, StatementTimeout(indexAnalyzeBound), func() error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local transaction_timeout = 0; `+StatementTimeoutSetting(indexAnalyzeBound)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `analyze `+pgx.Identifier{"public", table}.Sanitize())
			return err
		})
	})
	if err != nil {
		return fmt.Errorf("analyze %s: %w", table, err)
	}
	return nil
}

func endsIndexPass(err error) bool {
	return errors.Is(err, ErrIndexBuildDeferred) || errors.Is(err, ErrIndexBuildGaveWay)
}

var deferBM25ToMigrationSQL = `select exists (select from pg_locks l
	where l.database = (select oid from pg_database where datname = current_database()) and ` + pgmigrate.AdvisoryKeyHeld("l", "$1") + `)
	or exists (select from pg_locks w
		where w.database = (select oid from pg_database where datname = current_database())
		and w.locktype = 'relation' and not w.granted and w.relation = to_regclass('public.search_items'))`

func deferBM25ToMigration(ctx context.Context, conn *pgx.Conn) error {
	var waiting bool
	if err := conn.QueryRow(ctx, deferBM25ToMigrationSQL, pgx.QueryExecModeExec, MigrationRunLockKey).Scan(&waiting); err != nil {
		return fmt.Errorf("read whether a migration run waits for search_items: %w", err)
	}
	if waiting {
		return deferredIndexBuild{reasons: []error{errors.New("a migration run holds its key or waits for search_items, so no bm25 build starts")}}
	}
	return nil
}

// BM25BuildHoldsTableError is a migration's failed lock where a running bm25 build holds its table.
type BM25BuildHoldsTableError struct {
	Version      int
	Table, Index string
	PID          uint32
	Owed         []string
	Err          error
}

func (e *BM25BuildHoldsTableError) Error() string {
	message := fmt.Sprintf("migration %d could not lock %s: the bm25 index %s is being built (process %d), and nothing can end that build before its scan of the table is over. The running version goes on serving. Start the release again: while it tries, about 3 minutes, no other bm25 build starts, so it takes the table if this build ends in that time, and else fails again with this message.", e.Version, e.Table, e.Index, e.PID)
	if len(e.Owed) != 0 {
		message += " To start it only once, wait until these have ended too: " + strings.Join(e.Owed, ", ") + "."
	}
	return message
}

func (e *BM25BuildHoldsTableError) Unwrap() error { return e.Err }

func (s *Store) bm25BuildHoldingTable(ctx context.Context, migration pgmigrate.Migration, err error) error {
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &timedOut) || timedOut.Wait == nil || timedOut.Wait.LockType != "relation" {
		return err
	}
	pids := make([]int64, 0, len(timedOut.Wait.Holders))
	for _, holder := range timedOut.Wait.Holders {
		pids = append(pids, int64(holder.PID))
	}
	var pid uint32
	var table, index, name string
	readErr := s.Pool.QueryRow(ctx, `select p.pid, p.relid::regclass::text, p.index_relid::regclass::text, c.relname
		from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid join pg_am m on m.oid = c.relam
		where p.datid = (select oid from pg_database where datname = current_database())
		and p.pid = any($1::int[]) and p.relid = to_regclass($2) and m.amname = 'bm25'
		order by p.pid limit 1`, pids, timedOut.Wait.Object).Scan(&pid, &table, &index, &name)
	if readErr != nil {
		return err
	}
	ranking, readErr := s.SearchRanking(ctx, s.Pool)
	if readErr != nil {
		return err
	}
	var owed []string
	for _, search := range ranking.needs(searchIndexes) {
		if !search.bm25() || name == search.Name || name == searchIndexNext(search.Name) {
			continue
		}
		catalog, readErr := searchIndexCatalogOn(ctx, s.Pool, search)
		if readErr != nil {
			return err
		}
		if catalog.current != searchIndexValid || !catalog.currentDefined && !catalog.nextBuilt() {
			owed = append(owed, search.Name)
		}
	}
	slices.Sort(owed)
	return &BM25BuildHoldsTableError{Version: migration.Version, Table: table, Index: index, PID: pid, Owed: owed, Err: err}
}
