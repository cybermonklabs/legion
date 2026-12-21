package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// RotationResult says what RotateAuditGeneration did to make its generation the active one.
type RotationResult string

const (
	// Rotated is a rotation this call committed.
	Rotated RotationResult = "rotated"
	// AlreadyActive is a generation an earlier rotation of the same UUID made active; this call
	// changed nothing.
	AlreadyActive RotationResult = "already-active"
)

// AuditGenerationRotation is the active generation RotateAuditGeneration answers, the generation
// it sealed to make it so, and how it came to be active.
type AuditGenerationRotation struct {
	Result      RotationResult
	Generation  uuid.UUID
	Predecessor uuid.UUID
}

var (
	// ErrAuditGenerationNotFresh refuses a UUID that is not fresh: the initial generation, or one
	// a rotation already sealed. Nothing changed.
	ErrAuditGenerationNotFresh = errors.New("store: the audit generation is not fresh")
	// ErrAuditFenceTimeout is a rotation that waited out its lock_timeout for the audit table or
	// for the generation rows, behind a writer, an index build or another rotation. Nothing
	// changed.
	ErrAuditFenceTimeout = errors.New("store: the audit rotation's lock wait timed out")
	// ErrAuditRotationOutcomeUnknown is a rotation whose COMMIT went out and got no answer that
	// says what became of it: the rotation may or may not have committed, and the same UUID
	// rotated again answers which.
	ErrAuditRotationOutcomeUnknown = errors.New("store: the audit rotation's commit outcome is unknown")
)

// auditLockTimeout is the transaction-local lock_timeout of a rotation and of each audit facts
// backfill transaction (backfillTx): the migration runner's bound on a lock wait
// (pgmigrate.LockTimeout, 5 s).
var auditLockTimeout = strconv.FormatInt(pgmigrate.LockTimeout.Milliseconds(), 10) + "ms"

// RotateAuditGeneration makes fresh the active source generation of st's audit rows, sealing the
// one active now, in one READ COMMITTED transaction of st's pool. It is the database half of a
// move or a restore: once the data is in place and before any writer or exporter resumes, the
// destination's later rows belong to a generation no other history holds, whatever its row and
// transaction counters repeat.
//
// Every lock wait is bounded by a transaction-local lock_timeout of auditLockTimeout. It takes
// the audit table in SHARE ROW EXCLUSIVE mode first, which waits for every writer already
// appending and holds off every later one, holds off a concurrent index build, and conflicts with
// itself, so two rotations run one after the other and nothing else serializes them; then the
// registry row FOR UPDATE, which every insert reads FOR SHARE (audit_source_generation), then the
// active generation's row and its progress row. It seals the active generation, inserts fresh as
// active, with that generation as its predecessor, and fresh's progress row, updates the registry
// row in place and commits. No audit row changes.
//
// fresh already active, by an earlier rotation, answers AlreadyActive and changes nothing, so a
// caller that did not learn whether its rotation committed runs it again with the same UUID.
// fresh that the database already holds otherwise, sealed or the initial generation, is refused
// with ErrAuditGenerationNotFresh. A lock wait that times out is ErrAuditFenceTimeout. A COMMIT
// that got no answer, or an answer that ended the session, is ErrAuditRotationOutcomeUnknown; any
// other error left nothing committed.
func RotateAuditGeneration(ctx context.Context, st *Store, fresh uuid.UUID) (AuditGenerationRotation, error) {
	tx, err := st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return AuditGenerationRotation{}, err
	}
	defer tx.Rollback(ctx)
	rotation, err := rotateAuditGeneration(ctx, tx, fresh)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return AuditGenerationRotation{}, fmt.Errorf("%w: %w", ErrAuditFenceTimeout, err)
		}
		return AuditGenerationRotation{}, err
	}
	if rotation.Result == AlreadyActive {
		return rotation, nil
	}
	if err := tx.Commit(ctx); err != nil {
		if commitOutcomeUnknown(err) {
			return AuditGenerationRotation{}, fmt.Errorf("%w: %w", ErrAuditRotationOutcomeUnknown, err)
		}
		return AuditGenerationRotation{}, err
	}
	return rotation, nil
}

// rotateAuditGeneration is RotateAuditGeneration's statements in tx, everything but the COMMIT.
func rotateAuditGeneration(ctx context.Context, tx pgx.Tx, fresh uuid.UUID) (AuditGenerationRotation, error) {
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, auditLockTimeout); err != nil {
		return AuditGenerationRotation{}, err
	}
	if _, err := tx.Exec(ctx, `lock table audit in share row exclusive mode`); err != nil {
		return AuditGenerationRotation{}, err
	}
	var active uuid.UUID
	if err := tx.QueryRow(ctx, `select active from audit_generation_registry where singleton for update`).Scan(&active); err != nil {
		return AuditGenerationRotation{}, err
	}
	if active == fresh {
		var predecessor *uuid.UUID
		if err := tx.QueryRow(ctx, `select predecessor from audit_generations where id = $1`, active).Scan(&predecessor); err != nil {
			return AuditGenerationRotation{}, err
		}
		if predecessor == nil {
			return AuditGenerationRotation{}, fmt.Errorf("%w: %s is the initial generation", ErrAuditGenerationNotFresh, fresh)
		}
		return AuditGenerationRotation{Result: AlreadyActive, Generation: active, Predecessor: *predecessor}, nil
	}
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from audit_generations where id = $1)`, fresh).Scan(&held); err != nil {
		return AuditGenerationRotation{}, err
	}
	if held {
		return AuditGenerationRotation{}, fmt.Errorf("%w: %s is a sealed generation", ErrAuditGenerationNotFresh, fresh)
	}
	if _, err := tx.Exec(ctx, `select 1 from audit_generations where id = $1 for update`, active); err != nil {
		return AuditGenerationRotation{}, err
	}
	if _, err := tx.Exec(ctx, `select 1 from audit_export_cursor where source_generation = $1 for update`, active); err != nil {
		return AuditGenerationRotation{}, err
	}
	sealed, err := tx.Exec(ctx, `update audit_generations set state = 'sealed', sealed_at = now() where id = $1 and state = 'active'`, active)
	if err != nil {
		return AuditGenerationRotation{}, err
	}
	if sealed.RowsAffected() != 1 {
		return AuditGenerationRotation{}, fmt.Errorf("store: the registry's active generation %s is not active in audit_generations", active)
	}
	if _, err := tx.Exec(ctx, `insert into audit_generations (id, predecessor, state) values ($1, $2, 'active')`, fresh, active); err != nil {
		return AuditGenerationRotation{}, err
	}
	if _, err := tx.Exec(ctx, `insert into audit_export_cursor (source_generation) values ($1)`, fresh); err != nil {
		return AuditGenerationRotation{}, err
	}
	if _, err := tx.Exec(ctx, `update audit_generation_registry set active = $1, rotation = rotation + 1, rotated_at = now() where singleton`, fresh); err != nil {
		return AuditGenerationRotation{}, err
	}
	return AuditGenerationRotation{Result: Rotated, Generation: fresh, Predecessor: active}, nil
}

// commitOutcomeUnknown reports whether err, a COMMIT's, leaves it unknown whether the transaction
// committed. An ERROR the server answered rolled it back, and a COMMIT that never left the client
// (pgconn.SafeToRetry) reached no server; anything else, a lost connection, a cancelled wait or a
// FATAL that ended the session, may have come after the commit was durable.
func commitOutcomeUnknown(err error) bool {
	if errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		severity := cmp.Or(pgErr.SeverityUnlocalized, pgErr.Severity)
		return severity == "FATAL" || severity == "PANIC"
	}
	return true
}
