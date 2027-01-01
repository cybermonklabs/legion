package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refsindex"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions/versionstest"
)

func (r *seedRun) writeDocuments(ctx context.Context) error {
	return r.inItemBatches(ctx, "documents", len(r.plan.documents), batchDocuments,
		func(ctx context.Context, tx pgx.Tx, from, to int) error {
			for index := from; index < to; index++ {
				if err := r.writeDocument(ctx, tx, index); err != nil {
					return fmt.Errorf("document %s: %w", r.plan.documents[index].RefKey, err)
				}
			}
			return nil
		})
}

type indexedVersion struct {
	number   int
	markdown string
	blocks   []pmdoc.BlockOffset
}

type drawnDocument struct {
	title      string
	indexed    []indexedVersion
	latestTree *pmdoc.Node
}

func (d drawnDocument) latest() indexedVersion { return d.indexed[len(d.indexed)-1] }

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
			rendered, offsets, tableRow, tree, err := renderVersion(markdown, blocksPerLatestVersion+document.Tail)
			if err != nil {
				return drawnDocument{}, err
			}
			if r.tableRow != "" && r.tableRow != tableRow {
				return drawnDocument{}, fmt.Errorf("the table-row block id moved from %s to %s: every indexed version is laid out alike, so an anchor written for one names the same row in each",
					r.tableRow, tableRow)
			}
			r.tableRow = tableRow
			drawn.indexed = append(drawn.indexed, indexedVersion{number, rendered, offsets})
			markdown, schemaVersion = rendered, pmdoc.DocumentSince(tree)
			if document.Primary && number == document.Versions {
				drawn.latestTree = tree
			}
		case r.form.HasTextForm():
			tree, err := pmdoc.ParseRendering(markdown)
			if err != nil {
				return drawnDocument{}, fmt.Errorf("read version %d back for its schema version: %w", number, err)
			}
			schemaVersion = pmdoc.DocumentSince(tree)
		}
		if err := record(number, markdown, schemaVersion); err != nil {
			return drawnDocument{}, err
		}
	}
	return drawn, nil
}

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
	var starts map[string]int
	drawn, err := r.drawDocument(index, func(number int, markdown string, schemaVersion int) error {
		if versionstest.HasTaskRunStarts(r.form) {
			ids, err := versions.StoredPlanTaskIDs(markdown)
			if err != nil {
				return fmt.Errorf("version %d task run starts: %w", number, err)
			}
			starts, err = versions.TaskRunStartsForWrite(ctx, tx, document.ID, number, ids, &starts)
			if err != nil {
				return fmt.Errorf("version %d task run starts: %w", number, err)
			}
		}
		row, err := versionstest.CopyRow(
			r.form,
			uuidFor("artifact_version", index*versionsPerManyVersionDocument+number),
			document.ID, number, markdown, "[]", number%7 == 0,
			versionAt(number), schemaVersion, starts,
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
	if err := versionstest.CopyVersions(ctx, tx, r.form, rows); err != nil {
		return fmt.Errorf("version rows: %w", err)
	}

	latest := drawn.latest()
	located := refs.DocumentIndexed(latest.markdown, text.ExtractAt(latest.markdown, seedOrigins))
	for _, rendered := range drawn.indexed {
		var citations []text.Located
		if rendered.number == document.Versions {
			citations = located
		}
		_, won, blockWrite, err := refsindex.IndexBlocks(ctx, tx, r.form, document.ID, rendered.number, versionAt(rendered.number),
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
	if err := refsindex.WriteDocumentWindows(ctx, tx, document.ID, latest.markdown, latest.blocks); err != nil {
		return fmt.Errorf("write the document's windows: %w", err)
	}
	latestAt := versionAt(document.Versions)
	replacement, err := refs.PlanReplace(ctx, tx, "artifact", document.ID, text.Refs(located), &latestAt)
	if err != nil {
		return fmt.Errorf("index references: %w", err)
	}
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
	if document.Primary {
		if r.taskProgressRules {
			err = docs.RecordTaskProgress(ctx, tx, document.ID, drawn.latestTree)
		} else {
			err = recordTaskProgressBeforeRules(ctx, tx, document.ID, document.Versions, drawn.latestTree)
		}
		if err != nil {
			return fmt.Errorf("record task progress: %w", err)
		}
	}
	return nil
}

func recordTaskProgressBeforeRules(ctx context.Context, tx pgx.Tx, artifactID string, version int, tree *pmdoc.Node) error {
	progress := pmdoc.CountTasks(tree)
	_, err := tx.Exec(ctx, `
		update issues set tasks_done = $2, tasks_total = $3, tasks_version = $4
		where key = (select issue_key from artifacts where id = $1 and is_primary)
	`, artifactID, progress.Done, progress.Total, version)
	return err
}

const recordExcerptsBeforeFreshness = `
	with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[]))
	update refs r
	set excerpt_version = $2,
	    (excerpt_block_id, excerpt_text) = (select e.block_id, e.text from e where e.kind = r.to_kind and e.id = r.to_id)
	where r.from_kind = 'artifact' and r.from_id = $1
	  and (r.excerpt_version is null or r.excerpt_version < $2)`

func queueRecordExcerptsBeforeFreshness(b *store.WriteBatch, fromID string, version int, excerpts map[refs.Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := refs.ExcerptColumns(excerpts)
	b.Queue("record reference excerpts of "+fromID, recordExcerptsBeforeFreshness, fromID, version, kinds, ids, blockIDs, texts)
}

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

func queueRecordExcerptsBeforeOwed(b *store.WriteBatch, fromID string, version int, excerpts map[refs.Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := refs.ExcerptColumns(excerpts)
	b.Queue("record reference excerpts of "+fromID, recordExcerptsBeforeOwed, fromID, version, kinds, ids, blockIDs, texts)
}

const versionStep = 36 * time.Hour

func renderVersion(markdown string, wantBlocks int) (string, []pmdoc.BlockOffset, string, *pmdoc.Node, error) {
	block := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		block++
		return fmt.Sprintf("b%d", block)
	})
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("parse the generated markdown: %w", err)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("render the generated markdown: %w", err)
	}
	if len(offsets) != wantBlocks {
		return "", nil, "", nil, fmt.Errorf("version rendered %d blocks, not the %d the seed lays out",
			len(offsets), wantBlocks)
	}
	tables := 0
	firstTable := ""
	for _, offset := range offsets {
		if offset.Type == "table" {
			tables++
			if firstTable == "" {
				firstTable = offset.ID
			}
		}
	}
	if offsets[1].ID != firstParagraphBlock || offsets[1].Type != "paragraph" || tables != tablesPerVersion {
		return "", nil, "", nil, fmt.Errorf("the version's blocks are not laid out as the seed's mentions expect: block 2 is %s of type %s, and it holds %d tables",
			offsets[1].ID, offsets[1].Type, tables)
	}
	valid, err := pmdoc.ValidateDocument(tree, "TableRows")
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("validate the generated markdown: %w", err)
	}
	rows, err := valid.TableRows()
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("read the table rows of the generated markdown: %w", err)
	}
	if len(rows[firstTable]) < 2 {
		return "", nil, "", nil, fmt.Errorf("the first table of the version has no body row")
	}
	return rendered, offsets, rows[firstTable][1].ID, tree, nil
}

const (
	band1To5KB     = "1-5 KB"
	band5To10KB    = "5-10 KB"
	band10To20KB   = "10-20 KB"
	band100To660KB = "100-660 KB"
)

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
