package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// repairDocumentHistory runs `dispatch-seed --repair-document-history` on the database
// databaseURL names (repairDocumentHistories). It never migrates.
func repairDocumentHistory(ctx context.Context, databaseURL string, sizes sizes, out io.Writer) error {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	return repairDocumentHistories(ctx, database, sizes, out)
}

// checkDocumentHistory runs `dispatch-seed --check-document-history` on the database databaseURL
// names: it loads every document from its history and checks it (checkHistoriesLoad), and writes
// nothing.
func checkDocumentHistory(ctx context.Context, databaseURL string, out io.Writer) error {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Pool.Close()
	ids, err := allDocumentIDs(ctx, database)
	if err != nil {
		return err
	}
	return checkHistoriesLoad(ctx, database, ids, "check document history", out)
}

// allDocumentIDs is every document of database, in id order, the order the block-id backfill
// visits them in (docs.Service.BackfillBlockIDs).
func allDocumentIDs(ctx context.Context, database *store.Store) ([]string, error) {
	rows, err := database.Pool.Query(ctx, `select id::text from artifacts where kind = 'doc' order by id`)
	if err != nil {
		return nil, fmt.Errorf("list the documents: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the documents: %w", err)
	}
	return ids, nil
}

// historyTables are the tables that hold a document's history or work a server owes on it: its
// updates, its checkpoint and snapshots, and the settlement, compaction, authors, edit sources and
// conditional edits a server records beside them. A document a seed wrote before the seed wrote
// histories holds a row in none of them (historyState.absent).
var historyTables = []string{
	"doc_updates", "doc_checkpoints", "doc_snapshots", "doc_settlements_pending", "doc_compaction_owed",
	"doc_pending_authors", "doc_ask_block_authors", "doc_closed_edit_sources", "doc_conditional_edit_queue",
}

// historyColumns are what historyState reads of the document `a` names: its count of doc_updates
// rows, whether it holds a checkpoint, whether another table of historyTables holds a row of it,
// whether one of its versions records a doc_update_version, and whether one records a render
// stamp (migration 20261103085452), which names the history the version was rendered at.
const historyColumns = `
	(select count(*) from doc_updates u where u.artifact_id = a.id),
	exists (select 1 from doc_checkpoints c where c.artifact_id = a.id),
	exists (select 1 from doc_snapshots s where s.artifact_id = a.id)
	  or exists (select 1 from doc_settlements_pending p where p.artifact_id = a.id)
	  or exists (select 1 from doc_compaction_owed o where o.artifact_id = a.id)
	  or exists (select 1 from doc_pending_authors p where p.artifact_id = a.id)
	  or exists (select 1 from doc_ask_block_authors p where p.artifact_id = a.id)
	  or exists (select 1 from doc_closed_edit_sources p where p.artifact_id = a.id)
	  or exists (select 1 from doc_conditional_edit_queue p where p.artifact_id = a.id),
	exists (select 1 from artifact_versions v where v.artifact_id = a.id and v.doc_update_version <> 0),
	exists (select 1 from artifact_versions v where v.artifact_id = a.id
	          and (v.head_version is not null or v.doc_update_row is not null
	               or v.document_token is not null or v.renderer_version is not null))`

// historyState is what historyColumns read of one document.
type historyState struct {
	updates    int
	checkpoint bool
	other      bool
	cursor     bool
	stamped    bool
}

func (h *historyState) scanTargets() []any {
	return []any{&h.updates, &h.checkpoint, &h.other, &h.cursor, &h.stamped}
}

// absent is a document that holds no history and nothing that names one, as a seed left every
// document before it wrote histories: the one state the repair writes a history over.
func (h historyState) absent() bool {
	return h.updates == 0 && !h.checkpoint && !h.other && !h.cursor && !h.stamped
}

// held is a document whose history a load reads: a doc_updates row or a checkpoint.
func (h historyState) held() bool {
	return h.updates > 0 || h.checkpoint
}

// partial names what a document that holds no history holds of one, which no write of the
// server's leaves: the repair refuses such a document rather than write a history beside it.
func (h historyState) partial() string {
	var held []string
	if h.other {
		held = append(held, "a row of the work a server owes on a history")
	}
	if h.cursor {
		held = append(held, "a version that records a doc_update_version")
	}
	if h.stamped {
		held = append(held, "a version that records a render stamp")
	}
	return "it holds no update and no checkpoint, but it holds " + strings.Join(held, "; ")
}

// repairHistoryBatch is how many documents the repair reads, checks and writes at a time: each
// write transaction stores this many histories and moves this many cursors.
const repairHistoryBatch = 200

// historyRepair is one run of the repair over one database: the plan of the seed that filled it,
// each of the plan's documents by id, and the block ids each document's anchors name. form is the
// database's version form (versions.ReadForm), through which the repair reads a version's text.
type historyRepair struct {
	database *store.Store
	form     versions.Form
	plan     *seedPlan
	byID     map[string]int
	anchors  map[string][]string
	// tableRow is the block id of the first table's first body row of the first document the
	// repair rebuilt; every document's must be the same one, as the seed's are (renderVersion).
	tableRow string
	// written counts the documents whose history the repair has committed.
	written int
}

// repairDocumentHistories writes, to each document of the plan of a seed of sizes that holds no
// history, the history the seed writes of it now (writeDocument): the tree of its latest version,
// encoded as the seed encodes it (documentHistory), as its one doc_updates row, and that row's
// version as its latest version's doc_update_version, which was 0. The tree is rebuilt from the
// stored markdown of that version with the seed's own parse (renderVersion), which stamps the
// blocks, rows and cells the markdown names no id of b1, b2, … in document order, as the seed
// stamped them before it rendered that markdown.
//
// It reads and checks every document before it writes any, and it refuses, writing nothing, a
// database it would leave with a document a room cannot load, or with anything but the rows the
// seed writes now, naming the first such document:
//
//   - a document of the plan that the database holds no row of: another profile or scale filled
//     the database;
//   - a document that holds no update and no checkpoint but another part of a history
//     (historyState.partial);
//   - a document that is no document of the plan and holds no history: the repair has no tree to
//     write for it;
//   - a document of the plan that holds no history and whose rebuilt tree is not what the seed
//     stored (rebuild): its version count; its markdown, which must be the rendering of the
//     rebuilt tree byte for byte; its document_blocks rows, which must be the ids, types and text
//     digests of that rendering's blocks; and the blocks its asks' and comments' anchors and its
//     block asks name, each of which must be a block, row or cell of the tree;
//   - a document that holds a history which does not load as its latest version
//     (loadedHistoryRefusal).
//
// Then it writes the histories in transactions of repairHistoryBatch documents, in the order a new
// document's create writes them (docs.CreateDocument): the doc_updates rows, then the cursors. The
// statements check again that each document holds no update and no checkpoint and that its latest
// version is still the markdown the repair rebuilt, with no cursor, or the transaction rolls back.
// The repair writes no other row, and no trigger fires on what it writes, so no block index,
// window, embedding or search row moves. A document that holds a history is left as it is, so a
// second run writes nothing.
//
// After it writes, it runs `vacuum (analyze)` over the two tables it wrote, as the seed ends its
// own run (seedRun.vacuum), so a server started on the database owes no autovacuum or autoanalyze
// of what it wrote. Last, it proves that each document it wrote holds the seed's history and
// nothing a server owes work on (checkSeededHistories), and that every document of the database
// loads from its history as its latest version (checkHistoriesLoad).
func repairDocumentHistories(ctx context.Context, database *store.Store, sizes sizes, out io.Writer) error {
	started := time.Now()
	if sizes.expertPress {
		fmt.Fprintln(out, "dispatch-seed: repair document history: profile", expertPressProfile)
	}
	fmt.Fprintf(out, "dispatch-seed: repair document history: scale %g\n", sizes.Scale)
	for _, table := range historyTables {
		carried, err := schemaCarriesTable(ctx, database, table)
		if err != nil {
			return err
		}
		if !carried {
			return fmt.Errorf("the database's schema carries no %s, which the repair reads", table)
		}
	}
	form, err := versions.ReadForm(ctx, database.Pool)
	if err != nil {
		return fmt.Errorf("read the database's version form: %w", err)
	}
	repair := &historyRepair{database: database, form: form, plan: newPlan(sizes, newLegionPlan(sizes))}
	repair.byID = make(map[string]int, len(repair.plan.documents))
	for index, document := range repair.plan.documents {
		repair.byID[document.ID] = index
	}
	absent, held, err := repair.census(ctx)
	if err != nil {
		return err
	}
	if repair.anchors, err = readAnchoredBlocks(ctx, database); err != nil {
		return err
	}
	if err := repair.eachBatch(ctx, absent, nil); err != nil {
		return err
	}
	if err := checkHistoriesLoad(ctx, database, held, "repair document history: the histories held already", out); err != nil {
		return fmt.Errorf("the repair writes no history beside one that does not load: %w", err)
	}
	if err := repair.eachBatch(ctx, absent, repair.write); err != nil {
		return fmt.Errorf("after the repair committed the history of %d documents: %w", repair.written, err)
	}
	fmt.Fprintf(out, "dispatch-seed: repair document history: wrote the history of %d documents of the plan's %d; %d documents held a history already\n",
		repair.written, len(repair.plan.documents), len(held))
	if repair.written > 0 {
		vacuumed := time.Now()
		if _, err := database.Pool.Exec(ctx, `vacuum (analyze) doc_updates, artifact_versions`); err != nil {
			return fmt.Errorf("vacuum the tables the repair wrote: %w", err)
		}
		fmt.Fprintf(out, "dispatch-seed: repair document history: vacuum (analyze) doc_updates, artifact_versions in %s\n",
			time.Since(vacuumed).Round(time.Millisecond))
	}
	written := make([]string, len(absent))
	for offset, index := range absent {
		written[offset] = repair.plan.documents[index].ID
	}
	if err := checkSeededHistories(ctx, database, written); err != nil {
		return err
	}
	ids, err := allDocumentIDs(ctx, database)
	if err != nil {
		return err
	}
	if err := checkHistoriesLoad(ctx, database, ids, "repair document history: every document", out); err != nil {
		return err
	}
	fmt.Fprintf(out, "dispatch-seed: repair document history: done in %s\n", time.Since(started).Round(time.Millisecond))
	return nil
}

// census reads the history state of every document of the database (historyColumns). It answers
// the plan's documents that hold no history, in plan order, which the repair writes a history to,
// and the documents that hold one, in id order, and it refuses a database the repair would leave
// with a document a room cannot load (repairDocumentHistories).
func (h *historyRepair) census(ctx context.Context) (absent []int, held []string, err error) {
	rows, err := h.database.Pool.Query(ctx, `select a.id::text, `+historyColumns+` from artifacts a where a.kind = 'doc' order by a.id`)
	if err != nil {
		return nil, nil, fmt.Errorf("read the documents' histories: %w", err)
	}
	found := make([]bool, len(h.plan.documents))
	refusal := ""
	var id string
	var state historyState
	if _, err := pgx.ForEachRow(rows, append([]any{&id}, state.scanTargets()...), func() error {
		index, planned := h.byID[id]
		if planned {
			found[index] = true
		}
		switch {
		case refusal != "":
		case state.held():
			held = append(held, id)
		case !state.absent():
			refusal = fmt.Sprintf("document %s: %s; the repair writes a history only to a document that holds no part of one", id, state.partial())
		case !planned:
			refusal = fmt.Sprintf("document %s is no document of the plan and holds no history, so the repair has no tree to write for it", id)
		default:
			absent = append(absent, index)
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the documents' histories: %w", err)
	}
	if refusal != "" {
		return nil, nil, errors.New(refusal)
	}
	if missing := slices.Index(found, false); missing >= 0 {
		return nil, nil, fmt.Errorf("the database holds no document %s (%s) of the plan: give the profile and the scale the database was seeded with",
			h.plan.documents[missing].ID, h.plan.documents[missing].RefKey)
	}
	slices.Sort(absent)
	return absent, held, nil
}

// readAnchoredBlocks is the block ids anchors name in each document, by document id: each block an
// ask's or a comment's anchor names in a document, and each block ask's block.
func readAnchoredBlocks(ctx context.Context, database *store.Store) (map[string][]string, error) {
	rows, err := database.Pool.Query(ctx, `
		select anchor->>'artifact_id', anchor->>'block_id' from comments
		 where anchor->>'artifact_id' is not null and anchor->>'block_id' is not null
		union
		select anchor->>'artifact_id', anchor->>'block_id' from asks
		 where anchor->>'artifact_id' is not null and anchor->>'block_id' is not null
		union
		select block_artifact_id::text, block_id from asks
		 where block_artifact_id is not null and block_id is not null`)
	if err != nil {
		return nil, fmt.Errorf("read the anchored blocks: %w", err)
	}
	anchors := make(map[string][]string)
	var document, block string
	if _, err := pgx.ForEachRow(rows, []any{&document, &block}, func() error {
		anchors[document] = append(anchors[document], block)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the anchored blocks: %w", err)
	}
	return anchors, nil
}

// storedDocument is a document of the plan as the repair reads it (readBatch), and the history its
// latest version is the rendering of (rebuild).
type storedDocument struct {
	// index is the document's place in the plan.
	index int
	state historyState
	// versions is its count of versions; latest, markdown and at are its latest version's number,
	// markdown and time.
	versions int
	latest   int
	markdown string
	at       time.Time
	// blocks are its document_blocks rows, by block id.
	blocks map[string]indexedBlock

	// history and tableRow are rebuild's answer, and rebuildErr its refusal.
	history    []byte
	tableRow   string
	rebuildErr error
}

// eachBatch reads indexes, documents of the plan, repairHistoryBatch at a time (readBatch),
// rebuilds the history of each (rebuild), on as many goroutines as the process runs at once,
// refuses the run at the first document whose history the repair does not write, and hands the
// batch to use, unless use is nil.
func (h *historyRepair) eachBatch(ctx context.Context, indexes []int, use func(context.Context, []*storedDocument) error) error {
	for from := 0; from < len(indexes); from += repairHistoryBatch {
		batch, err := h.readBatch(ctx, indexes[from:min(from+repairHistoryBatch, len(indexes))])
		if err != nil {
			return err
		}
		var rebuilding errgroup.Group
		rebuilding.SetLimit(runtime.GOMAXPROCS(0))
		for _, document := range batch {
			rebuilding.Go(func() error {
				document.history, document.tableRow, document.rebuildErr = h.rebuild(document)
				return nil
			})
		}
		_ = rebuilding.Wait()
		for _, document := range batch {
			id := h.plan.documents[document.index].ID
			if !document.state.absent() {
				return fmt.Errorf("document %s holds a part of a history that it did not hold when the repair first read it: run the repair while no server serves the database", id)
			}
			if document.rebuildErr != nil {
				return fmt.Errorf("document %s is not as the seed wrote it, so the repair writes no history to it: %w", id, document.rebuildErr)
			}
			if h.tableRow == "" {
				h.tableRow = document.tableRow
			}
			if document.tableRow != h.tableRow {
				return fmt.Errorf("the first table's first body row of document %s is %s, not %s as in the documents before it: the seed lays out every latest version alike",
					id, document.tableRow, h.tableRow)
			}
		}
		if use != nil {
			if err := use(ctx, batch); err != nil {
				return err
			}
		}
	}
	return nil
}

// readBatch reads indexes, documents of the plan, as storedDocument holds them, in their order.
func (h *historyRepair) readBatch(ctx context.Context, indexes []int) ([]*storedDocument, error) {
	ids := make([]string, len(indexes))
	batch := make([]*storedDocument, len(indexes))
	for offset, index := range indexes {
		ids[offset] = h.plan.documents[index].ID
		batch[offset] = &storedDocument{index: index}
	}
	rows, err := h.database.Pool.Query(ctx, `
		select w.n - 1, `+historyColumns+`,
		       (select count(*) from artifact_versions v where v.artifact_id = a.id),
		       l.number, l.markdown, l.created_at
		from unnest($1::uuid[]) with ordinality as w (id, n)
		join artifacts a on a.id = w.id and a.kind = 'doc'
		join lateral (select v.number, `+h.form.TextOf("v")+` as markdown, v.created_at from artifact_versions v
		               where v.artifact_id = a.id order by v.number desc limit 1) l on true
		order by w.n`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the documents' latest versions: %w", err)
	}
	read := 0
	var offset int
	var row storedDocument
	targets := append([]any{&offset}, row.state.scanTargets()...)
	targets = append(targets, &row.versions, &row.latest, &row.markdown, &row.at)
	if _, err := pgx.ForEachRow(rows, targets, func() error {
		document := batch[offset]
		document.state, document.versions, document.latest = row.state, row.versions, row.latest
		document.markdown, document.at = row.markdown, row.at
		read++
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the documents' latest versions: %w", err)
	}
	if read != len(indexes) {
		return nil, fmt.Errorf("read %d of the %d documents of a batch: a document of the plan is gone or holds no version", read, len(indexes))
	}
	blocks, err := readIndexedBlocks(ctx, h.database, ids)
	if err != nil {
		return nil, err
	}
	for offset, id := range ids {
		batch[offset].blocks = blocks[id]
	}
	return batch, nil
}

// rebuild is the history of stored, a document of the plan, as the seed writes it: the tree its
// latest version's markdown parses to as the seed parses the markdown it renders that version from
// (renderVersion), checked to be the tree the seed stored and indexed (repairDocumentHistories),
// and encoded as the seed encodes it (documentHistory). It answers the block id of the tree's first
// table's first body row too.
func (h *historyRepair) rebuild(stored *storedDocument) ([]byte, string, error) {
	document := h.plan.documents[stored.index]
	if stored.versions != document.Versions || stored.latest != document.Versions {
		return nil, "", fmt.Errorf("it holds %d versions, the latest numbered %d, where the seed writes %d",
			stored.versions, stored.latest, document.Versions)
	}
	rendered, err := renderVersion(stored.markdown, blocksPerLatestVersion+document.Tail)
	if err != nil {
		return nil, "", err
	}
	if rendered.markdown != stored.markdown {
		return nil, "", fmt.Errorf("its latest version's markdown (%d bytes) is not the rendering of the tree it parses to (%d bytes)",
			len(stored.markdown), len(rendered.markdown))
	}
	if err := sameIndexedBlocks(stored.blocks, rendered.markdown, rendered.blocks); err != nil {
		return nil, "", err
	}
	if anchored := h.anchors[document.ID]; len(anchored) > 0 {
		ids := make(map[string]struct{})
		pmdoc.Walk(rendered.tree, func(node *pmdoc.Node) bool {
			if id := node.ID(); id != "" {
				ids[id] = struct{}{}
			}
			return true
		})
		for _, block := range anchored {
			if _, ok := ids[block]; !ok {
				return nil, "", fmt.Errorf("an anchor names block %s, and its rebuilt tree holds no block, row or cell of that id", block)
			}
		}
	}
	if repairs := pmdoc.BlockIDRepairCount(rendered.tree); repairs != 0 {
		return nil, "", fmt.Errorf("%d blocks of its rebuilt tree carry no id or a repeated one", repairs)
	}
	history, err := documentHistory(document.ID, rendered.tree)
	if err != nil {
		return nil, "", err
	}
	return history, rendered.tableRow, nil
}

// write stores the history of every document of batch in one transaction: the doc_updates rows,
// then the latest versions' doc_update_version (repairDocumentHistories). Each statement must
// write one row of every document, or the transaction rolls back.
func (h *historyRepair) write(ctx context.Context, batch []*storedDocument) error {
	ids := make([]string, len(batch))
	updates := make([][]byte, len(batch))
	times := make([]time.Time, len(batch))
	numbers := make([]int, len(batch))
	sums := make([]string, len(batch))
	for offset, document := range batch {
		ids[offset] = h.plan.documents[document.index].ID
		updates[offset] = document.history
		times[offset] = document.at
		numbers[offset] = document.latest
		sum := md5.Sum([]byte(document.markdown))
		sums[offset] = hex.EncodeToString(sum[:])
	}
	tx, err := h.database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	inserted, err := tx.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed, created_at)
		select h.id, $4::bigint, h.update, true, h.at
		from unnest($1::uuid[], $2::bytea[], $3::timestamptz[]) as h (id, update, at)
		where not exists (select 1 from doc_checkpoints c where c.artifact_id = h.id)
		  and not exists (select 1 from doc_updates u where u.artifact_id = h.id)`,
		ids, updates, times, documentHistoryVersion)
	if err != nil {
		return fmt.Errorf("store the histories: %w", err)
	}
	if int(inserted.RowsAffected()) != len(batch) {
		return fmt.Errorf("stored %d of %d histories: a document took an update or a checkpoint after the repair read it", inserted.RowsAffected(), len(batch))
	}
	moved, err := tx.Exec(ctx, `
		update artifact_versions v set doc_update_version = $4::bigint
		from unnest($1::uuid[], $2::int[], $3::text[]) as l (id, number, sum)
		where v.artifact_id = l.id and v.number = l.number and v.doc_update_version = 0
		  and md5(`+h.form.TextOf("v")+`) = l.sum
		  and not exists (select 1 from artifact_versions n where n.artifact_id = v.artifact_id and n.number > v.number)`,
		ids, numbers, sums, documentHistoryVersion)
	if err != nil {
		return fmt.Errorf("record the histories' version on the latest versions: %w", err)
	}
	if int(moved.RowsAffected()) != len(batch) {
		return fmt.Errorf("recorded the histories' version on %d of %d latest versions: a version was written or changed after the repair read it", moved.RowsAffected(), len(batch))
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	h.written += len(batch)
	return nil
}

// indexedBlock is a document_blocks row as the repair and the check compare it: its type and the
// digest of its text.
type indexedBlock struct {
	kind, sum string
}

// readIndexedBlocks reads the document_blocks rows of the documents ids names, by document id and
// block id.
func readIndexedBlocks(ctx context.Context, database *store.Store, ids []string) (map[string]map[string]indexedBlock, error) {
	rows, err := database.Pool.Query(ctx, `
		select artifact_id::text, block_id, type, text_sha256 from document_blocks where artifact_id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the documents' blocks: %w", err)
	}
	blocks := make(map[string]map[string]indexedBlock, len(ids))
	var id, block string
	var row indexedBlock
	if _, err := pgx.ForEachRow(rows, []any{&id, &block, &row.kind, &row.sum}, func() error {
		if blocks[id] == nil {
			blocks[id] = make(map[string]indexedBlock)
		}
		blocks[id][block] = row
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the documents' blocks: %w", err)
	}
	return blocks, nil
}

// sameIndexedBlocks refuses blocks, a rendering's blocks with their offsets into markdown, unless
// they are the blocks indexed holds of the document: as many, each with its id, its type and the
// digest of its text (refs.BlockTextSum).
func sameIndexedBlocks(indexed map[string]indexedBlock, markdown string, blocks []model.ArtifactBlock) error {
	if len(blocks) != len(indexed) {
		return fmt.Errorf("document_blocks holds %d rows of it, where it renders %d blocks", len(indexed), len(blocks))
	}
	for _, block := range blocks {
		held, ok := indexed[block.ID]
		switch {
		case !ok:
			return fmt.Errorf("document_blocks holds no row of block %s, which it renders", block.ID)
		case held.kind != block.Type:
			return fmt.Errorf("document_blocks holds block %s as a %s, which it renders as a %s", block.ID, held.kind, block.Type)
		case held.sum != refs.BlockTextSum(markdown[block.From:block.To]):
			return fmt.Errorf("document_blocks holds another text of block %s than it renders", block.ID)
		}
	}
	return nil
}

// historyCheckFailuresShown is how many failed documents a check names before it counts the rest.
const historyCheckFailuresShown = 20

// checkHistoriesLoad loads each document ids names from its history (loadedHistoryRefusal), on as
// many goroutines as the process runs at once, and writes to out how many it checked and how many
// failed, naming the first of those with the reason. It answers an error where one failed.
func checkHistoriesLoad(ctx context.Context, database *store.Store, ids []string, label string, out io.Writer) error {
	started := time.Now()
	form, err := versions.ReadForm(ctx, database.Pool)
	if err != nil {
		return fmt.Errorf("read the database's version form: %w", err)
	}
	persistence := docs.NewPgVersioned(database)
	refusals := make([]error, len(ids))
	var checking errgroup.Group
	checking.SetLimit(runtime.GOMAXPROCS(0))
	for index, id := range ids {
		checking.Go(func() error {
			refusals[index] = loadedHistoryRefusal(ctx, database, form, persistence, id)
			return ctx.Err()
		})
	}
	if err := checking.Wait(); err != nil {
		return err
	}
	var failed []string
	for index, refusal := range refusals {
		if refusal != nil {
			failed = append(failed, ids[index]+": "+refusal.Error())
		}
	}
	fmt.Fprintf(out, "dispatch-seed: %s: documents %d, loaded as their latest version %d, failed %d, in %s\n",
		label, len(ids), len(ids)-len(failed), len(failed), time.Since(started).Round(time.Millisecond))
	for _, line := range failed[:min(len(failed), historyCheckFailuresShown)] {
		fmt.Fprintln(out, "  failed "+line)
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d documents do not load from their history as their latest version; the first, %s", len(failed), len(ids), failed[0])
	}
	return nil
}

// loadedHistoryRefusal is why document id does not load from its history as its latest version,
// or nil where it does. The history is read and folded as a room's load reads it
// (docs.PgVersioned.Load), decoded whole, and read as the room reads it, through the Proof schema
// (docs.TreeOf), which refuses the empty document an empty history loads as: the refusal the
// block-id backfill reports of every document a seed wrote no history for. The latest version must
// record the history's head as its doc_update_version; every block of the tree must carry an id of
// its own (pmdoc.BlockIDRepairCount), so the backfill stamps none; and the tree must render that
// version's text (form.TextOf) byte for byte, with the blocks document_blocks indexes: their ids,
// their types and their texts.
func loadedHistoryRefusal(ctx context.Context, database *store.Store, form versions.Form, persistence *docs.PgVersioned, id string) error {
	var markdown string
	var cursor int64
	if err := database.Pool.QueryRow(ctx, `
		select `+form.TextOf("")+`, doc_update_version from artifact_versions
		where artifact_id = $1 order by number desc limit 1`, id).Scan(&markdown, &cursor); err != nil {
		return fmt.Errorf("read its latest version: %w", err)
	}
	indexed, err := readIndexedBlocks(ctx, database, []string{id})
	if err != nil {
		return err
	}
	loaded, err := persistence.Load(ctx, id)
	if err != nil {
		return fmt.Errorf("load its history: %w", err)
	}
	if len(loaded.Update) == 0 {
		return errors.New("it holds no history, so a room loads it as an empty document, which the Proof schema refuses")
	}
	if int64(loaded.Version) != cursor {
		return fmt.Errorf("its history's head is version %d, and its latest version records %d", loaded.Version, cursor)
	}
	live := crdt.New()
	if err := crdt.ApplyUpdateV1(live, loaded.Update, nil); err != nil {
		return fmt.Errorf("decode its history: %w", err)
	}
	if pending := live.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
		return fmt.Errorf("its history leaves %d items and %d delete ranges waiting on updates it does not hold", pending.Items, pending.DeleteRanges)
	}
	tree, err := docs.TreeOf(live)
	if err != nil {
		return err
	}
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		return fmt.Errorf("%d of its blocks carry no id or a repeated one, which the block-id backfill stamps", repairs)
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return fmt.Errorf("render its history: %w", err)
	}
	if rendered != markdown {
		return fmt.Errorf("its history renders %d bytes that are not its latest version's markdown (%d bytes)", len(rendered), len(markdown))
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	return sameIndexedBlocks(indexed[id], rendered, blocks)
}
