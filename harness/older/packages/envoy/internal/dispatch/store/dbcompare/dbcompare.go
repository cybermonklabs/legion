// Package dbcompare is what two Dispatch databases are compared with, in the store's tests and
// outside them: pg_dump's schema-only dump of each, the diff of two dumps, and the tables a
// comparison of their rows reads. It also runs PostgreSQL's clients (Client), and hands each the
// password of a database's URL in its environment, never in its arguments, which every user of
// the machine can read.
package dbcompare

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pgdsn"
)

// RestrictKey is the key every dump here takes. PostgreSQL 18's pg_dump opens a plain dump with
// `\restrict <key>` and closes it with `\unrestrict <key>`, which keep psql from running a
// meta-command a crafted dump could carry, and it draws a random key on each run when none is
// given: two dumps of one schema would then differ on those two lines. A fixed key leaves them
// equal.
const RestrictKey = "dispatchtest"

// Command is a run of one of PostgreSQL 18's client programs (pg_dump, pg_restore, psql): Program,
// found on PATH; Args, its arguments; DatabaseURL, the URL of the database it reaches, or "" for
// none; Stdin, its standard input, or nil for none; and Shown, what an error names the run by, since
// an error prints neither the URL nor an argument.
type Command struct {
	Program, Shown, DatabaseURL string
	Args                        []string
	Stdin                       io.Reader
}

// Client runs c, as command builds it, and answers its standard output. An error names the run by
// c.Shown and holds the program's standard error, which names the server and the database, never
// an argument. Where the program is not on PATH the error wraps exec.LookPath's *exec.Error.
func Client(ctx context.Context, c Command) (string, error) {
	run, err := command(ctx, c)
	if err != nil {
		return "", err
	}
	var stdout, stderr bytes.Buffer
	run.Stdout, run.Stderr = &stdout, &stderr
	if err := run.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", c.Program, c.Shown, err, stderr.String())
	}
	return stdout.String(), nil
}

func command(ctx context.Context, c Command) (*exec.Cmd, error) {
	program, err := exec.LookPath(c.Program)
	if err != nil {
		return nil, fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	args, password, given := c.Args, "", false
	if c.DatabaseURL != "" {
		var bare string
		if bare, password, given, err = pgdsn.WithoutPassword(c.DatabaseURL); err != nil {
			return nil, fmt.Errorf("%s %s: %w", c.Program, c.Shown, err)
		}
		args = append(slices.Clip(args), "--dbname="+bare)
	}
	run := exec.CommandContext(ctx, program, args...)
	run.Stdin = c.Stdin
	if given {
		environment := run.Environ()
		if slices.ContainsFunc(environment, func(entry string) bool { return strings.HasPrefix(entry, "PGSERVICE=") }) {
			return nil, fmt.Errorf("%s %s: refused a Postgres URL: a URL password and PGSERVICE cannot be used together (the URL is not printed)", c.Program, c.Shown)
		}
		run.Env = append(environment, "PGPASSWORD="+password)
	}
	return run, nil
}

// Dump is pg_dump's dump of the database databaseURL names, taken with args and RestrictKey,
// through Client. An error names the run by args, which hold no URL.
func Dump(ctx context.Context, databaseURL string, args ...string) (string, error) {
	return Client(ctx, Command{
		Program:     "pg_dump",
		Shown:       strings.Join(args, " ") + " of the database",
		DatabaseURL: databaseURL,
		Args:        append([]string{"--restrict-key=" + RestrictKey}, args...),
	})
}

// SchemaDump is pg_dump's --schema-only dump of the database databaseURL names (Dump). A pg_dump
// older than the server refuses to dump it, and the error carries pg_dump's message.
func SchemaDump(ctx context.Context, databaseURL string) (string, error) {
	return Dump(ctx, databaseURL, "--schema-only")
}

// SchemaDiffLines is how many lines of a schema diff a failure prints before it counts the rest.
const SchemaDiffLines = 40

// SchemaDiff is the unified diff of two schema dumps, with three lines of context, cut after
// SchemaDiffLines lines with the count of the lines it left out; "" when the dumps are equal. It
// prints each line only one side holds, under that side's sign, so an added column names its own
// line: the first differing line alone would name the column before it, which gains a comma.
func SchemaDiff(before, after string) string {
	if before == after {
		return ""
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        dumpLines(before),
		B:        dumpLines(after),
		FromFile: "before",
		ToFile:   "after",
		Context:  3,
	})
	if err != nil {
		return fmt.Sprintf("the dumps differ, and their diff failed: %v", err)
	}
	if diff == "" {
		// dumpLines reads a text with and without its last line end as the same lines.
		return "the dumps differ only in the line end after their last line\n"
	}
	lines := strings.SplitAfter(strings.TrimSuffix(diff, "\n"), "\n")
	if len(lines) <= SchemaDiffLines {
		return diff
	}
	return strings.Join(lines[:SchemaDiffLines], "") + fmt.Sprintf("… and %d more lines\n", len(lines)-SchemaDiffLines)
}

// dumpLines is a dump's lines, each with its line end, as difflib reads them: SplitLines adds a line
// end to the last line, so the dump's own last one is taken off first, as text.UnifiedDiff does.
func dumpLines(dump string) []string {
	if dump == "" {
		return nil
	}
	return difflib.SplitLines(strings.TrimSuffix(dump, "\n"))
}

// comparedTables lists every table a comparison reads: each table (relkind r) and each partitioned
// table (p) of every schema UserSchema admits. A partition counts as a table of its own, since the
// catalog lists it as one and its digest then names the partition that differs. Its rows are read
// through its parent as well, as a select from the parent reads them, so a difference in them is
// named twice and never missed.
func comparedTables() string {
	return `select c.oid::regclass::text
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	where ` + ComparedRelations()
}

// ComparedRelations is the filter of pg_class c and pg_namespace n that picks the tables a
// comparison reads (TableNames).
func ComparedRelations() string {
	return `c.relkind in ('r', 'p') and ` + UserSchema("n.nspname")
}

// UserSchema is the condition that schema, an SQL expression of a schema's name, names a schema
// that is no system schema: every schema but information_schema and those named pg_*, which
// Postgres reserves for its own (pg_catalog, pg_toast and the temporary schemas).
func UserSchema(schema string) string {
	return schema + " <> 'information_schema' and " + schema + " !~ '^pg_'"
}

// GraphHistoryWindow is the window of graph_tuples in which the facts of one subject and one
// predicate are one history (GraphFactPosition).
const GraphHistoryWindow = "window graph_history as (partition by from_kind, from_id, kind)"

// GraphFactPosition is, in a select from graph_tuples that ends in GraphHistoryWindow, what a
// comparison of two databases reads a fact by in place of its seq: its position in its history. It
// is null in a history that holds anything but values of attributes and supertags that no event
// wrote, whose facts are compared by seq. A migration that inserts such values from a select
// numbers them in the order that it reads the rows, and two databases that hold the same rows can
// hold them in another order.
const GraphFactPosition = `case
	when bool_and(from_kind in ('attribute', 'supertag') and to_kind = 'value' and source_event = 0) over graph_history
	then row_number() over (graph_history order by seq)
end`

// TableNames is every table a comparison reads, in name order.
func TableNames(ctx context.Context, q pgmigrate.Querier) ([]string, error) {
	listed, err := q.Query(ctx, comparedTables())
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	tables, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	slices.Sort(tables)
	return tables, nil
}
