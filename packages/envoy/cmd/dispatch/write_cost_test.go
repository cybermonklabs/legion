//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	writeCostProject             = "WCOST"
	writeCostEarlierComments     = 2_000
	writeCostUnderBlocks         = 1_599
	writeCostOverBlocks          = 8_001
	writeCostNesting             = 8
	writeCostPointersPerThousand = 40
	writeCostTickDocuments       = 8
	writeCostTickBlocks          = 1_601
	writeCostSession             = "session:s1"
	writeCostAbsolute            = time.Second
	writeCostTickPoll            = 5 * time.Millisecond
	writeCostTickWait            = 5 * time.Minute
	writeCostTickPath            = "reconciliation tick"
	writeCostOverPath            = "document version, 8,001 blocks"
)

var writeCostRecorded = []string{
	"1,999 blocks, indexed in its own write under the bound's earlier 2,000: 234, 239 and 252 ms (docs/reference_excerpts.go, deferBlockIndexBlocks)",
	"2,001 blocks, whose index the write deferred past that 2,000: 144, 145 and 157 ms (docs/reference_excerpts.go, deferBlockIndexBlocks)",
	"8,001 blocks: 347 ms inside IndexDocumentReferences, of a request total of 939-1,130 ms (sjawhar/legion#2519, docs/reference_excerpts.go)",
}

type writeCostCorpus struct {
	arm                     *costArm
	issue                   string
	under                   string
	over                    string
	mentioned               string
	tick                    []string
	targets                 []string
	underBlocks, overBlocks int
}

func seedWriteCost(t *testing.T, arm *costArm) *writeCostCorpus {
	t.Helper()
	started := time.Now()
	arm.server.call(t, http.MethodPost, "/api/v1/projects",
		`{"key":"`+writeCostProject+`","name":"The write-cost corpus"}`, http.StatusCreated)
	corpus := &writeCostCorpus{arm: arm}
	corpus.issue = createCostIssue(t, arm, writeCostProject, "The issue every measured write lands on")
	corpus.targets = costPointerTargets(t, arm, corpus.issue, "wtargets.md", costPointerCount(writeCostOverBlocks))

	corpus.under = costUploadDocument(t, arm, corpus.issue, "under.md",
		costDocumentText(writeCostUnderBlocks, writeCostNesting, costPointerCount(writeCostUnderBlocks), corpus.targets, 0, -1))
	corpus.over = costUploadDocument(t, arm, corpus.issue, "over.md",
		costDocumentText(writeCostOverBlocks, writeCostNesting, costPointerCount(writeCostOverBlocks), corpus.targets, 0, -1))
	for index := range writeCostTickDocuments {
		corpus.tick = append(corpus.tick, costUploadDocument(t, arm, corpus.issue, writeCostTickName(index),
			costDocumentText(writeCostTickBlocks, writeCostNesting, costPointerCount(writeCostTickBlocks), corpus.targets, 0, -1)))
	}
	corpus.mentioned = costMentionComment(t, arm, corpus.issue,
		"The comment every measured delivery record is recorded against.", writeCostSession)
	seedCostComments(t, arm, corpus.issue, writeCostEarlierComments)

	corpus.underBlocks = costBlockCount(t, arm, corpus.under)
	corpus.overBlocks = costBlockCount(t, arm, corpus.over)
	arm.analyze(t)
	t.Logf("%s: seeded in %s - %s holds %d comment(s), under.md %d block(s), over.md %d block(s), and %d tick document(s) of %d block(s)",
		arm.name, time.Since(started).Round(time.Second), corpus.issue,
		arm.count(t, `select count(*) from comments where issue_key = $1`, corpus.issue),
		corpus.underBlocks, corpus.overBlocks, len(corpus.tick), costBlockCount(t, arm, corpus.tick[0]))
	return corpus
}

func writeCostTickName(index int) string { return fmt.Sprintf("tick%d.md", index) }

func requireWriteCostShapes(t *testing.T, corpus *writeCostCorpus) {
	t.Helper()
	arm := corpus.arm
	if corpus.underBlocks != writeCostUnderBlocks {
		t.Fatalf("%s: under.md holds %d blocks, want %d", arm.name, corpus.underBlocks, writeCostUnderBlocks)
	}
	if corpus.overBlocks != writeCostOverBlocks {
		t.Fatalf("%s: over.md holds %d blocks, want %d", arm.name, corpus.overBlocks, writeCostOverBlocks)
	}
	comments := arm.count(t, `select count(*) from comments where issue_key = $1`, corpus.issue)
	if comments < writeCostEarlierComments {
		t.Fatalf("%s: %s holds %d comment(s), want at least the %d earlier ones the shape states",
			arm.name, corpus.issue, comments, writeCostEarlierComments)
	}
	for _, document := range []struct {
		name string
		id   string
		want int
	}{
		{"under.md", corpus.under, costPointerCount(writeCostUnderBlocks)},
		{"over.md", corpus.over, costPointerCount(writeCostOverBlocks)},
	} {
		pointers := arm.count(t, `select count(*) from block_refs where artifact_id = $1`, document.id)
		if pointers != int64(document.want) {
			t.Fatalf("%s: %s holds %d pointer(s) at other blocks, want the %d its shape states (40 for each 1,000 blocks)",
				arm.name, document.name, pointers, document.want)
		}
		if deep := costNestingDepth(t, arm, document.id); deep < writeCostNesting {
			t.Fatalf("%s: %s nests %d level(s) deep, want %d", arm.name, document.name, deep, writeCostNesting)
		}
	}
	t.Logf("%s: the corpus is the stated shape - under.md %d blocks with %d pointers, over.md %d blocks with %d pointers, "+
		"each nesting %d levels deep, in an issue of %d earlier comments",
		arm.name, corpus.underBlocks, costPointerCount(writeCostUnderBlocks), corpus.overBlocks,
		costPointerCount(writeCostOverBlocks), writeCostNesting, comments-1)
}

func costPointerCount(blocks int) int {
	return blocks * writeCostPointersPerThousand / 1000
}

func writeCostCommentCreate(t *testing.T, corpus *writeCostCorpus, run int) time.Duration {
	t.Helper()
	body, err := json.Marshal(map[string]any{"body": fmt.Sprintf("The comment create measured at run %d.", run)})
	if err != nil {
		t.Fatalf("encode the comment: %v", err)
	}
	taken, _ := corpus.arm.timed(t, http.MethodPost, "/api/v1/issues/"+corpus.issue+"/comments",
		string(body), http.StatusCreated)
	return taken
}

func writeCostDeliveryRecord(t *testing.T, corpus *writeCostCorpus, _ int) time.Duration {
	t.Helper()
	taken, _ := corpus.arm.timed(t, http.MethodPost, "/api/v1/comments/"+corpus.mentioned+"/deliveries",
		`{"delivery":"btw"}`, http.StatusCreated)
	return taken
}

func writeCostVersion(t *testing.T, corpus *writeCostCorpus, name string, blocks, run, changedOnly int) time.Duration {
	t.Helper()
	body := corpus.arm.server.documentUpload(t, corpus.issue, name,
		costDocumentText(blocks, writeCostNesting, costPointerCount(blocks), corpus.targets, run+1, changedOnly), costLogin)
	taken, _ := corpus.arm.timed(t, http.MethodPost, "/api/v1/issues/"+corpus.issue+"/artifacts",
		body, http.StatusCreated)
	return taken
}

func writeCostTick(t *testing.T, corpus *writeCostCorpus, run int) time.Duration {
	t.Helper()
	arm := corpus.arm
	release := costHoldBlockIndex(t, arm)
	for index := range corpus.tick {
		body := arm.server.documentUpload(t, corpus.issue, writeCostTickName(index),
			costDocumentText(writeCostTickBlocks, writeCostNesting, costPointerCount(writeCostTickBlocks), corpus.targets, run+2, -1),
			dispatchTestLogin)
		arm.server.call(t, http.MethodPost, "/api/v1/issues/"+corpus.issue+"/artifacts", body, http.StatusCreated)
	}
	owed := arm.count(t, `select count(*) from document_block_versions where version is null`)
	if owed != int64(len(corpus.tick)) {
		release()
		t.Fatalf("%s: %d document(s) are owed a block index before the measured tick, want the %d of the batch",
			arm.name, owed, len(corpus.tick))
	}
	release()

	deadline := time.Now().Add(writeCostTickWait)
	var first time.Time
	for {
		left := arm.count(t, `select count(*) from document_block_versions where version is null`)
		now := time.Now()
		if left < owed && first.IsZero() {
			first = now
		}
		if left == 0 {
			if first.IsZero() {
				t.Fatalf("%s: the tick indexed the whole batch between two %s polls, so this reading would be of the poll and not of the tick",
					arm.name, writeCostTickPoll)
			}
			return now.Sub(first)
		}
		if now.After(deadline) {
			t.Fatalf("%s: %d document(s) were still owed a block index %s after the pass's lease was given back:\n%s",
				arm.name, left, writeCostTickWait, arm.server.Output.String())
		}
		time.Sleep(writeCostTickPoll)
	}
}

const (
	writeCostCommentCreateRatio  = 1.75
	writeCostDeliveryRecordRatio = 1.25
	writeCostEditRatio           = 1.75
	writeCostOverRatio           = 1.25
)

type writeCostPath struct {
	name        string
	absolute    time.Duration
	ratio       float64
	perStoreRow time.Duration
	readings    int
	take        func(t *testing.T, corpus *writeCostCorpus, run int) time.Duration
}

func writeCostPaths() []writeCostPath {
	return []writeCostPath{
		{name: "comment create", ratio: writeCostCommentCreateRatio, readings: costReadReadings, take: writeCostCommentCreate},
		{name: "comment delivery record", ratio: writeCostDeliveryRecordRatio, readings: costReadReadings, take: writeCostDeliveryRecord},
		{name: "document version, one changed block of 1,599", ratio: writeCostEditRatio, readings: costWriteRuns, take: func(t *testing.T, corpus *writeCostCorpus, run int) time.Duration {
			return writeCostVersion(t, corpus, "under.md", writeCostUnderBlocks, run, writeCostUnderBlocks/2)
		}},
		{name: "document version, 1,599 blocks rewritten", perStoreRow: writeCostRewriteRowBudget, readings: costWriteRuns, take: func(t *testing.T, corpus *writeCostCorpus, run int) time.Duration {
			return writeCostVersion(t, corpus, "under.md", writeCostUnderBlocks, run, -1)
		}},
		{name: writeCostOverPath, absolute: writeCostAbsolute, ratio: writeCostOverRatio, readings: costWriteRuns, take: func(t *testing.T, corpus *writeCostCorpus, run int) time.Duration {
			return writeCostVersion(t, corpus, "over.md", writeCostOverBlocks, run, -1)
		}},
		{name: writeCostTickPath, readings: costWriteRuns, take: writeCostTick},
	}
}

func writeCostWhereTheTimeWent(t *testing.T, arms []*costArm, corpora map[*costArm]*writeCostCorpus) (storeRows int64) {
	t.Helper()
	for _, arm := range arms {
		corpus := corpora[arm]
		// The block texts are counted through the relation the arm's own schema reads them
		// from (costBlockHistory), and the rows this child's build stores of them in
		// document_block_spans beside it.
		history := costBlockHistory(t, arm)
		counts := []struct {
			name      string
			statement string
			head      bool
		}{
			{"document_blocks", `select count(*) from document_blocks`, false},
			{history, `select count(*) from ` + history, false},
			{"document_block_spans", `select count(*) from document_block_spans`, true},
			{"block_refs", `select count(*) from block_refs`, false},
			{"artifact_versions", `select count(*) from artifact_versions`, false},
			{"graph_nodes", `select count(*) from graph_nodes`, true},
			{"graph_tuples", `select count(*) from graph_tuples`, true},
		}
		before := make([]int64, len(counts))
		for index, count := range counts {
			if count.head && !arm.head {
				continue
			}
			before[index] = arm.count(t, count.statement)
		}
		release := costHoldBlockIndex(t, arm)
		taken := writeCostVersion(t, corpus, "under.md", writeCostUnderBlocks, costWriteRuns+7, -1)
		release()
		written := []string{}
		var nodes, tuples int64
		for index, count := range counts {
			if count.head && !arm.head {
				continue
			}
			delta := arm.count(t, count.statement) - before[index]
			written = append(written, fmt.Sprintf("%s %+d", count.name, delta))
			switch count.name {
			case "graph_nodes":
				nodes = delta
			case "graph_tuples":
				tuples = delta
			}
		}
		t.Logf("%s: one more version of the 1,599-block document took %.1f ms and wrote %s",
			arm.name, costMilliseconds(taken), strings.Join(written, ", "))
		if !arm.head {
			continue
		}
		storeRows = nodes + tuples
		storeWrite, storeNodes, storeTuples := writeCostStoreWrite(t, arm, nodes, tuples-2*nodes)
		t.Logf("%s: writing %d node(s) and %d tuple(s) through the store's own writer in one transaction takes %.1f ms, "+
			"against the %.1f ms of the whole request. The store writer issues one statement for the nodes and one for "+
			"each kind of tuple, so what is left of the request is the rest of the pass and not a round trip for each block.",
			arm.name, storeNodes, storeTuples, costMilliseconds(storeWrite), costMilliseconds(taken))
	}
	return storeRows
}

func writeCostWhatTheEditWrote(t *testing.T, arms []*costArm, corpora map[*costArm]*writeCostCorpus) {
	t.Helper()
	const changed = writeCostUnderBlocks / 2
	for _, arm := range arms {
		corpus := corpora[arm]
		release := costHoldBlockIndex(t, arm)
		writeCostVersion(t, corpus, "under.md", writeCostUnderBlocks, costWriteRuns+8, changed)
		release()
		costBlockIndexDrained(t, arm, 10*time.Minute)
		before := readWriteCostEditRows(t, arm, corpus.under, nil)
		release = costHoldBlockIndex(t, arm)
		taken := writeCostVersion(t, corpus, "under.md", writeCostUnderBlocks, costWriteRuns+9, changed)
		release()
		costBlockIndexDrained(t, arm, 10*time.Minute)
		after := readWriteCostEditRows(t, arm, corpus.under, &before)
		var printed strings.Builder
		for _, table := range before.tables {
			writeCostRowChanges(&printed, table, before.rows[table], after.rows[table])
		}
		for _, table := range after.appendedTables {
			rows := after.appended[table]
			fmt.Fprintf(&printed, "\n  %s: %d row(s) appended", table, len(rows))
			for index, row := range rows {
				if index == writeCostPrintedRows {
					fmt.Fprintf(&printed, "\n    and %d more", len(rows)-index)
					break
				}
				fmt.Fprintf(&printed, "\n    %s", row)
			}
		}
		t.Logf("%s: one edit of one block of the 1,599-block document took %.1f ms and wrote these rows, each before and after:%s",
			arm.name, costMilliseconds(taken), printed.String())
		if !arm.head {
			continue
		}
		if appended := len(after.appended["graph_tuples"]); appended != writeCostEditTuples {
			t.Errorf("one edit of one block of the 1,599-block document appended %d graph_tuples row(s), want %d: the tuples of the changed block alone%s",
				appended, writeCostEditTuples, printed.String())
		}
	}
}

const writeCostPrintedRows = 20

const writeCostEditTuples = 5

type writeCostEditRows struct {
	tables, appendedTables []string
	rows                   map[string]map[string]string
	appended               map[string][]string
	nodeIDs                []string
	textVersion, tupleSeq  int64
}

// costBlockHistory is the relation arm's schema reads the block texts of a document's versions
// from: document_block_history, the view of migration 20261225063000, where arm's build made it,
// and document_block_texts, the one table that held them, on a commit before that migration.
func costBlockHistory(t *testing.T, arm *costArm) string {
	t.Helper()
	var view bool
	if err := arm.pool.QueryRow(context.Background(),
		`select to_regclass('public.document_block_history') is not null`).Scan(&view); err != nil {
		t.Fatalf("%s: look up document_block_history: %v", arm.name, err)
	}
	if view {
		return "document_block_history"
	}
	return "document_block_texts"
}

func readWriteCostEditRows(t *testing.T, arm *costArm, document string, before *writeCostEditRows) writeCostEditRows {
	t.Helper()
	ctx := context.Background()
	read := writeCostEditRows{rows: map[string]map[string]string{}, appended: map[string][]string{}}
	keyed := func(table, statement string, args ...any) {
		rows, err := arm.pool.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("%s: read the %s rows of %s: %v", arm.name, table, document, err)
		}
		defer rows.Close()
		held := map[string]string{}
		for rows.Next() {
			var key, row string
			if err := rows.Scan(&key, &row); err != nil {
				t.Fatalf("%s: read a %s row of %s: %v", arm.name, table, document, err)
			}
			held[key] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: read the %s rows of %s: %v", arm.name, table, document, err)
		}
		read.tables = append(read.tables, table)
		read.rows[table] = held
	}
	appended := func(table, statement string, args ...any) {
		rows, err := arm.pool.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("%s: read the %s rows %s appended: %v", arm.name, table, document, err)
		}
		defer rows.Close()
		held := []string{}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatalf("%s: read a %s row %s appended: %v", arm.name, table, document, err)
			}
			held = append(held, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: read the %s rows %s appended: %v", arm.name, table, document, err)
		}
		read.appendedTables = append(read.appendedTables, table)
		read.appended[table] = held
	}

	keyed("document_blocks", `
		select d.block_id, to_jsonb(d)::text from document_blocks d where d.artifact_id = $1::uuid`, document)
	keyed("block_refs", `
		select r.block_id || ' ' || r.kind || ' -> ' || r.to_kind || ':' || r.to_id, to_jsonb(r)::text
		from block_refs r where r.artifact_id = $1::uuid`, document)
	// The block texts a version appended are read through the relation the arm's own schema
	// reads them from, each row as the table that held them alone rendered it: the view's
	// present is left out, so both arms print one shape.
	history := costBlockHistory(t, arm)
	read.textVersion = arm.count(t, `
		select coalesce(max(version), 0) from `+history+` where artifact_id = $1::uuid`, document)
	if before != nil {
		appended(history, `
			select (to_jsonb(b) - 'present')::text from `+history+` b
			where b.artifact_id = $1::uuid and b.version > $2 order by b.version, b.block_id`, document, before.textVersion)
	}
	if !arm.head {
		return read
	}
	for _, row := range read.rows["document_blocks"] {
		var block struct {
			NodeID string `json:"node_id"`
		}
		if err := json.Unmarshal([]byte(row), &block); err != nil {
			t.Fatalf("%s: read a block row of %s: %v", arm.name, document, err)
		}
		read.nodeIDs = append(read.nodeIDs, block.NodeID)
	}
	nodes := read.nodeIDs
	if before != nil {
		nodes = append(slices.Clone(before.nodeIDs), nodes...)
	}
	keyed("graph_nodes", `
		select n.id, to_jsonb(n)::text from graph_nodes n where n.kind = 'block' and n.id = any($1)`, nodes)
	read.tupleSeq = arm.count(t, `select coalesce(max(seq), 0) from graph_tuples`)
	if before != nil {
		appended("graph_tuples", `
			select to_jsonb(g)::text from graph_tuples g
			where g.seq > $1 and g.from_kind = 'block' and g.from_id = any($2) order by g.seq`, before.tupleSeq, nodes)
	}
	return read
}

func writeCostRowChanges(printed *strings.Builder, table string, before, after map[string]string) {
	keys := []string{}
	for key, row := range after {
		if before[key] != row {
			keys = append(keys, key)
		}
	}
	for key := range before {
		if _, held := after[key]; !held {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	fmt.Fprintf(printed, "\n  %s: %d row(s) written of the %d the document held", table, len(keys), len(before))
	for index, key := range keys {
		if index == writeCostPrintedRows {
			fmt.Fprintf(printed, "\n    and %d more", len(keys)-index)
			break
		}
		was, had := before[key]
		is, has := after[key]
		if !had {
			was = "(no row)"
		}
		if !has {
			is = "(no row)"
		}
		fmt.Fprintf(printed, "\n    %s\n      before %s\n      after  %s", key, was, is)
	}
}

func writeCostStoreWrite(t *testing.T, arm *costArm, nodes, relations int64) (time.Duration, int64, int64) {
	t.Helper()
	if nodes <= 0 {
		return 0, 0, 0
	}
	ctx := context.Background()
	actor := model.Actor{Kind: "user", ID: costLogin}
	at := time.Now().UTC()
	batch := make([]graphstore.Node, 0, nodes)
	for index := range int(nodes) {
		batch = append(batch, graphstore.Node{
			Kind: refs.BlockNodeKind, ID: fmt.Sprintf("00000000-0000-4000-9000-%012d", index),
			Supertag: refs.BlockSupertag, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: at, MadeBy: actor, SourceEvent: graphstore.NoEvent,
		})
	}
	stated := make([]graphstore.Tuple, 0, max(relations, 0))
	for index := range int(max(relations, 0)) {
		stated = append(stated, graphstore.Tuple{
			FromKind: "block", FromID: batch[index%len(batch)].ID, Kind: "part_of",
			ToKind: "artifact", ToID: fmt.Sprintf("00000000-0000-4000-9001-%012d", index),
			At: at, Who: actor, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	}
	conn, err := arm.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("%s: take a connection for the store write: %v", arm.name, err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: open the store write's transaction: %v", arm.name, err)
	}
	defer tx.Rollback(ctx)
	var nodesBefore, tuplesBefore int64
	if err := tx.QueryRow(ctx, `select count(*) from graph_nodes`).Scan(&nodesBefore); err != nil {
		t.Fatalf("%s: count the nodes: %v", arm.name, err)
	}
	if err := tx.QueryRow(ctx, `select count(*) from graph_tuples`).Scan(&tuplesBefore); err != nil {
		t.Fatalf("%s: count the tuples: %v", arm.name, err)
	}
	start := time.Now()
	if err := graphstore.Write(ctx, tx, batch, stated); err != nil {
		t.Fatalf("%s: the store write: %v", arm.name, err)
	}
	taken := time.Since(start)
	var nodesAfter, tuplesAfter int64
	if err := tx.QueryRow(ctx, `select count(*) from graph_nodes`).Scan(&nodesAfter); err != nil {
		t.Fatalf("%s: count the nodes again: %v", arm.name, err)
	}
	if err := tx.QueryRow(ctx, `select count(*) from graph_tuples`).Scan(&tuplesAfter); err != nil {
		t.Fatalf("%s: count the tuples again: %v", arm.name, err)
	}
	return taken, nodesAfter - nodesBefore, tuplesAfter - tuplesBefore
}

func costAbsoluteNote(absolute, here time.Duration) string {
	if absolute == 0 {
		return ""
	}
	return fmt.Sprintf(", and %.1f ms against its own %s absolute bound", costMilliseconds(here), absolute)
}

func requireWriteCostReachesTheStore(t *testing.T, head *costArm, corpus *writeCostCorpus) {
	t.Helper()
	comments := head.count(t, `select count(*) from graph_nodes where kind = 'comment'`)
	if comments == 0 {
		t.Fatal("this child's arm holds no comment node, so the comment create measured below writes nothing of this child")
	}
	head.server.call(t, http.MethodPost, "/api/v1/comments/"+corpus.mentioned+"/deliveries",
		`{"delivery":"btw"}`, http.StatusCreated)
	sessions := head.count(t, `select count(*) from graph_nodes where kind = 'session'`)
	if sessions == 0 {
		t.Fatalf("this child's arm wrote no session node for a delivery record, so the path measured below writes nothing of this child:\n%s",
			head.server.Output.String())
	}
	t.Logf("this child's arm: the measured paths reach the store - %d comment node(s) and %d session node(s) stand before the measurement. "+
		"What a delivery record writes in its own request is the session's node and its base attributes (graphstore.QueueReached); the "+
		"delivered_to tuple of a delivery is the outbox publisher's, written when it records the batch of that event "+
		"(outbox.deliveredGraph), out of this request and on both arms alike.",
		comments, sessions)
}

func costStoreCounts(t *testing.T, arm *costArm) string {
	t.Helper()
	if arm.count(t, `select count(to_regclass(name)) from unnest(array['graph_nodes', 'graph_tuples']) as name`) != 2 {
		return ", and no node and tuple store, which " + arm.name + " has not got"
	}
	return fmt.Sprintf(", %d node(s) and %d tuple(s)",
		arm.count(t, `select count(*) from graph_nodes`),
		arm.count(t, `select count(*) from graph_tuples`))
}

func createCostIssue(t *testing.T, arm *costArm, project, title string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"project": project, "title": title, "force": true,
		"spec": "# " + title + "\n\nThe corpus of one cost measurement hangs under this issue.\n",
	})
	if err != nil {
		t.Fatalf("encode the issue: %v", err)
	}
	created := arm.server.call(t, http.MethodPost, "/api/v1/issues", string(body), http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("%s: create the issue %q: %v: %s", arm.name, title, err, created)
	}
	return issue.Key
}

func costUploadDocument(t *testing.T, arm *costArm, issue, name, content string) string {
	t.Helper()
	body := arm.server.documentUpload(t, issue, name, content, dispatchTestLogin)
	created := arm.server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body, http.StatusCreated)
	var answer struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(created, &answer); err != nil || answer.Artifact.ID == "" {
		t.Fatalf("%s: upload %s: %v: %s", arm.name, name, err, created)
	}
	return answer.Artifact.ID
}

type costBlock struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

func costBlocksOf(t *testing.T, arm *costArm, artifact string) []costBlock {
	t.Helper()
	read := arm.server.call(t, http.MethodGet, "/api/v1/artifacts/"+artifact+"/blocks", "", http.StatusOK)
	var blocks []costBlock
	if err := json.Unmarshal(read, &blocks); err != nil {
		t.Fatalf("%s: read the blocks of %s: %v: %s", arm.name, artifact, err, read)
	}
	return blocks
}

func costBlockCount(t *testing.T, arm *costArm, artifact string) int {
	t.Helper()
	return len(costBlocksOf(t, arm, artifact))
}

func costNestingDepth(t *testing.T, arm *costArm, artifact string) int {
	t.Helper()
	deepest := 0
	for _, block := range costBlocksOf(t, arm, artifact) {
		read := arm.server.call(t, http.MethodGet,
			"/api/v1/artifacts/"+artifact+"/blocks/"+block.ID, "", http.StatusOK)
		var answer struct {
			Path []struct {
				Type string `json:"type"`
			} `json:"path"`
		}
		if err := json.Unmarshal(read, &answer); err != nil {
			t.Fatalf("%s: read where block %s of %s stands: %v: %s", arm.name, block.ID, artifact, err, read)
		}
		deepest = max(deepest, len(answer.Path)/2)
		if deepest >= writeCostNesting {
			return deepest
		}
	}
	return deepest
}

func costPointerTargets(t *testing.T, arm *costArm, issue, name string, want int) []string {
	t.Helper()
	var text strings.Builder
	text.WriteString("# The blocks this corpus points at\n\n")
	for index := range want {
		fmt.Fprintf(&text, "Target paragraph %d of this document.\n\n", index)
	}
	artifact := costUploadDocument(t, arm, issue, name, text.String())
	address := costDocumentAddress(t, arm, artifact)
	targets := []string{}
	for _, block := range costBlocksOf(t, arm, artifact) {
		if block.Type != "paragraph" {
			continue
		}
		targets = append(targets, address+"#b-"+block.ID)
	}
	if len(targets) < want {
		t.Fatalf("%s: %s holds %d paragraph(s) to point at, want %d", arm.name, name, len(targets), want)
	}
	return targets[:want]
}

func costDocumentAddress(t *testing.T, arm *costArm, artifact string) string {
	t.Helper()
	read := arm.server.call(t, http.MethodGet, "/api/v1/artifacts/"+artifact, "", http.StatusOK)
	var answer struct {
		IssueKey *string `json:"issue_key"`
		Slug     string  `json:"slug"`
		Kind     string  `json:"kind"`
		Primary  bool    `json:"primary"`
	}
	if err := json.Unmarshal(read, &answer); err != nil || answer.IssueKey == nil || answer.Slug == "" {
		t.Fatalf("%s: read the address of %s: %v: %s", arm.name, artifact, err, read)
	}
	if answer.Primary && answer.Kind == "doc" {
		return "dispatch://" + *answer.IssueKey + "/spec"
	}
	return "dispatch://" + *answer.IssueKey + "/artifact/" + answer.Slug
}

func costMentionComment(t *testing.T, arm *costArm, issue, body, target string) string {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"body": body, "mentions": []map[string]string{{"target": target}},
	})
	if err != nil {
		t.Fatalf("encode the mention: %v", err)
	}
	created := arm.server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", string(input), http.StatusCreated)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &comment); err != nil || comment.ID == "" {
		t.Fatalf("%s: create the mentioning comment: %v: %s", arm.name, err, created)
	}
	return comment.ID
}

func seedCostComments(t *testing.T, arm *costArm, issue string, count int) {
	t.Helper()
	for index := range count {
		body, err := json.Marshal(map[string]any{
			"body": fmt.Sprintf("Earlier comment %d, written before anything here was measured.", index),
		})
		if err != nil {
			t.Fatalf("encode the earlier comment: %v", err)
		}
		arm.server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", string(body), http.StatusCreated)
	}
}

func costDocumentText(blocks, deep, pointers int, targets []string, revision, changedOnly int) string {
	var text strings.Builder
	text.WriteString("# The document this run measures\n\n")
	for level := range deep {
		text.WriteString(strings.Repeat("  ", level))
		fmt.Fprintf(&text, "- nesting level %d\n", level+1)
	}
	text.WriteString("\nThe blocks below are the body of this document.\n\n")
	items := blocks - 3 - 2*deep
	every := 0
	if pointers > 0 {
		every = items / pointers
	}
	written := 0
	for index := range items {
		at := revision
		if changedOnly >= 0 && index != changedOnly {
			at = 0
		}
		if every > 0 && index%every == 0 && written < pointers && len(targets) > 0 {
			fmt.Fprintf(&text, "- item %d of revision %d points at %s\n", index, at, targets[written%len(targets)])
			written++
			continue
		}
		fmt.Fprintf(&text, "- item %d of revision %d\n", index, at)
	}
	return text.String()
}

func writeCostAbsoluteBound(before costReading) (time.Duration, string) {
	if before.p50() <= writeCostAbsolute {
		return writeCostAbsolute, fmt.Sprintf("the stated %s, which the commit before this child measures inside at %.1f ms",
			writeCostAbsolute, costMilliseconds(before.p50()))
	}
	return 0, fmt.Sprintf("no absolute bound - the ratio alone decides. The commit before this child, which this "+
		"change has not touched, already measures %.1f ms here, above the stated %s: this pod runs syscall-heavy work 2.2 to "+
		"3.8 times slower than the machine the stated bound was read on",
		costMilliseconds(before.p50()), writeCostAbsolute)
}
