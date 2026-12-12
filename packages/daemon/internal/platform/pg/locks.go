package pg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Querier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

const (
	takeApplyFact     = `select pg_advisory_xact_lock(hashtext('legion.apply_fact'))`
	takeGiveUp        = `select pg_advisory_xact_lock(hashtext('legion.intake_give_up_notice:' || $1::text))`
	takeLifecycle     = `select pg_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || $1::text))`
	takeCatchUp       = `select pg_advisory_xact_lock(hashtext('legion.outbox.catch-up:' || $1::text))`
	takeHookPrompts   = `select pg_advisory_xact_lock(hashtextextended('hook-prompts-message:' || $1::text || ':' || $2::text, 0))`
	takePause         = `select pg_advisory_xact_lock(hashtext('legion.pause.issue'), hashtext($1::text))`
	takeMigrate       = `select pg_advisory_xact_lock(1208001)`
	takeLeader        = `select pg_advisory_xact_lock(1208002, hashtext($1::text))`
	takeEngine        = `select pg_advisory_xact_lock(1208003, hashtext($1::text))`
	takeEngineKeys    = `select pg_advisory_xact_lock(1208003, h) from (select distinct hashtext(k) h from unnest($1::text[]) k) s order by h`
	takeEachLifecycle = `select pg_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || issue)) from outbox where id = $1 and kind = any($2::text[])`
	takeEachCatchUp   = `select pg_advisory_xact_lock(hashtext('legion.outbox.catch-up:' || issue)) from outbox where id = $1 and kind = $2 and payload->>'kind' = 'catch-up'`
	tryMergeRead      = `select pg_try_advisory_lock(hashtext('legion.merge_read'))`
	unlockMergeRead   = `select pg_advisory_unlock(hashtext('legion.merge_read'))`
	tryDaemon         = `select key, pg_try_advisory_lock(key), pg_backend_pid() from hashtextextended('legion.daemon:' || $1::text, 0) as key`
	unlockDaemon      = `select pg_advisory_unlock(hashtextextended('legion.daemon:' || $1::text, 0))`
)

// takeLeaderShared is the leader key in shared mode, which each write's opening batch takes on a
// gated pool (beginOn), and the take (TakeEpoch) waits for, holding it exclusively (takeLeader).
const takeLeaderShared = `select pg_advisory_xact_lock_shared(1208002, hashtext($1::text))`

// TakeLock takes key, a transaction key of the registry, in q's transaction.
func TakeLock(ctx context.Context, q pgx.Tx, key Key, params ...any) error {
	sql, err := takeSQL(key)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, sql, params...)
	return err
}

// takeSQL is the statement that takes key in a transaction: one constant for each transaction key
// of the registry, picked by key, so that the static walk of the daemon's SQL (claimwalk) reads
// each text.
func takeSQL(key Key) (string, error) {
	switch key {
	case KeyApplyFact:
		return takeApplyFact, nil
	case KeyIntakeGiveUpNotice:
		return takeGiveUp, nil
	case KeyOutboxLifecycle:
		return takeLifecycle, nil
	case KeyOutboxCatchUp:
		return takeCatchUp, nil
	case KeyHookPromptsMessage:
		return takeHookPrompts, nil
	case KeyPauseIssue:
		return takePause, nil
	case KeyMigrate:
		return takeMigrate, nil
	case KeyLeader:
		return takeLeader, nil
	case KeyEngine:
		return takeEngine, nil
	default:
		return "", fmt.Errorf("pg: key %q is not a transaction lock", key.Name())
	}
}

// TakeLockEach takes key over the column of each row that from selects, in q's transaction.
func TakeLockEach(ctx context.Context, q pgx.Tx, key Key, column, from string, args ...any) error {
	sql, err := takeEachSQL(key, column, from)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, sql, args...)
	return err
}

// takeEachSQL is the statement that takes key over column of each row from selects: one constant
// for each selection the registry knows.
func takeEachSQL(key Key, column, from string) (string, error) {
	switch {
	case key == KeyOutboxLifecycle && column == "issue" && from == "outbox where id = $1 and kind = any($2::text[])":
		return takeEachLifecycle, nil
	case key == KeyOutboxCatchUp && column == "issue" && from == "outbox where id = $1 and kind = $2 and payload->>'kind' = 'catch-up'":
		return takeEachCatchUp, nil
	default:
		return "", fmt.Errorf("pg: unsupported lock selection for %q", key.Name())
	}
}

func TryLock(ctx context.Context, q Querier, key Key, params ...any) (bool, error) {
	if key != KeyMergeRead {
		return false, fmt.Errorf("pg: key %q is not a try lock", key.Name())
	}
	var took bool
	err := q.QueryRow(ctx, tryMergeRead, params...).Scan(&took)
	return took, err
}

func Unlock(ctx context.Context, q Querier, key Key, params ...any) (bool, error) {
	var sql string
	switch key {
	case KeyMergeRead:
		sql = unlockMergeRead
	case KeyDaemon:
		sql = unlockDaemon
	default:
		return false, fmt.Errorf("pg: key %q is not a session lock", key.Name())
	}
	var unlocked bool
	err := q.QueryRow(ctx, sql, params...).Scan(&unlocked)
	return unlocked, err
}

func TryLockDaemon(ctx context.Context, q pgx.Tx, project string) (int64, bool, int32, error) {
	var key int64
	var took bool
	var pid int32
	err := q.QueryRow(ctx, tryDaemon, project).Scan(&key, &took, &pid)
	return key, took, pid, err
}
