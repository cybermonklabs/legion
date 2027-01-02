package graphcensus

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest/facts"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const walkPlanBlocksPerDocument = 500

type walkPlanRead struct {
	name, table, index string
	statement          explaintest.Statement
}

func TestTheBackfillsWalksReadOnlyTheirBatch(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedWalkPlan(t, pool, 16)

	blocks, err := readBlockRows(ctx, database, "")
	if err != nil {
		t.Fatalf("read the first block batch: %v", err)
	}
	gotBlocks := make([]string, 0, len(blocks))
	for _, row := range blocks {
		gotBlocks = append(gotBlocks, row.address)
	}
	requireFirstBatch(t, "the block batch", gotBlocks, walkKeys(t, pool, `
		select node_id from document_blocks where node_kind is null order by node_id limit $1`))

	refs, err := readBlockRefRows(ctx, database, []any{"", "", "", ""})
	if err != nil {
		t.Fatalf("read the first block reference batch: %v", err)
	}
	gotRefs := make([]string, 0, len(refs))
	for _, row := range refs {
		gotRefs = append(gotRefs, row.address+" "+row.kind+" "+row.toKind+" "+row.toID)
	}
	requireFirstBatch(t, "the block reference batch", gotRefs, walkKeys(t, pool, `
		select from_node || ' ' || kind || ' ' || to_kind || ' ' || to_id from block_refs where node_kind is null
		order by from_node, kind, to_kind, to_id limit $1`))

	keys := explaintest.NewIndexKeys(pool)
	for _, walk := range []walkPlanRead{{
		name:      "the block batch",
		table:     "document_blocks",
		index:     "document_blocks_naming_no_node",
		statement: explaintest.Statement{SQL: BlockRowsStatement, Args: []any{"", backfillBatch, graphstore.NoEvent}},
	}, {
		name:      "the block reference batch",
		table:     "block_refs",
		index:     "block_refs_naming_no_node",
		statement: explaintest.Statement{SQL: BlockRefRowsStatement, Args: []any{"", "", "", "", backfillBatch, graphstore.NoEvent}},
	}} {
		t.Run(walk.index, func(t *testing.T) {
			ctx := testwait.Context(t)
			dropped := []explaintest.Statement{{SQL: "drop index " + walk.index}}
			for _, mode := range explaintest.PlanCacheModes {
				reads := relationReads(t, keys, explaintest.ExplainAfter(t, ctx, pool, nil, walk.statement, mode, "json"), walk.table, walk.index)
				switch {
				case len(reads.unprobed) > 0 || reads.probeLoops == 0:
					t.Errorf("%s under %s reads %s other than from its cursor through %s:\n  %s\nplan:\n%s", walk.name, mode, walk.table, walk.index,
						strings.Join(slices.Concat(reads.unprobed, reads.probed), "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, walk.statement, mode, "text"))
				case reads.rows > backfillBatch:
					t.Errorf("%s under %s reads %.0f rows of %s, want one batch, %d at most:\n  %s\nplan:\n%s", walk.name, mode, reads.rows, walk.table,
						backfillBatch, strings.Join(reads.probed, "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, walk.statement, mode, "text"))
				default:
					t.Logf("%s under %s reads %.0f rows of %s:\n  %s", walk.name, mode, reads.rows, walk.table, strings.Join(reads.probed, "\n  "))
				}

				control := relationReads(t, keys, explaintest.ExplainAfter(t, ctx, pool, dropped, walk.statement, mode, "json"), walk.table, walk.index)
				if len(control.unprobed) == 0 || control.rows <= backfillBatch {
					t.Errorf("%s with %s dropped, the control, reads %.0f rows of %s under %s, so the check cannot tell a read of every row from a batch:\n%s",
						walk.name, walk.index, control.rows, walk.table, mode, explaintest.ExplainAfter(t, ctx, pool, dropped, walk.statement, mode, "text"))
				} else {
					t.Logf("%s with %s dropped under %s reads %.0f rows of %s and fails the check, as the control must:\n  %s",
						walk.name, walk.index, mode, control.rows, walk.table, strings.Join(control.unprobed, "\n  "))
				}
			}
		})
	}
}

const heldBlockRefGuardAsItStood = `exists (select 1 from graph_nodes block
		where block.kind = 'block' and block.id = r.from_node
			and block.state <> 'gone')`

func TestTheHeldBlockRefReadProbesEachRowsBlockNode(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedWalkPlan(t, pool, 4)
	if _, err := pool.Exec(ctx, `alter table graph_nodes set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("keep autovacuum from analyzing graph_nodes during the test: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze graph_nodes`); err != nil {
		t.Fatalf("analyze graph_nodes before the block nodes: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'block', d.node_id, 'block', 'project', 'live', '{}'::jsonb, now(), '{"kind":"system","id":"walk-plan"}'::jsonb, 0
		from document_blocks d join artifacts a on a.id = d.artifact_id where a.project_key = 'BWK'
	`); err != nil {
		t.Fatalf("write a node for every block: %v", err)
	}
	batch, err := readBlockRefRows(ctx, database, []any{"", "", "", ""})
	if err != nil || len(batch) != backfillBatch {
		t.Fatalf("read the first block reference batch: %d rows, %v", len(batch), err)
	}
	keys := make([][]string, 5)
	for _, row := range batch {
		for i, value := range []string{row.artifactID, row.blockID, row.kind, row.toKind, row.toID} {
			keys[i] = append(keys[i], value)
		}
	}
	args := []any{keys[0], keys[1], keys[2], keys[3], keys[4]}
	control := strings.Replace(HeldBlockRefRowsStatement, blockNodeStands("r"), heldBlockRefGuardAsItStood, 1)
	if control == HeldBlockRefRowsStatement {
		t.Fatalf("the control is the statement itself: the guard was not found in it")
	}
	indexKeys := explaintest.NewIndexKeys(pool)
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainAfter(t, ctx, pool, nil, explaintest.Statement{SQL: HeldBlockRefRowsStatement, Args: args}, mode, "json")
		answered := explaintest.Nodes(t, plan)[0].Rows
		nodes := relationReads(t, indexKeys, plan, "graph_nodes", "graph_nodes_pkey")
		refs := relationReads(t, indexKeys, plan, "block_refs", "block_refs_pkey")
		if answered != backfillBatch || nodes.rows > backfillBatch || refs.rows > backfillBatch {
			t.Errorf("the held read under %s answered %.0f rows and read %.0f of graph_nodes and %.0f of block_refs, want %d, at most %d and at most %d:\n%s",
				mode, answered, nodes.rows, refs.rows, backfillBatch, backfillBatch, backfillBatch,
				explaintest.ExplainAfter(t, ctx, pool, nil, explaintest.Statement{SQL: HeldBlockRefRowsStatement, Args: args}, mode, "text"))
		} else {
			t.Logf("the held read under %s reads %.0f rows of graph_nodes and %.0f of block_refs", mode, nodes.rows, refs.rows)
		}
		stood := relationReads(t, indexKeys, explaintest.ExplainAfter(t, ctx, pool, nil, explaintest.Statement{SQL: control, Args: args}, mode, "json"), "graph_nodes", "graph_nodes_pkey")
		if stood.rows <= backfillBatch {
			t.Errorf("the held read with its guard as it stood, the control, reads %.0f rows of graph_nodes under %s, so this test cannot tell a read of every block node from one per row:\n%s",
				stood.rows, mode, explaintest.ExplainAfter(t, ctx, pool, nil, explaintest.Statement{SQL: control, Args: args}, mode, "text"))
		} else {
			t.Logf("the held read with its guard as it stood under %s reads %.0f rows of graph_nodes, as the control must", mode, stood.rows)
		}
	}
}

func TestTheWalkOfTheDocumentsReadsTheNodesOfItsStepAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := database.Pool
	const documents, step = 3000, 1000
	seedWalkedIssues(t, database, 1, nil)
	seedWalkedDocuments(t, database, documents, nil, nil)
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze artifacts, graph_nodes`); err != nil {
		t.Fatalf("analyze the walked tables: %v", err)
	}
	read := objectKinds[slices.IndexFunc(objectKinds, func(kind objectKind) bool { return kind.kind == graphstore.KindArtifact })].read
	unbounded := strings.Replace(read, documentStepNodes, "", 1)
	if unbounded == read {
		t.Fatal("the control is the statement itself: the bounds of the nodes were not found in it")
	}
	keys := explaintest.NewIndexKeys(pool)
	byIndex, joinedWhole := "set local enable_seqscan = off", "set local enable_nestloop = off"
	nodesRead := func(sql string, settings ...string) (planReads, string) {
		plan := explaintest.AnalyzedPlanUnder(t, ctx, pool, sql, settings,
			fmt.Sprintf("WALK-10001/%d", 10000+documents-step), backfillBatch, fmt.Sprintf("WALK-10001/%d", 10000+documents))
		return relationReads(t, keys, plan, "graph_nodes", "graph_nodes_pkey"), explaintest.Outline(t, plan)
	}
	for _, settings := range [][]string{{byIndex}, {byIndex, joinedWhole}} {
		if reads, plan := nodesRead(read, settings...); reads.rows > step || len(reads.unprobed) > 0 {
			t.Errorf("under %q a step of %d documents reads %.0f nodes, and %q by no key, want those of its own documents by their key:\n%s", settings, step, reads.rows, reads.unprobed, plan)
		}
	}
	if reads, plan := nodesRead(unbounded, byIndex, joinedWhole); reads.rows < documents {
		t.Errorf("without its bounds, the control, a step of %d documents reads %.0f nodes, want all %d, so this test cannot tell the two apart:\n%s", step, reads.rows, documents, plan)
	}
}

const orphanedDocumentNodeAsJoins = `n.state <> 'gone'
		and not exists (select 1 from artifacts a where a.ref_key = n.id)
		and exists (select 1 from issues i where i.key = split_part(n.id, '/', 1))`

func TestAStepOfTheOrphanWalkProbesTheRowOfEachOfItsNodes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := database.Pool
	const issues, documents, step, orphans = 1000, 3000, 1000, 2
	seedWalkedIssues(t, database, issues, []int{})
	seedWalkedDocuments(t, database, documents, nil, []int{documents - step + 1, documents})
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze artifacts, graph_nodes, issues`); err != nil {
		t.Fatalf("analyze the walked tables: %v", err)
	}
	asJoins := strings.Replace(orphanedDocumentStep, orphanedDocumentNode("n"), orphanedDocumentNodeAsJoins, 1)
	if asJoins == orphanedDocumentStep {
		t.Fatal("the control is the statement itself: its condition was not found in it")
	}
	keys := explaintest.NewIndexKeys(pool)
	byIndex, joinedWhole := "set local enable_seqscan = off", "set local enable_nestloop = off"
	stepRead := func(sql string, settings ...string) (rows, parents planReads, unprobed []string, plan string) {
		read := explaintest.AnalyzedPlanUnder(t, ctx, pool, sql, settings,
			fmt.Sprintf("WALK-10001/%d", 10000+documents-step), fmt.Sprintf("WALK-10001/%d", 10000+documents))
		nodes := relationReads(t, keys, read, "graph_nodes", "graph_nodes_pkey")
		rows, parents = relationReads(t, keys, read, "artifacts", "artifacts_ref_key_key"), relationReads(t, keys, read, "issues", "issues_pkey")
		return rows, parents, slices.Concat(nodes.unprobed, rows.unprobed, parents.unprobed), explaintest.Outline(t, read)
	}
	for _, settings := range [][]string{{byIndex}, {byIndex, joinedWhole}} {
		if rows, parents, unprobed, plan := stepRead(orphanedDocumentStep, settings...); rows.probeLoops != step || parents.probeLoops != orphans || len(unprobed) > 0 {
			t.Errorf("under %q a step of %d nodes, %d of them orphaned, probes artifacts %.0f times and issues %.0f times, and reads %q by no key, want the row of each node and the issue of each orphaned one:\n%s",
				settings, step, orphans, rows.probeLoops, parents.probeLoops, unprobed, plan)
		}
	}
	if rows, _, _, plan := stepRead(asJoins, byIndex, joinedWhole); rows.rows < documents-orphans {
		t.Errorf("as joins, the control, a step of %d nodes reads %.0f rows of artifacts, want all %d, so this test cannot tell the two apart:\n%s", step, rows.rows, documents-orphans, plan)
	}
}

func TestTheBackfillAnalyzesTheColumnsItsWalksReadBy(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	document := seedPreStoreDocument(t, database, "only")
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'only', $2, 'issue', 'CORE-' || 1, 'mentions', 1)
	`, document.artifactID, document.refKey+"#only"); err != nil {
		t.Fatalf("write a block reference naming no node: %v", err)
	}
	facts.LetRowsDiffer(t, database.Pool)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select key, '{"kind":"user","id":"alice"}', 'A remark.' from issues where project_key = 'CORE'
	`); err != nil {
		t.Fatalf("write a comment naming no node: %v", err)
	}
	analyzed := func() int {
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stats
			where schemaname = current_schema() and attname = 'node_kind'
			  and tablename in ('document_blocks', 'block_refs', 'comments')
		`).Scan(&count); err != nil {
			t.Fatalf("read the statistics of node_kind: %v", err)
		}
		return count
	}
	if before := analyzed(); before != 0 {
		t.Fatalf("node_kind has statistics on %d of the three tables before the backfill, so this test cannot tell the backfill's analysis from another's", before)
	}
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if after := analyzed(); after != 3 {
		t.Errorf("node_kind has statistics on %d of the three tables after the backfill, want 3", after)
	}
}

func seedWalkPlan(t *testing.T, pool *store.Pool, documents int) {
	t.Helper()
	ctx := context.Background()
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"seed project BWK", `insert into projects (key, name, default_assignee) values ('BWK', 'Backfill walks', 'alice')`, nil},
		{"seed the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'BWK-' || i, 'BWK', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(1, $1::int) i`, []any{documents}},
		{"seed each issue's document", `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select key, 'BWK', 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from issues where project_key = 'BWK'`, nil},
		{"write the block rows naming no node", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'b' || k, a.ref_key || '#b' || k, 'paragraph', '', 'Block ' || k, 1, now()
			from artifacts a cross join generate_series(1, $1::int) k
			where a.project_key = 'BWK'`, []any{walkPlanBlocksPerDocument}},
		{"write a block reference naming no node out of each block", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select d.artifact_id, d.block_id, d.node_id, 'issue', a.issue_key, 'mentions', 1
			from document_blocks d join artifacts a on a.id = d.artifact_id
			where a.project_key = 'BWK'`, nil},
	} {
		if _, err := pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze document_blocks, block_refs, artifacts, issues`); err != nil {
		t.Fatalf("analyze the walked tables: %v", err)
	}
}

func walkKeys(t *testing.T, pool *store.Pool, query string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), query, backfillBatch)
	if err != nil {
		t.Fatalf("read the seeded keys: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the seeded keys: %v", err)
	}
	return keys
}

func requireFirstBatch(t *testing.T, batch string, got, want []string) {
	t.Helper()
	if len(want) != backfillBatch {
		t.Fatalf("the seed holds %d rows for %s, want at least %d", len(want), batch, backfillBatch)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s answered %d rows, want the first %d in the walk's order:\n got %q\nwant %q", batch, len(got), len(want), got, want)
	}
}
