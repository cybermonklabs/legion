package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// projectVisibilitiesStatement reads each project's key, its visibility, the id of the newest of
// its events that state its visibility (project.created, project.access_changed), 0 for none, and
// its GitHub repositories as Dispatch counts them (api's projectsNameRepositoryQuery): its default
// repository and each repository one of its issues names as its own, the two every issue of the
// project resolves to (refs.IssueRepository), each once, in lower case and in order. Both columns
// hold lower case already (projects_default_repo's check, parseIssueRepo); lower() keeps a row an
// older write left from escaping a store that holds each repository in lower case. It reads no
// repo_projects: no Dispatch code writes or reads that table now, and INFRA-8501 drops it.
//
// An event of those two types is its project's by its project_key: their writers (the project
// create, access.appendProjectChange) name the project alone, and events_one_owner (migration 0027)
// admits no issue or document beside a project_key, so that key is the owner the outbox orders the
// event's sends by (events_outbox_owner). Each project's newest is one backward read of its range
// of events_project_visibility (migration 20261220003939), an index of the events of those two
// types alone, so the read takes a few index pages for each project and no page of the log's
// other events. Its issues are read through their indexes and their heap, so what it reads of them
// from storage is at most that heap and those indexes: the heap of issues was 3,962 pages on the
// corpus of production's counts (migration 20261217081055), 2.72 s at 0.687 ms a page.
const projectVisibilitiesStatement = `
	select p.key, p.visibility, coalesce(stated.id, 0),
		array(
			select lower(p.default_repo) where p.default_repo is not null
			union
			select lower(i.repo) from issues i where i.project_key = p.key and i.repo is not null
			order by 1
		)
	from projects p
	left join lateral (
		select e.id from events e
		where e.project_key = p.key and e.type in ('project.created', 'project.access_changed')
		order by e.id desc
		limit 1
	) stated on true
	order by p.key`

// The bounds of the snapshot's transaction (readProjectVisibilities), which end it within the 5 s
// every transaction of the server keeps:
//   - projectVisibilitiesTransactionTimeout is its transaction_timeout, which ends the whole
//     transaction;
//   - projectVisibilitiesStatementTimeout is the statement_timeout of its read;
//   - projectVisibilitiesClientMargin puts the client's deadline that far past the transaction
//     bound, at 5 s, so PostgreSQL's own timer ends the read first and the client reads its error;
//   - projectVisibilitiesRollbackTimeout bounds the rollback of a read that failed, on a context
//     the read's own deadline does not end.
//
// A read they end, or whose lock the 1 ms lock_timeout refuses, as a migration's hold of a table it
// reads is, stores no snapshot that run, and telemetry.Run reads again after its retry pause.
const (
	projectVisibilitiesTransactionTimeout = 4500 * time.Millisecond
	projectVisibilitiesStatementTimeout   = 3500 * time.Millisecond
	projectVisibilitiesClientMargin       = 500 * time.Millisecond
	projectVisibilitiesRollbackTimeout    = 500 * time.Millisecond
)

// projectVisibilitiesBegin is the begin of the snapshot's transaction with its bounds armed: one
// query of the simple protocol, which pgx sends for a begin query that carries no argument
// (pgx.TxOptions.BeginQuery), so they hold before the read is parsed, and the parse's lock of each
// table it reads is a try. transaction_timeout is set to 0 first: PostgreSQL leaves running the
// timer a session default armed at the begin when a positive value replaces it, and arms one anew
// only from 0.
var projectVisibilitiesBegin = strings.Join([]string{
	"begin isolation level repeatable read read only",
	"set local transaction_timeout = 0",
	"set local transaction_timeout = " + strconv.FormatInt(projectVisibilitiesTransactionTimeout.Milliseconds(), 10),
	store.StatementTimeoutSetting(projectVisibilitiesStatementTimeout),
	"set local lock_timeout = 1",
}, "; ")

// projectVisibilities is the boot snapshot the event store's runner stores (telemetry.Run): each
// project's visibility with the id of the newest of its visibility events, and its repositories,
// read in one REPEATABLE READ, READ ONLY transaction, so each visibility is the one its event id
// left. The id is the project's own, not the log's newest: event ids are not commit order, so a
// change of P's visibility in flight as the read runs can hold an id below one the read sees, and a
// snapshot stamped with the log's newest id would outrank that change when it lands. Each write of
// a project's visibility takes the project's lock (access.LockForAccessWrite) before it takes its
// event's id, so P's visibility events commit in id order, and every change of P the read did not
// see carries an id above P's.
func projectVisibilities(pool *store.Pool) func(context.Context) ([]telemetry.Visibility, error) {
	return func(ctx context.Context) ([]telemetry.Visibility, error) {
		return readProjectVisibilities(ctx, pool, projectVisibilitiesStatement)
	}
}

// readProjectVisibilities runs statement, which answers projectVisibilitiesStatement's columns, in
// the snapshot's bounded transaction (projectVisibilitiesBegin).
func readProjectVisibilities(ctx context.Context, pool *store.Pool, statement string) ([]telemetry.Visibility, error) {
	ctx, cancel := context.WithTimeout(ctx, projectVisibilitiesTransactionTimeout+projectVisibilitiesClientMargin)
	defer cancel()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the read of each project's visibility: %w", err)
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), projectVisibilitiesRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	rows, err := tx.Query(ctx, statement)
	if err != nil {
		return nil, fmt.Errorf("read each project's visibility: %w", err)
	}
	visibilities, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (telemetry.Visibility, error) {
		var visibility telemetry.Visibility
		var id int64
		if err := row.Scan(&visibility.Project, &visibility.Visibility, &id, &visibility.Repositories); err != nil {
			return telemetry.Visibility{}, err
		}
		visibility.EventID = uint64(id)
		return visibility, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read each project's visibility: %w", err)
	}
	return visibilities, tx.Commit(ctx)
}
