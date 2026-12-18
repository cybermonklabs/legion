package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// The audit exporter's database side: which rows it may export next, the compare-and-set that
// records what an archive confirmed, and the lag sample. Each runs in a short transaction of its
// own on the pool the caller passes, the work pool (Store.WorkPool), and returns no live rows,
// transaction or connection: the exporter calls Cloud Storage only between them.
//
// A generation's export order is its legacy phase, the rows with a NULL xact_id in id order, then
// its xid phase, in (xact_id, id) order. A transaction id travels as a decimal string (xid8's
// text), never as a JSON number or the system's 32-bit xmin. Every read here walks one of the two
// INCLUDE (at) keysets of the expansion, audit_generation_legacy and audit_generation_xact, by
// generation.

// auditExportSubpage is the most identities one keyset query of a discovery reads. A discovery of
// a whole batch (auditexport.MaxIndexRows identities) reads several, inside its one snapshot, and
// no query reads any column but id, xact_id and at.
const auditExportSubpage = 1000

// auditLagStatementTimeout bounds each statement of the lag sample.
const auditLagStatementTimeout = "5s"

// auditLagLegacySQL and auditLagXactSQL are the lag sample's reads of one generation's oldest
// unexported at, from a position in its legacy phase and from one in its xid phase. Each min(at)
// aggregates a subquery that OFFSET 0 keeps apart, so PostgreSQL cannot take its min/max path for
// it: an at-ordered walk of audit_at_id that passes, with a heap fetch each, every exported row
// the filter rejects, which PostgreSQL 18 took for a plain min(at). The subquery is ordered by
// the key of its INCLUDE (at) index, audit_generation_legacy's or audit_generation_xact's, which
// that index answers with no Sort, so the range is read from the index alone even where it is
// most of the table and VACUUM has yet to mark its pages all-visible; unordered, such a range was
// read by a Seq Scan or a Bitmap Heap Scan. The order changes no answer: min(at) reads the whole
// range either way.
const (
	auditLagLegacySQL = `select least(
	(select min(at) from (select at from audit where source_generation = $1 and xact_id is null and id > $2 order by id offset 0) as legacy),
	(select min(at) from (select at from audit where source_generation = $1 and xact_id is not null order by xact_id, id offset 0) as xact))`
	auditLagXactSQL = `select min(at) from (select at from audit
	where source_generation = $1 and xact_id is not null and (xact_id, id) > ($2::text::xid8, $3) order by xact_id, id offset 0) as tail`
)

// boundIdleSource is the first statement of each read-only source transaction of the exporter,
// and of each projection fill (AuditProjection): a backend left idle inside it, its client gone,
// ends after idleInTransactionTimeout, whatever the pool's own default or the database URL says,
// rather than when TCP keepalive notices. A live transaction is never idle that long. It adds no
// statement timeout; the lag sample sets its own in the same statement (SampleAuditExportLag).
const boundIdleSource = `select set_config('idle_in_transaction_session_timeout', '` + idleInTransactionTimeout + `', true)`

var (
	// ErrAuditExportCursorAhead is an active generation whose committed cursor names a
	// transaction at or above the snapshot's xmax: a transaction this database has not begun.
	// Its history changed under it, as a restore without a rotation leaves it, and its rows
	// cannot be ordered after that cursor. The generation's export stops; nothing changed.
	ErrAuditExportCursorAhead = errors.New("store: the audit generation's export cursor is ahead of the database's transactions")
	// ErrAuditExportAnchorMissing is an active generation whose committed cursor, other than its
	// start, names no row of the generation in this database: the row it last confirmed is not
	// here, as a restore without a rotation can leave it. Which rows after it were exported cannot
	// be told, so the generation's export stops; nothing changed. A sealed generation's cursor may
	// name a row its history no longer holds, and is not held to this.
	ErrAuditExportAnchorMissing = errors.New("store: the audit generation's export cursor names no row of the generation")
	// ErrAuditExportBeyondHorizon is a range whose end names a transaction at or above an active
	// generation's snapshot xmin: a transaction that may still be running, whose rows are not
	// all visible yet. Nothing can say yet whether the range is covered; a later snapshot can.
	ErrAuditExportBeyondHorizon = errors.New("store: the audit range ends beyond the snapshot's horizon")
)

// AuditExportCandidate is one audit row the exporter may archive: its full export position and
// its at, the two halves of its projection's identity beside its generation.
type AuditExportCandidate struct {
	Cursor audit.Cursor
	At     time.Time
}

// AuditExportGeneration is one source generation's state and committed export cursor.
type AuditExportGeneration struct {
	Generation audit.SourceGeneration
	// Sealed is a generation a rotation sealed: no row is appended to it after the rotation's
	// commit, so all of its rows are final and none waits on a horizon.
	Sealed bool
	Cursor audit.Cursor
}

// AuditExportDiscovery is what one REPEATABLE READ snapshot read of a generation: its state, its
// committed cursor, the snapshot's bounds and the candidate identities after a position.
type AuditExportDiscovery struct {
	AuditExportGeneration
	// Xmin and Xmax are the snapshot's pg_snapshot_xmin and pg_snapshot_xmax. Every transaction
	// below Xmin had ended when the snapshot was taken.
	Xmin, Xmax uint64
	// Candidates are in export order, strictly after the position read from, at most the limit.
	// An active generation's are below Xmin; a sealed generation's take no horizon.
	Candidates []AuditExportCandidate
	// Reads is how many keyset queries of the audit table the snapshot ran for them.
	Reads int
}

// ListAuditExportGenerations reads every source generation the database holds: the sealed ones
// first, in the order they were sealed, then the active one.
func ListAuditExportGenerations(ctx context.Context, pool *pgxpool.Pool) ([]audit.SourceGeneration, error) {
	rows, err := pool.Query(ctx, `select id from audit_generations order by state = 'active', sealed_at nulls last, created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list the audit generations: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, fmt.Errorf("list the audit generations: %w", err)
	}
	out := make([]audit.SourceGeneration, len(ids))
	for i, id := range ids {
		out[i] = audit.SourceGeneration(id)
	}
	return out, nil
}

// DiscoverAuditExport reads, in one short REPEATABLE READ snapshot, generation's state, its full
// committed cursor and at most limit candidate identities after that cursor, appended to into[:0]:
// the legacy phase's remaining rows in id order, then the xid phase's in (xact_id, id) order.
// Keyset subpages of auditExportSubpage identities read them. An active generation's rows count
// only below the snapshot's xmin, since a transaction above it may still commit a row that sorts
// before one already committed; a sealed generation's rows count whatever their transaction ids,
// which may come from another history's counter. An active generation whose cursor is at or above
// the snapshot's xmax answers ErrAuditExportCursorAhead, and one whose cursor, other than its
// start, names no row of the generation in the snapshot answers ErrAuditExportAnchorMissing, each
// with the discovery read so far. The state read checks an active generation's anchor by one
// index probe of the same keysets, and a sealed generation's not at all. The transaction ends, and
// its connection returns to the pool, before it returns. On a context that carries an
// AuditSourceTimer the snapshot is one of the source transactions it times, from just before its
// BEGIN, the connection's wait in the pool apart, to the end of its COMMIT or ROLLBACK; its
// overrun line names the first and last candidates it returns, or none.
func DiscoverAuditExport(ctx context.Context, pool *pgxpool.Pool, generation audit.SourceGeneration, limit int, into []AuditExportCandidate) (AuditExportDiscovery, error) {
	return discoverAuditExport(ctx, pool, generation, nil, nil, limit, into)
}

// ReadAuditExportRange reads, in one short REPEATABLE READ snapshot, generation's state and
// committed cursor and its rows strictly after from and through through, at most limit of them,
// appended to into[:0]: the local rows an archive object that claims that range must hold. Only
// final rows can be compared with an archive, so a range of an active generation that ends at or
// above the snapshot's xmin answers ErrAuditExportBeyondHorizon. Its rows take no horizon
// otherwise: every row through the end is final then. Its snapshot is timed as a discovery's is.
func ReadAuditExportRange(ctx context.Context, pool *pgxpool.Pool, generation audit.SourceGeneration, from, through audit.Cursor, limit int, into []AuditExportCandidate) (AuditExportDiscovery, error) {
	return discoverAuditExport(ctx, pool, generation, &from, &through, limit, into)
}

func discoverAuditExport(ctx context.Context, pool *pgxpool.Pool, generation audit.SourceGeneration, from, through *audit.Cursor, limit int, into []AuditExportCandidate) (AuditExportDiscovery, error) {
	found := AuditExportDiscovery{Candidates: into[:0]}
	if limit < 1 {
		return found, fmt.Errorf("store: an audit export discovery of %d rows", limit)
	}
	for _, c := range []*audit.Cursor{from, through} {
		if c == nil {
			continue
		}
		if err := c.Validate(); err != nil || c.Generation != generation {
			return found, fmt.Errorf("store: an audit export position outside generation %s", generation)
		}
	}
	if from != nil && through != nil && through.Compare(*from) <= 0 {
		return found, fmt.Errorf("store: an audit export range from %s through %s is empty", from.Position(), through.Position())
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return found, fmt.Errorf("begin the audit export discovery: %w", err)
	}
	defer conn.Release()
	timer := auditSourceTimerOf(ctx)
	begun := timer.begin()
	// Runs after the rollback below, once the transaction has ended, whatever it returns.
	defer func() {
		if timer == nil {
			return
		}
		if n := len(found.Candidates); n > 0 {
			timer.end(ctx, sourceDiscovery, generation, begun,
				slog.Int64("first_audit_id", found.Candidates[0].Cursor.AuditID), slog.Int64("last_audit_id", found.Candidates[n-1].Cursor.AuditID))
		} else {
			timer.end(ctx, sourceDiscovery, generation, begun)
		}
	}()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return found, fmt.Errorf("begin the audit export discovery: %w", err)
	}
	// A read-only transaction: its rollback is its end, and then its connection goes back.
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, boundIdleSource); err != nil {
		return found, fmt.Errorf("bound the audit export discovery: %w", err)
	}
	var state, phase string
	var xact *string
	var lastID int64
	var xminText, xmaxText string
	var anchored bool
	// anchored: the generation is sealed, whose cursor is held to no anchor and so is not probed,
	// or the cursor is its generation's start, or names a row the snapshot sees, a legacy row by
	// id, an xid row by xact_id and id.
	if err := tx.QueryRow(ctx, `select g.state, c.phase, c.xact_id::text, c.last_id,
			pg_snapshot_xmin(pg_current_snapshot())::text, pg_snapshot_xmax(pg_current_snapshot())::text,
			case
				when g.state = 'sealed' then true
				when c.phase = 'legacy' and c.last_id = 0 then true
				when c.phase = 'legacy' then exists (select 1 from audit a
					where a.source_generation = g.id and a.xact_id is null and a.id = c.last_id)
				else exists (select 1 from audit a
					where a.source_generation = g.id and a.xact_id = c.xact_id and a.id = c.last_id)
			end
		from audit_generations g join audit_export_cursor c on c.source_generation = g.id
		where g.id = $1`, uuid.UUID(generation)).Scan(&state, &phase, &xact, &lastID, &xminText, &xmaxText, &anchored); err != nil {
		return found, fmt.Errorf("read audit generation %s's export state: %w", generation, err)
	}
	found.Generation, found.Sealed = generation, state == "sealed"
	if found.Cursor, err = exportCursor(generation, phase, xact, lastID); err != nil {
		return found, err
	}
	if found.Xmin, err = strconv.ParseUint(xminText, 10, 64); err != nil {
		return found, fmt.Errorf("read the snapshot's xmin %q: %w", xminText, err)
	}
	if found.Xmax, err = strconv.ParseUint(xmaxText, 10, 64); err != nil {
		return found, fmt.Errorf("read the snapshot's xmax %q: %w", xmaxText, err)
	}
	if !found.Sealed && found.Cursor.Phase == audit.CursorXact && found.Cursor.XactID >= found.Xmax {
		return found, fmt.Errorf("%w: generation %s's cursor %s, snapshot xmax %d", ErrAuditExportCursorAhead, generation, found.Cursor.Position(), found.Xmax)
	}
	if !found.Sealed && !anchored {
		return found, fmt.Errorf("%w: generation %s's cursor %s", ErrAuditExportAnchorMissing, generation, found.Cursor.Position())
	}
	after := found.Cursor
	if from != nil {
		after = *from
	}
	// horizon is the transaction id an active generation's rows stay below; zero is none.
	var horizon uint64
	if !found.Sealed {
		horizon = found.Xmin
		if through != nil && through.Phase == audit.CursorXact && through.XactID >= found.Xmin {
			return found, fmt.Errorf("%w: generation %s's range through %s, snapshot xmin %d", ErrAuditExportBeyondHorizon, generation, through.Position(), found.Xmin)
		}
	}
	for len(found.Candidates) < limit {
		want := min(auditExportSubpage, limit-len(found.Candidates))
		read, err := readCandidates(ctx, tx, generation, after, through, horizon, want, &found.Candidates)
		found.Reads++
		if err != nil {
			return found, err
		}
		if read == want {
			after = found.Candidates[len(found.Candidates)-1].Cursor
			continue
		}
		// The phase is exhausted: the legacy phase goes on into the xid phase, from its start.
		if after.Phase == audit.CursorXact || through != nil && through.Phase == audit.CursorLegacy {
			break
		}
		after = audit.Cursor{Generation: generation, Phase: audit.CursorXact}
	}
	if err := tx.Commit(ctx); err != nil {
		return found, fmt.Errorf("end the audit export discovery: %w", err)
	}
	return found, nil
}

// readCandidates appends to out at most want identities of generation's rows in after's phase
// strictly after after, through through when it is given in the same phase, and below horizon
// when it is not zero, and answers how many it read.
func readCandidates(ctx context.Context, tx pgx.Tx, generation audit.SourceGeneration, after audit.Cursor, through *audit.Cursor, horizon uint64, want int, out *[]AuditExportCandidate) (int, error) {
	// Each bound is written into the statement only when it is given, so the planner takes it as
	// a bound of the keyset's index scan rather than a filter of a generic plan.
	var query string
	args := []any{uuid.UUID(generation)}
	if after.Phase == audit.CursorLegacy {
		query = `select id, at from audit where source_generation = $1 and xact_id is null and id > $2::bigint`
		args = append(args, after.AuditID)
		// The legacy phase ends at through when through is legacy, and is read whole otherwise.
		if through != nil && through.Phase == audit.CursorLegacy {
			args = append(args, through.AuditID)
			query += ` and id <= $` + strconv.Itoa(len(args)) + `::bigint`
		}
		args = append(args, want)
		query += ` order by id limit $` + strconv.Itoa(len(args))
	} else {
		query = `select xact_id::text, id, at from audit where source_generation = $1 and xact_id is not null
			and (xact_id, id) > ($2::text::xid8, $3::bigint)`
		args = append(args, strconv.FormatUint(after.XactID, 10), after.AuditID)
		if through != nil {
			args = append(args, strconv.FormatUint(through.XactID, 10), through.AuditID)
			query += ` and (xact_id, id) <= ($` + strconv.Itoa(len(args)-1) + `::text::xid8, $` + strconv.Itoa(len(args)) + `::bigint)`
		}
		if horizon != 0 {
			args = append(args, strconv.FormatUint(horizon, 10))
			query += ` and xact_id < $` + strconv.Itoa(len(args)) + `::text::xid8`
		}
		args = append(args, want)
		// The order names the table's columns: a bare xact_id would name the select list's
		// xact_id::text, whose order puts transaction 10 before 9, so a page would take rows out of
		// the numeric order of the keyset bound above and of audit.Cursor.Compare, and the next
		// page, bounded after its last row, would pass over the rows it left behind.
		query += ` order by audit.xact_id, audit.id limit $` + strconv.Itoa(len(args))
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("read audit generation %s's rows after %s: %w", generation, after.Position(), err)
	}
	defer rows.Close()
	read := 0
	for rows.Next() {
		c := AuditExportCandidate{Cursor: audit.Cursor{Generation: generation, Phase: after.Phase}}
		var scanErr error
		if after.Phase == audit.CursorLegacy {
			scanErr = rows.Scan(&c.Cursor.AuditID, &c.At)
		} else {
			var xact string
			if scanErr = rows.Scan(&xact, &c.Cursor.AuditID, &c.At); scanErr == nil {
				c.Cursor.XactID, scanErr = strconv.ParseUint(xact, 10, 64)
			}
		}
		if scanErr != nil {
			return read, fmt.Errorf("read an audit row of generation %s: %w", generation, scanErr)
		}
		c.At = c.At.UTC()
		*out = append(*out, c)
		read++
	}
	if err := rows.Err(); err != nil {
		return read, fmt.Errorf("read audit generation %s's rows after %s: %w", generation, after.Position(), err)
	}
	return read, nil
}

// exportCursor is the cursor an audit_export_cursor row holds.
func exportCursor(generation audit.SourceGeneration, phase string, xact *string, lastID int64) (audit.Cursor, error) {
	c := audit.Cursor{Generation: generation, AuditID: lastID}
	switch {
	case phase == "legacy" && xact == nil:
		c.Phase = audit.CursorLegacy
	case phase == "xid" && xact != nil:
		id, err := strconv.ParseUint(*xact, 10, 64)
		if err != nil {
			return c, fmt.Errorf("audit generation %s's export cursor names transaction %q: %w", generation, *xact, err)
		}
		c.Phase, c.XactID = audit.CursorXact, id
	default:
		return c, fmt.Errorf("audit generation %s's export cursor is in no phase it can be in", generation)
	}
	if err := c.Validate(); err != nil {
		return c, fmt.Errorf("audit generation %s's export cursor: %w", generation, err)
	}
	return c, nil
}

// cursorColumns are the phase, xact_id (nil in the legacy phase) and last_id that hold c.
func cursorColumns(c audit.Cursor) (string, *string, int64) {
	if c.Phase == audit.CursorLegacy {
		return "legacy", nil, c.AuditID
	}
	xact := strconv.FormatUint(c.XactID, 10)
	return "xid", &xact, c.AuditID
}

// AdvanceAuditExport records that the archive confirmed from's generation through to: in one
// short READ COMMITTED transaction it moves that generation's progress row from exactly from, its
// phase, xact_id and last_id together, to to, naming object, the batch index that holds the range,
// and its object generation. It answers false, changing nothing, when the row no longer holds from:
// another exporter advanced it first, and the caller reloads the committed cursor rather than
// write over it. to must follow from in the same generation.
func AdvanceAuditExport(ctx context.Context, pool *pgxpool.Pool, from, to audit.Cursor, object string, objectGeneration int64) (bool, error) {
	if from.Validate() != nil || to.Validate() != nil || to.Generation != from.Generation || to.Compare(from) <= 0 {
		return false, fmt.Errorf("store: an audit export advance from %s to %s does not move forward in one generation", from.Position(), to.Position())
	}
	if object == "" || objectGeneration <= 0 {
		return false, errors.New("store: an audit export advance names no confirmed object")
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("begin the audit export advance: %w", err)
	}
	defer tx.Rollback(ctx)
	fromPhase, fromXact, fromID := cursorColumns(from)
	toPhase, toXact, toID := cursorColumns(to)
	tag, err := tx.Exec(ctx, `update audit_export_cursor
		set phase = $2, xact_id = $3::text::xid8, last_id = $4, confirmed_object = $5, confirmed_object_generation = $6
		where source_generation = $1 and phase = $7 and xact_id is not distinct from $8::text::xid8 and last_id = $9`,
		uuid.UUID(from.Generation), toPhase, toXact, toID, object, objectGeneration, fromPhase, fromXact, fromID)
	if err != nil {
		return false, fmt.Errorf("advance audit generation %s's export cursor: %w", from.Generation, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit audit generation %s's export cursor: %w", from.Generation, err)
	}
	return tag.RowsAffected() == 1, nil
}

// SampleAuditExportLag reads the age of the oldest unexported committed audit row, in seconds of
// the database's clock: the largest over generations of the clock minus the oldest at among a
// generation's rows after its position, 0 only when no generation has such a row. A generation's
// position is its committed cursor, or the one from names for it, a generation whose progress
// failed validation, counted from its last verified position. Each generation's whole tail is
// read, every committed row the snapshot sees, those behind a still-running transaction's xmin
// included, since cursor order is not at order: min(at) over the INCLUDE (at) keysets by an
// index-only scan (auditLagLegacySQL, auditLagXactSQL), never the tail's first row. It runs in
// its own short REPEATABLE READ transaction whose statements each stop after
// auditLagStatementTimeout.
func SampleAuditExportLag(ctx context.Context, pool *pgxpool.Pool, from map[audit.SourceGeneration]audit.Cursor) (float64, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, fmt.Errorf("begin the audit export lag sample: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, boundIdleSource+`, set_config('statement_timeout', $1, true)`, auditLagStatementTimeout); err != nil {
		return 0, fmt.Errorf("bound the audit export lag sample: %w", err)
	}
	rows, err := tx.Query(ctx, `select source_generation, phase, xact_id::text, last_id from audit_export_cursor`)
	if err != nil {
		return 0, fmt.Errorf("read the audit export cursors: %w", err)
	}
	var positions []audit.Cursor
	for rows.Next() {
		var id uuid.UUID
		var phase string
		var xact *string
		var lastID int64
		if err := rows.Scan(&id, &phase, &xact, &lastID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the audit export cursors: %w", err)
		}
		c, err := exportCursor(audit.SourceGeneration(id), phase, xact, lastID)
		if err != nil {
			rows.Close()
			return 0, err
		}
		if start, held := from[c.Generation]; held {
			c = start
		}
		positions = append(positions, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read the audit export cursors: %w", err)
	}
	var oldest *time.Time
	for _, c := range positions {
		var at *time.Time
		if c.Phase == audit.CursorLegacy {
			err = tx.QueryRow(ctx, auditLagLegacySQL, uuid.UUID(c.Generation), c.AuditID).Scan(&at)
		} else {
			err = tx.QueryRow(ctx, auditLagXactSQL, uuid.UUID(c.Generation), strconv.FormatUint(c.XactID, 10), c.AuditID).Scan(&at)
		}
		if err != nil {
			return 0, fmt.Errorf("sample audit generation %s's oldest unexported row: %w", c.Generation, err)
		}
		if at != nil && (oldest == nil || at.Before(*oldest)) {
			oldest = at
		}
	}
	var clock time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&clock); err != nil {
		return 0, fmt.Errorf("read the database's clock: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("end the audit export lag sample: %w", err)
	}
	if oldest == nil {
		return 0, nil
	}
	return max(0, clock.Sub(*oldest).Seconds()), nil
}
