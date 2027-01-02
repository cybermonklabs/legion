package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func statementsWith(recorder *storetest.StatementRecorder, part string) int {
	return len(slices.DeleteFunc(recorder.Statements(), func(sql string) bool { return !strings.Contains(sql, part) }))
}

func seedWalkedIssues(t *testing.T, database *store.Store, issues int, withoutNode []int) {
	t.Helper()
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"the project", `insert into projects (key, name, default_assignee) values ('WALK', 'Walked', 'alice')`, nil},
		{"the issues' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select 'issue', 'WALK-' || n, 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'WALK'
			from generate_series(10001, 10000 + $1::int) n where n - 10000 <> all($2::int[])`, []any{issues, withoutNode}},
		{"the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'WALK-' || n, 'WALK', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(10001, 10000 + $1::int) n`, []any{issues}},
	} {
		if _, err := database.Pool.Exec(context.Background(), step.sql, step.args...); err != nil {
			t.Fatalf("seed %s: %v", step.what, err)
		}
	}
}

func seedWalkedDocuments(t *testing.T, database *store.Store, documents int, withoutNode, withoutRow []int) {
	t.Helper()
	for _, step := range []struct {
		what, sql string
		without   []int
	}{
		{"the documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'WALK-10001', 'WALK', n::text, n::text, 'file', '{"kind":"user","id":"alice"}'
			from generate_series(10001, 10000 + $1::int) n where n - 10000 <> all(coalesce($2::int[], '{}'))`, withoutRow},
		{"the documents' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select 'artifact', 'WALK-10001/' || n, 'artifact', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'WALK'
			from generate_series(10001, 10000 + $1::int) n where n - 10000 <> all(coalesce($2::int[], '{}'))`, withoutNode},
	} {
		if _, err := database.Pool.Exec(context.Background(), step.sql, documents, step.without); err != nil {
			t.Fatalf("seed %s: %v", step.what, err)
		}
	}
}

func walkedDocuments(numbers ...int) []string {
	var ids []string
	for _, number := range numbers {
		ids = append(ids, fmt.Sprintf("WALK-10001/%d", number))
	}
	return ids
}

func TestTheWalkForRowsThatOweANodePassesABoundedNumberInEachStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const walkRows, rows = 10, 30
	owing := []int{1, walkRows, walkRows + 1, 2 * walkRows}
	seedWalkedIssues(t, database, rows, owing)
	seedWalkedDocuments(t, database, rows, owing, nil)

	for _, walk := range []struct{ kind, id, read string }{
		{graphstore.KindIssue, "WALK-%d", "from issues i"},
		{graphstore.KindArtifact, "WALK-10001/%d", "from artifacts a"},
	} {
		kind := objectKinds[slices.IndexFunc(objectKinds, func(kind objectKind) bool { return kind.kind == walk.kind })]
		kind.walkRows = walkRows
		var want []string
		for _, number := range owing {
			want = append(want, fmt.Sprintf(walk.id, 10000+number))
		}
		for _, limit := range []int{1, 2, 3, backfillBatch} {
			statements := &storetest.StatementRecorder{}
			traced := storetest.TracedStore(t, database, statements)
			var got []string
			for after := kind.start; ; {
				nodes, err := readObjectNodes(ctx, traced, kind, after, limit)
				if err != nil {
					t.Fatalf("read the rows of kind %s with no node, %d at a time: %v", walk.kind, limit, err)
				}
				for _, node := range nodes {
					got = append(got, node.ID)
				}
				if len(nodes) < limit {
					break
				}
				after = nodes[len(nodes)-1].ID
			}
			if !slices.Equal(got, want) {
				t.Errorf("%d at a time, the walk of kind %s found %v with no node, want %v", limit, walk.kind, got, want)
			}
			if reads := statementsWith(statements, walk.read); limit == backfillBatch && reads != rows/walkRows {
				t.Errorf("the walk over %d rows of kind %s read them in %d statements, want one for each %d", rows, walk.kind, reads, walkRows)
			}
		}
		if remaining, err := countUnmarked(ctx, database, kind); err != nil || remaining != int64(len(owing)) {
			t.Errorf("counted %d rows of kind %s with no node, %v; want %d", remaining, walk.kind, err, len(owing))
		}
	}
}

func TestTheWalkForOrphanedDocumentNodesPassesABoundedNumberInEachStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const walkRows, rows = 10, 30
	seedWalkedIssues(t, database, 1, []int{})
	seedWalkedDocuments(t, database, rows, nil, []int{1, 10, 11, 15, 20, 21, 30})
	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes set state = 'gone' where kind = 'artifact' and id = 'WALK-10001/10015'`); err != nil {
		t.Fatalf("state the node of a removed document gone: %v", err)
	}
	orphaned := walkedDocuments(10001, 10010, 10011, 10020, 10021, 10030)
	for _, read := range []struct{ limit, statements int }{{1, 1}, {2, 1}, {3, 2}, {6, 3}, {7, 3}} {
		statements := &storetest.StatementRecorder{}
		got, err := orphanedDocumentNodes(t.Context(), storetest.TracedStore(t, database, statements).Pool, read.limit, walkRows)
		if want := orphaned[:min(read.limit, len(orphaned))]; err != nil || !slices.Equal(got, want) {
			t.Errorf("the first %d orphaned nodes are %v (%v), want %v", read.limit, got, err, want)
		}
		if reads := statementsWith(statements, orphanedDocumentStep); reads != read.statements {
			t.Errorf("the walk over %d nodes for the first %d orphaned ones read them in %d statements, want %d of %d nodes each",
				rows, read.limit, reads, read.statements, walkRows)
		}
	}
}

type interruptedQueries struct {
	store.Queryer
	statements int
	interrupt  func(statement int)
}

func (q *interruptedQueries) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.statements++
	q.interrupt(q.statements)
	return q.Queryer.Query(ctx, sql, args...)
}

func (q *interruptedQueries) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.statements++
	q.interrupt(q.statements)
	return q.Queryer.QueryRow(ctx, sql, args...)
}

func TestANodeOrphanedBehindTheWalksPlaceIsTheNextWalksToFind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const walkRows, rows, statements = 10, 30, 7
	seedWalkedIssues(t, database, 1, []int{})
	seedWalkedDocuments(t, database, rows, nil, []int{1, 10, 11, 20, 21, 30})
	before := walkedDocuments(10001, 10010, 10011, 10020, 10021, 10030)
	behindAndAhead := walkedDocuments(10001, 10010, 10011, 10020, 100255, 10030)
	after := walkedDocuments(10001, 100055, 10011, 10020, 100255, 10030)
	for changedBefore, want := range map[int][]string{1: after, 2: after, 3: behindAndAhead, 4: behindAndAhead, 5: behindAndAhead, 6: behindAndAhead, statements: before} {
		t.Run(fmt.Sprintf("changed before statement %d", changedBefore), func(t *testing.T) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			walk := &interruptedQueries{Queryer: tx, interrupt: func(statement int) {
				if statement != changedBefore {
					return
				}
				if _, err := tx.Exec(ctx, `
					with cured as (
						update graph_nodes set state = 'gone' where kind = 'artifact' and id in ('WALK-10001/10010', 'WALK-10001/10021')
					)
					insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
					select 'artifact', added.id, 'artifact', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'WALK'
					from (values ('WALK-10001/100055'), ('WALK-10001/100255')) added (id)
				`); err != nil {
					t.Fatalf("cure two orphaned nodes and add two: %v", err)
				}
			}}
			if got, err := orphanedDocumentNodes(ctx, walk, rows, walkRows); err != nil || !slices.Equal(got, want) {
				t.Errorf("the walk found %v (%v), want %v", got, err, want)
			}
			if walk.statements < changedBefore {
				t.Fatalf("the walk ended after %d statements, so nothing changed under it", walk.statements)
			}
			whole, err := tx.Query(ctx, `select n.id from graph_nodes n where n.kind = 'artifact' and `+orphanedDocumentNode("n")+` order by n.id`)
			if err != nil {
				t.Fatalf("read the orphaned nodes in one statement: %v", err)
			}
			stand, err := pgx.CollectRows(whole, pgx.RowTo[string])
			if err != nil || !slices.Equal(stand, after) {
				t.Fatalf("one statement finds %v (%v), want %v", stand, err, after)
			}
			if got, err := orphanedDocumentNodes(ctx, tx, rows, walkRows); err != nil || !slices.Equal(got, stand) {
				t.Errorf("the next walk found %v (%v), want the %v that one statement finds", got, err, stand)
			}
		})
	}
}
