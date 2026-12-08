package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// writeDocuments writes every document with its versions and indexes the latest version of each,
// the only version a block index records (refs.PlanBlocks) and the only one search, the
// related-item check and every anchor read look at.
func (r *seedRun) writeDocuments(ctx context.Context) error {
	return r.inBatches(ctx, "documents", len(r.plan.documents), batchDocuments,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			for index := from; index < to; index++ {
				if err := r.writeDocument(ctx, tx, index); err != nil {
					return fmt.Errorf("document %s: %w", r.plan.documents[index].RefKey, err)
				}
			}
			return nil
		})
}

// writeDocument writes one document, its versions and the index of its latest version. The
// latest version's markdown is the markdown the renderer wrote (RenderWithBlockOffsets), not the
// markdown the renderer was given, because refs.PlanBlocks indexes `markdown[block.From:block.To]`
// and those offsets are into that render: a row holding anything else would index the wrong
// bytes.
func (r *seedRun) writeDocument(ctx context.Context, tx pgx.Tx, index int) error {
	document := r.plan.documents[index]
	var issueKey *string
	owner := ""
	if document.Issue >= 0 {
		issueKey = &r.plan.issues[document.Issue].Key
		owner = *issueKey
	}
	projectKey := r.plan.projects[document.Project].Key
	created := timeAt(index, len(r.plan.documents))
	// The document's node goes in before its row, in its project, as the server's upload writes
	// it (api's storeArtifact); the seed records no event of a document, so what the node write
	// states carries the sentinel.
	node := graphstore.ArtifactNode(graphstore.ArtifactRefKey(owner, projectKey, "", document.Slug), projectKey, "", seedAuthor, created)
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
		return fmt.Errorf("artifact node: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
		values ($1, $2, $3, $4, $5, 'doc', $6, $7::jsonb, $8, 0)
	`, document.ID, issueKey, projectKey, document.Slug,
		r.plan.vocabulary.phrase(r.random, 4), document.Primary, seedActor, created); err != nil {
		return fmt.Errorf("artifact row: %w", err)
	}

	var latest string
	var blocks []model.ArtifactBlock
	rows := make([][]any, 0, document.Versions)
	for number := 1; number <= document.Versions; number++ {
		bytes, band := r.versionBytes(document, number)
		r.bands[band]++
		markdown := r.plan.documentMarkdown(index, number, r.random, bytes)
		if number == document.Versions {
			rendered, offsets, tableRow, err := renderVersion(markdown)
			if err != nil {
				return err
			}
			if r.tableRow != "" && r.tableRow != tableRow {
				return fmt.Errorf("the table-row block id moved from %s to %s: every latest version is laid out alike, so an anchor written for one names the same row in each",
					r.tableRow, tableRow)
			}
			r.tableRow = tableRow
			latest, blocks = rendered, offsets
			markdown = rendered
		}
		rows = append(rows, []any{
			uuidFor("artifact_version", index*versionsPerManyVersionDocument+number),
			document.ID, number, markdown, "[]", number%7 == 0,
			created.Add(time.Duration(number-1) * versionStep),
		})
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"artifact_versions"},
		[]string{"id", "artifact_id", "number", "markdown", "authors", "named", "created_at"},
		pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("version rows: %w", err)
	}

	versionAt := created.Add(time.Duration(document.Versions-1) * versionStep)
	located := text.ExtractAt(latest, seedOrigins)
	// No block pointers and no typed facts: a typed block's `block[]` attribute is what carries
	// a pointer, and a decision, a reading or an ask is what the typed-node pass reads, and every
	// document this tool writes is plain markdown with no typed block in it, so the lists the
	// server builds from a document's block tree are empty here.
	//
	// The index the version is planned against is the one the document holds, which is empty:
	// this is its first indexing, the rows being written here. The seed's transaction joins no
	// write phase of anyone's, so the plan's statements run at once, as a batch of their own
	// (refs.IndexBlocks). The targets the plan moves are counted by nobody: the seed appends no
	// event for a document write, which is what names them.
	_, _, blockWrite, err := refs.IndexBlocks(ctx, tx, document.ID, document.Versions, versionAt, latest, blocks, located, nil, seedOrigins, refs.TypedFacts{})
	if err != nil {
		return fmt.Errorf("index blocks: %w", err)
	}
	// The seed records no event of a document's version, so what the index stated in the node
	// and tuple store carries the sentinel, the cause of a write no event recorded.
	if err := graphstore.Caused(ctx, tx, blockWrite, graphstore.NoEvent); err != nil {
		return fmt.Errorf("record what the block index stated: %w", err)
	}
	// The version write records the blocks and marks the document owed the windows that stand
	// for them, which the block-index tick's window arm writes (refs.BlockIndexing.Queue), so
	// the seed writes them here as that arm would: a seeded database a server has to window is
	// one it would rewrite.
	if err := refs.WriteDocumentWindows(ctx, tx, document.ID, latest, blocks); err != nil {
		return fmt.Errorf("write the document's windows: %w", err)
	}
	// The document's own references are reconciled after its blocks, as the server's own version
	// write reconciles them (docs.indexRenderedVersion): the block mentions of a first indexing
	// date from the document's refs row for their target, so they are written while the document
	// holds no refs row yet, and take this version's time. Its blocks are indexed, so the
	// reconciliation settles the document's row of the forms queue too.
	replacement, err := refs.PlanReplace(ctx, tx, "artifact", document.ID, text.Refs(located), &versionAt)
	if err != nil {
		return fmt.Errorf("index references: %w", err)
	}
	// The excerpts are stored at this version number, which is the document's highest:
	// refs.MarkStaleExcerpts re-owes a mention whose excerpt_version is below
	// max(artifact_versions.number) where the document's freshness is missing or below it too, so a
	// seed that wrote 1 would leave every one of the 28-version documents owed, which settle.go's
	// staleExcerptCounts refuses and a server started on the data set would rewrite. The record
	// writes the document's freshness row at this version as well, which staleExcerptCounts also
	// holds every document with a mention to. The record is the statement of the schema the
	// database carries: on one with no reference_excerpt_freshness (excerptFreshness), the release
	// before's, which keeps no freshness (recordExcerptsBeforeFreshness); on one with that table
	// and no reference_excerpt_owed (excerptOwed), that of the releases between the two
	// migrations, which deletes no owed row (recordExcerptsBeforeOwed). They are queued after the
	// reconciliation, whose rows the update reads (refs.QueueRecordExcerpts).
	excerpts := refs.MentionExcerpts(latest, blocks, located, seedOrigins)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		replacement.SettlingForms().Queue(b)
		switch {
		case !r.excerptFreshness:
			queueRecordExcerptsBeforeFreshness(b, document.ID, document.Versions, excerpts)
		case !r.excerptOwed:
			queueRecordExcerptsBeforeOwed(b, document.ID, document.Versions, excerpts)
		default:
			refs.QueueRecordExcerpts(b, document.ID, document.Versions, excerpts)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("index references: %w", err)
	}
	if document.Primary {
		if err := docs.RecordTaskProgressMarkdown(ctx, tx, document.ID, latest); err != nil {
			return fmt.Errorf("record task progress: %w", err)
		}
	}
	return nil
}

// writeLiveSpec writes document index, a --counts shape's subject spec (documentPlan.LiveSpec),
// in a transaction of its own, through the run's document service as an issue's create writes a
// spec. It takes the spec owner's lock first (store.LockOwner of store.OwnerOf: the issue's for an
// issue's spec, the artifact's own for a document no issue owns), before any graph, artifact,
// room or ledger write, as every writer of that owner takes it first. Then it writes the
// artifact's node and row, then joins the service's ledger to the transaction, which seeds the
// text, queues its first version, records its task progress, indexes its references and commits
// the transaction once the block index's queued writes land.
func (r *seedRun) writeLiveSpec(ctx context.Context, index int) error {
	document := r.plan.documents[index]
	live := document.LiveSpec
	var issueKey *string
	owner := ""
	if document.Issue >= 0 {
		issueKey = &r.plan.issues[document.Issue].Key
		owner = *issueKey
	}
	projectKey := r.plan.projects[document.Project].Key
	created := timeAt(index, len(r.plan.documents))
	actorJSON, err := r.actorJSON(live.Actor)
	if err != nil {
		return fmt.Errorf("the spec's author: %w", err)
	}
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := store.LockOwner(ctx, tx, *store.OwnerOf(issueKey, &document.ID)); err != nil {
		return fmt.Errorf("lock spec owner: %w", err)
	}
	node := graphstore.ArtifactNode(graphstore.ArtifactRefKey(owner, projectKey, "", document.Slug), projectKey, "", live.Actor, created)
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
		return fmt.Errorf("artifact node: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
		values ($1, $2, $3, $4, 'spec.md', 'doc', $5, $6::jsonb, $7, 0)
	`, document.ID, issueKey, projectKey, document.Slug, document.Primary, actorJSON, created); err != nil {
		return fmt.Errorf("artifact row: %w", err)
	}
	documentCtx, ledger := r.documents.Join(ctx, tx)
	defer ledger.Discard()
	ledger.RegisterPendingArtifact(document.ID, refs.DocumentAddress{
		RefKey:   document.RefKey,
		IssueKey: owner,
		Ref:      refs.ArtifactRef(issueKey, projectKey, nil, document.Slug, "doc", document.Primary),
		Project:  projectKey,
	})
	rendered, err := r.documents.SeedText(documentCtx, document.ID, live.Markdown, live.Actor)
	if err != nil {
		return fmt.Errorf("seed spec text: %w", err)
	}
	specVersion, err := ledger.QueueVersion(ctx, document.ID, rendered, []model.Actor{live.Actor}, nil)
	if err != nil {
		return fmt.Errorf("queue spec version: %w", err)
	}
	ledger.WroteVersionText(document.ID, rendered)
	documentReadBack := ledger.ReadBackOf(document.ID, rendered)
	if err := docs.RecordWrittenTaskProgress(documentCtx, tx, document.ID, documentReadBack, rendered); err != nil {
		return fmt.Errorf("record spec task progress: %w", err)
	}
	_, specBlocks, err := r.documents.IndexDocumentReferences(documentCtx, document.ID, specVersion.Number, rendered)
	if err != nil {
		return fmt.Errorf("index spec references: %w", err)
	}
	// CommitReading runs specBlocks's cause statement inside the ledger's transaction right
	// after the block index's queued writes land, then commits tx.
	return ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return graphstore.Caused(ctx, tx, specBlocks, graphstore.NoEvent)
	})
}

// recordExcerptsBeforeFreshness is the statement the release before 20261204150510 queued to record
// a document's excerpts (its refs.QueueRecordExcerpts), kept here for a database another commit
// migrated without reference_excerpt_freshness (--no-migrate, seedRun.excerptFreshness): it writes
// each mention of the document $1 owed an excerpt or stamped below version $2, with the block and
// the text $3 to $6 hold for its target, null where they hold none, stamped $2. Every mention of a
// seeded document is new, and so owed, so it writes the rows this release's record writes, without
// the freshness row that schema has no table for.
const recordExcerptsBeforeFreshness = `
	with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[]))
	update refs r
	set excerpt_version = $2,
	    (excerpt_block_id, excerpt_text) = (select e.block_id, e.text from e where e.kind = r.to_kind and e.id = r.to_id)
	where r.from_kind = 'artifact' and r.from_id = $1
	  and (r.excerpt_version is null or r.excerpt_version < $2)`

// queueRecordExcerptsBeforeFreshness queues recordExcerptsBeforeFreshness on a write phase's batch
// for the document fromID's version, with excerpts as the columns it unnests (refs.ExcerptColumns).
func queueRecordExcerptsBeforeFreshness(b *store.WriteBatch, fromID string, version int, excerpts map[refs.Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := refs.ExcerptColumns(excerpts)
	b.Queue("record reference excerpts of "+fromID, recordExcerptsBeforeFreshness, fromID, version, kinds, ids, blockIDs, texts)
}

// recordExcerptsBeforeOwed is the statement the releases from 20261204150510 through the one
// before 20261205112557 queued to record a document's excerpts (their refs.QueueRecordExcerpts:
// queueRecordExcerptsStatement as c586f74a, INFRA-7790's merge, assembles it), kept here for a
// database another commit migrated with reference_excerpt_freshness and without
// reference_excerpt_owed (--no-migrate, seedRun.excerptOwed): this release's statement ends with
// the delete of the document's owed row (refs.RecordExcerpts' rule 6), and a statement that names
// a table that is not there fails whole. It is the record rule's rules 2 to 5 for the document $1
// at version $2, with the block and the text $3 to $6 hold for each target, null where they hold
// none: each owed mention written stamped $2, each mention stamped below $2 whose cut differs
// written too where the document's freshness is missing or below $2, and the freshness moved to
// $2. It answers the targets whose served answer it moved, which the batch does not read. The
// seed writes no owed row, so the delete it lacks would delete nothing: it writes the rows and the
// freshness row this release's record writes, without the delete of an owed row that schema has
// no table for.
const recordExcerptsBeforeOwed = `
	with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[])),
	document as (
		select true as recorded,
		       not exists (select 1 from reference_excerpt_freshness f where f.artifact_id = $1::text::uuid and f.version >= $2) as unchecked
	),
	cut as (
		select r.to_kind, r.to_id, e.block_id, e.text,
		       case when r.excerpt_version is not null then r.excerpt_text end as served_text,
		       case when r.excerpt_version is not null and r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as served_block
		from refs r left join e on e.kind = r.to_kind and e.id = r.to_id
		where r.from_kind = 'artifact' and r.from_id = $1::text and (select recorded from document)
	),
	written as (
		update refs r
		set excerpt_version = $2, excerpt_block_id = c.block_id, excerpt_text = c.text
		from cut c
		where r.from_kind = 'artifact' and r.from_id = $1::text and r.to_kind = c.to_kind and r.to_id = c.to_id
		  and (r.excerpt_version is null
		       or (r.excerpt_version < $2 and (select unchecked from document)
		           and (r.excerpt_block_id, r.excerpt_text) is distinct from (c.block_id, c.text)))
		returning r.to_kind, r.to_id, c.served_block, c.served_text, r.excerpt_text as text_after,
		          case when r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as block_after
	),
	checked as (
		insert into reference_excerpt_freshness as f (artifact_id, version)
		select $1::text::uuid, $2 from document where recorded and unchecked
		on conflict (artifact_id) do update set version = excluded.version where f.version < excluded.version
	)
	select w.to_kind, w.to_id from written w
	where (w.served_block, w.served_text) is distinct from (w.block_after, w.text_after)
	order by w.to_kind, w.to_id`

// queueRecordExcerptsBeforeOwed queues recordExcerptsBeforeOwed on a write phase's batch for the
// document fromID's version, with excerpts as the columns it unnests (refs.ExcerptColumns).
func queueRecordExcerptsBeforeOwed(b *store.WriteBatch, fromID string, version int, excerpts map[refs.Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := refs.ExcerptColumns(excerpts)
	b.Queue("record reference excerpts of "+fromID, recordExcerptsBeforeOwed, fromID, version, kinds, ids, blockIDs, texts)
}

// versionStep is how far apart two versions of one document are written.
const versionStep = 36 * time.Hour

// renderVersion parses the generated markdown and renders it back with its blocks' offsets, the
// pair a version write stores and indexes together (docs' indexDocument). It also answers the
// block id of the first table's first body row, which is what an anchor on a table row names.
//
// Every block the markdown leaves without an id is stamped b1, b2, … in document order, from a
// counter of this render's own (pmdoc.ParseWithBlockIDs), so a version's ids are the same in every
// run, a mention naming `#b-b2` names the same block each time, and renders at once share nothing.
//
// Only a block the renderer writes through its block path carries an offset, so a table is one
// block and its rows and its cells are none, although pmdoc stamps an id on each of them
// (EnsureBlockIDsCount). That is why a table-row anchor names a block id that `document_blocks`
// holds no row for, exactly as a production anchor on a table row does.
//
// It refuses a render whose shape is not the one the seed lays out, so a change in pmdoc that
// moved a block shows up here rather than as a wrong anchor in the data set.
func renderVersion(markdown string) (string, []model.ArtifactBlock, string, error) {
	block := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		block++
		return fmt.Sprintf("b%d", block)
	})
	if err != nil {
		return "", nil, "", fmt.Errorf("parse the generated markdown: %w", err)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return "", nil, "", fmt.Errorf("render the generated markdown: %w", err)
	}
	if len(offsets) != blocksPerLatestVersion {
		return "", nil, "", fmt.Errorf("the latest version rendered %d blocks, not the %d the seed lays out",
			len(offsets), blocksPerLatestVersion)
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	tables := 0
	firstTable := ""
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
		if offset.Type == "table" {
			tables++
			if firstTable == "" {
				firstTable = offset.ID
			}
		}
	}
	if blocks[1].ID != firstParagraphBlock || blocks[1].Type != "paragraph" || tables != tablesPerVersion {
		return "", nil, "", fmt.Errorf("the latest version's blocks are not laid out as the seed's mentions expect: block 2 is %s of type %s, and it holds %d tables",
			blocks[1].ID, blocks[1].Type, tables)
	}
	rows, err := pmdoc.TableRows(tree)
	if err != nil {
		return "", nil, "", fmt.Errorf("read the table rows of the generated markdown: %w", err)
	}
	if len(rows[firstTable]) < 2 {
		return "", nil, "", fmt.Errorf("the first table of the latest version has no body row")
	}
	return rendered, blocks, rows[firstTable][1].ID, nil
}

// The markdown size bands versionBytes draws a version's size in, by the names the report counts
// them under (run.bands).
const (
	band1To5KB     = "1-5 KB"
	band5To10KB    = "5-10 KB"
	band10To20KB   = "10-20 KB"
	band100To660KB = "100-660 KB"
)

// versionBytes is how much markdown version number of document holds, and the band the report
// counts it in. Only the latest version of a large document is large: every other version of it
// is an ordinary one. The other reading is about 4 GB of markdown, which does not fit the disk
// the measurement cluster runs on (the plan's Decision "The large documents are large only at
// their latest version").
func (r *seedRun) versionBytes(document documentPlan, number int) (int, string) {
	if document.Large && number == document.Versions {
		return largeBandMin + r.random.IntN(largeBandMax-largeBandMin), band100To660KB
	}
	switch draw := r.random.Float64(); {
	case draw < 0.5:
		return versionBandMin + r.random.IntN(4<<10), band1To5KB
	case draw < 0.8:
		return 5<<10 + r.random.IntN(5<<10), band5To10KB
	default:
		return 10<<10 + r.random.IntN(10<<10), band10To20KB
	}
}
