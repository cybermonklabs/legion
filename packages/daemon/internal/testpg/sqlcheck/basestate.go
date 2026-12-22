package sqlcheck

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestSchema holds the test-only write log. Its name must not match the build Job's database
// user, which would put it ahead of public on PostgreSQL's default search path.
const TestSchema = "legion_tree_audit"

// baseStateLog is the test schema's log of each write of a pull request's base or state that the
// database could not count as the engine's write path's, which a trigger on pull_requests writes.
// The trigger reads the kind of the write, which record's PutPullRequest names for its own upsert
// alone in the setting legion.pull_request_write (record.PullRequestWrite), at the row:
//
//   - "move", the engine's one write path (workflow's putPullRequest), and "put", a test's own
//     fixture, write what they like;
//   - "back", a caller that writes back a row it read, may leave the base and the state as they
//     stand and no more: a write under it that inserts a row or moves either column is logged;
//   - no kind at all is a second writer, whatever it writes: every insert, and every update that
//     names either column, is logged. A SQL function, a trigger of another table, COPY, a statement
//     a test sends and any statement of the transaction after PutPullRequest returned all reach the
//     row this way, since the kind is of the transaction for one statement and not of a text.
//
// Which function of the daemon's source may pass which kind, and that only PutPullRequest names
// one, is record's TestOnlyTheEngineWritePathCallsPutPullRequest and
// TestOnlyPutPullRequestNamesAPullRequestWrite. A shared fact may read the open pull requests on a
// base across trees (treelock.ProjectReadOfBase) because the engine's write path asks a
// merge-state read of a base it moves: a second writer would move a pull request onto a base, or
// reopen it there, without that read.
//
// The log is in a schema of its own, so no test that reads the daemon's own schema sees it, and the
// write fence holds none of it. A write is kept once by its digest, since a long statement is past
// what a btree index holds.
const baseStateLog = `create schema ` + TestSchema + `;
create table ` + TestSchema + `.base_state_writes (digest text primary key, query text not null, mark text not null, moved boolean not null, op text not null);
create function ` + TestSchema + `.log_base_state_write() returns trigger language plpgsql as $$
declare mark text := coalesce(current_setting('legion.pull_request_write', true), '');
  moved boolean := tg_op <> 'UPDATE' or old.base is distinct from new.base or old.state is distinct from new.state;
begin
  if mark in ('move', 'put') or (mark = 'back' and not moved) then
    return null;
  end if;
  if tg_op = 'UPDATE' and old.base is not distinct from new.base then
    if mark = 'left-end' and new.state in ('closed', 'merged') then
      return null;
    end if;
    if mark = 'left-reopen' and old.ended_while_left and not new.ended_while_left and new.state = 'open' then
      return null;
    end if;
  end if;
  insert into ` + TestSchema + `.base_state_writes (digest, query, mark, moved, op)
    values (md5(current_query() || mark), current_query(), mark, moved, tg_op) on conflict do nothing;
  return null;
end $$;
create trigger zz_test_base_state_writes after insert or update of base, state on pull_requests
  for each row execute function ` + TestSchema + `.log_base_state_write();`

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
	notesMu sync.Mutex
	// sentBy is who sent each statement Process traced, by the clone's database and the
	// statement's text: the first function of the daemon's own code that sent it, or "" where only
	// a test's own functions did. The database logs the text of a write it could not count as the
	// engine's (current_query()), and the trace says whether the daemon's code or a test sent it.
	sentBy = map[string]map[string]string{}
)

// noteSent notes that the function from sent sql to the clone database names, from the daemon's
// code where product holds, else from a test.
func noteSent(database, sql, from string, product bool) {
	notesMu.Lock()
	defer notesMu.Unlock()
	if sentBy[database] == nil {
		sentBy[database] = map[string]string{}
	}
	held, seen := sentBy[database][sql]
	switch {
	case product && held == "":
		sentBy[database][sql] = from
	case !seen:
		sentBy[database][sql] = ""
	}
}

// copyText is the statement pgx sends for a CopyFrom of data, as PostgreSQL's current_query()
// reads it: pgx's copyFrom.run builds it so.
func copyText(data pgx.TraceCopyFromStartData) string {
	columns := make([]string, len(data.ColumnNames))
	for i, name := range data.ColumnNames {
		columns[i] = pgx.Identifier{name}.Sanitize()
	}
	return fmt.Sprintf("copy %s ( %s ) from stdin binary;", data.TableName.Sanitize(), strings.Join(columns, ", "))
}

// BaseStateViolations reads the base and state log of the database q reaches and answers each write
// in it that it cannot count as the engine's write path's or a test's own:
//
//   - a write of the kind "back" that inserted a row or moved a base or a state: a caller that
//     writes a row back moved it;
//   - a write of no kind, where the daemon's code sent its statement's text, or where no traced
//     pool saw anyone send it: a test's own fixture writes raw, and is not judged;
//   - a write of any other kind, which no writer names.
//
// It forgets what the trace noted of the database, which the clone's test has ended with.
func BaseStateViolations(ctx context.Context, q querier) ([]string, error) {
	var database string
	if err := q.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		return nil, fmt.Errorf("read the name of the database holding the log of pull_requests' base and state writes: %w", err)
	}
	rows, err := q.Query(ctx, "select query, mark, moved, op from "+TestSchema+".base_state_writes order by query, mark")
	if err != nil {
		return nil, fmt.Errorf("read the log of pull_requests' base and state writes: %w", err)
	}
	type write struct {
		query, mark, op string
		moved           bool
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (write, error) {
		var one write
		err := row.Scan(&one.query, &one.mark, &one.moved, &one.op)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the log of pull_requests' base and state writes: %w", err)
	}
	notesMu.Lock()
	sent := sentBy[database]
	delete(sentBy, database)
	notesMu.Unlock()
	const only = "only the engine's write path (workflow's putPullRequest) may insert a pull request or move its base or state"
	var violations []string
	for _, one := range written {
		statement := strings.Join(strings.Fields(one.query), " ")
		what := fmt.Sprintf("wrote a pull request's base or state (%s)", one.op)
		if one.moved {
			what = fmt.Sprintf("moved a pull request's base or state (%s)", one.op)
		}
		switch one.mark {
		case "back":
			violations = append(violations, fmt.Sprintf("a caller that writes a pull request back as it read it (record.PullRequestWriteBack) %s with %q; %s", what, statement, only))
		case "":
			from, seen := sent[one.query]
			switch {
			case from != "":
				violations = append(violations, fmt.Sprintf("%s %s outside record's PutPullRequest, under no kind of write, with %q; %s", from, what, statement, only))
			case !seen:
				violations = append(violations, fmt.Sprintf("a statement no traced pool saw sent %s outside record's PutPullRequest, under no kind of write: %q; %s", what, statement, only))
			}
		default:
			violations = append(violations, fmt.Sprintf("a write of the kind %q, which no writer of the daemon names, %s with %q", one.mark, what, statement))
		}
	}
	return violations, nil
}
