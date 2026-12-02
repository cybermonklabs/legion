package api

import (
	"context"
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
)

// The references read's in statement (refs' linksInQuery) leaves the issue's own nodes out of the
// nodes that link into them by an anti-join, under each plan-cache mode (explaintest's
// PlanCacheModes). Over the seed of
// TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks (seedLinkedInto), its plan,
// read by EXPLAIN (ANALYZE, BUFFERS), holds a join node of join type Anti whose condition names
// the own relation's columns, x.kind and x.id, and no node whose filter holds
// `ROW(...) <> ALL ((InitPlan n).col1)`: a test of each link row against an array of the own
// nodes.
//
// That test costs link rows × own nodes: Postgres does not hash an array an InitPlan reads, so it
// compares each link row with the own nodes in turn, here each of 10,000 link rows with the 2,042
// rows of targets. A bound on the read's time alone cannot fail on a fast machine, as the times
// oneRowPerNode's comment gives show; the plan shows which form the statement takes on any
// machine.
//
// The statement is the one the server builds and binds (referencesInStatement), explained as the
// planner plans it for the server, with no setting of its own (explaintest.ExplainBuffered). Both
// plans are printed in text form.
//
// Negative control: with the array put back in oneRowPerNode,
// `not (row(f.node_kind, f.node_id) = any(array(...)))` over the in statement's list,
// `select row(t.kind, t.id) from targets t`, the plan holds no anti-join, and the Subquery Scan of
// each of the links' five arms filters by
// `ROW(r_n.node_kind, r_n.node_id) <> ALL ((InitPlan n).col1)` under each mode, so the test fails
// naming that filter.
func TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedInto(t)
	in := referencesInStatement(t, ctx, seed)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the in statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, seed.store.Pool, in, mode, "text"))
		var antiJoins int
		var arrayFilters []string
		for _, node := range explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, seed.store.Pool, in, mode, "json")) {
			conditions := node.HashCond + " " + node.MergeCond + " " + node.JoinFilter
			if node.JoinType == "Anti" && ownKind.MatchString(conditions) && ownID.MatchString(conditions) {
				antiJoins++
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
// out in silence. The index is partial on two lists of literals: the three kinds the arm's own
// test names as a tuple's from_kind (block, comment and ask, migration 20261125163554), and those
// kinds of node as the tuple's to_kind. readEdgeRows writes the kind of the node it reads into its
// statement as a literal, so the planner proves both lists from the statement's text, under the
// generic plan too, while a read that states `to_kind <> 'value'` alone, binds the kind or names
// no from_kind cannot prove both and so cannot read the index (heldDocumentBlocks' read of each
// block's links in refs, graphstore's CurrentIn and AsOfIn). So a build whose registry resolves a
// kind the index's list lacks, and a migration that gives the arm another from_kind, fail this
// test for the reads they add, as its controls do: the change that adds the kind carries the
// migration that builds the index again.
//
// Over the seed of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks
// (seedLinkedInto). The document is one of the issue's, into which each of its blocks states its
// tuples, among the tuples of every other document and block of the seed, and the test fails
// where the index holds no tuple into it, since a read of an empty range says nothing of the
// index a read of the document's tuples takes; the block is one of that document's, which blocks
// of other documents mention, and the issue is the seed's. The seed holds no node of the other
// kinds, whose read is planned for an address nothing holds: the planner picks its index from the
// statement and the table's statistics, which count no tuple into such a kind. Each plan, read
// by EXPLAIN (ANALYZE, BUFFERS), holds a scan of graph_tuples, and every such scan is an index
// scan of graph_tuples_current_in whose Index Cond names to_kind, the index's first key column,
// and to_id.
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
// naming that kind alone.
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
		        where g.to_kind = 'artifact' and g.to_id = a.ref_key and g.from_kind in ('block', 'comment', 'ask'))
		from artifacts a
		where a.issue_key = $1 and exists (
			select 1 from document_blocks d join block_refs r on r.to_kind = 'block' and r.to_id = d.node_id
			where d.artifact_id = a.id)
		order by a.ref_key limit 1`, seed.issue.Key).Scan(&document, &slug, &block, &into); err != nil {
		t.Fatalf("read a document of %s that blocks link into, and one of those blocks: %v", seed.issue.Key, err)
	}
	if into == 0 {
		t.Fatalf("no block, comment or ask states a tuple into %s, so its in read reads an empty range of %s", document, currentInIndex)
	}
	t.Logf("blocks, comments and asks state %d tuples into %s", into, document)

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

	keys := explaintest.NewIndexKeys(seed.store.Pool)
	for _, read := range reads {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, seed.store.Pool, read.statement, mode, "json")
			nodes := explaintest.Nodes(t, plan)
			var scans, keyed int
			var unkeyed []string
			for at, node := range nodes {
				if node.Relation != "graph_tuples" {
					continue
				}
				scans++
				if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == currentInIndex &&
					explaintest.CondNamesFirstKey(node.IndexCond, keys.FirstKey(t, currentInIndex)) &&
					explaintest.CondNamesFirstKey(node.IndexCond, "to_id") {
					keyed++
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
			t.Logf("under %s, %s reads graph_tuples %d times, %d of them through %s by to_kind and to_id", mode, read.name, scans, keyed, currentInIndex)
			if scans == 0 {
				t.Errorf("under %s, %s holds no scan of graph_tuples", mode, read.name)
			}
			if len(unkeyed) > 0 {
				t.Errorf("under %s, %s reads graph_tuples otherwise than through %s by to_kind and to_id:\n%s",
					mode, read.name, currentInIndex, strings.Join(unkeyed, "\n"))
			}
		}
	}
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
// reservedProbeAlias matches the alias of graph_nodes in the probe of the reserved nodes (refs'
// visibleReservedWhere), as EXPLAIN names each of the statement's probes: reserved_node, then
// reserved_node_1 and on. reservedIndex is the partial index that probe reads (migration
// 20261202103750), and currentInIndex the index the tuple arm of graph_edges reads the tuples
// into one node through (migration 20261202194346).
var (
	ownKind            = regexp.MustCompile(`\bx\.kind\b`)
	ownID              = regexp.MustCompile(`\bx\.id\b`)
	arrayOfOwnNodes    = regexp.MustCompile(`ROW\(.*\) <> ALL \(\(InitPlan \d+\)\.col\d+\)`)
	reservedProbeAlias = regexp.MustCompile(`^reserved_node(?:_\d+)?$`)
)

const (
	reservedIndex  = "graph_nodes_reserved"
	currentInIndex = "graph_tuples_current_in"
)
