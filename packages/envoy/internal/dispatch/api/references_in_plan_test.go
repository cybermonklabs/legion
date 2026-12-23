package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The references read's in statement (refs' linksInQuery) leaves the issue's own nodes out of the
// nodes that link into them by an anti-join, under each plan-cache mode (explaintest's
// PlanCacheModes), and that anti-join reads only the own nodes that are no block. Over the large
// issue of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks (seedLinkedIntoIssue
// with 40 documents of its own and 500 that link into them), its plan, read by EXPLAIN (ANALYZE,
// BUFFERS), holds a join node of join type Anti whose condition names the own relation's columns,
// x.kind and x.id, and no node whose filter holds `ROW(...) <> ALL ((InitPlan n).col1)`: a test of
// each row against an array of the own nodes. Each such anti-join reads targets under alias x, the
// own relation, through a scan whose Filter names every block kind (ownBlockKinds), and no Sort
// and no Hash between that scan and the join, the join's inner side, holds more rows than the
// issue's own nodes that are no block (ownNonBlockNodes): here the issue and its 41 documents, 42
// of the 2,042 targets.
//
// That test costs rows × own nodes: Postgres does not hash an array an InitPlan reads, so it
// compares each row with the own nodes in turn, here each of the 500 rows the statement groups its
// 10,000 links into, one for each source and kind, with the 2,042 rows of targets, and each of the
// 10,000 link rows themselves before the statement grouped its links. A bound on the read's time
// alone cannot fail on a fast machine, as the times oneRowPerNode's comment gives show, and the
// rows the read's plans handle grow no faster with the array than with the anti-join
// (referencesGrowthBound), since its comparisons are made inside one expression; the plan shows
// which form the statement takes on any machine. An anti-join over every target sorts or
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
// If this test fails because it is brittle, delete it.
func TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedIntoIssue(t, 40, 500)
	in := referencesInStatement(t, ctx, seed)
	nonBlock := ownNonBlockNodes(t, ctx, seed)
	t.Logf("the issue's own nodes that are no block: %d", nonBlock)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the in statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, in, mode, "text"))
		var antiJoins int
		var arrayFilters, innerSides []string
		nodes := explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, in, mode, "json"))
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
func ownNonBlockNodes(t *testing.T, ctx context.Context, seed linkedIntoIssue) int64 {
	t.Helper()
	var count int64
	if err := seed.served.Pool.QueryRow(ctx, `
		select 1 + (select count(*) from artifacts a where a.issue_key = $1)
		         + (select count(*) from comments c where c.issue_key = $1)
		         + (select count(*) from messages m where m.issue_key = $1)
		         + (select count(*) from asks k where k.issue_key = $1)
	`, seed.key).Scan(&count); err != nil {
		t.Fatalf("count the own nodes of %s that are no block: %v", seed.key, err)
	}
	return count
}

// The references read's out statement (refs' linksOutQuery) leaves out a document's or an ask's
// own mention of a target a block of that same source holds by an anti-join against its
// block_links CTE, under each plan-cache mode (explaintest's PlanCacheModes), and not by a
// correlated SubPlan probe of block_refs or ask_block_refs for each mention (heldByABlock). Over
// the large issue of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks
// (seedLinkedIntoIssue with 40 documents of its own and 500 that link into them), whose own
// documents are given blocks that mention other documents (so the out statement's refs
// arm reads held mentions of the issue's own documents and its block_links CTE holds them), its
// plan, read by EXPLAIN (ANALYZE, BUFFERS), holds a join node of join type Anti whose condition
// names the block_links relation's columns, h.from_kind, h.from_id, h.to_kind and h.to_id, and
// holds no scan of block_refs (nor of ask_block_refs) inside a SubPlan, nor any scan of
// block_refs_to_source.
//
// With heldByABlock's probe, each refs row of a document or an ask probed block_refs_to_source by
// (to_kind, to_id, artifact_id::text): on a copy of Dispatch at production's size, for one large
// issue, 6,049 probes took 2,238 ms cold of the out statement's 3,488 ms, when the statement
// already read every block link of each own document once. The anti-join joins the refs rows
// against those block links in memory.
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
// If this test fails because it is brittle, delete it.
func TestTheReferencesOutStatementLeavesHeldMentionsOutByAnAntiJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedIntoIssue(t, 40, 500)
	// Give the issue's own documents held mentions of the linking documents (a refs row and a
	// block_refs row each), so the out statement's refs arm reads held mentions and block_links
	// holds them, as on a real issue whose documents cite other documents.
	if _, err := seed.served.Pool.Exec(ctx, `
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
	`, seed.key); err != nil {
		t.Fatalf("seed held mentions on the own documents of %s: %v", seed.key, err)
	}
	if _, err := seed.served.Pool.Exec(ctx, `analyze refs, block_refs`); err != nil {
		t.Fatalf("analyze refs and block_refs: %v", err)
	}
	out := referencesOutStatement(t, ctx, seed)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the out statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, out, mode, "text"))
		var antiJoins int
		var subplanScans, targetIndexScans []string
		nodes := explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, out, mode, "json"))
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

// recordedReads runs read, a read of refs as the server builds and binds it, for the acting
// reader of the route's test request (issueReferencesQueryRequest's X-Dispatch-User: alice) as
// the server's actingReader resolves it, which GET /api/v1/references and
// GET /api/v1/artifacts/{id}/references resolve too, on seed's store through
// explaintest.RecordedTx, in a transaction it rolls back. It answers the recorder, which holds
// every statement read sent.
func recordedReads(t *testing.T, ctx context.Context, seed linkedIntoIssue, read func(recorded *explaintest.RecordedTx, who model.Actor)) *explaintest.RecordedTx {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+seed.key+"/references", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	refused := httptest.NewRecorder()
	who, ok := seed.server.actingReader(refused, request)
	if !ok {
		t.Fatalf("resolve the reader of the references request: status=%d body=%s", refused.Code, refused.Body.String())
	}
	tx, err := seed.served.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references read: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	recorded := &explaintest.RecordedTx{Tx: tx}
	read(recorded, who)
	return recorded
}

// recordedClosure runs the references read of seed's issue, refs.Closure, as the server builds and
// binds it (recordedReads). It answers the recorder, which holds every statement the read sent.
func recordedClosure(t *testing.T, ctx context.Context, seed linkedIntoIssue) *explaintest.RecordedTx {
	t.Helper()
	return recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		if _, err := refs.Closure(ctx, recorded, who, seed.key, text.Origins{}); err != nil {
			t.Fatalf("read the references of %s: %v", seed.key, err)
		}
	})
}

// referencesInStatement is the in statement of the references read of seed's issue as the server
// builds and binds it (recordedClosure): the one statement refs.Closure sent that holds
// `targets (kind, id)`.
func referencesInStatement(t *testing.T, ctx context.Context, seed linkedIntoIssue) explaintest.Statement {
	t.Helper()
	return recordedClosure(t, ctx, seed).Holding(t, "targets (kind, id)")
}

// referencesOutStatement is the out statement of the references read of seed's issue as the server
// builds and binds it (recordedClosure): the one statement refs.Closure sent that holds
// `own (kind, id)`.
func referencesOutStatement(t *testing.T, ctx context.Context, seed linkedIntoIssue) explaintest.Statement {
	t.Helper()
	return recordedClosure(t, ctx, seed).Holding(t, "own (kind, id)")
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
// (refs' blockNodeKinds), which the anti-join's scan of the own nodes filters out. heldFromKind,
// heldFromID, heldToKind and heldToID match a column of the out statement's block_links as its
// anti-join names it, by the alias h.
var (
	ownKind         = regexp.MustCompile(`\bx\.kind\b`)
	ownID           = regexp.MustCompile(`\bx\.id\b`)
	heldFromKind    = regexp.MustCompile(`\bh\.from_kind\b`)
	heldFromID      = regexp.MustCompile(`\bh\.from_id\b`)
	heldToKind      = regexp.MustCompile(`\bh\.to_kind\b`)
	heldToID        = regexp.MustCompile(`\bh\.to_id\b`)
	arrayOfOwnNodes = regexp.MustCompile(`ROW\(.*\) <> ALL \(\(InitPlan \d+\)\.col\d+\)`)
	ownBlockKinds   = []string{"block", refs.ItemComment.BlockKind(), refs.ItemMessage.BlockKind(), refs.ItemAsk.BlockKind()}
)
