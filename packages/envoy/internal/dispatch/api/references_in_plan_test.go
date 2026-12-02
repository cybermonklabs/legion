package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// recordedReferencesReads runs the references reads of seed as the server builds and binds them,
// for the acting reader of the route's test request (issueReferencesQueryRequest's
// X-Dispatch-User: alice) as the server's actingReader resolves it, which
// GET /api/v1/artifacts/{id}/references resolves too: refs.Closure of seed's issue and, where
// document is a ref_key, refs.ReferencedBy of that document, on seed's store through
// explaintest.RecordedTx, in a transaction it rolls back. It answers the recorder, which holds
// every statement they sent.
func recordedReferencesReads(t *testing.T, ctx context.Context, seed linkedIntoSeed, document string) *explaintest.RecordedTx {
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
	if _, err := refs.Closure(ctx, recorded, who, seed.issue.Key, text.Origins{}); err != nil {
		t.Fatalf("read the references of %s: %v", seed.issue.Key, err)
	}
	if document != "" {
		if _, err := refs.ReferencedBy(ctx, recorded, who, document, text.Origins{}); err != nil {
			t.Fatalf("read what references %s: %v", document, err)
		}
	}
	return recorded
}

// referencesInStatement is the in statement of the references read of seed's issue as the server
// builds and binds it (recordedReferencesReads): the one statement refs.Closure sent that holds
// `targets (kind, id)`.
func referencesInStatement(t *testing.T, ctx context.Context, seed linkedIntoSeed) explaintest.Statement {
	t.Helper()
	return recordedReferencesReads(t, ctx, seed, "").Holding(t, "targets (kind, id)")
}

// ownKind and ownID match a column of the own nodes as the in statement's anti-join names it, by
// the alias oneRowPerNode gives their relation; arrayOfOwnNodes matches the test of a row against
// the array an InitPlan reads, which is how the statement left the own nodes out before.
// reservedProbeAlias matches the alias of graph_nodes in the probe of the reserved nodes (refs'
// visibleReservedWhere), as EXPLAIN names each of the statement's probes: reserved_node, then
// reserved_node_1 and on. reservedIndex is the partial index that probe reads (migration
// 20261202103750).
var (
	ownKind            = regexp.MustCompile(`\bx\.kind\b`)
	ownID              = regexp.MustCompile(`\bx\.id\b`)
	arrayOfOwnNodes    = regexp.MustCompile(`ROW\(.*\) <> ALL \(\(InitPlan \d+\)\.col\d+\)`)
	reservedProbeAlias = regexp.MustCompile(`^reserved_node(?:_\d+)?$`)
)

const reservedIndex = "graph_nodes_reserved"
