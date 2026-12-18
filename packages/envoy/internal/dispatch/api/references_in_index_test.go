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

// tupleArmAlias matches the alias graph_edges' tuple arm and findings arm give graph_tuples
// (migration 20261126050007), as EXPLAIN names each scan of the view's arms: tuple, then tuple_1
// and on. currentInIndex is the index those arms read the tuples into one node through (migration
// 20261218033500).
var tupleArmAlias = regexp.MustCompile(`^tuple(?:_\d+)?$`)

const currentInIndex = "graph_tuples_current_in"

// The in-direction edge read of a node of every kind the graph resolves reads the tuple log
// through graph_tuples_current_in (currentInIndex, migration 20261218033500), keyed by the far
// end's kind and id, under each plan-cache mode (explaintest's PlanCacheModes): readEdgeRows'
// statement as refs.Edges sends it for the in read of one node of each kind, and for a document
// also as GET /api/v1/references?to=<document> sends it with no ?kind= (referencesQueryFor's
// Query) and as refs.ReferencedBy sends it for GET /api/v1/artifacts/{id}/references. Each reads
// graph_edges by to_kind and to_id, and each of the view's two tuple arms, the tuple arm and the
// arm of a lens's findings, then picks the newest tuple of each relation into the node by
// `distinct on (to_kind, to_id, kind, from_kind, from_id)`, ordered by those columns and
// `seq desc`: the index's own key, so the arm walks the node's range of it and sorts nothing.
//
// The kinds are the registry's (refs.VisibilityKinds) for which readEdgeRows sends a statement,
// which are refs' nodeKinds, the kinds whose nodes a loader resolves; the test fails unless they
// are the kinds the graph counts links into (refstest.BacklinkKinds), so no kind's read is left
// out in silence. The index is partial on a list of literals, every kind the graph resolves as
// the tuple's to_kind, and on the two arms' own tests of kinds word for word (migration
// 20261126050007): the tuple arm's seven alternatives and the findings arm's one, and the planner
// proves an OR from a clause that equals one of its alternatives. readEdgeRows writes the kind of
// the node it reads into its statement as a literal, and each arm writes its test of kinds as
// literals, so the planner proves the predicate from the statement's text, under the generic plan
// too, while a read that states `to_kind <> 'value'` alone, binds the kind or names none of the
// arms' tests cannot and so cannot read the index (heldDocumentBlocks' read of each block's links
// in refs, graphstore's CurrentIn and AsOfIn). So a build whose registry resolves a kind the
// index's list lacks fails this test for the reads of that kind, as its second control shows, and
// a migration that restates either arm's test of kinds fails it for every read: either change
// carries an index of a new name, since `create index concurrently if not exists` keeps this one
// as it stands.
//
// Over the large issue of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks
// (seedLinkedIntoIssue with 40 documents of its own and 500 that link into them). The document is
// one of the issue's, into which each of its blocks states its tuples, among the tuples of every
// other document and block of the seed, and the test fails where the index holds no tuple into
// it, since a read of an empty range says nothing of the index a read of the document's tuples
// takes; the block is one of that document's, which blocks of other documents mention, and the
// issue is the seed's. The seed holds no node of the other kinds, whose read is planned for an
// address nothing holds: the planner picks its index from the statement and the table's
// statistics, which count no tuple into such a kind. Each plan, read by EXPLAIN (ANALYZE,
// BUFFERS), holds a scan of graph_tuples under the alias the view's two tuple arms give it, tuple
// (tupleArmAlias), and every such scan is an Index Only Scan of graph_tuples_current_in whose
// Index Cond names to_kind, the index's first key column, and to_id, which fetches no row from the
// table (its Heap Fetches is 0), and over which no Sort or Incremental Sort stands below the
// Unique that picks an arm's newest tuple of each relation. The index keys the five columns of the
// relation and seq and includes at, legacy_source_seq and asserted, which is every column of
// graph_tuples either arm reads, so an arm that comes to read a column outside them, or a key out
// of the arm's order, fails here.
//
// The statement reads graph_tuples in two other ways, which the test logs and does not judge. The
// visibility of a source of a standing kind tests its staleness (refs' StaleSQL), a walk up its
// part_of tuples keyed on the near end, (from_kind, from_id, kind), through graph_tuples_current,
// in every read. And the read of a document or an item reads the links into each of its blocks
// that the view's tuple arms answer by the block, through graph_tuples_as_of_in (refs'
// keyedTupleArm, by each block_refs row's relation, and keyedStoreArm, by the block and the kinds
// of the store's own relations), not through the view.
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
// are read, each statement's tuple arms read its node's tuples through graph_tuples_as_of_in under
// each mode, so the test fails naming each kind, each statement, each mode and that index. With
// the index built again with one kind left out of its to_kind list, the tuple arms of the reads of
// a node of that kind read graph_tuples_as_of_in under each mode and every other read keeps the
// index, so the test fails naming that kind alone. With the index built again with asserted left
// out of its INCLUDE list, every read's tuple arms read graph_tuples_current_in by an Index Scan
// under each mode, since each arm reads asserted from the table, so the test fails naming each
// statement, each mode and that node type.
func TestTheEdgeReadIntoANodeOfEveryKindReadsTheTupleLogThroughItsInDirectionIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedIntoIssue(t, 40, 500)
	var document, slug, block string
	var into int
	if err := seed.served.Pool.QueryRow(ctx, `
		select a.ref_key, a.slug,
		       (select min(d.node_id) from document_blocks d
		        where d.artifact_id = a.id and exists (select 1 from block_refs r where r.to_kind = 'block' and r.to_id = d.node_id)),
		       (select count(*) from graph_tuples g
		        where g.to_kind = 'artifact' and g.to_id = a.ref_key
		          and ((not (g.from_kind = 'block' and g.from_id like 'lens/%')
		                and (g.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
		                     or (g.kind in ('part_of', 'authored_by')
		                         and g.from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
		               or (g.from_kind = 'block' and g.kind = 'in_document')
		               or (g.from_kind = 'block' and g.kind <> 'part_of')
		               or (g.from_kind = 'comment' and g.kind in ('anchored_to', 'owned_by'))
		               or (g.from_kind = 'ask' and g.kind in ('anchored_to', 'owned_by'))
		               or (g.from_kind = 'ask' and g.kind = 'followed_by')
		               or (g.from_kind = 'ask' and g.kind = 'shaped')
		               or (g.from_kind = 'block' and g.from_id like 'lens/%'
		                   and g.kind in ('part_of', 'authored_by', 'changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by'))))
		from artifacts a
		where a.issue_key = $1 and exists (
			select 1 from document_blocks d join block_refs r on r.to_kind = 'block' and r.to_id = d.node_id
			where d.artifact_id = a.id)
		order by a.ref_key limit 1`, seed.key).Scan(&document, &slug, &block, &into); err != nil {
		t.Fatalf("read a document of %s that blocks link into, and one of those blocks: %v", seed.key, err)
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
	held := map[string]string{"artifact": document, "block": block, "issue": seed.key}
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

	query, _, _, err := referencesQueryFor("dispatch://"+seed.key+"/artifact/"+slug, "", "", text.Origins{})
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
		if _, err := seed.served.Pool.Exec(ctx, `vacuum graph_tuples`); err != nil {
			t.Fatalf("vacuum graph_tuples: %v", err)
		}
		var pages, visible int
		if err := seed.served.Pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'graph_tuples'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of graph_tuples: %v", err)
		}
		return fmt.Sprintf("%d of %d pages all-visible", visible, pages), pages > 0 && visible == pages
	})

	keys := explaintest.NewIndexKeys(seed.served.Pool)
	for _, read := range reads {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, seed.served.Pool, read.statement, mode, "json")
			nodes := explaintest.Nodes(t, plan)
			var keyed int
			var scans, unjudged, unkeyed, fetching, sorted []string
			for at, node := range nodes {
				if node.Relation != "graph_tuples" {
					continue
				}
				if !tupleArmAlias.MatchString(node.Alias) {
					unjudged = append(unjudged, node.Alias+": "+indexRead(node))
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
			t.Logf("under %s, %s reads graph_tuples %d times in the view's tuple arms, %d of them through %s by to_kind and to_id: %s; and %d times elsewhere, unjudged: %s",
				mode, read.name, len(scans), keyed, currentInIndex, strings.Join(scans, "; "), len(unjudged), strings.Join(unjudged, "; "))
			if len(scans) == 0 {
				t.Errorf("under %s, %s holds no scan of graph_tuples in the view's tuple arms (alias tuple)", mode, read.name)
			}
			if len(unkeyed) > 0 {
				t.Errorf("under %s, %s reads graph_tuples in the view's tuple arms otherwise than through %s by to_kind and to_id:\n%s",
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
func recordedReferencesReads(t *testing.T, ctx context.Context, seed linkedIntoIssue, document string) *explaintest.RecordedTx {
	t.Helper()
	return recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		if _, err := refs.Closure(ctx, recorded, who, seed.key, text.Origins{}); err != nil {
			t.Fatalf("read the references of %s: %v", seed.key, err)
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

// referencesInStatement is the in statement of the references read of seed's issue as the server
// builds and binds it (recordedReferencesReads): the one statement refs.Closure sent that holds
