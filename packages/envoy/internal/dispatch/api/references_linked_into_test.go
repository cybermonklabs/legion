package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	linkedIntoOwnBlocks     = 50
	linkedIntoLinkingBlocks = 20
)

const referencesGrowthBound = 7

// The references read of an issue that 10,000 blocks of other documents link into answers 200
// through the server's own route inside its 2 s budget (referencesClosureBound), and linked_from
// lists each of the 500 documents that hold those blocks once; and the read's work grows with the
// links it reads, not with the links times the issue's own targets.
//
// The seed stands for production, where 17 issues never got a 200 from the route and 57 of its 65
// statement timeouts were in its in statement (refs' linksInQuery). The issue holds its spec and
// 40 documents of 50 blocks, so its own targets are 2,042 - the issue, its 41 documents and their
// 2,000 blocks - about the size of the issue measured on a copy seeded at production's size; refs'
// oneRowPerNode's comment gives the read's times there and on this seed. Here 500 documents of 20
// blocks link into the issue's documents, each block mentioning one of their 2,000 blocks: 10,000
// links, 5 into each block. The server's sessions run with JIT off, as production's Cloud SQL runs
// every statement: it does not support PostgreSQL's LLVM JIT.
//
// The budget alone measures the machine as much as the query: the array of the negative controls
// below reads that issue in 0.9 s on the build farm, inside it, and in about 6 s in the
// implementer's pod. So the test also seeds an issue a fifth the size: its spec and 8 documents of
// 50 blocks, so 410 own targets, and 100 documents of 20 blocks that link into them, 2,000 links, 5
// into each block. A read linear in its links reads 5 times the rows at the large issue as at the
// small one; a test of each link against every own target makes 10,000 × 2,042 comparisons at the
// one and 2,000 × 410 at the other, 25 times as many.
//
// The growth is counted, not timed, since a ratio of two read times moves with the load on the
// machine. Each statement refs.Closure sends for each issue is explained with ANALYZE under each
// plan-cache mode, since pgx prepares every statement and the server may run either plan, and the
// rows its plan's nodes handled are summed over the read (closureWork); the large issue's sum is
// at most referencesGrowthBound times the small one's. The count sees a read that grows with the
// links times the own nodes wherever that growth shows as rows, in any statement of the read: an
// own node read again for each link, or a join that tests each link against each own node of its
// kind. It does not see comparisons inside one expression, as the array's test of each link row
// makes: TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin holds the in
// statement's plan to an anti-join and fails on the array, so neither check alone holds the whole
// read. The route then reads the large issue 3 times, and their median answers 200 inside the
// budget: one read a slow spell of the machine pushes past it does not fail the test, and two do.
// Each issue has a database and a server of its own (seedLinkedIntoIssue).
//
// One document of each side is written through the API, and the rest are copies of its rows
// written in SQL (seedDocumentCopies), so the rows the read reads are as the server's own writes
// make them. The database is then vacuumed and analyzed, as dispatch-seed leaves the database it
// seeds.
//
// Negative controls, each written into oneRowPerNode's exclusion in place of its `not exists`,
// with the rows of each mode's plans on PostgreSQL 18.6 and what
// TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin, the plan test, makes of it:
//   - the array, `where not (row(f.node_kind, f.node_id) = any(array(select row(x.kind, x.id) from
//     ` + own + ` x)))`: 4.11 times the rows, under the bound, and every route read answers 200
//     inside the budget on a fast machine; the plan test fails on it.
//   - a scan of the own targets for each link, `offset 0` in the `not exists`' subquery: 24.05
//     times the rows, and the plan test fails on it too.
//   - an anti-join keyed by the kind alone, `x.kind = f.node_kind and x.id >= f.node_id and x.id
//     <= f.node_id`, which tests each link against every own node of its kind: 10.34 times the
//     rows, and the plan test passes, since its anti-join's condition names x.kind and x.id.
//
//nolint:paralleltest // it holds the route's reads to their 2 s budget (referencesClosureBound), wall clock that the load of the tests beside it can push past.
func TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks(t *testing.T) {
	small := seedLinkedIntoIssue(t, 8, 100)
	large := seedLinkedIntoIssue(t, 40, 500)
	const reads = 3

	smallWork, largeWork := closureWork(t, small), closureWork(t, large)
	for _, mode := range explaintest.PlanCacheModes {
		smallRows, largeRows := sumRows(smallWork[mode]), sumRows(largeWork[mode])
		ratio := largeRows / smallRows
		if ratio > referencesGrowthBound {
			t.Errorf("under %s the plans of refs.Closure's read of an issue %d blocks link into handled %.0f rows (%s), %.2f times the %.0f (%s) of an issue %d blocks link into; want at most %v times (referencesGrowthBound)",
				mode, large.links, largeRows, describeRows(largeWork[mode]), ratio, smallRows, describeRows(smallWork[mode]), small.links, referencesGrowthBound)
		} else {
			t.Logf("under %s the plans of refs.Closure's read handled %.0f rows (%s) for the issue %d blocks link into and %.0f rows (%s) for the issue %d blocks link into, %.2f times as many, at most %v",
				mode, smallRows, describeRows(smallWork[mode]), small.links, largeRows, describeRows(largeWork[mode]), large.links, ratio, referencesGrowthBound)
		}
	}

	var answer *httptest.ResponseRecorder
	var inside int
	routeReads := make([]string, 0, reads)
	for range reads {
		started := time.Now()
		response := issueReferencesRequest(t, large.handler, large.key, "")
		took := time.Since(started)
		described := strconv.Itoa(response.Code) + " in " + took.Round(time.Millisecond).String()
		if response.Code != http.StatusOK {
			described += " " + strings.TrimSpace(response.Body.String())
		}
		routeReads = append(routeReads, described)
		if response.Code == http.StatusOK && took <= referencesClosureBound {
			inside++
			if answer == nil {
				answer = response
			}
		}
	}
	if inside <= reads/2 {
		t.Errorf("the route's %d reads of the references of an issue %d blocks link into answered %s; want their median to answer 200 inside the %s budget",
			reads, large.links, strings.Join(routeReads, "; "), referencesClosureBound)
	} else {
		t.Logf("the route's %d reads of the references of the issue %d blocks link into answered %s", reads, large.links, strings.Join(routeReads, "; "))
	}

	if answer == nil {
		return
	}
	references := decodeBody[model.IssueReferences](t, answer)
	listed := map[string]int{}
	var others []string
	for _, row := range references.LinkedFrom {
		if row.Node.Kind != "artifact" || !large.linking[row.Node.ID] {
			others = append(others, row.Node.Kind+" "+row.Node.ID)
			continue
		}
		listed[row.Node.ID]++
	}
	var missing, repeated int
	for id := range large.linking {
		switch count := listed[id]; {
		case count == 0:
			missing++
		case count > 1:
			repeated++
		}
	}
	if missing != 0 || repeated != 0 || len(others) != 0 {
		t.Errorf("linked_from holds %d rows: %d of the %d linking documents missing, %d listed more than once, and %d other nodes %v; want each linking document once",
			len(references.LinkedFrom), missing, len(large.linking), repeated, len(others), others)
	}
}

var linkedIntoReader = model.Actor{Kind: "user", ID: "alice", Proven: true}

func closureWork(t *testing.T, issue linkedIntoIssue) map[string][]float64 {
	t.Helper()
	ctx := context.Background()
	statements := closureStatements(t, ctx, issue)
	work := map[string][]float64{}
	for _, mode := range explaintest.PlanCacheModes {
		for _, statement := range statements {
			plan := explaintest.ExplainBuffered(t, ctx, issue.served.Pool, statement, mode, "json")
			work[mode] = append(work[mode], planRowsHandled(explaintest.Nodes(t, plan)))
		}
		if rows := sumRows(work[mode]); rows < float64(issue.links) {
			t.Fatalf("under %s the plans of refs.Closure's %d statements for %s handled %.0f rows (%s), fewer than its %d links",
				mode, len(statements), issue.key, rows, describeRows(work[mode]), issue.links)
		}
	}
	return work
}

func closureStatements(t *testing.T, ctx context.Context, issue linkedIntoIssue) []explaintest.Statement {
	t.Helper()
	tx, err := issue.served.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references read of %s: %v", issue.key, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	recorded := &explaintest.RecordedTx{Tx: tx}
	references, err := refs.Closure(ctx, recorded, linkedIntoReader, issue.key, text.Origins{})
	if err != nil {
		t.Fatalf("refs.Closure's read of the references of %s: %v", issue.key, err)
	}
	if len(references.LinkedFrom) != len(issue.linking) {
		t.Fatalf("refs.Closure's read of the references of %s lists %d nodes in linked_from, want its %d linking documents",
			issue.key, len(references.LinkedFrom), len(issue.linking))
	}
	return recorded.Sent
}

func planRowsHandled(nodes []explaintest.Node) float64 {
	var rows float64
	for _, node := range nodes {
		rows += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByJoinFilter + node.RowsRemovedByIndexRecheck) * node.Loops
	}
	return rows
}

func sumRows(statements []float64) float64 {
	var rows float64
	for _, statementRows := range statements {
		rows += statementRows
	}
	return rows
}

func describeRows(statements []float64) string {
	described := make([]string, len(statements))
	for at, rows := range statements {
		described[at] = strconv.FormatFloat(rows, 'f', 0, 64)
	}
	return strings.Join(described, " + ")
}

type linkedIntoIssue struct {
	handler http.Handler
	server  *server
	served  *store.Store
	key     string
	links   int
	linking map[string]bool
}

func seedLinkedIntoIssue(t *testing.T, ownDocuments, linkingDocuments int) linkedIntoIssue {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	served := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
	handler, _, _, registered := newRegisteredTestServer(t, testServerOptions{store: served, referencesBound: referencesClosureBound})
	var jit string
	if err := served.Pool.QueryRow(ctx, `select current_setting('jit')`).Scan(&jit); err != nil || jit != "off" {
		t.Fatalf("the server's sessions read jit = %q (%v), want off", jit, err)
	}

	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "OPS")
	issue := createReferenceAPIIssue(t, handler, "CORE")

	ownTexts := make([]string, linkedIntoOwnBlocks)
	for index := range ownTexts {
		ownTexts[index] = "Block " + strconv.Itoa(index+1) + " of a document of the issue's own."
	}
	ownTemplate := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "own-1.md", paragraphsMarkdown(ownTexts)).Artifact
	ownTemplateBlocks := templateBlockIDs(t, served, ownTemplate.ID, ownTexts)
	type ownBlock struct{ slug, refKey, id string }
	own := make([]ownBlock, 0, ownDocuments*linkedIntoOwnBlocks)
	for _, id := range ownTemplateBlocks {
		own = append(own, ownBlock{ownTemplate.Slug, ownTemplate.RefKey, id})
	}
	ownCopies := make([]seededDocument, 0, ownDocuments-1)
	for number := 2; number <= ownDocuments; number++ {
		slug := "own-" + strconv.Itoa(number) + "-md"
		document := seededDocument{
			id: uuid.NewString(), slug: slug, name: "own-" + strconv.Itoa(number) + ".md",
			refKey: issue.Key + "/" + slug, markdown: paragraphsMarkdown(ownTexts),
		}
		for index, text := range ownTexts {
			block := seededBlock{template: ownTemplateBlocks[index], id: uuid.NewString(), text: text}
			document.blocks = append(document.blocks, block)
			own = append(own, ownBlock{slug, document.refKey, block.id})
		}
		ownCopies = append(ownCopies, document)
	}

	linkTexts := func(document int) (texts, targets []string) {
		for index := range linkedIntoLinkingBlocks {
			target := own[(document*linkedIntoLinkingBlocks+index)%len(own)]
			texts = append(texts, "Block "+strconv.Itoa(index+1)+" cites dispatch://"+issue.Key+"/artifact/"+target.slug+"#b-"+target.id+" here.")
			targets = append(targets, target.refKey+"#"+target.id)
		}
		return texts, targets
	}
	templateTexts, _ := linkTexts(0)
	linkingTemplate := createProjectDocument(t, handler, "OPS", "Linking document 1", paragraphsMarkdown(templateTexts))
	linkingTemplateBlocks := templateBlockIDs(t, served, linkingTemplate.ID, templateTexts)
	linking := map[string]bool{linkingTemplate.ID: true}
	linkingCopies := make([]seededDocument, 0, linkingDocuments-1)
	for document := 1; document < linkingDocuments; document++ {
		texts, targets := linkTexts(document)
		number := strconv.Itoa(document + 1)
		copied := seededDocument{
			id: uuid.NewString(), slug: "linking-document-" + number, name: "Linking document " + number,
			refKey: "OPS/linking-document-" + number, markdown: paragraphsMarkdown(texts),
		}
		for index, text := range texts {
			copied.blocks = append(copied.blocks, seededBlock{template: linkingTemplateBlocks[index], id: uuid.NewString(), text: text, target: targets[index]})
		}
		linking[copied.id] = true
		linkingCopies = append(linkingCopies, copied)
	}

	seeded := time.Now()
	seedDocumentCopies(t, served, ownTemplate, ownCopies)
	seedDocumentCopies(t, served, linkingTemplate, linkingCopies)
	if _, err := served.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum and analyze the seeded database: %v", err)
	}
	var ownBlocks, linksInto int
	if err := served.Pool.QueryRow(ctx, `
		select (select count(*) from document_blocks d join artifacts a on a.id = d.artifact_id where a.issue_key = $1),
		       (select count(*) from block_refs r
		        join document_blocks d on d.node_id = r.to_id
		        join artifacts a on a.id = d.artifact_id
		        where a.issue_key = $1 and r.to_kind = 'block' and r.kind = 'mentions')
	`, issue.Key).Scan(&ownBlocks, &linksInto); err != nil {
		t.Fatalf("count the seed's blocks and links: %v", err)
	}
	if want := ownDocuments * linkedIntoOwnBlocks; ownBlocks != want {
		t.Fatalf("the issue's documents hold %d blocks, want %d", ownBlocks, want)
	}
	if want := linkingDocuments * linkedIntoLinkingBlocks; linksInto != want {
		t.Fatalf("%d block links reach the issue's blocks, want %d", linksInto, want)
	}
	t.Logf("seed: %d own blocks, %d links into them from %d documents, copied and vacuumed in %s",
		ownBlocks, linksInto, len(linking), time.Since(seeded).Round(time.Millisecond))
	return linkedIntoIssue{handler: handler, server: registered, served: served, key: issue.Key, links: linksInto, linking: linking}
}

func paragraphsMarkdown(texts []string) string {
	return strings.Join(texts, "\n\n") + "\n"
}

func templateBlockIDs(t *testing.T, database *store.Store, id string, texts []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, excerpt,
		       text_sha256 = encode(sha256(convert_to(excerpt, 'UTF8')), 'hex') and parent_block_id is null
		from document_blocks where artifact_id = $1
	`, id)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", id, err)
	}
	defer rows.Close()
	places := make(map[string]int, len(texts))
	for index, text := range texts {
		places[text] = index
	}
	ids := make([]string, len(texts))
	for rows.Next() {
		var blockID, excerpt string
		var copiable bool
		if err := rows.Scan(&blockID, &excerpt, &copiable); err != nil {
			t.Fatalf("scan a block of %s: %v", id, err)
		}
		index, found := places[excerpt]
		if !found || !copiable || ids[index] != "" {
			t.Fatalf("block %s of %s, %q, is not one top-level block of a paragraph its document was written with, whose excerpt is its text and whose text_sha256 is that text's SHA-256", blockID, id, excerpt)
		}
		ids[index] = blockID
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of %s: %v", id, err)
	}
	for index, blockID := range ids {
		if blockID == "" {
			t.Fatalf("%s holds no block of its paragraph %q", id, texts[index])
		}
	}
	return ids
}

type seededDocument struct {
	id, slug, name, refKey, markdown string
	blocks                           []seededBlock
}

type seededBlock struct {
	template, id, text, target string
}

func seedDocumentCopies(t *testing.T, database *store.Store, template model.Artifact, copies []seededDocument) {
	t.Helper()
	ctx := context.Background()
	documents := make([][]any, 0, len(copies))
	var blocks [][]any
	for _, document := range copies {
		documents = append(documents, []any{document.id, document.slug, document.name, document.refKey, document.markdown})
		for _, block := range document.blocks {
			var target any
			if block.target != "" {
				target = block.target
			}
			blocks = append(blocks, []any{document.id, document.refKey, block.template, block.id, document.refKey + "#" + block.id, block.text, target})
		}
	}
	steps := []struct {
		what, sql string
		args      []any
	}{
		{"the documents", `
			insert into artifacts (id, issue_key, slug, name, kind, is_primary, created_by, created_at, project_key, ref_key, last_seq, session_id, role)
			select d.id::uuid, a.issue_key, d.slug, d.name, a.kind, a.is_primary, a.created_by, a.created_at, a.project_key, d.ref_key, a.last_seq, a.session_id, a.role
			from seeded_documents d cross join artifacts a where a.id = $1`, []any{template.ID}},
		{"the store's nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
			select n.kind, d.ref_key, n.supertag, n.visibility, n.state, n.attributes, n.made_at, n.made_by, n.source_event, n.project_key, n.parties
			from seeded_documents d join graph_nodes n on n.kind = 'artifact' and n.id = $1::text
			union all
			select n.kind, b.node_id, n.supertag, n.visibility, n.state, n.attributes, n.made_at, n.made_by, n.source_event, n.project_key, n.parties
			from seeded_blocks b join graph_nodes n on n.kind = 'block' and n.id = $1::text || '#' || b.template_block`, []any{template.RefKey}},
		{"the store's tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			select g.from_kind, d.ref_key, g.kind, g.to_kind, g.to_id, g.at, g.who, g.source_event, g.legacy_source_seq, g.asserted
			from seeded_documents d join graph_tuples g on g.from_kind = 'artifact' and g.from_id = $1::text
			union all
			select g.from_kind, b.node_id, g.kind, g.to_kind,
			       case when g.to_id = $1::text then b.ref_key when g.to_kind = 'block' then b.target else g.to_id end,
			       g.at, g.who, g.source_event, g.legacy_source_seq, g.asserted
			from seeded_blocks b join graph_tuples g on g.from_kind = 'block' and g.from_id = $1::text || '#' || b.template_block`, []any{template.RefKey}},
		{"the versions", `
			insert into artifact_versions (artifact_id, number, markdown, content, mime, size, sha256, authors, named, summary, created_at, doc_update_version)
			select d.id::uuid, v.number, d.markdown, v.content, v.mime, v.size, v.sha256, v.authors, v.named, v.summary, v.created_at, v.doc_update_version
			from seeded_documents d cross join artifact_versions v where v.artifact_id = $1`, []any{template.ID}},
		{"the block index's version", `
			insert into document_block_versions (artifact_id, version, windows_owed_at, store_version, store_owed_at, store_owed_rule)
			select d.id::uuid, v.version, v.windows_owed_at, v.store_version, v.store_owed_at, v.store_owed_rule
			from seeded_documents d cross join document_block_versions v where v.artifact_id = $1
			on conflict (artifact_id) do update set version = excluded.version, windows_owed_at = excluded.windows_owed_at,
				store_version = excluded.store_version, store_owed_at = excluded.store_owed_at, store_owed_rule = excluded.store_owed_rule`, []any{template.ID}},
		{"the grammar index's debts", `
			delete from refs_grammar_owed o using seeded_documents d
			where o.id = d.id::uuid and o.kind not in (select t.kind from refs_grammar_owed t where t.id = $1)`, []any{template.ID}},
		{"the indexed versions", `
			insert into document_indexed_versions (artifact_id, version)
			select d.id::uuid, v.version from seeded_documents d cross join document_indexed_versions v where v.artifact_id = $1`, []any{template.ID}},
		{"the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at, node_kind, node_address, parent_block_id)
			select b.document::uuid, b.block_id, b.node_id, t.type, encode(sha256(convert_to(b.text, 'UTF8')), 'hex'), b.text,
			       t.changed_version, t.changed_at, t.created_at, t.node_kind, case when t.node_kind is not null then b.node_id end, t.parent_block_id
			from seeded_blocks b join document_blocks t on t.artifact_id = $1 and t.block_id = b.template_block`, []any{template.ID}},
		{"the blocks' texts", `
			insert into document_block_texts (artifact_id, block_id, version, text)
			select b.document::uuid, b.block_id, t.version, b.text
			from seeded_blocks b join document_block_texts t on t.artifact_id = $1 and t.block_id = b.template_block`, []any{template.ID}},
		{"the blocks' links", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_at, created_version, source_seq, to_types, node_kind, node_address)
			select b.document::uuid, b.block_id, b.node_id, r.to_kind, b.target, r.kind, r.created_at, r.created_version, r.source_seq, r.to_types,
			       r.node_kind, case when r.node_kind is not null then b.node_id end
			from seeded_blocks b join block_refs r on r.artifact_id = $1 and r.block_id = b.template_block`, []any{template.ID}},
		{"the documents' mentions", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
			select r.from_kind, b.document, r.to_kind, b.target, r.kind, r.created_at, r.source_seq, b.block_id, b.text, r.excerpt_version
			from seeded_blocks b join refs r on r.from_kind = 'artifact' and r.from_id = $1::text and r.excerpt_block_id = b.template_block`, []any{template.ID}},
		{"the documents' excerpt freshness", `
			insert into reference_excerpt_freshness (artifact_id, version)
			select d.id::uuid, f.version from seeded_documents d join reference_excerpt_freshness f on f.artifact_id = $1`, []any{template.ID}},
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			create temp table seeded_documents (id text, slug text, name text, ref_key text, markdown text) on commit drop;
			create temp table seeded_blocks (document text, ref_key text, template_block text, block_id text, node_id text, text text, target text) on commit drop
		`); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"seeded_documents"}, []string{"id", "slug", "name", "ref_key", "markdown"}, pgx.CopyFromRows(documents)); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"seeded_blocks"}, []string{"document", "ref_key", "template_block", "block_id", "node_id", "text", "target"}, pgx.CopyFromRows(blocks)); err != nil {
			return err
		}
		for _, step := range steps {
			if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
				return fmt.Errorf("copy %s: %w", step.what, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("copy %s %d times: %v", template.RefKey, len(copies), err)
	}
}
