package record

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// A connection can read string literals with standard_conforming_strings off: a DSN option, a role
// or database default, or a server connection a pooler hands on with a session setting another
// client left. With it off, a backslash is an escape in a plain '…' literal, so doubling the quotes
// of a value does not keep a backslash before a quote from ending the literal early.
var backslashValues = []string{
	"plain",
	"it's",
	`back\slash`,
	`\`,
	`a backslash before a quote: \'`,
	injectedValue,
}

// injectedValue ends a quote-doubled literal early where a backslash escapes: the rest of it runs as
// SQL, sets legion.injected on the session, and comments out the closing quote.
const injectedValue = `\' || set_config($$legion.injected$$, $$ran$$, false) --`

// injectedKind does the same inside the pause clause's list of kinds: it closes the list and the
// held kinds' group, so the clause stays well formed, and comments out the rest of the line.
const injectedKind = `\') or set_config($$legion.injected$$, $$ran$$, false) = $$ran$$) --`

func connWithConformingStrings(t *testing.T, st *store.Store, setting string) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	config := st.Pool().Config().ConnConfig.Copy()
	config.Tracer = nil
	config.RuntimeParams["standard_conforming_strings"] = setting
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect with standard_conforming_strings %s: %v", setting, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if got := conn.PgConn().ParameterStatus("standard_conforming_strings"); got != setting {
		t.Fatalf("the connection reads standard_conforming_strings %q, want %q", got, setting)
	}
	return conn
}

func injectedOn(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	var injected string
	if err := conn.QueryRow(context.Background(), `select coalesce(current_setting('legion.injected', true), '')`).Scan(&injected); err != nil {
		t.Fatalf("read legion.injected: %v", err)
	}
	return injected
}

func TestAValueTheStoreWritesAsALiteralReadsAsItselfWhateverTheConnectionQuotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	for _, setting := range []string{"on", "off"} {
		t.Run("standard_conforming_strings "+setting, func(t *testing.T) {
			conn := connWithConformingStrings(t, st, setting)
			for _, value := range backslashValues {
				statement := "select " + sqlText(value)
				var got string
				if err := conn.QueryRow(ctx, statement).Scan(&got); err != nil || got != value {
					t.Errorf("%s read %q, %v; want %q", statement, got, err, value)
				}
				if injected := injectedOn(t, conn); injected != "" {
					t.Fatalf("%s ran SQL from inside the value: legion.injected is %q", statement, injected)
				}
			}
		})
	}
}

func TestAPauseHoldsARowOfAKindItNamesWhateverTheConnectionQuotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	_, _, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is down", At: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC),
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) {
			return store.PauseRow{}, errors.New("this project has no claim to stop")
		}})
	must(t, err)
	statement := `select count(*) from (values ('LEGION', $1::text, '{}'::jsonb)) as outbox(project, kind, payload)
		where ` + pauseFreeClause([]pauseHold{{kind: OutboxKind(injectedKind)}, {kind: OutboxKindSupervise, op: SuperviseOp(injectedKind)}})
	for _, setting := range []string{"on", "off"} {
		t.Run("standard_conforming_strings "+setting, func(t *testing.T) {
			conn := connWithConformingStrings(t, st, setting)
			var free int
			if err := conn.QueryRow(ctx, statement, injectedKind).Scan(&free); err != nil || free != 0 {
				t.Errorf("the paused project's row of the kind %q is free %d times, %v; want 0, the pause holds it: %s", injectedKind, free, err, statement)
			}
			if injected := injectedOn(t, conn); injected != "" {
				t.Errorf("the pause clause ran SQL from inside a kind: legion.injected is %q: %s", injected, statement)
			}
		})
	}
}

// sqlTextLiteral is a literal that sqlText wrote: E'…', each quote and backslash doubled.
var sqlTextLiteral = regexp.MustCompile(`\bE'(?:[^']|'')*'`)

var statementParameter = regexp.MustCompile(`\$([0-9]+)`)

// bindSQLTextLiterals is statement with each literal that sqlText wrote bound as a parameter instead,
// numbered after the statement's own, and the values those parameters take.
func bindSQLTextLiterals(statement string) (string, []string) {
	last := 0
	for _, found := range statementParameter.FindAllStringSubmatch(statement, -1) {
		if n, err := strconv.Atoi(found[1]); err == nil && n > last {
			last = n
		}
	}
	var values []string
	bound := sqlTextLiteral.ReplaceAllStringFunc(statement, func(literal string) string {
		value := strings.ReplaceAll(strings.ReplaceAll(literal[2:len(literal)-1], `''`, `'`), `\\`, `\`)
		values = append(values, value)
		return "$" + strconv.Itoa(last+len(values)) + "::text"
	})
	return bound, values
}

// genericPlanScans plans statement in a generic plan (EXPLAIN (GENERIC_PLAN), which plans it with
// no parameter values) on a copy of outbox that keeps only the index index, with sequential scans
// off, so that the planner takes index wherever it can prove the statement may use it. It answers
// the plan's scans of outbox, and rolls back what it dropped.
func genericPlanScans(t *testing.T, st *store.Store, statement, index string) []pgplan.Node {
	t.Helper()
	ctx := context.Background()
	conn := connWithConformingStrings(t, st, "on")
	var version int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil || version < 160000 {
		t.Fatalf("the server's version number is %d (%v); EXPLAIN (GENERIC_PLAN) needs 160000 or later", version, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `select c.relname::text, coalesce(con.conname::text, '') from pg_index i
		join pg_class c on c.oid = i.indexrelid
		left join pg_constraint con on con.conindid = i.indexrelid and con.conrelid = i.indrelid
		where i.indrelid = 'outbox'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	type outboxIndex struct{ name, constraint string }
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (outboxIndex, error) {
		var found outboxIndex
		err := row.Scan(&found.name, &found.constraint)
		return found, err
	})
	if err != nil || !slices.ContainsFunc(indexes, func(found outboxIndex) bool { return found.name == index }) {
		t.Fatalf("the indexes of outbox are %v (%v), want %s among them", indexes, err, index)
	}
	for _, other := range indexes {
		if other.name == index {
			continue
		}
		drop := "drop index " + pgx.Identifier{other.name}.Sanitize()
		if other.constraint != "" {
			drop = "alter table outbox drop constraint " + pgx.Identifier{other.constraint}.Sanitize() + " cascade"
		}
		if _, err := tx.Exec(ctx, drop); err != nil {
			t.Fatalf("%s: %v", drop, err)
		}
	}
	if _, err := tx.Exec(ctx, `select set_config('enable_seqscan', 'off', true)`); err != nil {
		t.Fatal(err)
	}
	results, err := conn.PgConn().Exec(ctx, `explain (generic_plan, format json) `+statement).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("PostgreSQL returned no single generic plan (%v): %+v\n%s", err, results, statement)
	}
	var scans []pgplan.Node
	for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, results[0].Rows[0][0])) {
		if node.Relation == "outbox" {
			scans = append(scans, node)
		}
	}
	return scans
}

// The pause clause and the lifecycle kind list write outbox kinds as literals (sqlText), not as
// bound parameters, because the statements they are in use the partial indexes outbox_pause_due and
// outbox_project_kind_due. The planner uses a partial index only where it can prove that the
// statement's WHERE clause implies the index's predicate, and in a generic plan a parameter has no
// value to prove it with. Each case plans the store's statement as it is and with each such
// literal bound as a parameter: the first plan must use the index, and the second must not.
func TestThePartialOutboxIndexesServeTheirKindsOnlyAsLiterals(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	for _, c := range []struct {
		name, index string
		statement   builtSQL
	}{
		{"the rows a pause holds", "outbox_pause_due", pauseHeldRowsSQL},
		{"the held rows of the lifecycle lane", "outbox_project_kind_due", heldRowsSQL},
	} {
		t.Run(c.name, func(t *testing.T) {
			literal := string(c.statement)
			bound, values := bindSQLTextLiterals(literal)
			if len(values) == 0 {
				t.Fatalf("the statement holds no literal that sqlText wrote, so the case compares nothing: %s", literal)
			}
			uses := func(scans []pgplan.Node) bool {
				return slices.ContainsFunc(scans, func(node pgplan.Node) bool { return node.Index == c.index })
			}
			asLiterals := genericPlanScans(t, st, literal, c.index)
			asParameters := genericPlanScans(t, st, bound, c.index)
			t.Logf("with the kinds as literals, the generic plan scans outbox by %v", asLiterals)
			t.Logf("with the kinds as parameters %q, the generic plan scans outbox by %v", values, asParameters)
			if !uses(asLiterals) {
				t.Errorf("with the kinds as literals, the generic plan does not use %s: %v", c.index, asLiterals)
			}
			if uses(asParameters) {
				t.Errorf("with the kinds as parameters, the generic plan still uses %s, so the literals are not needed: %v", c.index, asParameters)
			}
		})
	}
}
