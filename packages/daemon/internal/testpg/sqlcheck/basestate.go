package sqlcheck

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// BaseStateWriter is the one function of the daemon that may send a statement that changes a pull
// request's base or state, by frame name: record's PutPullRequest, whose upsert writes a row whole.
// A shared fact may read the open pull requests on a base across trees
// (treelock.ProjectReadOfBase) because the engine's one write path that moves a base or reopens a
// pull request asks a merge-state read of it (workflow's putPullRequest), and PutPullRequest's
// callers are held to that path (record's TestOnlyTheEngineWritePathCallsPutPullRequest). A second
// writer of either column would move a pull request onto a base, or reopen it there, without that
// read.
const BaseStateWriter = "internal/record.(*Postgres).PutPullRequest"

// TestSchema is the schema that holds the tests' own tables: the base and state log. No migration
// writes it.
const TestSchema = "legion_test"

// baseStateLog is the test schema's log of each statement that writes a pull request's base or
// state, as PostgreSQL read it (current_query()), which a trigger on pull_requests writes: every
// insert, and every update that names either column, whatever the values it writes. A second
// writer that sets a column to what it already holds is a second writer still, and the walk this
// replaces failed it whatever the value. It is in a schema of its own, so no test that reads the
// daemon's own schema sees it, and the write fence holds none of it. A text is kept once, by its
// digest: a long text is past what a btree index holds.
const baseStateLog = `create schema legion_test;
create table legion_test.base_state_writes (digest text primary key, query text not null);
create function legion_test.log_base_state_write() returns trigger language plpgsql as $$
begin
  insert into legion_test.base_state_writes (digest, query) values (md5(current_query()), current_query())
    on conflict do nothing;
  return null;
end $$;
create trigger zz_test_base_state_writes after insert or update of base, state on pull_requests
  for each row execute function legion_test.log_base_state_write();`

// execer runs a statement, as a pool does.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// InstallBaseStateLog adds the base and state log to the database e reaches: testpg.Main adds it to
// its template, so every clone carries it.
func InstallBaseStateLog(ctx context.Context, e execer) error {
	if _, err := e.Exec(ctx, baseStateLog); err != nil {
		return fmt.Errorf("add the log of pull_requests' base and state writes: %w", err)
	}
	return nil
}

var (
	writersMu sync.Mutex
	// writers is the daemon's functions that sent each text naming pull_requests on a pool
	// Process traces, by text.
	writers = map[string]map[string]bool{}
)

// noteWriter notes that the daemon's function sender sent sql.
func noteWriter(sql, sender string) {
	writersMu.Lock()
	defer writersMu.Unlock()
	if writers[sql] == nil {
		writers[sql] = map[string]bool{}
	}
	writers[sql][sender] = true
}

// BaseStateViolations reads the base and state log of the database q reaches and answers each
// statement in it that a function of the daemon other than BaseStateWriter sent, with the
// function. A statement that no traced pool sent from the daemon's code (a test's fixture, or a
// pool the tests open without Process) is not judged.
func BaseStateViolations(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.Query(ctx, "select query from legion_test.base_state_writes order by query")
	if err != nil {
		return nil, fmt.Errorf("read the log of pull_requests' base and state writes: %w", err)
	}
	queries, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the log of pull_requests' base and state writes: %w", err)
	}
	writersMu.Lock()
	defer writersMu.Unlock()
	var violations []string
	for _, query := range queries {
		for _, sender := range slices.Sorted(maps.Keys(writers[query])) {
			if sender != BaseStateWriter {
				violations = append(violations, fmt.Sprintf("%s changed a pull request's base or state with %q; only %s may",
					sender, strings.Join(strings.Fields(query), " "), BaseStateWriter))
			}
		}
	}
	return violations, nil
}
