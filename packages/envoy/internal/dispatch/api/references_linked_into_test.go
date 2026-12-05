package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The sizes of TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks' seed: the issue's
// own documents and the current blocks each one holds, 2,000 blocks, and the other documents and
// the blocks each one holds, 10,000 blocks, each of which mentions one of the 2,000.
const (
	linkedIntoOwnDocuments     = 40
	linkedIntoOwnBlocks        = 50
	linkedIntoLinkingDocuments = 500
	linkedIntoLinkingBlocks    = 20
)

// The references read of an issue that 10,000 blocks of other documents link into answers 200
// through the server's own route, inside its 2 s budget (referencesClosureBound), and linked_from
// lists each of the 500 documents that hold those blocks once.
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
// seedLinkedInto writes the seed. One document of each side is written through the API, and the
// rest are copies of its rows written in SQL (seedDocumentCopies), so the rows the read reads are
// as the server's own writes make them. The database is then vacuumed and analyzed, as
// dispatch-seed leaves the database it seeds.
//
// Negative control: with the array put back in oneRowPerNode,
// `not (row(f.node_kind, f.node_id) = any(array(...)))` over `select row(o.kind, o.id) from own o`
// in the out statement and `select row(t.kind, t.id) from targets t` in the in statement, the read
// answers 503 REFERENCES_TIMEOUT on a slow machine, where the test fails at its status, and 200 on
// a fast one, where it passes.
// TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin is the control that fails on
// every machine: it holds the in statement's plan to the anti-join.
func TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks(t *testing.T) {
	// Not parallel: it holds the read to a wall-clock budget, the route's 2 s
	// (referencesClosureBound), which the package's parallel tests would share the machine with.
	seed := seedLinkedInto(t)

	started := time.Now()
	response := issueReferencesRequest(t, seed.handler, seed.issue.Key, "")
	took := time.Since(started)
	t.Logf("the references read of %s, which %d blocks link into, answered %d in %s", seed.issue.Key, seed.linksInto, response.Code, took.Round(time.Millisecond))
	if response.Code != http.StatusOK {
		t.Fatalf("references of an issue %d blocks link into: status=%d after %s body=%s, want 200 inside the %s budget",
			seed.linksInto, response.Code, took.Round(time.Millisecond), response.Body.String(), referencesClosureBound)
	}
	answer := decodeBody[model.IssueReferences](t, response)
	listed := map[string]int{}
	var others []string
	for _, row := range answer.LinkedFrom {
		if row.Node.Kind != "artifact" || !seed.linking[row.Node.ID] {
			others = append(others, row.Node.Kind+" "+row.Node.ID)
			continue
		}
		listed[row.Node.ID]++
	}
	var missing, repeated int
	for id := range seed.linking {
		switch count := listed[id]; {
		case count == 0:
			missing++
		case count > 1:
			repeated++
		}
	}
	if missing != 0 || repeated != 0 || len(others) != 0 {
		t.Errorf("linked_from holds %d rows: %d of the %d linking documents missing, %d listed more than once, and %d other nodes %v; want each linking document once",
			len(answer.LinkedFrom), missing, len(seed.linking), repeated, len(others), others)
	}
}

// linkedIntoSeed is what seedLinkedInto seeded: the server that serves it, through handler, and
// its store, whose every session runs with JIT off; the issue; how many block links reach the
// issue's blocks; and the id of each document that holds those links.
type linkedIntoSeed struct {
	handler   http.Handler
	server    *server
	store     *store.Store
	issue     model.Issue
	linksInto int
	linking   map[string]bool
}

// seedLinkedInto writes the seed TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks
// describes, which TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin reads too,
// on a database of its own whose server reads it with JIT off: an issue whose 40 documents beside
// its spec hold 50 blocks each, and 500 other documents of 20 blocks, each block mentioning one of
// the issue's 2,000 (seedIssueLinkedInto, which fails t unless the issue's documents hold 2,000
// blocks and 10,000 block links reach them).
func seedLinkedInto(t *testing.T) linkedIntoSeed {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	served := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
	handler, _, _, registered := newRegisteredTestServer(t, testServerOptions{store: served})
	var jit string
	if err := served.Pool.QueryRow(ctx, `select current_setting('jit')`).Scan(&jit); err != nil || jit != "off" {
		t.Fatalf("the server's sessions read jit = %q (%v), want off", jit, err)
	}

	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "OPS")
	issue := createReferenceAPIIssue(t, handler, "CORE")

	seeded := time.Now()
	layout := linkedIntoLayout{
		ownDocuments: linkedIntoOwnDocuments, ownBlocks: linkedIntoOwnBlocks,
		linkingDocuments: linkedIntoLinkingDocuments, linkingBlocks: linkedIntoLinkingBlocks,
	}
	documents := seedIssueLinkedInto(t, handler, served, issue, "OPS", layout, linkedIntoNames{own: "own-", linking: "Linking document "}, uuid.NewString)
	if _, err := served.Pool.Exec(ctx, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum and analyze the seeded database: %v", err)
	}
	linking := make(map[string]bool, len(documents))
	for _, document := range documents {
		linking[document.id] = true
	}
	linksInto := layout.linkingDocuments * layout.linkingBlocks
	t.Logf("seed: %d own blocks, %d links into them from %d documents, written and vacuumed in %s",
		layout.ownDocuments*layout.ownBlocks, linksInto, len(linking), time.Since(seeded).Round(time.Millisecond))
	return linkedIntoSeed{handler: handler, server: registered, store: served, issue: issue, linksInto: linksInto, linking: linking}
}

// linkedIntoLayout is the shape seedIssueLinkedInto writes for an issue: how many documents the
// issue holds and how many blocks each, and how many documents of another project link into them
// and how many blocks each of those holds, every one of which mentions one of the issue's blocks.
// Every document of a side holds as many blocks, since all but its first are copies of the rows
// the API wrote for that one.
type linkedIntoLayout struct {
	ownDocuments, ownBlocks, linkingDocuments, linkingBlocks int
}

// linkedIntoNames name the documents seedIssueLinkedInto writes: an own document is own, its
// number and ".md", and a linking document is linking and its number, each slug the name's
// (model.ArtifactSlug).
type linkedIntoNames struct{ own, linking string }

// linkingDocument is a document seedIssueLinkedInto wrote that links into the issue: its uuid and
// ref_key, and the node id of the block each of its blocks mentions, in their order.
type linkingDocument struct {
	id, refKey string
	targets    []string
}

// seedIssueLinkedInto writes layout's documents for issue: its own documents, and the linking
// documents of project, block j of linking document k mentioning the issue's own block
// (k*linkingBlocks+j) mod their count. One document of each side is written through the API,
// and the rest are copies of its rows written in SQL (seedDocumentCopies), each copy and each of
// its blocks named by newID, so the rows a read reads are as the server's own writes make them.
// It fails t unless the issue's documents hold ownDocuments*ownBlocks blocks and
// linkingDocuments*linkingBlocks block links reach them, and answers the linking documents, the
// one the API wrote first.
func seedIssueLinkedInto(t *testing.T, handler http.Handler, database *store.Store, issue model.Issue, project string, layout linkedIntoLayout, names linkedIntoNames, newID func() string) []linkingDocument {
	t.Helper()
	// The issue's own documents: the first through the API, and the others its copies. own lists
	// their blocks, document by document, each in its place in its document.
	ownTexts := make([]string, layout.ownBlocks)
	for index := range ownTexts {
		ownTexts[index] = "Block " + strconv.Itoa(index+1) + " of a document of the issue's own."
	}
	ownTemplate := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, names.own+"1.md", paragraphsMarkdown(ownTexts)).Artifact
	ownTemplateBlocks := templateBlockIDs(t, database, ownTemplate.ID, ownTexts)
	type ownBlock struct{ slug, refKey, id string }
	own := make([]ownBlock, 0, layout.ownDocuments*layout.ownBlocks)
	for _, id := range ownTemplateBlocks {
		own = append(own, ownBlock{ownTemplate.Slug, ownTemplate.RefKey, id})
	}
	ownCopies := make([]seededDocument, 0, layout.ownDocuments-1)
	for number := 2; number <= layout.ownDocuments; number++ {
		name := names.own + strconv.Itoa(number) + ".md"
		slug := model.ArtifactSlug(name)
		document := seededDocument{
			id: newID(), slug: slug, name: name,
			refKey: issue.Key + "/" + slug, markdown: paragraphsMarkdown(ownTexts),
		}
		for index, text := range ownTexts {
			block := seededBlock{template: ownTemplateBlocks[index], id: newID(), text: text}
			document.blocks = append(document.blocks, block)
			own = append(own, ownBlock{slug, document.refKey, block.id})
		}
		ownCopies = append(ownCopies, document)
	}

	// The linking documents: the first through the API, and the others its copies. Block j of
	// document k mentions the block own[(k*linkingBlocks+j) mod len(own)].
	linkTexts := func(document int) (texts, targets []string) {
		for index := range layout.linkingBlocks {
			target := own[(document*layout.linkingBlocks+index)%len(own)]
			texts = append(texts, "Block "+strconv.Itoa(index+1)+" cites dispatch://"+issue.Key+"/artifact/"+target.slug+"#b-"+target.id+" here.")
			targets = append(targets, target.refKey+"#"+target.id)
		}
		return texts, targets
	}
	templateTexts, templateTargets := linkTexts(0)
	linkingTemplate := createProjectDocument(t, handler, project, names.linking+"1", paragraphsMarkdown(templateTexts))
	linkingTemplateBlocks := templateBlockIDs(t, database, linkingTemplate.ID, templateTexts)
	linking := make([]linkingDocument, 0, layout.linkingDocuments)
	linking = append(linking, linkingDocument{linkingTemplate.ID, linkingTemplate.RefKey, templateTargets})
	linkingCopies := make([]seededDocument, 0, layout.linkingDocuments-1)
	for document := 1; document < layout.linkingDocuments; document++ {
		texts, targets := linkTexts(document)
		name := names.linking + strconv.Itoa(document+1)
		slug := model.ArtifactSlug(name)
		copied := seededDocument{
			id: newID(), slug: slug, name: name,
			refKey: project + "/" + slug, markdown: paragraphsMarkdown(texts),
		}
		for index, text := range texts {
			copied.blocks = append(copied.blocks, seededBlock{template: linkingTemplateBlocks[index], id: newID(), text: text, target: targets[index]})
		}
		linking = append(linking, linkingDocument{copied.id, copied.refKey, targets})
		linkingCopies = append(linkingCopies, copied)
	}

	seedDocumentCopies(t, database, ownTemplate, ownCopies)
	seedDocumentCopies(t, database, linkingTemplate, linkingCopies)
	var ownBlocks, linksInto int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from document_blocks d join artifacts a on a.id = d.artifact_id where a.issue_key = $1),
		       (select count(*) from block_refs r
		        join document_blocks d on d.node_id = r.to_id
		        join artifacts a on a.id = d.artifact_id
		        where a.issue_key = $1 and r.to_kind = 'block' and r.kind = 'mentions')
	`, issue.Key).Scan(&ownBlocks, &linksInto); err != nil {
		t.Fatalf("count the blocks of %s and the links into them: %v", issue.Key, err)
	}
	if want := layout.ownDocuments * layout.ownBlocks; ownBlocks != want {
		t.Fatalf("the documents of %s hold %d blocks, want %d", issue.Key, ownBlocks, want)
	}
	if want := layout.linkingDocuments * layout.linkingBlocks; linksInto != want {
		t.Fatalf("%d block links reach the blocks of %s, want %d", linksInto, issue.Key, want)
	}
	return linking
}

// paragraphsMarkdown is the markdown of a document of texts, one paragraph each.
func paragraphsMarkdown(texts []string) string {
	return strings.Join(texts, "\n\n") + "\n"
}

// templateBlockIDs is the id of the block the API wrote for each of texts, in their order, in the
// document id, a document of those paragraphs alone. Each block's excerpt is its whole text, its
// text_sha256 the SHA-256 of that text, and it sits at the document's top level, which is how
// seedDocumentCopies writes a copy's blocks; a block that is not so fails the test.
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

// seededDocument is a copy seedDocumentCopies writes of a document the API wrote: its uuid, slug,
// name and ref_key, the markdown of its one version, its owner, and its blocks. The owner is
// issueKey and projectKey, an issue and its project, or for a project's document projectKey
// alone; a copy whose projectKey is empty has the template's owner.
type seededDocument struct {
	id, slug, name, refKey, markdown string
	issueKey, projectKey             string
	blocks                           []seededBlock
}

// seededBlock is a block of a seededDocument: the template's block in its place, its own id, its
// text, and the node id of what it mentions, where it mentions something.
type seededBlock struct {
	template, id, text, target string
}

// copiedOwner is the arm of the case that writes a copied tuple's to_id, in a statement that reads
// the template's artifacts row as t and the copy's seeded_documents row as d, for a tuple that
// names the template's owner: an issue tuple naming its issue, or a project tuple or the project
// attribute naming its project, names the copy's instead.
const copiedOwner = `when g.to_kind = 'issue' and g.to_id = t.issue_key then d.issue_key
			            when g.to_id = t.project_key and (g.to_kind = 'project' or (g.to_kind = 'value' and g.kind = 'project')) then d.project_key`

// seedDocumentCopies writes copies, each a copy of the rows the API wrote for template, in one
// transaction. Each copy takes the template's rows with its own uuid, slug, name, ref_key, owner
// and markdown, its own block ids, and each block's own text and the target it mentions: the
// artifacts row; the store's nodes of the document and its blocks, which the rows of its blocks
// and their links name, and its tuples about them (graph_nodes, graph_tuples), a block's tuple of
// its link naming the copy's target; the version, with no render stamp, since a copy holds no
// document state of its own (doc_updates) to have rendered it from, as a version an upload writes
// without one does; the rows the version's triggers write, left as the template's write left them
// (document_block_versions, refs_grammar_owed); document_indexed_versions; the blocks and their
// texts, a block's node id being its document's ref_key, '#' and its block id; and each block's
// links (block_refs) and the document's mention of each target (refs). Every row that names the
// template's owner names the copy's: the artifacts row's issue_key and project_key, the
// project_key of the nodes, and the tuples copiedOwner rewrites. It writes no event.
func seedDocumentCopies(t *testing.T, database *store.Store, template model.Artifact, copies []seededDocument) {
	t.Helper()
	if len(copies) == 0 {
		return
	}
	ctx := context.Background()
	documents := make([][]any, 0, len(copies))
	var blocks [][]any
	for _, document := range copies {
		documents = append(documents, []any{document.id, document.slug, document.name, document.refKey, document.markdown,
			nullableText(document.issueKey), nullableText(document.projectKey)})
		for _, block := range document.blocks {
			blocks = append(blocks, []any{document.id, document.refKey, block.template, block.id, document.refKey + "#" + block.id, block.text, nullableText(block.target)})
		}
	}
	steps := []struct {
		what, sql string
		args      []any
	}{
		{"the copies' owners", `
			update seeded_documents d set issue_key = t.issue_key, project_key = t.project_key
			from artifacts t where t.id = $1 and d.project_key is null`, []any{template.ID}},
		{"the documents", `
			insert into artifacts (id, issue_key, slug, name, kind, is_primary, created_by, created_at, project_key, ref_key, last_seq, session_id, role)
			select d.id::uuid, d.issue_key, d.slug, d.name, a.kind, a.is_primary, a.created_by, a.created_at, d.project_key, d.ref_key, a.last_seq, a.session_id, a.role
			from seeded_documents d cross join artifacts a where a.id = $1`, []any{template.ID}},
		{"the store's nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
			select n.kind, d.ref_key, n.supertag, n.visibility, n.state, n.attributes, n.made_at, n.made_by, n.source_event,
			       case when n.project_key = t.project_key then d.project_key else n.project_key end, n.parties
			from seeded_documents d join artifacts t on t.id = $1 join graph_nodes n on n.kind = 'artifact' and n.id = t.ref_key
			union all
			select n.kind, b.node_id, n.supertag, n.visibility, n.state, n.attributes, n.made_at, n.made_by, n.source_event,
			       case when n.project_key = t.project_key then d.project_key else n.project_key end, n.parties
			from seeded_blocks b join seeded_documents d on d.id = b.document join artifacts t on t.id = $1
			join graph_nodes n on n.kind = 'block' and n.id = t.ref_key || '#' || b.template_block`, []any{template.ID}},
		{"the store's tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
			select g.from_kind, d.ref_key, g.kind, g.to_kind,
			       case ` + copiedOwner + `
			            else g.to_id end,
			       g.at, g.who, g.source_event, g.legacy_source_seq, g.asserted
			from seeded_documents d join artifacts t on t.id = $1 join graph_tuples g on g.from_kind = 'artifact' and g.from_id = t.ref_key
			union all
			select g.from_kind, b.node_id, g.kind, g.to_kind,
			       case when g.to_id = t.ref_key then b.ref_key
			            when exists (select from block_refs r where r.artifact_id = t.id and r.block_id = b.template_block
			                         and r.kind = g.kind and r.to_kind = g.to_kind and r.to_id = g.to_id) then b.target
			            ` + copiedOwner + `
			            else g.to_id end,
			       g.at, g.who, g.source_event, g.legacy_source_seq, g.asserted
			from seeded_blocks b join seeded_documents d on d.id = b.document join artifacts t on t.id = $1
			join graph_tuples g on g.from_kind = 'block' and g.from_id = t.ref_key || '#' || b.template_block`, []any{template.ID}},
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
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			create temp table seeded_documents (id text, slug text, name text, ref_key text, markdown text, issue_key text, project_key text) on commit drop;
			create temp table seeded_blocks (document text, ref_key text, template_block text, block_id text, node_id text, text text, target text) on commit drop
		`); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"seeded_documents"}, []string{"id", "slug", "name", "ref_key", "markdown", "issue_key", "project_key"}, pgx.CopyFromRows(documents)); err != nil {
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
