package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// The bounds of one batch of BackfillAuditFacts. A batch reads a page of at most
// backfillBatchRows audit rows, so it holds at most that many candidates, a bound of this
// command's own and not one an existing page or sweep already held, and freezes the candidates'
// facts in the page's order until the facts it holds reach backfillBatchBytes of JSON: the
// candidates after that one wait for the next batch, and the candidate that reaches the bound
// goes in whatever its size, so a wide row is neither dropped nor refused. backfillFacts reads a
// candidate's facts only when it admits that candidate, so a batch holds no facts beyond the
// bound but that one candidate's. The batch after a cut one reads a page of no more rows than the
// cut one froze, and each batch after a whole one reads a page twice as long as the one before
// it, up to backfillBatchRows.
const (
	backfillBatchRows  = 1000
	backfillBatchBytes = 8 << 20
)

// ErrAuditBackfillSchema refuses a backfill of a database whose recorded migrations are not this
// build's: one that records none, one that records a version this build has no file of or would
// refuse, and one where a migration of this build is still pending. The backfill migrates
// nothing, so it runs only on the schema whose tables and indexes it was written for.
var ErrAuditBackfillSchema = errors.New("store: the database's migrations are not this build's")

// AuditFactsBackfill is what one BackfillAuditFacts pass did and what it saw.
type AuditFactsBackfill struct {
	// SchemaDigest is MigrationsDigest of the migration set the pass found the database to record,
	// "" where it did not get that far.
	SchemaDigest string
	// SessionUser and CurrentUser are the login the pass's work connection signed in as and the
	// role its statements ran as, "" where it did not read them.
	SessionUser, CurrentUser string
	// Inserted counts the audit_facts_backfill rows the pass's committed batches inserted: rows it
	// won, never a row another pass inserted first, and never a row of a batch whose COMMIT failed
	// or got no answer.
	Inserted int64
	// Final is the fresh observation the pass ended on, which found no row whose facts are missing;
	// nil for a pass that failed or was cancelled, whatever it observed before.
	Final *AuditFactsObservation
}

// Complete reports whether the pass ended on an observation that found no row whose facts are
// missing.
func (b AuditFactsBackfill) Complete() bool {
	return b.Final != nil && b.Final.Remaining == 0
}

// AuditFactsObservation is one count, in one statement's snapshot, of the audit rows of every
// generation whose facts are missing: SQL NULL facts and no audit_facts_backfill row.
type AuditFactsObservation struct {
	Remaining int64
	// ActiveGeneration is the generation audit_generations held active in the same snapshot. The
	// count covers every generation, not this one alone.
	ActiveGeneration uuid.UUID
	// CheckedAt is the database's time of the statement that counted.
	CheckedAt time.Time
}

// backfillPage is the walk's next page: at most $3 audit rows of every generation past the row
// ($1, $2), in (id, source_generation) order, each with its at, its keys, and whether its facts
// are missing: SQL NULL facts and no audit_facts_backfill row. A row that holds facts, the empty
// object included, is not missing. Whether a row holds an xact_id makes no difference, so a row
// the previous release wrote after the expansion, which holds its transaction's id and no facts,
// is missing as a row from before the expansion is. It reads a row's identity, at and keys, never
// its detail or its facts.
//
// The page is read in id order because the id is what every form of the table indexes for every
// row: the id primary key, and audit_id_lookup on the form partitioned by (at, id), where an id
// can repeat across generations and the generation breaks the tie. No form indexes
// (source_generation, id) for every row (audit_generation_legacy holds the legacy rows alone),
// so a page of one generation in id order is a sort of every row of that generation past the
// cursor wherever the planner reads the generation as selective, as it does where the column has
// no statistics yet; a walk of such pages costs the square of the table. The missing-facts test is
// a scalar subquery of the side table's primary key for each row, which the planner runs as one
// index probe a row and never as a hash of the whole side table.
const backfillPage = `select p.id, p.source_generation, p.at, coalesce(p.enrollment_id::text, ''), coalesce(p.request_id::text, ''),
		p.missing and (select true from audit_facts_backfill b where b.source_generation = p.source_generation and b.audit_id = p.id) is null
	from (select a.id, a.source_generation, a.at, a.enrollment_id, a.request_id, a.facts is null as missing
		from audit a
		where (a.id, a.source_generation) > ($1, $2)
		order by a.id, a.source_generation
		limit $3) p
	order by p.id, p.source_generation`

// backfillInsert writes one batch's facts: for each audit row its generation, its id, its own at
// and its facts, frozen at the batch transaction's timestamp. A row another pass inserted first
// keeps its facts and its frozen_at (ON CONFLICT DO NOTHING), and is not counted.
const backfillInsert = `insert into audit_facts_backfill (source_generation, audit_id, at, facts, frozen_at)
	select k.source_generation, k.id, k.at, k.facts::jsonb, transaction_timestamp()
	from unnest($1::uuid[], $2::bigint[], $3::timestamptz[], $4::text[]) as k(source_generation, id, at, facts)
	on conflict (source_generation, audit_id) do nothing`

// missingFactsObservation counts, in one statement and so in one snapshot, every audit row of every
// generation whose facts are missing, beside the generation audit_generations holds active and
// the statement's time.
const missingFactsObservation = `select
		(select count(*) from audit a where a.facts is null
			and not exists (select from audit_facts_backfill b where b.source_generation = a.source_generation and b.audit_id = a.id)),
		(select g.id from audit_generations g where g.state = 'active'),
		statement_timestamp()`

// backfillRow is one audit row backfillPage answers.
type backfillRow struct {
	ID                      int64
	Generation              uuid.UUID
	At                      time.Time
	EnrollmentID, RequestID string
	Missing                 bool
}

// backfillCursor is the identity of the last audit row a batch passed, which the next batch's page
// starts after.
type backfillCursor struct {
	id         int64
	generation uuid.UUID
}

// BackfillAuditFacts freezes the facts of every audit row whose facts are missing, an older
// broker's row that holds SQL NULL facts and has no audit_facts_backfill row yet, into
// audit_facts_backfill, in batches on st's work pool (Store.WorkPool), and answers what the pass
// did. It is the migration-class backfill the audit-facts backfill subcommand runs. It changes no
// audit row, no signed request and no record, and adds no row to audit; the export's projection
// v1 reads no audit_facts_backfill row, so no archived object and no retry of one changes.
//
// First it reads what broker_schema_migrations records against this build's migrations
// (Store.CheckVersions) and refuses, with ErrAuditBackfillSchema, a database that records none, a
// version this build has no file of or refuses, or a pending migration of this build; it applies
// none. Then it reads the login it signed in as and the role it runs as, and walks the audit rows
// of every source generation by their identity, (source_generation, id), in pages in id order
// (backfillPage says why that order). Each batch is one REPEATABLE READ transaction, whose every
// lock wait is bounded by a transaction-local lock_timeout of five seconds (pgmigrate.LockTimeout):
// it reads its page (backfillBatchRows rows at most), freezes the facts of each of the page's rows
// whose facts are missing from the grant log's join in its own snapshot (projectFacts, as
// AppendAudit's facts are), redacted of the credentials of a known shape (audit.Redactor),
// inserts them frozen at its transaction's timestamp, and commits. These are facts the join reads
// when the batch runs, not the facts the row would have frozen when it was written. A row that
// names neither an enrollment nor a request freezes the empty object; a row that names an
// enrollment or a request with no row fails the batch with ErrAuditFactsSourceMissing, naming it,
// rather than freezing facts that would read as empty.
//
// A batch that fails before COMMIT rolls back whole and the pass stops there. An unanswered
// COMMIT may have committed the whole batch, so that batch is not counted and the pass fails.
// Earlier committed batches stay, and a later pass skips their winners.
// Another pass's winner keeps its facts and freeze time. If that winner committed after this
// batch's snapshot, the insert fails with SQLSTATE 40001 and this batch commits nothing.
//
// Once the walk has passed every row, the pass counts the rows whose facts are still missing, of
// every generation, in a fresh snapshot (missingFactsObservation), so it sees a row whose
// transaction took a lower id and committed after the walk had passed it. While that count finds
// any, the pass walks again; it answers once a count finds none, with that observation as Final.
// That completion holds for the observation's snapshot: a row an older broker appends after it
// holds no facts again.
//
// When ctx ends, pgx closes its connection and the backend receives a bounded cancel request.
// Any uncommitted batch rolls back. Cancellation during COMMIT can leave its outcome unknown,
// but never produces a completed pass.
//
// On an error it answers what the pass did up to it, with no Final.
func BackfillAuditFacts(ctx context.Context, st *Store) (AuditFactsBackfill, error) {
	var pass AuditFactsBackfill
	digest, err := backfillSchemaDigest(ctx, st)
	if err != nil {
		return pass, err
	}
	pass.SchemaDigest = digest
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return pass, err
	}
	if err := backfillTx(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select session_user, current_user`).Scan(&pass.SessionUser, &pass.CurrentUser)
	}); err != nil {
		return pass, fmt.Errorf("store: read the login the backfill signed in as: %w", err)
	}
	for {
		if err := walkMissingFacts(ctx, pool, &pass.Inserted); err != nil {
			return pass, err
		}
		observed, err := observeMissingFacts(ctx, pool)
		if err != nil {
			return pass, err
		}
		if err := ctx.Err(); err != nil {
			return pass, err
		}
		if observed.Remaining == 0 {
			pass.Final = &observed
			return pass, nil
		}
	}
}

// backfillSchemaDigest is MigrationsDigest, once st's database records this build's migrations:
// every version a file of this build, none refused, none pending (Store.CheckVersions), and
// otherwise ErrAuditBackfillSchema saying what differs.
func backfillSchemaDigest(ctx context.Context, st *Store) (string, error) {
	check, err := st.CheckVersions(ctx)
	if err != nil {
		return "", fmt.Errorf("store: read the database's migrations: %w", err)
	}
	switch {
	case check.Recorded == 0:
		return "", fmt.Errorf("%w: %s records no migration; run envoy-broker migrate of this image first", ErrAuditBackfillSchema, check.Table)
	case len(check.Refusals) > 0:
		return "", fmt.Errorf("%w: %d recorded versions are refused, the first: %w", ErrAuditBackfillSchema, len(check.Refusals), check.Refusals[0])
	case len(check.NoFile) > 0:
		return "", fmt.Errorf("%w: it ran versions %v, of which this build has no file", ErrAuditBackfillSchema, check.NoFile)
	case len(check.Pending) > 0:
		return "", fmt.Errorf("%w: %d of this build's migrations are pending, the first %s; run envoy-broker migrate of this image first",
			ErrAuditBackfillSchema, len(check.Pending), check.Pending[0])
	}
	return MigrationsDigest()
}

// walkMissingFacts takes one walk of the audit rows of every generation, from before the first id
// the audit sequence gives, in batches (backfillFactsBatch), adding to inserted what each
// committed batch inserted. The walk ends at the first batch whose page is shorter than it asked
// for and that froze every candidate the page held.
func walkMissingFacts(ctx context.Context, pool *pgxpool.Pool, inserted *int64) error {
	after := backfillCursor{id: math.MinInt64}
	limit := backfillBatchRows
	for {
		batch, err := backfillFactsBatch(ctx, pool, after, limit)
		if err != nil {
			return err
		}
		*inserted += batch.inserted
		if !batch.cut && batch.read < limit {
			return nil
		}
		after = batch.next
		if batch.cut {
			limit = batch.frozen
		} else {
			limit = min(2*limit, backfillBatchRows)
		}
	}
}

// backfillBatch is what one batch read, froze and inserted: the rows of its page, whether the
// facts bound cut it before the page's last candidate, how many candidates it froze and how many
// rows its insert added, and the row the next batch's page starts after.
type backfillBatch struct {
	read     int
	cut      bool
	frozen   int
	inserted int64
	next     backfillCursor
}

// backfillFactsBatch is one batch of BackfillAuditFacts: a page of at most limit audit rows past
// after (backfillPage), the facts of those of them whose facts are missing frozen and inserted, in
// one REPEATABLE READ transaction it commits. A page with no such row commits nothing.
func backfillFactsBatch(ctx context.Context, pool *pgxpool.Pool, after backfillCursor, limit int) (backfillBatch, error) {
	var batch backfillBatch
	err := backfillTx(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, backfillPage, after.id, after.generation, limit)
		if err != nil {
			return fmt.Errorf("store: read the audit rows after %s/%d: %w", after.generation, after.id, err)
		}
		page, err := pgx.CollectRows(rows, pgx.RowToStructByPos[backfillRow])
		if err != nil {
			return fmt.Errorf("store: read the audit rows after %s/%d: %w", after.generation, after.id, err)
		}
		if len(page) == 0 {
			return nil
		}
		last := page[len(page)-1]
		next := backfillCursor{id: last.ID, generation: last.Generation}
		candidates := page[:0]
		for _, row := range page {
			if row.Missing {
				candidates = append(candidates, row)
			}
		}
		if len(candidates) == 0 {
			batch = backfillBatch{read: len(page), next: next}
			return nil
		}
		facts, err := backfillFacts(ctx, tx, candidates)
		if err != nil {
			return fmt.Errorf("store: the facts of the audit rows after %s/%d: %w", after.generation, after.id, err)
		}
		frozen := candidates[:len(facts)]
		first, end := frozen[0], frozen[len(frozen)-1]
		cut := len(frozen) < len(candidates)
		if cut {
			next = backfillCursor{id: end.ID, generation: end.Generation}
		}
		generations, ids, ats := make([]uuid.UUID, len(frozen)), make([]int64, len(frozen)), make([]time.Time, len(frozen))
		for i, row := range frozen {
			generations[i], ids[i], ats[i] = row.Generation, row.ID, row.At
		}
		tag, err := tx.Exec(ctx, backfillInsert, generations, ids, ats, facts)
		if err != nil {
			return fmt.Errorf("store: insert the facts of the audit rows %s/%d to %s/%d: %w", first.Generation, first.ID, end.Generation, end.ID, err)
		}
		if err := tx.Commit(ctx); err != nil {
			if commitOutcomeUnknown(err) {
				return fmt.Errorf("store: the COMMIT of the facts of the audit rows %s/%d to %s/%d got no answer, so they may have committed, and none of them is counted: %w",
					first.Generation, first.ID, end.Generation, end.ID, err)
			}
			return fmt.Errorf("store: the COMMIT of the facts of the audit rows %s/%d to %s/%d failed, and none of them committed: %w",
				first.Generation, first.ID, end.Generation, end.ID, err)
		}
		batch = backfillBatch{read: len(page), cut: cut, frozen: len(frozen), inserted: tag.RowsAffected(), next: next}
		return nil
	})
	return batch, err
}

// backfillFacts is the facts each of candidates freezes, as JSON, in their order, read in tx: the
// grant log's join of the pair of keys the candidate names (projectFacts), redacted of the
// credentials of a known shape (audit.Redactor.Facts), and the empty object for a candidate that
// names neither an enrollment nor a request. It stops after the candidate whose facts bring their
// JSON to backfillBatchBytes, so it may answer fewer facts than there are candidates, and never
// none.
//
// It projects a pair of keys when the first candidate that names it is admitted, one pair a
// statement, and reuses that pair's JSON for each later candidate that names it. So it holds the
// facts of the candidates it admits and nothing else: a pair no admitted candidate names is never
// read, however wide its facts would be, and at most the one candidate that reaches the bound
// takes it past backfillBatchBytes. A batch of many distinct pairs costs one statement each.
func backfillFacts(ctx context.Context, tx pgx.Tx, candidates []backfillRow) ([]string, error) {
	var known audit.Redactor
	encoded := make(map[factsKey]string)
	facts := make([]string, 0, len(candidates))
	size := 0
	for _, c := range candidates {
		key := factsKey{enrollmentID: c.EnrollmentID, requestID: c.RequestID}
		raw, seen := encoded[key]
		switch {
		case key == (factsKey{}):
			raw = "{}"
		case !seen:
			joined, err := projectFacts(ctx, tx, []factsKey{key})
			if err != nil {
				return nil, err
			}
			data, err := json.Marshal(known.Facts(joined[0]))
			if err != nil {
				return nil, err
			}
			raw = string(data)
			encoded[key] = raw
		}
		facts = append(facts, raw)
		if size += len(raw); size >= backfillBatchBytes {
			break
		}
	}
	return facts, nil
}

// observeMissingFacts takes one missingFactsObservation, in a statement of its own and so in a
// snapshot taken after every batch before it committed.
func observeMissingFacts(ctx context.Context, pool *pgxpool.Pool) (AuditFactsObservation, error) {
	var observed AuditFactsObservation
	if err := backfillTx(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, missingFactsObservation).Scan(&observed.Remaining, &observed.ActiveGeneration, &observed.CheckedAt)
	}); err != nil {
		return AuditFactsObservation{}, fmt.Errorf("store: count the audit rows whose facts are missing: %w", err)
	}
	return observed, nil
}

// backfillTx runs work in one transaction of pool, the canonical work pool, whose lock waits are
// bounded by auditLockTimeout. Work commits its writes; anything left open rolls back. A
// cancelled context is pgx 5.13's to clean up: pgconn.asyncClose sends CancelRequest, terminates
// the connection and drains its response, and the pool's shutdown waits for that cleanup.
func backfillTx(ctx context.Context, pool *pgxpool.Pool, opts pgx.TxOptions, work func(tx pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, auditLockTimeout); err != nil {
		return err
	}
	return work(tx)
}
