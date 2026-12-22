package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// writeDocuments writes every document and its versions. The latest is always indexed;
// expert-press also indexes recent historical versions for block-text history.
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

// documentHistoryVersion is the version of a seeded document's one doc_updates row, and so the
// doc_update_version its latest version records: a new document's first update, as
// docs.CreateDocument writes it.
const documentHistoryVersion = 1

// insertDocumentHistory stores a seeded document's history: its update $3 as the document's one
// doc_updates row, at version $2 (documentHistoryVersion), a content change, dated $4, its latest
// version's time. It names no pending settlement and no compaction, as a new document's create
// names neither where its seed owes no settlement (docs.CreateDocument, seedOwesSettlement): every
// block of a seeded tree carries an id, and the tree holds no ask or check block.
const insertDocumentHistory = `
	insert into doc_updates (artifact_id, version, update, content_changed, created_at)
	values ($1, $2, $3, true, $4)`

// latestDocUpdateVersion records on document $1's latest version, number $2, the version $3 of the
// history it holds (documentHistoryVersion), after the versions' bulk write, which names no such
// column (versions.Form.CopyColumns).
const latestDocUpdateVersion = `update artifact_versions set doc_update_version = $3 where artifact_id = $1 and number = $2`

// documentHistory is tree, a seeded document's latest version as renderVersion parsed it, as the
// first durable update a room loads the document from: the server's own encoding of a new
// document's tree (docs.EncodeDocumentTree). Its client id is the document's own
// (documentClientID), so every run stores the same bytes.
func documentHistory(documentID string, tree *pmdoc.Node) ([]byte, error) {
	update, err := docs.EncodeDocumentTree(tree, crdt.WithClientID(documentClientID(documentID)))
	if err != nil {
		return nil, fmt.Errorf("encode the latest version's tree: %w", err)
	}
	return update, nil
}

// documentClientID is the client id a seeded document's history is written under: the first four
// bytes of a sha256 of the document's id. It is a function of the id alone, so two runs write the
// same update, and it is within the 32 bits a browser's random client id takes (crdt.NewClientID),
// so a later writer of the document is as unlikely to draw it as any other.
func documentClientID(documentID string) crdt.ClientID {
	sum := sha256.Sum256([]byte("document history:" + documentID))
	return crdt.ClientID(binary.BigEndian.Uint32(sum[:4]))
}

// indexedVersion is one version of a document whose blocks the seed indexes: the markdown the
// renderer wrote, its block offsets into that markdown, and the tree it renders.
type indexedVersion struct {
	number   int
	markdown string
	blocks   []model.ArtifactBlock
	// tree is the tree markdown was rendered from (renderVersion), which the latest version's
	// task count and the document's history read.
	tree *pmdoc.Node
}

// drawnDocument is a document's title and its indexed versions, oldest first: the latest, and
// for expert-press at most two historical versions before it (firstIndexedVersion).
type drawnDocument struct {
	title   string
	indexed []indexedVersion
}

// latest is the document's latest version, which drawDocument always indexes.
func (d drawnDocument) latest() indexedVersion { return d.indexed[len(d.indexed)-1] }

// drawDocument consumes the draws for every version, even when the caller only needs the
// latest. The write keeps all versions through record, while --plan discards the old text.
// record is given each version's number, its markdown and the schema version that reads its tree
// (pmdoc.DocumentSince): an indexed version's from the tree it was rendered from, and, where record
// is set and the database stores versions with their form (seedRun.form), every other's from its
// markdown read back (pmdoc.ParseRendering), one parse a version; on the previous release's
// schema, which records none, every other version's is 0. record's error ends the draw.
func (r *seedRun) drawDocument(index int, record func(number int, markdown string, schemaVersion int) error) (drawnDocument, error) {
	document := r.plan.documents[index]
	drawn := drawnDocument{title: r.plan.vocabulary.phrase(r.random, 4)}
	firstIndexed := r.sizes.firstIndexedVersion(index, document.Versions)
	drawn.indexed = make([]indexedVersion, 0, document.Versions-firstIndexed+1)
	for number := 1; number <= document.Versions; number++ {
		bytes, band := r.versionBytes(document, number)
		r.bands[band]++
		shouldIndex := number >= firstIndexed
		markdown := r.plan.documentMarkdown(index, number, r.random, bytes, shouldIndex)
		schemaVersion := 0
		switch {
		case shouldIndex:
			rendered, err := renderVersion(markdown, blocksPerLatestVersion+document.Tail)
			if err != nil {
				return drawnDocument{}, err
			}
			if r.tableRow != "" && r.tableRow != rendered.tableRow {
				return drawnDocument{}, fmt.Errorf("the table-row block id moved from %s to %s: every indexed version is laid out alike, so an anchor written for one names the same row in each",
					r.tableRow, rendered.tableRow)
			}
			r.tableRow = rendered.tableRow
			drawn.indexed = append(drawn.indexed, indexedVersion{number, rendered.markdown, rendered.blocks, rendered.tree})
			markdown, schemaVersion = rendered.markdown, rendered.since
		case record != nil && r.form.HasTextForm():
			tree, err := pmdoc.ParseRendering(markdown)
			if err != nil {
				return drawnDocument{}, fmt.Errorf("read version %d back for its schema version: %w", number, err)
			}
			schemaVersion = pmdoc.DocumentSince(tree)
		}
		if record != nil {
			if err := record(number, markdown, schemaVersion); err != nil {
				return drawnDocument{}, err
			}
		}
	}
	return drawn, nil
}

// writeDocument writes one document, its history, its versions and the index of each version it
// indexes: the latest, and in expert-press its recent earlier ones too (sizes.firstIndexedVersion).
// An indexed version's markdown is the markdown the renderer wrote (RenderWithBlockOffsets), not
// the markdown the renderer was given, because refs.PlanBlocks indexes
// `markdown[block.From:block.To]` and those offsets are into that render: a row holding anything
// else would index the wrong bytes. The document's history is the tree that render wrote
// (documentHistory): a parse of the stored markdown would mint ids of its own for the blocks,
// rows and cells the markdown names no id of, and the index, the anchors and the mentions the seed
// writes name these. The rows go in the order a new document's create writes them
// (docs.CreateDocument): the document's row, its history, which names that row, and then its
// versions; the latest then records the history's version as its doc_update_version, in a
// statement of its own, since the accessor's bulk write names no such column.
//
// The version rows are written by the accessor's bulk write (versions.Form.CopyRow,
// CopyVersions) for the database's form (seedRun.form). On this release's schema each version
// row is written with its form row, which records the schema version that reads its tree
// (pmdoc.DocumentSince): each indexed version's from the tree it was rendered from, and every
// other's from its markdown read back (pmdoc.ParseRendering), one parse a version. On the previous
// release's schema, which has no form table, the version rows are written alone and no version is
// parsed for it.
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
	versionAt := func(number int) time.Time {
		return created.Add(time.Duration(number-1) * versionStep)
	}
	rows := make([][]any, 0, document.Versions)
	drawn, err := r.drawDocument(index, func(number int, markdown string, schemaVersion int) error {
		row, err := r.form.CopyRow(
			uuidFor("artifact_version", index*versionsPerManyVersionDocument+number),
			document.ID, number, markdown, "[]", number%7 == 0,
			versionAt(number), schemaVersion,
		)
		if err != nil {
			return fmt.Errorf("version %d row: %w", number, err)
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		return err
	}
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
		drawn.title, document.Primary, seedActor, created); err != nil {
		return fmt.Errorf("artifact row: %w", err)
	}
	history, err := documentHistory(document.ID, drawn.latest().tree)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, insertDocumentHistory, document.ID, documentHistoryVersion, history, versionAt(document.Versions)); err != nil {
		return fmt.Errorf("history row: %w", err)
	}
	if err := r.form.CopyVersions(ctx, tx, rows); err != nil {
		return fmt.Errorf("version rows: %w", err)
	}
	if _, err := tx.Exec(ctx, latestDocUpdateVersion, document.ID, document.Versions, documentHistoryVersion); err != nil {
		return fmt.Errorf("the latest version's doc_update_version: %w", err)
	}

	latest := drawn.latest()
	located := text.ExtractAt(latest.markdown, seedOrigins)
	for _, rendered := range drawn.indexed {
		var citations []text.Located
		if rendered.number == document.Versions {
			citations = located
		}
		// These are plain markdown versions, with no typed block pointers and no typed facts
		// (a decision, a reading or an ask, which the typed-node pass reads). Attribute each
		// index write to the sentinel: the seed did not append a document version event.
		_, won, blockWrite, err := refs.IndexBlocks(ctx, tx, r.form, document.ID, rendered.number, versionAt(rendered.number),
			rendered.markdown, rendered.blocks, citations, nil, seedOrigins, refs.TypedFacts{})
		if err != nil {
			return fmt.Errorf("index blocks: %w", err)
		}
		if !won {
			return fmt.Errorf("block index refused version %d", rendered.number)
		}
		if err := graphstore.Caused(ctx, tx, blockWrite, graphstore.NoEvent); err != nil {
			return fmt.Errorf("record what the block index stated: %w", err)
		}
	}
	// The version write records the blocks and marks the document owed the windows that stand
	// for them, which the block-index tick's window arm writes (refs.BlockIndexing.Queue), so
	// the seed writes them here as that arm would: a seeded database a server has to window is
	// one it would rewrite.
	if err := refs.WriteDocumentWindows(ctx, tx, document.ID, latest.markdown, latest.blocks); err != nil {
		return fmt.Errorf("write the document's windows: %w", err)
	}
	// The document's own references are reconciled after its blocks, as the server's own version
	// write reconciles them (docs.indexRenderedVersion): the block mentions of a first indexing
	// date from the document's refs row for their target, so they are written while the document
	// holds no refs row yet, and take this version's time. Its blocks are indexed, so the
	// reconciliation settles the document's row of the forms queue too.
	latestAt := versionAt(document.Versions)
	replacement, err := refs.PlanReplace(ctx, tx, "artifact", document.ID, text.Refs(located), &latestAt)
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
	excerpts := refs.MentionExcerpts(latest.markdown, latest.blocks, located, seedOrigins)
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
	// The count of a primary document is recorded at its latest version by the writer of the
	// schema the database carries: on one with issue_task_progress_rules (taskProgressRules), the
	// server's own, which stamps it, so the server's reconciliation counts no seeded issue again;
	// on an older one, the statement of the releases before that table
	// (recordTaskProgressBeforeRules). Either counts the tree the latest version's markdown was
	// rendered from (renderVersion), so nothing here reads that markdown again.
	if document.Primary {
		if r.taskProgressRules {
			err = docs.RecordTaskProgress(ctx, tx, document.ID, latest.tree)
		} else {
			err = recordTaskProgressBeforeRules(ctx, tx, document.ID, document.Versions, latest.tree)
		}
		if err != nil {
			return fmt.Errorf("record task progress: %w", err)
		}
	}
	return nil
}

// recordTaskProgressBeforeRules records the task count of the primary document artifactID at
// version, its latest, for a database another commit migrated without issue_task_progress_rules
// (--no-migrate, seedRun.taskProgressRules): the count docs.RecordTaskProgress takes of tree, the
// one the version was rendered from (pmdoc.CountTasks), written to the three count columns alone,
// since the stamp that writer adds names a table that schema does not carry and a statement
// naming it fails whole. The releases of that schema read no stamp, so the count it
// writes is current to them; a release that carries the table counts it again once it migrates
// the database, as it counts every count an earlier build wrote.
func recordTaskProgressBeforeRules(ctx context.Context, tx pgx.Tx, artifactID string, version int, tree *pmdoc.Node) error {
	progress := pmdoc.CountTasks(tree)
	_, err := tx.Exec(ctx, `
		update issues set tasks_done = $2, tasks_total = $3, tasks_version = $4
		where key = (select issue_key from artifacts where id = $1 and is_primary)
	`, artifactID, progress.Done, progress.Total, version)
	return err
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

// renderedVersion is a version as renderVersion renders it: the markdown the renderer wrote, its
// blocks' offsets into that markdown, the block id of its first table's first body row, the tree
// the markdown is the rendering of, every block of which carries the id the render gave it, and
// the schema version that reads that tree (pmdoc.DocumentSince).
type renderedVersion struct {
	markdown string
	blocks   []model.ArtifactBlock
	tableRow string
	tree     *pmdoc.Node
	since    int
}

// renderVersion parses the generated markdown and renders it back with its blocks' offsets, the
// pair a version write stores and indexes together (docs' indexDocument), and answers the tree it
// rendered from, which a primary document's task count and a latest version's history read
// (documentHistory). It also answers the block id of the first table's first body row, which is
// what an anchor on a table row names, and the schema version that reads the tree it rendered
// (pmdoc.DocumentSince), which the version's row records.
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
func renderVersion(markdown string, wantBlocks int) (renderedVersion, error) {
	block := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		block++
		return fmt.Sprintf("b%d", block)
	})
	if err != nil {
		return renderedVersion{}, fmt.Errorf("parse the generated markdown: %w", err)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return renderedVersion{}, fmt.Errorf("render the generated markdown: %w", err)
	}
	if len(offsets) != wantBlocks {
		return renderedVersion{}, fmt.Errorf("version rendered %d blocks, not the %d the seed lays out",
			len(offsets), wantBlocks)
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
		return renderedVersion{}, fmt.Errorf("the version's blocks are not laid out as the seed's mentions expect: block 2 is %s of type %s, and it holds %d tables",
			blocks[1].ID, blocks[1].Type, tables)
	}
	rows, err := pmdoc.TableRows(tree)
	if err != nil {
		return renderedVersion{}, fmt.Errorf("read the table rows of the generated markdown: %w", err)
	}
	if len(rows[firstTable]) < 2 {
		return renderedVersion{}, fmt.Errorf("the first table of the version has no body row")
	}
	return renderedVersion{markdown: rendered, blocks: blocks, tableRow: rows[firstTable][1].ID, tree: tree, since: pmdoc.DocumentSince(tree)}, nil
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
