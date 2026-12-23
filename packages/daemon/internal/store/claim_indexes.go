package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// claimIndex is an index of claims that the daemon builds while it serves (Store.BuildClaimIndexes)
// and no migration builds: a migration runs in one transaction under the migration lock before the
// daemon serves (Store.Migrate), where a create index holds a share lock on claims, which stops
// every claim write for as long as the build reads the table, and where create index concurrently
// cannot run at all.
type claimIndex struct {
	name string
	// build is the index's create index concurrently if not exists, and drop its drop index
	// concurrently if exists.
	build, drop string
	// method, key, predicate and options are the parts of the index's definition as the catalog
	// gives them back (readClaimIndex).
	method, key, predicate, options string
}

// claimIndexes are the indexes of claims the daemon builds while it serves, in the order it builds
// them. A change that adds or rebuilds an index of claims adds it here, not to a migration
// (TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone).
//
// claims_architect holds the live architects of each tree, which record.Postgres.StepAgentClaims
// reads, where claims_tree would read every claim the tree ever held. It keeps one entry for each
// row version, as claims_live and claims_issue do (20261212194018_claims_without_deduplication says
// why), and it reads role and over, which no write of a turn, a step or a suspension changes, so
// those writes stay HOT (TestNoIndexOfClaimsReadsAColumnATurnStepOrSuspensionWrites). A database
// that built it before 20261222232929_claims_over reads `NOT retired`, which that migration's
// rename of the column makes `NOT over`, so the build keeps it.
//
// claims_release_stopped holds the claims a project release stopped (claims.release_stopped,
// 20261222232931_claims_release_stopped), which record.Postgres.ProjectReleasedClaims reads at the
// boot, where claims_project would read every claim the project ever held, over ones included,
// since that read takes over claims too. The mark stands only from the release's stop to the
// claim's next launch or end, so the index holds a release's claims and no more. It reads
// release_stopped, which no write of a turn or a step changes, so those writes stay HOT
// (TestNoIndexOfClaimsReadsAColumnATurnStepOrSuspensionWrites), and keeps one entry for each row
// version, as claims_architect does. Until its build ends, which the first boot after the upgrade
// does not wait for, that read scans claims. The way back of 20261222232931 drops the column, and
// with it the index.
var claimIndexes = []claimIndex{{
	name:      "claims_architect",
	build:     `create index concurrently if not exists claims_architect on claims (tree) with (deduplicate_items = off) where role = 'architect' and not over`,
	drop:      `drop index concurrently if exists claims_architect`,
	method:    "btree",
	key:       "tree",
	predicate: "((role = 'architect'::text) AND (NOT over))",
	options:   "deduplicate_items=off",
}, {
	name:      "claims_release_stopped",
	build:     `create index concurrently if not exists claims_release_stopped on claims (project) with (deduplicate_items = off) where release_stopped`,
	drop:      `drop index concurrently if exists claims_release_stopped`,
	method:    "btree",
	key:       "project",
	predicate: "release_stopped",
	options:   "deduplicate_items=off",
}}

// ErrClaimIndexBuildHeld is what BuildClaimIndexes answers, having built nothing, where another
// session holds the build's key (pg.KeyClaimIndexBuild): another daemon's builder, or the backend of a daemon killed in
// mid-build, which builds on to the build's end and holds the key until it ends.
var ErrClaimIndexBuildHeld = errors.New("store: another session holds the claim index build's advisory key, so this attempt builds nothing")

// ErrClaimIndexNameTaken is what BuildClaimIndexes answers where the name of an index of
// claimIndexes is held by another relation, or by a valid index of claims whose definition differs:
// no build of the index can end while that relation stands, so it builds nothing more, and only an
// operator's drop or rename of the relation lets the daemon's next boot build the index. The error
// names the relation and each part that differs.
var ErrClaimIndexNameTaken = errors.New("store: another relation holds the name of an index of claims the daemon builds")

// claimIndexRead reads the relation named $2 in the schema of the table $1 names: its description
// (pg_describe_object); for an index, its table, whether that table is $1's, whether it is valid,
// and the parts of its definition, each column of its key as pg_get_indexdef gives it.
const claimIndexRead = `select pg_describe_object('pg_class'::regclass, c.oid, 0), c.relkind = 'i',
	coalesce(i.indrelid::regclass::text, ''), coalesce(i.indrelid = t.oid, false),
	coalesce(i.indisvalid and i.indisready and i.indislive, false), coalesce(a.amname::text, ''),
	coalesce((select string_agg(pg_get_indexdef(c.oid, k, true), ', ' order by k) from generate_series(1, i.indnatts) as k), ''),
	coalesce(pg_get_expr(i.indpred, i.indrelid), ''), coalesce(array_to_string(c.reloptions, ','), '')
	from pg_class t
	join pg_class c on c.relnamespace = t.relnamespace and c.relname = $2
	left join pg_index i on i.indexrelid = c.oid
	left join pg_am a on a.oid = c.relam
	where t.oid = to_regclass($1)`

// BuildClaimIndexes makes one attempt to build each of claimIndexes that claims does not hold
// valid, beside the daemon's claim writes: a create index concurrently takes a share update
// exclusive lock on claims, which no read or write of a claim waits on. The daemon starts it once
// it serves and tries it again after a failed attempt (internal/daemon's buildClaimIndexes); the
// test templates call it once after Migrate, so every clone holds the indexes, valid.
//
// It dials a connection of its own from a copy of the pool's configuration, with no tracer, since
// pgx's ConnConfig.Copy keeps the pool's, and closes it when it returns: a build can wait for
// hours, and a pooled connection held that long is one the claim writes and reads share. On it:
//
//  1. It takes pg.KeyClaimIndexBuild, session-level, with pg_try_advisory_lock. Where another session
//     holds it, it builds nothing and answers ErrClaimIndexBuildHeld; it never waits for the key.
//  2. It sets statement_timeout and lock_timeout to 0 on the session, and transaction_timeout too
//     where the server has that setting, through pg_settings, so a server before PostgreSQL 17
//     needs no other text.
//  3. For each index it reads the catalog (claimIndexRead), with claims and the index's name as
//     parameters. A valid index of claims of the parts the index declares is kept: nothing more is
//     sent for it. An index of claims of its name that is not valid, the leftover of a build that
//     stopped, is dropped with drop index concurrently, and then built. A name no relation holds is
//     built. Any other relation of the name, or a valid index whose parts differ, answers
//     ErrClaimIndexNameTaken, and nothing more is built.
//  4. It reads the catalog again after a build, and answers an error unless the index is now valid,
//     of the parts it declares.
//  5. It frees the key, then closes the connection.
//
// The build waits as long as the oldest snapshot does, with no lock bound. A bound would end a
// build whose last wait is for an old snapshot, which on a table of production's size leaves an
// INVALID index whose next try reads the whole heap twice again; with none, the build ends when
// that snapshot ends, which is also when vacuum can remove dead rows again. While it builds it
// holds off autovacuum and analyze of claims, and a later migration that alters claims waits behind
// it; the project's hold keeps a second daemon of the project off (ProjectLock). The end of ctx
// cancels the build's statement, since pgx sends the server a cancel when a statement's context
// ends, and the build leaves its index INVALID, which the next call drops and builds again.
//
// The way back from a release that builds an index here is `drop index concurrently if exists`
// of its name, claims_architect's and claims_release_stopped's today: an older release builds
// nothing and keeps any INVALID leftover a stopped build left.
func (s *Store) BuildClaimIndexes(ctx context.Context) error {
	config := s.pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pg.Dial(ctx, config, pg.ClassHold, s.pool.pg.Counts())
	if err != nil {
		return fmt.Errorf("store: dial the claim index build's connection: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	took, err := ReadOnly(ctx, conn, "store: take the claim index build's key", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		took, err := pg.TryLock(ctx, tx, pg.KeyClaimIndexBuild)
		if err != nil {
			return false, fmt.Errorf("store: take the claim index build's key: %w", err)
		}
		return took, nil
	})
	if err != nil {
		return err
	}
	if !took {
		return ErrClaimIndexBuildHeld
	}
	// The unlock frees the key before it answers, where a close returns before the server's session
	// has ended, so a call right after this one could still find the key held. An unlock that
	// fails leaves the key to the close: the server frees it as the session ends.
	defer func() {
		_, _ = ReadOnly(ctx, conn, "store: free the claim index build's key", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
			_, err := pg.Unlock(ctx, tx, pg.KeyClaimIndexBuild)
			return struct{}{}, err
		})
	}()
	if _, err := ReadOnly(ctx, conn, "store: lift the claim index build's timeouts", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		if _, err := tx.Exec(ctx, `select set_config(name, '0', false) from pg_settings
			where name in ('statement_timeout', 'lock_timeout', 'transaction_timeout')`); err != nil {
			return struct{}{}, fmt.Errorf("store: lift the claim index build's timeouts: %w", err)
		}
		return struct{}{}, nil
	}); err != nil {
		return err
	}
	for _, index := range claimIndexes {
		if err := buildClaimIndex(ctx, conn, index); err != nil {
			return err
		}
	}
	return nil
}

// buildClaimIndex builds index on conn unless the catalog holds it valid, of its parts (steps 3
// and 4 of BuildClaimIndexes).
func buildClaimIndex(ctx context.Context, conn *pg.Conn, index claimIndex) error {
	found, err := readClaimIndex(ctx, conn, index)
	if err != nil {
		return err
	}
	switch kept, err := found.judge(index); {
	case err != nil:
		return err
	case kept:
		return nil
	case found.described != "":
		if err := concurrently(ctx, conn, index.drop); err != nil {
			return fmt.Errorf("store: drop the INVALID leftover of %s: %w", index.name, err)
		}
	}
	if err := concurrently(ctx, conn, index.build); err != nil {
		return fmt.Errorf("store: build %s: %w", index.name, err)
	}
	built, err := readClaimIndex(ctx, conn, index)
	if err != nil {
		return err
	}
	switch kept, err := built.judge(index); {
	case err != nil:
		return err
	case !kept:
		return fmt.Errorf("store: %s is not valid after its build", index.name)
	}
	return nil
}

// concurrently sends statement, the build or the drop of an index of claimIndexes, on conn outside
// any transaction, where PostgreSQL alone runs a create index concurrently or a drop index
// concurrently.
func concurrently(ctx context.Context, conn *pg.Conn, statement string) error {
	_, err := conn.Exec(ctx, statement)
	return err
}

// claimIndexState is the relation of an index's name in the schema of claims, as claimIndexRead
// reads it. described is "" where no relation holds the name.
type claimIndexState struct {
	described                       string
	isIndex                         bool
	table                           string
	onClaims, valid                 bool
	method, key, predicate, options string
}

// readClaimIndex reads the relation of index's name on conn (claimIndexRead).
func readClaimIndex(ctx context.Context, conn *pg.Conn, index claimIndex) (claimIndexState, error) {
	return ReadOnly(ctx, conn, "store: read "+index.name+" in the catalog", func(ctx context.Context, tx pgx.Tx) (claimIndexState, error) {
		var state claimIndexState
		err := tx.QueryRow(ctx, claimIndexRead, "claims", index.name).Scan(&state.described, &state.isIndex, &state.table,
			&state.onClaims, &state.valid, &state.method, &state.key, &state.predicate, &state.options)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return claimIndexState{}, fmt.Errorf("store: read %s in the catalog: %w", index.name, err)
		}
		return state, nil
	})
}

// judge answers whether state keeps index: a valid index of claims of the parts index declares.
// Another relation of the name, or a valid index of claims whose parts differ, answers
// ErrClaimIndexNameTaken naming it and each part that differs. No relation of the name, and an
// index of claims of the name that is not valid, answer false and no error: index is to be built.
func (state claimIndexState) judge(index claimIndex) (bool, error) {
	switch {
	case state.described == "":
		return false, nil
	case !state.isIndex:
		return false, fmt.Errorf("%w: %s is no index of claims but %s; drop or rename it, and the daemon's next boot builds the index",
			ErrClaimIndexNameTaken, index.name, state.described)
	case !state.onClaims:
		return false, fmt.Errorf("%w: %s is no index of claims but an index of %s; drop or rename it, and the daemon's next boot builds the index",
			ErrClaimIndexNameTaken, index.name, state.table)
	case !state.valid:
		return false, nil
	}
	var differs []string
	for _, part := range []struct{ name, found, declared string }{
		{"access method", state.method, index.method},
		{"key", state.key, index.key},
		{"predicate", state.predicate, index.predicate},
		{"options", state.options, index.options},
	} {
		if part.found != part.declared {
			differs = append(differs, fmt.Sprintf("%s %q, not %q", part.name, part.found, part.declared))
		}
	}
	if len(differs) > 0 {
		return false, fmt.Errorf("%w: %s is a valid index of claims of %s; drop or rename it, and the daemon's next boot builds the index",
			ErrClaimIndexNameTaken, index.name, strings.Join(differs, ", "))
	}
	return true, nil
}
