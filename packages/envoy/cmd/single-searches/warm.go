//go:build testhooks

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// connections is the size of the pool: a search by meaning over every project uses up to five at once.
const connections = 6

// keepConnections makes the pool hold the same connections for the whole run.
func keepConnections(config *pgxpool.Config, size int32) {
	config.MaxConns, config.MinConns = size, size
	config.MaxConnLifetime, config.MaxConnLifetimeJitter, config.MaxConnIdleTime = 24*time.Hour, 0, 24*time.Hour
}

// holdAll takes every connection of the pool, each by a transaction, and answers the transactions and their backends. A connection
// taken by Acquire would be closed when it is given back.
func holdAll(t *testing.T, ctx context.Context, pool *store.Pool) ([]pgx.Tx, []int32) {
	held, backends := make([]pgx.Tx, pool.Config().MaxConns), make([]int32, pool.Config().MaxConns)
	for i := range held {
		held[i], backends[i] = hold(t, ctx, pool)
	}
	return held, backends
}

func hold(t *testing.T, ctx context.Context, pool *store.Pool) (pgx.Tx, int32) {
	waits, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tx, err := pool.Begin(waits)
	if err != nil {
		t.Fatalf("open the connections to warm: %s", code(err))
	}
	// A test that fails here would else wait for ever for its pool to close.
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	// A session that sits idle in a transaction is ended after store.IdleTransactionTimeout, and a slow search on another one can take longer.
	if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		t.Fatalf("open the connections to warm: %s", code(err))
	}
	var backend int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("open the connections to warm: %s", code(err))
	}
	return tx, backend
}

// warm lets each connection of the pool serve each search once while every other connection is held, so no other one can take it, and a
// search by meaning does the helpers' work itself. A connection's first search reads in the parts and indexes of the tables, which the
// later ones have at hand. A search that runs into a limit can lose its connection, and the one that takes its place gets one more turn.
// It answers the backends, and how many ran a statement in every search of their turn. It stops at until.
func warm(t *testing.T, ctx context.Context, watch *pgx.Conn, pool *store.Pool, searches []func(), until time.Time) (backends []int32, served int) {
	held, backends := holdAll(t, ctx, pool)
	for i := range held {
		for range 2 {
			_ = held[i].Rollback(ctx)
			ran := 0
			for _, search := range searches {
				if time.Now().After(until) {
					break
				}
				before := lastStatement(t, ctx, watch, backends[i])
				search()
				if lastStatement(t, ctx, watch, backends[i]).After(before) {
					ran++
				}
			}
			backend := backends[i]
			held[i], backends[i] = hold(t, ctx, pool)
			if backends[i] != backend {
				continue
			}
			if ran == len(searches) {
				served++
			}
			break
		}
	}
	for _, tx := range held {
		_ = tx.Rollback(ctx)
	}
	return backends, served
}

// lastStatement answers when the backend began its last statement, and no time at all for one that has ended.
func lastStatement(t *testing.T, ctx context.Context, watch *pgx.Conn, backend int32) (at time.Time) {
	err := watch.QueryRow(ctx, `select coalesce(query_start, backend_start) from pg_stat_activity where pid = $1`, backend).Scan(&at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the connections to warm: %s", code(err))
	}
	return at
}
