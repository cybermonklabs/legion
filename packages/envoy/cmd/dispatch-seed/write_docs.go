package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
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
// related-item check and every anchor read look at. A document the document service writes
// (documentPlan.LiveSpec), which only a --counts shape holds, is writeLiveSpec's.
//
// A batch's documents are drawn before it is written (draftDocument, inPreparedBatches). A small
// document (documentPlan.Small) mentions nothing, so its write reads no row of another document
// and its batch waits for none; a batch that holds any other document waits for every batch
// before it, since its mentions name earlier documents, whose blocks and rows the index of its
// latest version reads. Every document a --counts shape writes as rows is small.
//
// The step first analyzes embeddings (analyzeEmbeddings), whose rows the issues' writes made.
func (r *seedRun) writeDocuments(ctx context.Context) error {
	if err := r.analyzeEmbeddings(ctx); err != nil {
		return err
	}
	return r.inPreparedBatches(ctx, "documents", len(r.plan.documents), batchDocuments, func(from, to int) (preparedBatch, error) {
		drafts := make([]documentDraft, 0, to-from)
		var after []int
		for index := from; index < to; index++ {
			document := r.plan.documents[index]
			if document.LiveSpec != nil {
				continue
			}
			if !document.Small && after == nil {
				for earlier := range from / batchDocuments {
					after = append(after, earlier)
				}
			}
			draft, err := r.draftDocument(index)
			if err != nil {
				return preparedBatch{}, fmt.Errorf("document %s: %w", document.RefKey, err)
			}
			drafts = append(drafts, draft)
		}
		return preparedBatch{after: after, write: func(ctx context.Context, tx pgx.Tx) error {
			for _, draft := range drafts {
				if err := r.writeDocument(ctx, tx, draft); err != nil {
					return fmt.Errorf("document %s: %w", r.plan.documents[draft.index].RefKey, err)
				}
			}
			return nil
		}}, nil
	})
}

// analyzeEmbeddings analyzes embeddings, so the plans the server's triggers cached while the table
// was near empty are made again at its size. Each version of a primary document, each primary
// document's row and each issue row of embeddings a write enqueues refreshes the issue's row of
// search_coverage_issues (search_coverage_issue_refresh), whose update reads the issue's row of
// embeddings by kind and id. The migrated template's tables have never been analyzed, so the
// connections that wrote the issues, while embeddings held a few rows, planned that read on
// embeddings_kind_project, a smaller index of the same kind, and cached the plan as the
// function's generic one; the documents step writes on the same connections. Read by kind alone,
// each refresh walked every issue's row of embeddings, three refreshes to a document, so the step's
// time per document grew with the issues: at a fifth of production the update read 604 buffers a
// call against 77 at a twentieth. An analyze invalidates the cached plans, and the next plan,
// made with the table's statistics, reads embeddings_pkey. Analyze reads the table and writes
// statistics alone, so no row of the data set moves; the run's last step analyzes every table
// again (vacuum).
func (r *seedRun) analyzeEmbeddings(ctx context.Context) error {
	if _, err := r.database.Pool.Exec(ctx, `analyze embeddings`); err != nil {
		return fmt.Errorf("analyze embeddings: %w", err)
	}
	return nil
}

// documentDraft is one document of the plan as writeDocument writes it, drawn from the run's text
// source by draftDocument: its name, the markdown of each of its versions in number order, and its
// latest version's markdown as the renderer wrote it, with that render's blocks.
type documentDraft struct {
	index    int
	name     string
	versions []string
	latest   string
	blocks   []model.ArtifactBlock
}

// draftDocument draws document index from the run's text source and counts its versions in their
// size bands, writing nothing. The latest version's markdown is the markdown the renderer wrote
// (RenderWithBlockOffsets), not the markdown the renderer was given, because refs.PlanBlocks
// indexes `markdown[block.From:block.To]` and those offsets are into that render: a row holding
// anything else would index the wrong bytes. A small document (documentPlan.Small) is one version
// of smallDocumentParagraphs paragraphs at versionBandMin (smallDocumentMarkdown,
// renderSmallDocument).
func (r *seedRun) draftDocument(index int) (documentDraft, error) {
	document := r.plan.documents[index]
	draft := documentDraft{index: index, name: r.plan.vocabulary.phrase(r.random, 4)}
	draft.versions = make([]string, 0, document.Versions)
	for number := 1; number <= document.Versions; number++ {
		if document.Small {
			r.bands[band1To5KB]++
			rendered, offsets, err := renderSmallDocument(r.plan.smallDocumentMarkdown(r.random))
			if err != nil {
				return documentDraft{}, err
			}
			draft.latest, draft.blocks = rendered, offsets
			draft.versions = append(draft.versions, rendered)
			continue
		}
		bytes, band := r.versionBytes(document, number)
		r.bands[band]++
		markdown := r.plan.documentMarkdown(index, number, r.random, bytes)
		if number == document.Versions {
			rendered, offsets, tableRow, err := renderVersion(markdown)
			if err != nil {
				return documentDraft{}, err
			}
			if r.tableRow != "" && r.tableRow != tableRow {
				return documentDraft{}, fmt.Errorf("the table-row block id moved from %s to %s: every latest version is laid out alike, so an anchor written for one names the same row in each",
					r.tableRow, tableRow)
			}
			r.tableRow = tableRow
			draft.latest, draft.blocks = rendered, offsets
			markdown = rendered
		}
		draft.versions = append(draft.versions, markdown)
	}
	return draft, nil
}

// writeDocument writes one drafted document, its versions and the index of its latest version.
//
// The document's planner supplies its CreatedAt. A shape's primary document written as rows
// shares its issue's time: an issue's create writes version 1 of its primary document and appends
// its issue.created in one transaction, both at that transaction's now() (api's createIssueFrom,
// docs.Ledger.NextVersion). The keyword fill takes that version as the text of the issue's first
// version (textversions' issueCreated), so those times must agree (writeShapeIssueEvents).
func (r *seedRun) writeDocument(ctx context.Context, tx pgx.Tx, draft documentDraft) error {
	index := draft.index
	document := r.plan.documents[index]
	var issueKey *string
	owner := ""
	if document.Issue >= 0 {
		issueKey = &r.plan.issues[document.Issue].Key
		owner = *issueKey
	}
	projectKey := r.plan.projects[document.Project].Key
	created := document.CreatedAt
	// The document's node goes in before its row, in its project, as the server's upload writes
	// it (api's storeArtifact); the seed records no event of a document, so what the node write
	// states carries the sentinel. Where the schema carries the marker of a document's node
	// (objectMarkers), the row names that node in its insert, as the upload's row does. Its version
	// rows follow its row, in number order, in one statement, as one copy of them wrote them: each
	// row's triggers fire in that order, and the statement's own once. The three go in one round
	// trip.
	node := graphstore.ArtifactNode(graphstore.ArtifactRefKey(owner, projectKey, "", document.Slug), projectKey, "", seedAuthor, created)
	ids := make([]string, len(draft.versions))
	numbers := make([]int32, len(draft.versions))
	named := make([]bool, len(draft.versions))
	at := make([]time.Time, len(draft.versions))
	for position := range draft.versions {
		number := position + 1
		ids[position] = uuidFor("artifact_version", index*versionsPerManyVersionDocument+number)
		numbers[position], named[position] = int32(number), number%7 == 0
		at[position] = created.Add(time.Duration(number-1) * versionStep)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueWrite(b, []graphstore.Node{node}, nil)
		if r.objectMarkers {
			b.Queue("artifact row", `
				insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq,
				                       node_kind, node_address)
				values ($1, $2, $3, $4, $5, 'doc', $6, $7::jsonb, $8, 0, $9, $10)
			`, document.ID, issueKey, projectKey, document.Slug, draft.name, document.Primary, seedActor, created, node.Kind, node.ID)
		} else {
			b.Queue("artifact row", `
				insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
				values ($1, $2, $3, $4, $5, 'doc', $6, $7::jsonb, $8, 0)
			`, document.ID, issueKey, projectKey, document.Slug, draft.name, document.Primary, seedActor, created)
		}
		b.Queue("version rows", `
			insert into artifact_versions (id, artifact_id, number, markdown, authors, named, created_at)
			select v.id::uuid, $1::uuid, v.number, v.markdown, '[]', v.named, v.created_at
			from unnest($2::text[], $3::integer[], $4::text[], $5::boolean[], $6::timestamptz[]) with ordinality
				as v (id, number, markdown, named, created_at, place)
			order by v.place
		`, document.ID, ids, numbers, draft.versions, named, at)
		return nil
	}); err != nil {
		return fmt.Errorf("the document's node, row and versions: %w", err)
	}
	latest, blocks := draft.latest, draft.blocks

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

// writeLiveSpec writes document index, one of a --counts shape's documents of its subject issues
// (documentPlan.LiveSpec), through the run's document service: as a new document
// (createLiveDocument) where its markdown is no heavier than a new document may be, and otherwise
// as a real document grows past that limit (growLiveDocument).
func (r *seedRun) writeLiveSpec(ctx context.Context, index int) error {
	if heavierThanNew(r.plan.documents[index].LiveSpec.Markdown) {
		return r.growLiveDocument(ctx, index)
	}
	return r.createLiveDocument(ctx, index, r.plan.documents[index].LiveSpec.Markdown)
}

// createLiveDocument writes document index new, holding markdown, in a transaction of its own, by
// one of three paths. Each takes the document's owner lock first (store.LockOwner of
// store.OwnerOf: its issue's, or the document's own where no issue owns it), before any node, row,
// room or ledger write, as every writer of that owner takes it first (the store's lock order, on
// api/inbox_read.go's markInboxReadThreads). On each the document service seeds the text, queues
// version 1, records task progress and indexes the references, and its ledger commits the queued
// writes together. None arms the document's settlement: the seed settles each document it writes
// here itself, once every update it plans for that document is stored (writeLiveDocuments and
// growAndSettle, through settleShapeDocuments).
//
// A removable document (an issue's, not primary, with no role) is an upload: it uses the upload's
// steps, docs.QueueNewArtifact, docs.WriteDocumentText and api.QueueArtifactEvent, under the
// issue's owner lock, with the plan's id and slug. Its artifact.created causes both its node's
// and its block index's statements. The route schedules settlement after commit; the seed
// settles the document only after storing every update it plans for it.
//
// A primary document of an issue is its spec, a live subject issue's, and its transaction is the
// issue's create (api's createIssueFrom), of an issue whose row the seed has written already
// (writeIssues), under the issue's owner lock, which the create takes first too. It holds what the
// spec's node write states for the issue's event (graphstore.PlanUncaused). Once the index is
// queued it queues, as the create queues them, the issue's issue.created through the server's
// broker (events.Broker.QueueAppend), which takes the issue's row and its first seq, 1, and is
// dated at the transaction's now(), the time the ledger dates the spec's version 1 at
// (docs.Ledger.NextVersion); the stamp of the spec's new references with that event
// (refs.QueueStamp); and what the node write and the block index stated, under it
// (graphstore.QueueCaused). The event's payload is the issue as its create left it, which the
// issue events step kept (liveCreated), naming the spec as the issue's primary document and the
// references its index moved, and its actor is the issue's author, the row's created_by.
//
// A role document (the issue's Verification document or plan) and a document no issue owns keep
// the seed's own path, under the owner lock taken first (the issue's for a role document, the
// document's own for one no issue owns) and with no event: the document's node (graphstore.Write)
// and then its row before the document service's work, and what the block index stated appended at
// the sentinel once the ledger's write phase has landed (graphstore.Caused).
func (r *seedRun) createLiveDocument(ctx context.Context, index int, markdown string) error {
	document := r.plan.documents[index]
	live := document.LiveSpec
	var issueKey *string
	owner := ""
	if document.Issue >= 0 {
		issueKey = &r.plan.issues[document.Issue].Key
		owner = *issueKey
	}
	creates := document.Primary && issueKey != nil
	var create model.IssueEventPayload
	if creates {
		var kept bool
		if create, kept = r.liveCreated[owner]; !kept || create.CreatedBy == nil {
			return fmt.Errorf("issue %s holds no issue.created for the create of its spec %s: the issue events step keeps one, with its author, for each live subject issue (writeShapeIssueEvents)", owner, document.RefKey)
		}
	}
	projectKey := r.plan.projects[document.Project].Key
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := store.LockOwner(ctx, tx, *store.OwnerOf(issueKey, &document.ID)); err != nil {
		return fmt.Errorf("lock the document's owner: %w", err)
	}
	if issueKey != nil && !document.Primary && live.Role == "" {
		documentCtx, ledger := r.documents.Join(ctx, tx)
		defer ledger.Discard()
		// The plan supplies the same slug field the upload fills with nextArtifactSlug, and
		// fixes the id before the other rows that name this document are drawn. The author is
		// shapeReaderActor (alice), never a roster session, so the database-clock create cannot
		// add to the census's day_events even if the seed runs during that day.
		artifact, node, err := docs.QueueNewArtifact(documentCtx, ledger, docs.NewArtifact{
			ID: document.ID, IssueKey: issueKey, Project: &projectKey, RefPrefix: owner,
			Slug: document.Slug, Name: live.Name, Kind: "doc", CreatedBy: live.Actor,
		})
		if err != nil {
			return fmt.Errorf("queue the document's node and row: %w", err)
		}
		written, err := docs.WriteDocumentText(documentCtx, r.documents, artifact.ID, markdown, live.Actor, nil, true, nil)
		if err != nil {
			return fmt.Errorf("seed the document's text and queue its first version: %w", err)
		}
		artifact.Versions = []model.Version{written.Version}
		event := model.Event{IssueKey: issueKey, Type: "artifact.created", Actor: live.Actor,
			Payload: docs.ArtifactCreatedEventPayload(artifact, written.Changes)}
		if _, err := api.QueueArtifactEvent(ledger, r.broker, &event, "artifact", artifact.ID, written.Blocks, node); err != nil {
			return fmt.Errorf("queue the document's create event: %w", err)
		}
		return ledger.Commit(documentCtx)
	}
	created := document.CreatedAt
	actorJSON, err := r.actorJSON(live.Actor)
	if err != nil {
		return fmt.Errorf("the document's author: %w", err)
	}
	node := graphstore.ArtifactNode(graphstore.ArtifactRefKey(owner, projectKey, "", document.Slug), projectKey, "", live.Actor, created)
	var nodeWrite graphstore.Uncaused
	if creates {
		nodeWrite = graphstore.PlanUncaused([]graphstore.Node{node}, nil)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, nodeWrite)
			return nil
		}); err != nil {
			return fmt.Errorf("artifact node: %w", err)
		}
	} else if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
		return fmt.Errorf("artifact node: %w", err)
	}
	// The row names the node just written (node_kind and node_address), as the issue's create names
	// its spec's: a --counts seed refuses a database its build's migrations have not reached, so the
	// schema carries the marker.
	if _, err := tx.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, role, created_by, created_at, last_seq,
		                       node_kind, node_address)
		values ($1, $2, $3, $4, $5, 'doc', $6, nullif($7, ''), $8::jsonb, $9, 0, $10, $11)
	`, document.ID, issueKey, projectKey, document.Slug, live.Name, document.Primary, live.Role, actorJSON, created, node.Kind, node.ID); err != nil {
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
	rendered, err := r.documents.SeedText(documentCtx, document.ID, markdown, live.Actor)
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
	specChanges, specBlocks, err := r.documents.IndexDocumentReferences(documentCtx, document.ID, specVersion.Number, rendered)
	if err != nil {
		return fmt.Errorf("index spec references: %w", err)
	}
	if !creates {
		// CommitReading runs specBlocks's cause statement inside the ledger's transaction right
		// after the block index's queued writes land, then commits tx.
		return ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return graphstore.Caused(ctx, tx, specBlocks, graphstore.NoEvent)
		})
	}
	create.PrimaryArtifactID = document.ID
	create.ReferenceChangesPayload = model.NewReferenceChangesPayload(specChanges)
	event := model.Event{IssueKey: issueKey, Type: "issue.created", Actor: *create.CreatedBy, Payload: create}
	// The issue.created and its stamp of the spec's new edges follow the spec's queued writes, and
	// what the node write and the block index stated follow the event right after, under it, as
	// the create queues them (api's queueStampedEvent and its graphstore.QueueCaused).
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if err := r.broker.QueueAppend(b, event, func(model.Event) {}); err != nil {
			return err
		}
		refs.QueueStamp(b, "artifact", document.ID)
		graphstore.QueueCaused(b, nodeWrite, graphstore.LatestEvent)
		graphstore.QueueCaused(b, specBlocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return fmt.Errorf("queue the issue's issue.created: %w", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	delete(r.liveCreated, owner)
	return nil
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

// smallDocumentParagraphs is the paragraphs a small document holds (documentPlan.Small), the
// SMALL_DOCUMENT_BLOCKS of e2e/scale-seed.ts.
const smallDocumentParagraphs = 3

// smallDocumentMarkdown is the one version of a small document: smallDocumentParagraphs
// paragraphs drawn from random, versionBandMin bytes together, the floor of the ordinary band.
func (p *seedPlan) smallDocumentMarkdown(random *rand.Rand) string {
	var builder strings.Builder
	builder.Grow(versionBandMin + 256)
	for paragraph := range smallDocumentParagraphs {
		if paragraph > 0 {
			builder.WriteString("\n\n")
		}
		p.vocabulary.paragraph(&builder, random, versionBandMin/smallDocumentParagraphs)
	}
	builder.WriteString("\n")
	return builder.String()
}

// renderSmallDocument is renderVersion for a small document: its markdown parsed with the ids b1,
// b2, b3 and rendered back with its blocks' offsets. It refuses a render that is not
// smallDocumentParagraphs paragraphs.
func renderSmallDocument(markdown string) (string, []model.ArtifactBlock, error) {
	block := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		block++
		return fmt.Sprintf("b%d", block)
	})
	if err != nil {
		return "", nil, fmt.Errorf("parse the small document's markdown: %w", err)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return "", nil, fmt.Errorf("render the small document's markdown: %w", err)
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		if offset.Type != "paragraph" {
			return "", nil, fmt.Errorf("the small document's block %s is of type %s, not a paragraph", offset.ID, offset.Type)
		}
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	if len(blocks) != smallDocumentParagraphs {
		return "", nil, fmt.Errorf("the small document rendered %d blocks, not the %d paragraphs the seed lays out", len(blocks), smallDocumentParagraphs)
	}
	return rendered, blocks, nil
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
