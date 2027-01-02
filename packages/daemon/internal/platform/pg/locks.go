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
	takeTree              = `select pg_advisory_xact_lock(1208003, hashtext('tree/' || $1::text))`
	takeBarrier           = `select pg_advisory_xact_lock(1208004, hashtext($1::text))`
	takeGiveUp            = `select pg_advisory_xact_lock(hashtext('legion.intake_give_up_notice:' || $1::text))`
	takeLifecycle         = `select pg_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || $1::text))`
	takeCatchUp           = `select pg_advisory_xact_lock(hashtext('legion.outbox.catch-up:' || $1::text))`
	takeHookPrompts       = `select pg_advisory_xact_lock(hashtextextended('hook-prompts-message:' || $1::text || ':' || $2::text, 0))`
	takePause             = `select pg_advisory_xact_lock(hashtext('legion.pause.issue'), hashtext($1::text))`
	takeMigrate           = `select pg_advisory_xact_lock(1208001)`
	takeLeader            = `select pg_advisory_xact_lock(1208002, ` + leaderHash + `)`
	takeEngine            = `select pg_advisory_xact_lock(` + engineNamespace + `, hashtext($1::text))`
	takeEngineKeys        = `select pg_advisory_xact_lock(` + engineNamespace + `, h) from (select distinct hashtext(k) h from unnest($1::text[]) k) s order by h`
	takeEvidenceTable     = `select pg_advisory_xact_lock(hashtext('public.legion_session_evidence'))`
	takeEachLifecycle     = `select pg_advisory_xact_lock(hashtext('legion.outbox.lifecycle:' || issue)) from outbox where id = $1 and kind = any($2::text[])`
	takeEachCatchUp       = `select pg_advisory_xact_lock(hashtext('legion.outbox.catch-up:' || issue)) from outbox where id = $1 and kind = $2 and payload->>'kind' = 'catch-up'`
	tryMergeRead          = `select pg_try_advisory_lock(hashtext('legion.merge_read'))`
	unlockMergeRead       = `select pg_advisory_unlock(hashtext('legion.merge_read'))`
	tryDaemon             = `select key, pg_try_advisory_lock(key), pg_backend_pid() from ` + daemonKey + ` as key`
	unlockDaemon          = `select pg_advisory_unlock(` + daemonKey + `)`
	tryClaimIndexBuild    = `select pg_try_advisory_lock(4849322681856246872)`
	unlockClaimIndexBuild = `select pg_advisory_unlock(4849322681856246872)`
)

const takeLeaderShared = `select pg_advisory_xact_lock_shared(1208002, ` + leaderHash + `)`

// daemonKey is the key of a project's daemon lock, and leaderHash the second key of its leader gate:
// the ways back's check of the daemons (daemons.go) computes both with these expressions.
const (
	daemonKey  = `hashtextextended('legion.daemon:' || $1::text, 0)`
	leaderHash = `hashtext($1::text)`
)

// tryDaemonXact, tryLeaderXact and tryClaimIndexBuildXact take for the transaction, without waiting,
// the lock of the class daemon of project $1 (tryDaemon's), the leader gate of project $1
// exclusively (takeLeader's) and the claim index build's lock (tryClaimIndexBuild's): the ways back
// hold the daemons off with them (HoldDaemonsOff).
const (
	tryDaemonXact          = `select pg_try_advisory_xact_lock(` + daemonKey + `)`
	tryLeaderXact          = `select pg_try_advisory_xact_lock(1208002, ` + leaderHash + `)`
	tryClaimIndexBuildXact = `select pg_try_advisory_xact_lock(4849322681856246872)`
)

const takeAgentSessionWorkspace = `select pg_advisory_xact_lock(hashtext('legion.agentsession.workspace'), hashtext($1::text))`
const takeAgentSessionDescendants = `select pg_advisory_xact_lock(hashtext('legion.agentsession.descendants'), hashtext($1::text))`

func TakeLock(ctx context.Context, q pgx.Tx, key Key, params ...any) error {
	sql, err := takeSQL(key)
	if err != nil {
		return err
	}
	if err := checkLockArgs(key, sql, params); err != nil {
		return err
	}
	_, err = q.Exec(ctx, sql, params...)
	return err
}

func takeSQL(key Key) (string, error) {
	switch key {
	case KeyTree, KeyBarrier:
		return "", fmt.Errorf("pg: key %q is taken only by the tree_locks migration's functions (treelock.Take)", key.Name())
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
	case KeyEvidenceTable:
		return takeEvidenceTable, nil
	case KeyAgentSessionWorkspace:
		return takeAgentSessionWorkspace, nil
	case KeyAgentSessionDescendants:
		return takeAgentSessionDescendants, nil
	default:
		return "", fmt.Errorf("pg: key %q is not a transaction lock", key.Name())
	}
}

func TakeLockEach(ctx context.Context, q pgx.Tx, key Key, args ...any) error {
	sql, err := takeEachByKey(key)
	if err != nil {
		return err
	}
	if err := checkLockArgs(key, sql, args); err != nil {
		return err
	}
	_, err = q.Exec(ctx, sql, args...)
	return err
}

func takeEachByKey(key Key) (string, error) {
	switch key {
	case KeyOutboxLifecycle:
		return takeEachLifecycle, nil
	case KeyOutboxCatchUp:
		return takeEachCatchUp, nil
	default:
		return "", fmt.Errorf("pg: key %q has no per-row lock", key.Name())
	}
}

func TryLock(ctx context.Context, q Querier, key Key, params ...any) (bool, error) {
	var sql string
	switch key {
	case KeyMergeRead:
		sql = tryMergeRead
	case KeyClaimIndexBuild:
		sql = tryClaimIndexBuild
	default:
		return false, fmt.Errorf("pg: key %q is not a try lock", key.Name())
	}
	if err := checkLockArgs(key, sql, params); err != nil {
		return false, err
	}
	var took bool
	err := q.QueryRow(ctx, sql, params...).Scan(&took)
	return took, err
}

func Unlock(ctx context.Context, q Querier, key Key, params ...any) (bool, error) {
	var sql string
	switch key {
	case KeyMergeRead:
		sql = unlockMergeRead
	case KeyDaemon:
		sql = unlockDaemon
	case KeyClaimIndexBuild:
		sql = unlockClaimIndexBuild
	default:
		return false, fmt.Errorf("pg: key %q is not a session lock", key.Name())
	}
	if err := checkLockArgs(key, sql, params); err != nil {
		return false, err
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
