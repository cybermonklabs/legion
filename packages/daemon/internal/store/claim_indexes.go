package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type claimIndex struct {
	name                            string
	build, drop                     string
	method, key, predicate, options string
}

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
}, {
	name:      "claims_live_token",
	build:     `create index concurrently if not exists claims_live_token on claims (project, token collate "C") with (deduplicate_items = off) where not over and octet_length(token) > 0`,
	drop:      `drop index concurrently if exists claims_live_token`,
	method:    "btree",
	key:       "project, token",
	predicate: "((NOT over) AND (octet_length(token) > 0))",
	options:   "deduplicate_items=off",
}, {
	name:      "claims_over_issue",
	build:     `create index concurrently if not exists claims_over_issue on claims (project, issue, token collate "C") with (deduplicate_items = off) where over and octet_length(token) > 0`,
	drop:      `drop index concurrently if exists claims_over_issue`,
	method:    "btree",
	key:       "project, issue, token",
	predicate: "(over AND (octet_length(token) > 0))",
	options:   "deduplicate_items=off",
}, {
	name:      "claims_over_tree",
	build:     `create index concurrently if not exists claims_over_tree on claims (project, tree, token collate "C") with (deduplicate_items = off) where over and octet_length(token) > 0`,
	drop:      `drop index concurrently if exists claims_over_tree`,
	method:    "btree",
	key:       "project, tree, token",
	predicate: "(over AND (octet_length(token) > 0))",
	options:   "deduplicate_items=off",
}}

var ErrClaimIndexBuildHeld = errors.New("store: another session holds the claim index build's advisory key, so this attempt builds nothing")

var ErrClaimIndexNameTaken = errors.New("store: another relation holds the name of an index of claims the daemon builds")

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

func concurrently(ctx context.Context, conn *pg.Conn, statement string) error {
	_, err := conn.Exec(ctx, statement)
	return err
}

type claimIndexState struct {
	described                       string
	isIndex                         bool
	table                           string
	onClaims, valid                 bool
	method, key, predicate, options string
}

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
