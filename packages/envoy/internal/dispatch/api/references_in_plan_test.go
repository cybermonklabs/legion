package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The references read's in statement (refs' linksInQuery) leaves the issue's own nodes out of the
// nodes that link into them by an anti-join, under each plan-cache mode (explaintest's
// PlanCacheModes), and that anti-join reads only the own nodes that are no block. Over the seed of
// TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks (seedLinkedInto), its plan,
// read by EXPLAIN (ANALYZE, BUFFERS), holds a join node of join type Anti whose condition names
// the own relation's columns, x.kind and x.id, and no node whose filter holds
// `ROW(...) <> ALL ((InitPlan n).col1)`: a test of each row against an array of the own nodes.
// Each such anti-join reads targets under alias x, the own relation, through a scan whose Filter
// names every block kind (ownBlockKinds), and no Sort and no Hash between that scan and the join,
// the join's inner side, holds more rows than the issue's own nodes that are no block
// (ownNonBlockNodes): here the issue and its 41 documents, 42 of the 2,042 targets.
//
// That test costs rows × own nodes: Postgres does not hash an array an InitPlan reads, so it
// compares each row with the own nodes in turn, here each of the 500 rows the statement groups its
// 10,000 links into, one for each source and kind, with the 2,042 rows of targets, and each of the
// 10,000 link rows themselves before the statement grouped its links. A bound on the read's time
// alone cannot fail on a fast machine, as the times oneRowPerNode's comment gives show; the plan
// shows which form the statement takes on any machine. An anti-join over every target sorts or
// hashes the own blocks too, which no row of the statement matches: the 235 ms Sort of 51,842 rows,
// 50,040 of them blocks, that linksInQuery's comment gives for a copy at production's size. Here
// it sorts or hashes 2,042 rows where 42 do, too few to time, so the plan is the proof here too.
//
// The statement is the one the server builds and binds (referencesInStatement), explained as the
// planner plans it for the server, with no setting of its own (explaintest.ExplainBuffered). Both
// plans are printed in text form.
//
// Negative controls: with the array put back in oneRowPerNode,
// `not (row(f.node_kind, f.node_id) = any(array(select row(x.kind, x.id) from targets x)))` in the
// in statement, the plan holds no anti-join, and the Nested Loop that names the source of each
// grouped row filters by `ROW("*SELECT* 1".from_kind, CASE ... END) <> ALL ((InitPlan n).col1)`
// under each mode, so the test fails naming that filter. With the in statement's anti-join put
// back to every target, `not exists (select 1 from targets x where x.kind = f.node_kind and
// x.id = f.node_id)` as the whole of its test, the scan of targets x under each mode's Hash Anti
// Join filters by no block kind, and the join's Hash holds all 2,042 targets, so the test fails
// naming that scan and that Hash under each mode.
func TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedInto(t)
	in := referencesInStatement(t, ctx, seed)
	nonBlock := ownNonBlockNodes(t, ctx, seed)
	t.Logf("the issue's own nodes that are no block: %d", nonBlock)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the in statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, seed.store.Pool, in, mode, "text"))
		var antiJoins int
		var arrayFilters, innerSides []string
		nodes := explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, seed.store.Pool, in, mode, "json"))
		for at, node := range nodes {
			conditions := node.HashCond + " " + node.MergeCond + " " + node.JoinFilter
			if node.JoinType == "Anti" && ownKind.MatchString(conditions) && ownID.MatchString(conditions) {
				antiJoins++
				innerSides = append(innerSides, ownSideFaults(nodes, at, nonBlock)...)
			}
			for _, filter := range [...]struct{ label, text string }{{"Filter", node.Filter}, {"Join Filter", node.JoinFilter}} {
				if arrayOfOwnNodes.MatchString(filter.text) {
					arrayFilters = append(arrayFilters, "  "+node.String()+": "+filter.label+": "+filter.text)
				}
			}
		}
		if antiJoins == 0 {
			t.Errorf("under %s the in statement's plan holds no anti-join node whose condition names x.kind and x.id, the own nodes' columns", mode)
		}
		if len(arrayFilters) > 0 {
			t.Errorf("under %s the in statement's plan tests each link row against an array of the own nodes:\n%s",
				mode, strings.Join(arrayFilters, "\n"))
		}
		if len(innerSides) > 0 {
			t.Errorf("under %s the in statement's anti-join over the own nodes reads more than the %d own nodes that are no block:\n%s",
				mode, nonBlock, strings.Join(innerSides, "\n"))
		}
	}
}

// ownSideFaults is each fault of the own nodes' side of the anti-join at position at of nodes,
// Nodes' answer: the scan of targets under alias x below it, outside any subplan of its own, must
// filter out every block kind (ownBlockKinds), and no Sort and no Hash between that scan and the
// join may hold more than nonBlock rows, the own nodes that are no block. A join that reads no
// such scan is a fault too, since nothing of it is then held.
func ownSideFaults(nodes []explaintest.Node, at int, nonBlock int64) []string {
	join := nodes[at].String() + " (join type " + nodes[at].JoinType + ")"
	var faults []string
	scans := 0
	for _, below := range explaintest.Subtree(nodes, at) {
		scan := nodes[below]
		if scan.CTE != "targets" || scan.Alias != "x" || scan.Subplan != nodes[at].Subplan {
			continue
		}
		scans++
		var unnamed []string
		for _, kind := range ownBlockKinds {
			if !regexp.MustCompile(`\b` + kind + `\b`).MatchString(scan.Filter) {
				unnamed = append(unnamed, kind)
			}
		}
		if len(unnamed) > 0 {
			faults = append(faults, fmt.Sprintf("  %s (alias x) under %s filters out no block of kind %s (Filter: %q), so the join reads the own blocks",
				scan.String(), join, strings.Join(unnamed, ", "), scan.Filter))
		}
		for above := scan.Parent; above != at && above >= 0; above = nodes[above].Parent {
			if held := nodes[above]; (held.Type == "Sort" || held.Type == "Hash") && held.Rows > float64(nonBlock) {
				faults = append(faults, fmt.Sprintf("  %s under %s holds %.0f rows of targets x, more than the %d own nodes that are no block",
					held.String(), join, held.Rows, nonBlock))
			}
		}
	}
	if scans == 0 {
		faults = append(faults, "  "+join+" reads no scan of targets under alias x")
	}
	return faults
}

// ownNonBlockNodes is how many of the own nodes of seed's issue are no block: the issue, and its
// documents, comments, messages and asks, which bound the targets of the in statement that are no
// block, those the acting reader may see.
func ownNonBlockNodes(t *testing.T, ctx context.Context, seed linkedIntoSeed) int64 {
	t.Helper()
	var count int64
	if err := seed.store.Pool.QueryRow(ctx, `
		select 1 + (select count(*) from artifacts a where a.issue_key = $1)
		         + (select count(*) from comments c where c.issue_key = $1)
		         + (select count(*) from messages m where m.issue_key = $1)
		         + (select count(*) from asks k where k.issue_key = $1)
	`, seed.issue.Key).Scan(&count); err != nil {
		t.Fatalf("count the own nodes of %s that are no block: %v", seed.issue.Key, err)
	}
	return count
}

// The references read's out statement (refs' linksOutQuery) leaves out a document's or an ask's
// own mention of a target a block of that same source holds by an anti-join against its
// block_links CTE, under each plan-cache mode (explaintest's PlanCacheModes), and not by a
// correlated SubPlan probe of block_refs or ask_block_refs for each mention (heldByABlock). Over
// the seed of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks (seedLinkedInto),
// whose own documents are given blocks that mention other documents (so the out statement's refs
// arm reads held mentions of the issue's own documents and its block_links CTE holds them), its
// plan, read by EXPLAIN (ANALYZE, BUFFERS), holds a join node of join type Anti whose condition
// names the block_links relation's columns, h.from_kind, h.from_id, h.to_kind and h.to_id, and
// holds no scan of block_refs (nor of ask_block_refs) inside a SubPlan, nor any scan of
// block_refs_to_source.
//
// With heldByABlock's probe, each refs row of a document or an ask probed block_refs_to_source by
// (to_kind, to_id, artifact_id::text): on plant 4 (a copy at production's size), for SEED1-2495,
// 6,049 probes took 2,238 ms cold of the out statement's 3,488 ms, when the statement already read
// every block link of each own document once. The anti-join joins the refs rows against those
// block links in memory.
//
// The statement is the one the server builds and binds (referencesOutStatement), explained as the
// planner plans it for the server, with no setting of its own (explaintest.ExplainBuffered). Both
// plans are printed in text form.
//
// Negative control: with heldByABlock(r) put back in the refs arm of linksOutQuery,
// `(s.kind not in ('artifact', 'ask') or not heldByABlock(r))`, the plan holds no anti-join
// against block_links h, and the refs arm's filter runs SubPlan scans of block_refs (through
// block_refs_to_source) and ask_block_refs under each mode, so the test fails naming those SubPlan
// scans and the missing anti-join.
func TestTheReferencesOutStatementLeavesHeldMentionsOutByAnAntiJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedInto(t)
	// Give the issue's own documents held mentions of the linking documents (a refs row and a
	// block_refs row each), so the out statement's refs arm reads held mentions and block_links
	// holds them, as on a real issue whose documents cite other documents.
	if _, err := seed.store.Pool.Exec(ctx, `
		with own_docs as (
			select a.id, a.ref_key, row_number() over (order by a.id) as n
			from artifacts a where a.issue_key = $1
		),
		targets as (
			select a.ref_key, row_number() over (order by a.id) as n
			from artifacts a where a.issue_key is null order by a.id limit 20
		),
		own_blocks as (
			select distinct on (d.artifact_id) d.artifact_id, d.block_id, d.node_id
			from document_blocks d join own_docs o on o.id = d.artifact_id
			order by d.artifact_id, d.block_id
		),
		pairs as (
			select o.id as artifact_id, b.block_id, b.node_id, t.ref_key as to_id
			from own_docs o
			join own_blocks b on b.artifact_id = o.id
			cross join targets t
		),
		written_refs as (
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'artifact', artifact_id::text, 'artifact', to_id, 'mentions' from pairs
			on conflict do nothing
		)
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		select artifact_id, block_id, node_id, 'artifact', to_id, 'mentions', 1 from pairs
		on conflict do nothing
	`, seed.issue.Key); err != nil {
		t.Fatalf("seed held mentions on the own documents of %s: %v", seed.issue.Key, err)
	}
	if _, err := seed.store.Pool.Exec(ctx, `analyze refs, block_refs`); err != nil {
		t.Fatalf("analyze refs and block_refs: %v", err)
	}
	out := referencesOutStatement(t, ctx, seed)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the out statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, seed.store.Pool, out, mode, "text"))
		var antiJoins int
		var subplanScans, targetIndexScans []string
		nodes := explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, seed.store.Pool, out, mode, "json"))
		for _, node := range nodes {
			conditions := node.HashCond + " " + node.MergeCond + " " + node.JoinFilter
			if node.JoinType == "Anti" &&
				heldFromKind.MatchString(conditions) && heldFromID.MatchString(conditions) &&
				heldToKind.MatchString(conditions) && heldToID.MatchString(conditions) {
				antiJoins++
			}
			if (node.Relation == "block_refs" || node.Relation == "ask_block_refs") && strings.HasPrefix(node.Subplan, "SubPlan ") {
				subplanScans = append(subplanScans, "  "+node.Subplan+": "+indexRead(node))
			}
			if node.Index == "block_refs_to_source" {
				targetIndexScans = append(targetIndexScans, "  "+node.Subplan+": "+indexRead(node))
			}
		}
		if antiJoins == 0 {
			t.Errorf("under %s the out statement's plan holds no anti-join node whose condition names h.from_kind, h.from_id, h.to_kind and h.to_id (block_links)", mode)
		}
		if len(subplanScans) > 0 {
			t.Errorf("under %s the out statement's plan scans block_refs or ask_block_refs inside a SubPlan:\n%s",
				mode, strings.Join(subplanScans, "\n"))
		}
		if len(targetIndexScans) > 0 {
			t.Errorf("under %s the out statement's plan scans block_refs_to_source:\n%s",
				mode, strings.Join(targetIndexScans, "\n"))
		}
	}
}

// The references reads probe the nodes reserved for their author (refs' visibleReservedWhere)
// through the partial index graph_nodes_reserved, keyed by the node's kind and id, under each
// plan-cache mode (explaintest's PlanCacheModes): the closure's out and in statements (refs'
// linksOutQuery and linksInQuery), which GET /api/v1/issues/{key}/references sends, and
// readEdgeRows' statement as refs.ReferencedBy sends it for GET /api/v1/artifacts/{id}/references,
// read for a document of the issue that blocks of other documents link into. Over the seed of
// TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks (seedLinkedInto), whose
// graph_nodes holds a node for each of its documents and blocks and reserves none, each plan,
// read by EXPLAIN (ANALYZE, BUFFERS), holds a scan of graph_nodes under the probe's alias,
// reserved_node (reservedProbeAlias), and every such scan is an index scan of graph_nodes_reserved
// whose Index Cond names kind, the index's first key column, and id.
//
// graph_nodes_pkey keys (kind, id) too, so a probe that reads it answers alike and is a keyed read
// to every other plan test, while it reads, for each end of each link, the row of a node every
// reader sees: the read the partial index removes. The generic plan is the one that loses the
// index where the probe's `visibility = 'author'` reaches the planner through a parameter, since
// the planner proves an index's predicate from what it knows when it plans, and a generic plan
// knows no parameter's value.
//
// Each statement is the one the server builds and binds (recordedReferencesReads), explained as the
// planner plans it for the server, with no setting of its own (explaintest.ExplainBuffered).
//
// Negative controls: with graph_nodes_reserved dropped after the reads and before their plans are
// read, every probe of each statement reads graph_nodes_pkey under each mode, so the test fails
// naming each statement, each mode and that index. With `'author'` bound as a parameter of each
// statement in place of the probe's literal, each custom plan still reads graph_nodes_reserved and
// each generic plan reads graph_nodes_pkey, so the test fails under force_generic_plan alone.
func TestTheReferencesReadsProbeTheReservedNodesThroughTheirPartialIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedInto(t)
	var document string
	if err := seed.store.Pool.QueryRow(ctx, `
		select a.ref_key from artifacts a
		where a.issue_key = $1 and exists (
			select 1 from document_blocks d join block_refs r on r.to_kind = 'block' and r.to_id = d.node_id
			where d.artifact_id = a.id)
		order by a.ref_key limit 1`, seed.issue.Key).Scan(&document); err != nil {
		t.Fatalf("read a document of %s that blocks link into: %v", seed.issue.Key, err)
	}
	recorded := recordedReferencesReads(t, ctx, seed, document)
	keys := explaintest.NewIndexKeys(seed.store.Pool)
	for _, read := range []struct {
		name      string
		statement explaintest.Statement
	}{
		{"the closure's out statement", recorded.Holding(t, "own (kind, id)")},
		{"the closure's in statement", recorded.Holding(t, "targets (kind, id)")},
		{"readEdgeRows' statement as ReferencedBy sends it for " + document, recorded.Holding(t, refs.EdgesTag)},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, seed.store.Pool, read.statement, mode, "json")
			var probes, keyed int
			var unkeyed []string
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Relation != "graph_nodes" || !reservedProbeAlias.MatchString(node.Alias) {
					continue
				}
				probes++
				if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == reservedIndex &&
					explaintest.CondNamesFirstKey(node.IndexCond, keys.FirstKey(t, reservedIndex)) &&
					explaintest.CondNamesFirstKey(node.IndexCond, "id") {
					keyed++
					continue
				}
				unkeyed = append(unkeyed, "  "+node.Alias+": "+node.String()+", Index Cond `"+node.IndexCond+"`")
			}
			t.Logf("under %s, %s probes the reserved nodes %d times, %d of them through %s by kind and id", mode, read.name, probes, keyed, reservedIndex)
			if probes == 0 {
				t.Errorf("under %s, %s holds no probe of the reserved nodes: no scan of graph_nodes as reserved_node", mode, read.name)
			}
			if len(unkeyed) > 0 {
				t.Errorf("under %s, %s probes the reserved nodes otherwise than through %s by kind and id:\n%s",
					mode, read.name, reservedIndex, strings.Join(unkeyed, "\n"))
			}
		}
	}
}

// The in-direction edge read of a node of every kind the graph resolves reads the tuple log
// through graph_tuples_current_in (currentInIndex, migration 20261202194346), keyed by the far
// end's kind and id, under each plan-cache mode (explaintest's PlanCacheModes): readEdgeRows'
// statement as refs.Edges sends it for the in read of one node of each kind, and for a document
// also as GET /api/v1/references?to=<document> sends it with no ?kind= (referencesQueryFor's
// Query) and as refs.ReferencedBy sends it for GET /api/v1/artifacts/{id}/references. Each reads
// graph_edges by to_kind and to_id, and the view's tuple arm then picks the newest tuple of each
// relation into the node by `distinct on (to_kind, to_id, kind, from_kind, from_id)`, ordered by
// those columns and `seq desc`: the index's own key, so the arm walks the node's range of it and
// sorts nothing.
//
// The kinds are the registry's (refs.VisibilityKinds) for which readEdgeRows sends a statement,
// which are refs' nodeKinds, the kinds whose nodes a loader resolves; the test fails unless they
// are the kinds the graph counts links into (refstest.BacklinkKinds), so no kind's read is left
// out in silence. The index is partial on two lists of literals and on the rest of the arm's own
// test of kinds (migration 20261125163554): the three kinds the arm's test names as a tuple's
// from_kind (block, comment and ask), those kinds of node as the tuple's to_kind, any kind but
// part_of, and for a tuple that is no block's one of the four kinds the arm reads of a comment's
// or an ask's. readEdgeRows writes the kind of the node it reads into its statement as a literal,
// and the arm writes its test of kinds as literals, so the planner proves the predicate from the
// statement's text, under the generic plan too, while a read that states `to_kind <> 'value'`
// alone, binds the kind or names no from_kind cannot and so cannot read the index
// (heldDocumentBlocks' read of each block's links in refs, graphstore's CurrentIn and AsOfIn). So
// a build whose registry resolves a kind the index's list lacks fails this test for the reads of
// that kind, as its second control shows, and a migration that gives the arm's test a kind the
// predicate leaves out fails it for every read: either change carries an index of a new name,
// since `create index concurrently if not exists` keeps this one as it stands.
//
// Over the seed of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks
// (seedLinkedInto). The document is one of the issue's, into which each of its blocks states its
// tuples, among the tuples of every other document and block of the seed, and the test fails
// where the index holds no tuple into it, since a read of an empty range says nothing of the
// index a read of the document's tuples takes; the block is one of that document's, which blocks
// of other documents mention, and the issue is the seed's. The seed holds no node of the other
// kinds, whose read is planned for an address nothing holds: the planner picks its index from the
// statement and the table's statistics, which count no tuple into such a kind. Each plan, read
// by EXPLAIN (ANALYZE, BUFFERS), holds a scan of graph_tuples, and every such scan is an Index
// Only Scan of graph_tuples_current_in whose Index Cond names to_kind, the index's first key
// column, and to_id, which fetches no row from the table (its Heap Fetches is 0), and over which
// no Sort or Incremental Sort stands below the Unique that picks the arm's newest tuple of each
// relation. The index keys the five columns of the relation and seq and includes at,
// legacy_source_seq and asserted, which is every column of graph_tuples the arm reads, so an arm
// that comes to read a column outside them, or a key out of the arm's order, fails here.
//
// An index-only scan reads a tuple's row from the table wherever the visibility map does not mark
// its page all-visible. A vacuum marks a page so once every row on it is visible to every
// transaction and carries its committed hint, and the hint of a row whose transaction committed
// asynchronously, as the test servers' synchronous_commit off leaves the seed's writes for a
// moment, waits for that commit to be flushed: the seed's own `vacuum (analyze)`, right after
// those writes, can leave pages unmarked. So before the plans are read the test vacuums
// graph_tuples again until pg_class counts every page of it all-visible. That vacuum is a plain
// one, with no ANALYZE, so the statistics the planner plans each read from stay the seed's.
//
// graph_tuples_as_of_in leads with (to_kind, to_id, kind) too, and the read proves its predicate
// as well, so a read of it is a keyed read to every other plan test and answers alike, while it
// reads each of the node's inbound tuples from the table and sorts them before the arm can pick:
// the read this index removes.
//
// Each statement is the one the server builds and binds (recordedReads), explained as the planner
// plans it for the server, with no setting of its own (explaintest.ExplainBuffered).
//
// Negative controls: with graph_tuples_current_in dropped after the reads and before their plans
// are read, each statement reads its node's tuples through graph_tuples_as_of_in under each mode,
// so the test fails naming each kind, each statement, each mode and that index. With the index
// built again with one kind left out of its to_kind list, the reads of a node of that kind read
// graph_tuples_as_of_in under each mode and every other read keeps the index, so the test fails
// naming that kind alone. With the index built again with asserted left out of its INCLUDE list,
// every read reads graph_tuples_current_in by an Index Scan under each mode, since the arm reads
// asserted from the table, so the test fails naming each statement, each mode and that node type.
func TestTheEdgeReadIntoANodeOfEveryKindReadsTheTupleLogThroughItsInDirectionIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedInto(t)
	var document, slug, block string
	var into int
	if err := seed.store.Pool.QueryRow(ctx, `
		select a.ref_key, a.slug,
		       (select min(d.node_id) from document_blocks d
		        where d.artifact_id = a.id and exists (select 1 from block_refs r where r.to_kind = 'block' and r.to_id = d.node_id)),
		       (select count(*) from graph_tuples g
		        where g.to_kind = 'artifact' and g.to_id = a.ref_key and g.from_kind in ('block', 'comment', 'ask')
		          and g.kind <> 'part_of' and (g.from_kind = 'block' or g.kind in ('anchored_to', 'owned_by', 'followed_by', 'shaped')))
		from artifacts a
		where a.issue_key = $1 and exists (
			select 1 from document_blocks d join block_refs r on r.to_kind = 'block' and r.to_id = d.node_id
			where d.artifact_id = a.id)
		order by a.ref_key limit 1`, seed.issue.Key).Scan(&document, &slug, &block, &into); err != nil {
		t.Fatalf("read a document of %s that blocks link into, and one of those blocks: %v", seed.issue.Key, err)
	}
	if into == 0 {
		t.Fatalf("no tuple of %s's predicate ends at %s, so its in read reads an empty range of it", currentInIndex, document)
	}
	t.Logf("%d tuples of %s's predicate end at %s", into, currentInIndex, document)

	type edgeRead struct {
		name      string
		statement explaintest.Statement
	}
	// held is the node of each kind the seed holds, and absent the address of no node: a uuid, as
	// an ask, a comment and a message are addressed, so the read of one is the read of an item
	// with its blocks' arm.
	held := map[string]string{"artifact": document, "block": block, "issue": seed.issue.Key}
	absent := uuid.NewString()
	var reads []edgeRead
	var resolved, unresolved []string
	recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		for _, kind := range refs.VisibilityKinds() {
			node := "the seed's " + kind + " " + held[kind]
			id := held[kind]
			if id == "" {
				id, node = absent, "the "+kind+" "+absent+" that the seed does not hold"
			}
			sent := len(recorded.Sent)
			if _, err := refs.Edges(ctx, recorded, who, refs.Query{Direction: "in", Kind: kind, ID: id}); err != nil {
				t.Fatalf("read the edges into %s: %v", node, err)
			}
			var statements []explaintest.Statement
			for _, statement := range recorded.Sent[sent:] {
				if strings.HasPrefix(statement.SQL, refs.EdgesTag) {
					statements = append(statements, statement)
				}
			}
			switch len(statements) {
			case 0:
				unresolved = append(unresolved, kind)
			case 1:
				resolved = append(resolved, kind)
				reads = append(reads, edgeRead{"readEdgeRows' statement as Edges sends it for the in read of " + node, statements[0]})
			default:
				t.Fatalf("refs.Edges sent %d statements starting with refs.EdgesTag for the in read of %s, want one", len(statements), node)
			}
		}
	})
	if counted := refstest.BacklinkKinds(); !slices.Equal(resolved, counted) {
		t.Fatalf("readEdgeRows sends a statement for the in read of a node of the kinds %v and none for %v, and the kinds the graph counts links into are %v (refstest.BacklinkKinds): a kind's in read is not held to %s here",
			resolved, unresolved, counted, currentInIndex)
	}
	t.Logf("readEdgeRows reads into a node of %d kinds, %v, and sends no statement for %v", len(resolved), resolved, unresolved)

	query, _, _, err := referencesQueryFor("dispatch://"+seed.issue.Key+"/artifact/"+slug, "", "", text.Origins{})
	if err != nil {
		t.Fatalf("build the Query of GET /api/v1/references?to= for %s: %v", document, err)
	}
	if query.Direction != "in" || query.Kind != "artifact" || query.ID != document {
		t.Fatalf("the Query of GET /api/v1/references?to= for %s is %+v, want the in read of the artifact %s", document, query, document)
	}
	route := recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		if _, err := refs.Edges(ctx, recorded, who, query); err != nil {
			t.Fatalf("read the edges into %s: %v", document, err)
		}
	})
	reads = append(reads,
		edgeRead{"readEdgeRows' statement as GET /api/v1/references?to= sends it for the seed's artifact " + document, route.Holding(t, refs.EdgesTag)},
		edgeRead{"readEdgeRows' statement as ReferencedBy sends it for the seed's artifact " + document, recordedReferencesReads(t, ctx, seed, document).Holding(t, refs.EdgesTag)})

	// Every page of graph_tuples all-visible, so an index-only scan reads no row of the table: a
	// plain vacuum, which gathers no statistics, again until pg_class counts every page so.
	testwait.Until(t, "every page of graph_tuples all-visible", func() (string, bool) {
		if _, err := seed.store.Pool.Exec(ctx, `vacuum graph_tuples`); err != nil {
			t.Fatalf("vacuum graph_tuples: %v", err)
		}
		var pages, visible int
		if err := seed.store.Pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'graph_tuples'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of graph_tuples: %v", err)
		}
		return fmt.Sprintf("%d of %d pages all-visible", visible, pages), pages > 0 && visible == pages
	})

	keys := explaintest.NewIndexKeys(seed.store.Pool)
	for _, read := range reads {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, seed.store.Pool, read.statement, mode, "json")
			nodes := explaintest.Nodes(t, plan)
			var keyed int
			var scans, unkeyed, fetching, sorted []string
			for at, node := range nodes {
				if node.Relation != "graph_tuples" {
					continue
				}
				scans = append(scans, fmt.Sprintf("%s, %g heap fetches", node, node.HeapFetches))
				if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == currentInIndex &&
					explaintest.CondNamesFirstKey(node.IndexCond, keys.FirstKey(t, currentInIndex)) &&
					explaintest.CondNamesFirstKey(node.IndexCond, "to_id") {
					keyed++
					if node.Type != "Index Only Scan" || node.HeapFetches != 0 {
						fetching = append(fetching, fmt.Sprintf("  %s: %s, %g heap fetches", node.Alias, node, node.HeapFetches))
					}
					switch sorts, picked := sortsBelowThePick(nodes, at); {
					case !picked:
						sorted = append(sorted, "  "+node.Alias+": no Unique stands over it")
					case len(sorts) > 0:
						sorted = append(sorted, "  "+node.Alias+": "+strings.Join(sorts, " over ")+" between it and the Unique over it")
					}
					continue
				}
				// A bitmap heap scan names no index of its own: the bitmap index scans under it do.
				described := []string{indexRead(node)}
				for _, under := range explaintest.Subtree(nodes, at) {
					if nodes[under].Type == "Bitmap Index Scan" {
						described = append(described, indexRead(nodes[under]))
					}
				}
				unkeyed = append(unkeyed, "  "+node.Alias+": "+strings.Join(described, "; "))
			}
			t.Logf("under %s, %s reads graph_tuples %d times, %d of them through %s by to_kind and to_id: %s",
				mode, read.name, len(scans), keyed, currentInIndex, strings.Join(scans, "; "))
			if len(scans) == 0 {
				t.Errorf("under %s, %s holds no scan of graph_tuples", mode, read.name)
			}
			if len(unkeyed) > 0 {
				t.Errorf("under %s, %s reads graph_tuples otherwise than through %s by to_kind and to_id:\n%s",
					mode, read.name, currentInIndex, strings.Join(unkeyed, "\n"))
			}
			if len(fetching) > 0 {
				t.Errorf("under %s, %s reads graph_tuples through %s otherwise than by an Index Only Scan that fetches no row from the table, every page of it all-visible:\n%s",
					mode, read.name, currentInIndex, strings.Join(fetching, "\n"))
			}
			if len(sorted) > 0 {
				t.Errorf("under %s, %s sorts what it reads through %s before the tuple arm picks the newest tuple of each relation:\n%s",
					mode, read.name, currentInIndex, strings.Join(sorted, "\n"))
			}
		}
	}
}

// sortsBelowThePick is the type of each Sort and Incremental Sort between the scan at position at
// of nodes, Nodes' answer, and the Unique nearest above it, nearest first: the Unique that picks
// the tuple arm's newest tuple of each relation (its `distinct on`), which reads the scan's order
// as it stands where no sort lies between them. picked is false where no Unique stands over it.
func sortsBelowThePick(nodes []explaintest.Node, at int) (sorts []string, picked bool) {
	for above := nodes[at].Parent; above >= 0; above = nodes[above].Parent {
		switch nodes[above].Type {
		case "Unique":
			return sorts, true
		case "Sort", "Incremental Sort":
			sorts = append(sorts, nodes[above].Type)
		}
	}
	return sorts, false
}

// recordedReferencesReads runs the references reads of seed as the server builds and binds them,
// for the acting reader recordedReads resolves: refs.Closure of seed's issue and, where document
// is a ref_key, refs.ReferencedBy of that document. It answers the recorder, which holds every
// statement they sent.
func recordedReferencesReads(t *testing.T, ctx context.Context, seed linkedIntoSeed, document string) *explaintest.RecordedTx {
	t.Helper()
	return recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		if _, err := refs.Closure(ctx, recorded, who, seed.issue.Key, text.Origins{}); err != nil {
			t.Fatalf("read the references of %s: %v", seed.issue.Key, err)
		}
		if document != "" {
			if _, err := refs.ReferencedBy(ctx, recorded, who, document, text.Origins{}); err != nil {
				t.Fatalf("read what references %s: %v", document, err)
			}
		}
	})
}

// recordedReads runs read, a read of refs as the server builds and binds it, for the acting
// reader of the route's test request (issueReferencesQueryRequest's X-Dispatch-User: alice) as
// the server's actingReader resolves it, which GET /api/v1/references and
// GET /api/v1/artifacts/{id}/references resolve too, on seed's store through
// explaintest.RecordedTx, in a transaction it rolls back. It answers the recorder, which holds
// every statement read sent.
func recordedReads(t *testing.T, ctx context.Context, seed linkedIntoSeed, read func(recorded *explaintest.RecordedTx, who model.Actor)) *explaintest.RecordedTx {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+seed.issue.Key+"/references", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	refused := httptest.NewRecorder()
	who, ok := seed.server.actingReader(refused, request)
	if !ok {
		t.Fatalf("resolve the reader of the references request: status=%d body=%s", refused.Code, refused.Body.String())
	}
	tx, err := seed.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references read: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	recorded := &explaintest.RecordedTx{Tx: tx}
	read(recorded, who)
	return recorded
}

// referencesInStatement is the in statement of the references read of seed's issue as the server
// builds and binds it (recordedReferencesReads): the one statement refs.Closure sent that holds
// `targets (kind, id)`.
func referencesInStatement(t *testing.T, ctx context.Context, seed linkedIntoSeed) explaintest.Statement {
	t.Helper()
	return recordedReferencesReads(t, ctx, seed, "").Holding(t, "targets (kind, id)")
}

// referencesOutStatement is the out statement of the references read of seed's issue as the server
// builds and binds it (recordedReferencesReads): the one statement refs.Closure sent that holds
// `own (kind, id)`.
func referencesOutStatement(t *testing.T, ctx context.Context, seed linkedIntoSeed) explaintest.Statement {
	t.Helper()
	return recordedReferencesReads(t, ctx, seed, "").Holding(t, "own (kind, id)")
}

// indexRead names a scan as a failure cites it: the node, and the Index Cond it reads its index
// by where it carries one, which a bitmap heap scan and a sequential scan do not.
func indexRead(node explaintest.Node) string {
	if node.IndexCond == "" {
		return node.String()
	}
	return node.String() + ", Index Cond `" + node.IndexCond + "`"
}

// ownKind and ownID match a column of the own nodes as the in statement's anti-join names it, by
// the alias oneRowPerNode gives their relation; arrayOfOwnNodes matches the test of a row against
// the array an InitPlan reads, which is how the statement left the own nodes out before.
// ownBlockKinds is every kind a block node is stored under, a document's and each item kind's
// (refs' blockNodeKinds), which the anti-join's scan of the own nodes filters out.
// reservedProbeAlias matches the alias of graph_nodes in the probe of the reserved nodes (refs'
// visibleReservedWhere), as EXPLAIN names each of the statement's probes: reserved_node, then
// reserved_node_1 and on. reservedIndex is the partial index that probe reads (migration
// 20261202103750), and currentInIndex the index the tuple arm of graph_edges reads the tuples
// into one node through (migration 20261202194346).
var (
	ownKind            = regexp.MustCompile(`\bx\.kind\b`)
	ownID              = regexp.MustCompile(`\bx\.id\b`)
	heldFromKind       = regexp.MustCompile(`\bh\.from_kind\b`)
	heldFromID         = regexp.MustCompile(`\bh\.from_id\b`)
	heldToKind         = regexp.MustCompile(`\bh\.to_kind\b`)
	heldToID           = regexp.MustCompile(`\bh\.to_id\b`)
	arrayOfOwnNodes    = regexp.MustCompile(`ROW\(.*\) <> ALL \(\(InitPlan \d+\)\.col\d+\)`)
	ownBlockKinds      = []string{"block", refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind(), refs.ItemAsk.BlockKind()}
	reservedProbeAlias = regexp.MustCompile(`^reserved_node(?:_\d+)?$`)
)

const (
	reservedIndex  = "graph_nodes_reserved"
	currentInIndex = "graph_tuples_current_in"
)
