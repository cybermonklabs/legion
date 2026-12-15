package sqlcheck

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestSchema is the schema that holds the tests' own tables: the base and state log. No migration
// writes it.
const TestSchema = "legion_test"

// pullRequestWriteSetting is the transaction-local setting under which a write of a pull request
// names what it is (record.MarkPullRequestWrite). This package cannot import record, whose tests
// import testpg, so it spells the name again, as the trigger below does.
const pullRequestWriteSetting = "legion.pull_request_write"

// putMark begins the mark record's own upsert takes under a caller that marked nothing; the number
// after it names the one write (record's markPut).
const putMark = "put:"

// putPullRequest is record's upsert of a pull request, by frame name: the frame above it is the
// caller a write under putMark is judged by.
const putPullRequest = module + "internal/record.(*Postgres).PutPullRequest"

// baseStateLog is the test schema's log of each write of a pull request's base or state that the
// database could not count as the engine's write path's, which a trigger on pull_requests writes.
// The trigger reads the write's own mark, the setting legion.pull_request_write, at the row:
//
//   - "move", the engine's one write path (workflow's putPullRequest), writes what it likes;
//   - "back", a caller that writes back a row it read, and "put:<n>", record's upsert under a
//     caller that marked nothing, may leave the base and the state as they stand and no more: a
//     write under either that inserts a row or moves either column is logged;
//   - no mark at all is a second writer, whatever it writes: every insert, and every update that
//     names either column, is logged. A SQL function, a trigger of another table, COPY and a
//     statement a test sends all reach the row this way, since the mark is of the transaction and
//     not of the statement's text.
//
// A shared fact may read the open pull requests on a base across trees (treelock.ProjectReadOfBase)
// because the engine's write path asks a merge-state read of a base it moves, and PutPullRequest's
// callers are held to that path (record's TestOnlyTheEngineWritePathCallsPutPullRequest). A second
// writer would move a pull request onto a base, or reopen it there, without that read.
//
// The log is in a schema of its own, so no test that reads the daemon's own schema sees it, and the
// write fence holds none of it. A write is kept once by its digest, since a long statement is past
// what a btree index holds.
const baseStateLog = `create schema legion_test;
create table legion_test.base_state_writes (digest text primary key, query text not null, mark text not null, moved boolean not null, op text not null);
create function legion_test.log_base_state_write() returns trigger language plpgsql as $$
declare mark text := coalesce(current_setting('legion.pull_request_write', true), '');
  moved boolean := tg_op <> 'UPDATE' or old.base is distinct from new.base or old.state is distinct from new.state;
begin
  if mark = 'move' or ((mark = 'back' or mark like 'put:%') and not moved) then
    return null;
  end if;
  insert into legion_test.base_state_writes (digest, query, mark, moved, op)
    values (md5(current_query() || mark), current_query(), mark, moved, tg_op) on conflict do nothing;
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

// sender is who sent one statement's text to one clone: the first function of the daemon's own
// code that sent it, and whether a test's own function sent it.
type sender struct {
	product string
	test    bool
}

// putCaller is the function that called record's upsert for one write under its own mark, and
// whether that function is the daemon's code rather than a test's.
type putCaller struct {
	function string
	product  bool
}

var (
	notesMu sync.Mutex
	// sentBy is who sent each statement Process traced, by the clone's database and the
	// statement's text: the database logs the text of a write it could not count as the engine's
	// (current_query()), and the trace says whether the daemon's code or a test sent that text.
	sentBy = map[string]map[string]sender{}
	// putBy is the caller of each write record's upsert made under its own mark, by the clone's
	// database and the mark, which names the one write.
	putBy = map[string]map[string]putCaller{}
)

// noteSent notes that the function from sent sql to the clone database names, from the daemon's
// code where product holds, else from a test.
func noteSent(database, sql, from string, product bool) {
	notesMu.Lock()
	defer notesMu.Unlock()
	if sentBy[database] == nil {
		sentBy[database] = map[string]sender{}
	}
	held := sentBy[database][sql]
	switch {
	case product && held.product == "":
		held.product = from
	case !product:
		held.test = true
	}
	sentBy[database][sql] = held
}

// notePut notes the caller of record's upsert whose statement named mark, the mark of its write,
// where args are the statement's arguments and the statement is record's markPut: the setting's
// name, the mark, and the two marks a caller sets.
func notePut(database string, args []any) {
	if len(args) != 4 || args[0] != pullRequestWriteSetting {
		return
	}
	mark, ok := args[1].(string)
	if !ok || !strings.HasPrefix(mark, putMark) {
		return
	}
	caller := upsertCaller()
	notesMu.Lock()
	defer notesMu.Unlock()
	if putBy[database] == nil {
		putBy[database] = map[string]putCaller{}
	}
	putBy[database][mark] = caller
}

// upsertCaller is the function of the daemon's module that called record's PutPullRequest on the
// stack of this goroutine, and whether it is the daemon's code: a test's fixture writes a row
// through the same upsert.
func upsertCaller() putCaller {
	pcs := make([]uintptr, 128)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	above := false
	for {
		frame, more := frames.Next()
		switch {
		case frame.Function == putPullRequest:
			above = true
		case above && strings.HasPrefix(frame.Function, module):
			return putCaller{function: strings.TrimPrefix(frame.Function, module), product: !strings.HasSuffix(frame.File, "_test.go")}
		}
		if !more {
			return putCaller{}
		}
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
//   - a write under the mark "back" that inserted a row or moved a base or a state: a caller that
//     writes a row back moved it;
//   - a write under record's own mark that did so, where the function that called record's upsert
//     is the daemon's code, or where no traced pool saw which function called it;
//   - a write under no mark, where the daemon's code sent its statement's text, or where no traced
//     pool saw anyone send it: a test's own fixture writes raw, and is not judged;
//   - a write under any other mark, which no writer sets.
//
// It forgets what the trace noted of the database, which the clone's test has ended with.
func BaseStateViolations(ctx context.Context, q querier) ([]string, error) {
	var database string
	if err := q.QueryRow(ctx, "select current_database()").Scan(&database); err != nil {
		return nil, fmt.Errorf("read the name of the database holding the log of pull_requests' base and state writes: %w", err)
	}
	rows, err := q.Query(ctx, "select query, mark, moved, op from legion_test.base_state_writes order by query, mark")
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
	sent, puts := sentBy[database], putBy[database]
	delete(sentBy, database)
	delete(putBy, database)
	notesMu.Unlock()
	const only = "only the engine's write path (workflow's putPullRequest) may insert a pull request or move its base or state"
	var violations []string
	for _, one := range written {
		statement := strings.Join(strings.Fields(one.query), " ")
		what := fmt.Sprintf("wrote a pull request's base or state (%s)", one.op)
		if one.moved {
			what = fmt.Sprintf("moved a pull request's base or state (%s)", one.op)
		}
		switch {
		case one.mark == "back":
			violations = append(violations, fmt.Sprintf("a caller that writes a pull request back as it read it (record.PullRequestWriteBack) %s with %q; %s", what, statement, only))
		case strings.HasPrefix(one.mark, putMark):
			caller, seen := puts[one.mark]
			switch {
			case !seen:
				violations = append(violations, fmt.Sprintf("record's PutPullRequest %s under its own mark %s, and no traced pool saw which function called it, with %q; %s", what, one.mark, statement, only))
			case caller.product:
				violations = append(violations, fmt.Sprintf("%s %s through record's PutPullRequest, under no mark of the engine's write path, with %q; %s", caller.function, what, statement, only))
			}
		case one.mark == "":
			from, seen := sent[one.query]
			switch {
			case from.product != "":
				violations = append(violations, fmt.Sprintf("%s %s under no mark of the engine's write path with %q; %s", from.product, what, statement, only))
			case !seen:
				violations = append(violations, fmt.Sprintf("a statement no traced pool saw sent %s under no mark of the engine's write path: %q; %s", what, statement, only))
			}
		default:
			violations = append(violations, fmt.Sprintf("a write under the mark %q, which no writer of the daemon sets, %s with %q", one.mark, what, statement))
		}
	}
	return violations, nil
}
