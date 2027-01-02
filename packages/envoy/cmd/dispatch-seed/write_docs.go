package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refsindex"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/versions/versionstest"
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

func (r *seedRun) drawDocument(ctx context.Context, index int, record func(number int, markdown string, schemaVersion int) error) (drawnDocument, error) {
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
			rendered, offsets, tableRow, tree, err := renderVersion(ctx, r.codec, markdown, blocksPerLatestVersion+document.Tail)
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
			tree, _, err := doctext.ReadUnstamped(ctx, r.codec, markdown)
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
	drawn, err := r.drawDocument(ctx, index, func(number int, markdown string, schemaVersion int) error {
		if r.form.TaskRunStarts {
			ids, err := versions.StoredPlanTaskIDs(ctx, r.codec, markdown)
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
		_, won, blockWrite, err := refsindex.IndexBlocks(ctx, tx, r.form.Form, document.ID, rendered.number, versionAt(rendered.number),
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
		refs.QueueRecordExcerpts(b, document.ID, document.Versions, excerpts)
		return nil
	}); err != nil {
		return fmt.Errorf("index references: %w", err)
	}
	if document.Primary {
		if err := docs.RecordTaskProgress(ctx, tx, document.ID, drawn.latestTree); err != nil {
			return fmt.Errorf("record task progress: %w", err)
		}
	}
	return nil
}

const versionStep = 36 * time.Hour

func renderVersion(ctx context.Context, codec doctext.Codec, markdown string, wantBlocks int) (string, []pmdoc.BlockOffset, string, *pmdoc.Node, error) {
	block := 0
	tree, err := doctext.ReadSent(ctx, codec, markdown, func() string {
		block++
		return fmt.Sprintf("b%d", block)
	})
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("parse the generated markdown: %w", err)
	}
	written, err := doctext.WriteDocument(ctx, codec, tree)
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("render the generated markdown: %w", err)
	}
	rendered, offsets := written.Markdown, written.Offsets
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
