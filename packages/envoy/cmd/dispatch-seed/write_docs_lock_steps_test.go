package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestTheSeedsDocumentWriteTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeedLockFixture(t)
	f.run.plan.projects = []projectPlan{{Key: seedLockProject}}
	f.run.bands = map[string]int{}

	t.Run("the write takes no owner row", func(t *testing.T) {
		index := f.nextDocument()
		holder, release := beginSeedLockHolder(t, f.database)
		var open bool
		if err := holder.QueryRow(ctx,
			`select closed_at is null from issues where key = $1 for no key update`, seedLockIssue).Scan(&open); err != nil {
			t.Fatalf("hold the issue's row: %v", err)
		}
		pid, done := f.startDocument(t, index)
		f.requireUnblocked(t, holder, pid, done, "the issue's owner row",
			"the seed takes no owner row; a write that takes one after its fence or its node rows takes the owner out of the order")
		release()
		f.requireDocumentWritten(t, index)
	})

	holdTable := func(table string) func(*testing.T, pgx.Tx, int) {
		return func(t *testing.T, holder pgx.Tx, _ int) {
			t.Helper()
			if _, err := holder.Exec(ctx, "lock table "+table+" in share mode"); err != nil {
				t.Fatalf("hold the writes of %s: %v", table, err)
			}
		}
	}
	steps := []struct {
		name, table, statement string
		hold                   func(t *testing.T, holder pgx.Tx, index int)
	}{
		{"the document's node", "graph_nodes", "insert into graph_nodes (", holdTable("graph_nodes")},
		{"the document's tuples", "graph_tuples", "with written as (", holdTable("graph_tuples")},
		{"the document's row", "artifacts", "insert into artifacts (", holdTable("artifacts")},
		{"the revision fence", "document_block_versions",
			"with copied as ( delete from pg_temp.artifact_versions_copied returning * ), written as ( insert into artifact_versions (",
			holdTable("document_block_versions")},
		{"the block nodes", "graph_nodes", "insert into graph_nodes (", f.holdBlockNode},
		{"the block rows", "document_blocks", "insert into document_blocks (", holdTable("document_blocks")},
		{"the tuple append", "graph_tuples", "with written as (", f.holdIndexTuple},
	}
	tables := make([]string, len(steps))
	for position, step := range steps {
		tables[position] = step.table
	}
	for at, step := range steps {
		t.Run("the write waits at "+step.name+" holding only the steps before it", func(t *testing.T) {
			index := f.nextDocument()
			holder, release := beginSeedLockHolder(t, f.database)
			step.hold(t, holder, index)
			pid, done := f.startDocument(t, index)
			f.waitForHolder(t, []pgx.Tx{holder}, pid, done, "the document write")
			running := strings.TrimSpace(seedLockStatement(t, f.database, pid))
			locked := seedLockWrites(t, f.database, pid)
			t.Logf("held at %s, the document write waits on: %s", step.name, running)
			t.Logf("held at %s, the document write holds write locks on: %v", step.name, locked)
			if !strings.HasPrefix(running, step.statement) {
				t.Errorf("the document write held at %s waits on %q, which is not the statement that takes it (%q)", step.name, running, step.statement)
			}
			for position, other := range steps {
				written := slices.Contains(tables[:at+1], other.table)
				switch has := slices.Contains(locked, other.table); {
				case position < at && !has:
					t.Errorf("the document write held at %s holds no lock on %s (it holds %v): it reached %s before %s, an earlier step",
						step.name, other.table, locked, step.name, other.name)
				case position > at && has && !written:
					t.Errorf("the document write held at %s already holds a lock on %s (it holds %v): it took %s, a later step, before %s",
						step.name, other.table, locked, other.name, step.name)
				}
			}
			release()
			requireSeedLockCommitted(t, done)
			f.requireDocumentWritten(t, index)
			storetest.RequireNoMarkedCause(t, f.database, "the seed's document write held at "+step.name)
		})
	}
}

func (f *seedLockFixture) holdBlockNode(t *testing.T, holder pgx.Tx, index int) {
	t.Helper()
	holdNewSeedLockNode(t, holder, graphstore.Node{
		Kind: refs.BlockNodeKind, ID: f.documentRefKey(index) + "#" + firstParagraphBlock, Supertag: refs.BlockSupertag,
		Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
		MadeAt: baseTime, MadeBy: seedAuthor, SourceEvent: graphstore.NoEvent,
	})
}

func (f *seedLockFixture) holdIndexTuple(t *testing.T, holder pgx.Tx, index int) {
	t.Helper()
	ctx := context.Background()
	document := f.run.plan.documents[index]
	node := graphstore.ArtifactNode(f.documentRefKey(index), f.run.plan.projects[document.Project].Key, "", seedAuthor, baseTime)
	before := 2
	if node.Project != "" || len(node.Parties) > 0 {
		before++
	}
	var next int64
	if err := holder.QueryRow(ctx, `
		select coalesce(pg_sequence_last_value(pg_get_serial_sequence('graph_tuples', 'seq')::regclass), 0) + 1
	`).Scan(&next); err != nil {
		t.Fatalf("read the next seq of graph_tuples: %v", err)
	}
	if _, err := holder.Exec(ctx, `
		insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, 'held', 'held', 'held', 'held', 'held', $2, $3::jsonb, 0, true)
	`, next+int64(before), baseTime, seedActor); err != nil {
		t.Fatalf("hold the seq of the block index's first tuple: %v", err)
	}
}

func (f *seedLockFixture) documentRefKey(index int) string {
	document := f.run.plan.documents[index]
	return graphstore.ArtifactRefKey(f.run.plan.issues[document.Issue].Key, f.run.plan.projects[document.Project].Key, "", document.Slug)
}

func (f *seedLockFixture) nextDocument() int {
	f.batches++
	f.run.plan.documents = append(f.run.plan.documents, documentPlan{
		ID:   fmt.Sprintf("5eed0000-0000-4000-9000-%012d", f.batches),
		Slug: fmt.Sprintf("seed-lock-document-%d", f.batches), Issue: 0, Project: 0,
		Versions: 1, Chain: -1,
	})
	return len(f.run.plan.documents) - 1
}

func (f *seedLockFixture) startDocument(t *testing.T, index int) (uint32, chan error) {
	t.Helper()
	ctx := context.Background()
	var pid int64
	if err := f.run.database.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend the seed runs on: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- f.run.inTransaction(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return f.run.writeDocument(ctx, tx, index)
		})
	}()
	return uint32(pid), done
}

// seedLockWrites leaves RowShareLock out: a node's stamp locks its item's row for key share before the item is written.
func seedLockWrites(t *testing.T, database *store.Store, pid uint32) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select distinct c.relname::text from pg_locks l
		join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.granted and c.relkind in ('r', 'p') and l.mode not in ('AccessShareLock', 'RowShareLock')
		order by 1`, pid)
	if err != nil {
		t.Fatalf("read the tables backend %d has written: %v", pid, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables backend %d has written: %v", pid, err)
	}
	return tables
}

func (f *seedLockFixture) requireDocumentWritten(t *testing.T, index int) {
	t.Helper()
	document := f.run.plan.documents[index].ID
	var rows, named, stated int
	if err := f.database.Pool.QueryRow(context.Background(), `
		select count(*),
		       count(*) filter (where exists (
		           select 1 from graph_nodes n where n.kind = b.node_kind and n.id = b.node_address)),
		       count(*) filter (where exists (
		           select 1 from graph_tuples t
		           where t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = $2))
		from document_blocks b where b.artifact_id = $1::uuid
	`, document, refs.TupleInDocument).Scan(&rows, &named, &stated); err != nil {
		t.Fatalf("read back the blocks of document %s: %v", document, err)
	}
	if rows != blocksPerLatestVersion || named != rows || stated != rows {
		t.Errorf("the write left document %s with %d block rows, %d naming a node of the store and %d with an in_document tuple, want %d of each",
			document, rows, named, stated, blocksPerLatestVersion)
	}
}
