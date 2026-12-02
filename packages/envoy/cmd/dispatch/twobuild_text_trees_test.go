//go:build twobuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheReleaseBeforeServesAndStoresTreesAcrossTheRename keeps the previous process serving
// while this build replaces text_trees. A second boot of the previous build beside this build
// proves the same reads still store their misses, without the first process's in-memory trees.
func TestTheReleaseBeforeServesAndStoresTreesAcrossTheRename(t *testing.T) {
	build := openPreviousBuild(t)
	ctx := testwait.Context(t)
	// The usual laneDatabase is already migrated to this build. Here the previous process
	// must serve on the original table before this build ever starts.
	database, err := store.Open(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the database for the two builds: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	b := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, binary: cmdtest.Build(t, "envoy-dispatch")}
	previous := b.startPrevious(t, nil)
	previous.waitForLog(t, time.Minute, "dispatch duty: leased pass ran", "lease=text-tree-fill ")
	var filled struct {
		version int
		through time.Time
	}
	if err := database.Pool.QueryRow(ctx, `select version, through from text_tree_rebuild where done`).Scan(&filled.version, &filled.through); err != nil {
		t.Fatalf("read the previous build's completed display tree fill: %v", err)
	}
	requireCursor := func(stage string) {
		t.Helper()
		var through time.Time
		var done bool
		err := database.Pool.QueryRow(ctx, `select through, done from text_tree_rebuild where version = $1`, filled.version).Scan(&through, &done)
		if err != nil || !done || !through.Equal(filled.through) {
			t.Fatalf("%s: fill cursor at parser version %d is through=%s done=%t (read: %v); want through=%s done=true",
				stage, filled.version, through, done, err, filled.through)
		}
	}

	project := uniqueProjectKey(t, "TREE")
	previous.createProject(t, project, "Tree rollout")
	issue, document := previous.createIssueIn(t, project, "A document across the tree table rename", "# Rollout\n\nThe document has **formatted text**.\n")
	commentsPath, textPath := "/api/v1/issues/"+issue+"/comments", "/api/v1/artifacts/"+document+"/text"
	const comment = "The comment has *formatted text*."
	previous.call(t, http.MethodPost, commentsPath, jsonBody(t, map[string]string{"body": comment}), http.StatusCreated)
	before := rolloutTreeReads(t, previous, commentsPath, textPath)
	if before[0].text != comment {
		t.Fatalf("the comment list returned %q; want %q", before[0].text, comment)
	}

	// Parser version 7 introduced body-mode rows. The deployed previous release can
	// predate that change, while the same-build lane already uses it.
	const bodyModeVersion = 7
	treeMode := func(read rolloutTreeRead) pmdoc.DisplayMode {
		if read.name == "comment body" && filled.version >= bodyModeVersion {
			return pmdoc.DisplayBody
		}
		return pmdoc.DisplayLatest
	}

	storedTree := func(read rolloutTreeRead) []byte {
		t.Helper()
		sum := pmdoc.TextSum(read.text)
		var tree []byte
		err := database.Pool.QueryRow(ctx, `select tree from text_trees where version = $1 and mode = $2 and sum = $3`,
			filled.version, int16(treeMode(read)), sum[:]).Scan(&tree)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the %s tree at parser version %d: %v", read.name, filled.version, err)
		}
		return tree
	}
	waitForTrees := func(stage string, reads [2]rolloutTreeRead) {
		t.Helper()
		for _, read := range reads {
			tree := testwait.Until(t, stage+": the previous build to store the "+read.name+" tree", func() ([]byte, bool) {
				tree := storedTree(read)
				return tree, len(tree) != 0
			})
			if !bytes.Equal(tree, read.tree) {
				t.Fatalf("%s: stored %s tree at parser version %d = %s; want the served tree %s", stage, read.name, filled.version, tree, read.tree)
			}
		}
	}
	waitForTrees("before this build boots", before)

	original := rolloutTreeTableState(t, ctx, database)
	alreadyMigrated := original.migrations == 3
	if !alreadyMigrated && (original.migrations != 0 || original.indexed || original.retired) {
		t.Fatalf("the previous build left a partial text_trees migration: %+v", original)
	}
	logStart := len(previous.logLines(rolloutFillMessage))
	b.startCurrent(t, nil)
	replacement := rolloutTreeTableState(t, ctx, database)
	if replacement.migrations != 3 || !replacement.indexed || replacement.retired || alreadyMigrated != (original.oid == replacement.oid) {
		t.Fatalf("text_trees before this build booted: %+v; after: %+v; want a new table unless already migrated, a valid created_at index, no retired table and all three migrations recorded",
			original, replacement)
	}
	requireCursor("after this build boots")

	// The original process stays up across the rename and answers both requests again.
	requireSameRolloutTrees(t, "the previous process still serving", rolloutTreeReads(t, previous, commentsPath, textPath), before)
	stop(t, previous)
	requireNoRolloutFill(t, "the previous process after this build booted", previous, logStart)

	if alreadyMigrated {
		// In dispatch-two-builds-same the first build already installed the new table.
		// Evict only these rows so that lane still exercises the cold read and store.
		t.Log("the earlier binary already has the three migrations; evicting the two tree rows for the cold-read check")
		for _, read := range before {
			sum := pmdoc.TextSum(read.text)
			if _, err := database.Pool.Exec(ctx, `delete from text_trees where version = $1 and mode = $2 and sum = $3`,
				filled.version, int16(treeMode(read)), sum[:]); err != nil {
				t.Fatalf("evict the %s tree in the same-schema run: %v", read.name, err)
			}
		}
	}

	cold := b.startPrevious(t, nil)
	for _, read := range before {
		if tree := storedTree(read); tree != nil {
			t.Fatalf("the %s tree at the previous build's parser version %d was stored before the cold read: %s", read.name, filled.version, tree)
		}
	}
	after := rolloutTreeReads(t, cold, commentsPath, textPath)
	requireSameRolloutTrees(t, "the previous build's cold reads", after, before)
	waitForTrees("after the cold reads", after)
	stop(t, cold)
	requireNoRolloutFill(t, "the restarted previous build", cold, 0)
	requireCursor("after the cold reads")
}

type rolloutTreeRead struct {
	name string
	text string
	tree json.RawMessage
}

// rolloutTreeReads asks the process for the trees in the comment list and the document's text.
func rolloutTreeReads(t *testing.T, process *dispatchProcess, commentsPath, textPath string) [2]rolloutTreeRead {
	t.Helper()
	header := asUser(dispatchTestLogin)
	header.Set("Dispatch-Trees", "1")
	get := func(path string, into any) {
		t.Helper()
		answer := process.send(t, http.MethodGet, path, "", header)
		if answer.status != http.StatusOK {
			t.Fatalf("GET %s with Dispatch-Trees: 1: status=%d, want 200: %s", path, answer.status, answer.body)
		}
		if err := json.Unmarshal(answer.body, into); err != nil {
			t.Fatalf("decode GET %s: %v: %s", path, err, answer.body)
		}
	}
	var comments []struct {
		Body string          `json:"body"`
		Tree json.RawMessage `json:"body_tree"`
	}
	get(commentsPath, &comments)
	if len(comments) != 1 {
		t.Fatalf("GET %s answered %d comments; want one", commentsPath, len(comments))
	}
	var document struct {
		Markdown string          `json:"markdown"`
		Tree     json.RawMessage `json:"markdown_tree"`
	}
	get(textPath, &document)
	reads := [2]rolloutTreeRead{
		{name: "comment body", text: comments[0].Body, tree: comments[0].Tree},
		{name: "document markdown", text: document.Markdown, tree: document.Tree},
	}
	for _, read := range reads {
		var root struct {
			Type    string            `json:"type"`
			Content []json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(read.tree, &root); err != nil || root.Type != "doc" || len(root.Content) == 0 || read.text == "" {
			t.Fatalf("the %s read must carry nonempty text and a display tree; got text=%q tree=%s (decode: %v)", read.name, read.text, read.tree, err)
		}
	}
	return reads
}

// requireSameRolloutTrees compares only the text and the corresponding display tree, not the
// rest of either response.
func requireSameRolloutTrees(t *testing.T, stage string, got, want [2]rolloutTreeRead) {
	t.Helper()
	for i, read := range got {
		if read.text != want[i].text || !bytes.Equal(read.tree, want[i].tree) {
			t.Errorf("%s: %s = %q with tree %s; before the rollout it was %q with tree %s",
				stage, read.name, read.text, read.tree, want[i].text, want[i].tree)
		}
	}
}

type rolloutTreeTable struct {
	oid              uint32
	indexed, retired bool
	migrations       int
}

// rolloutTreeTableState reads the table's identity and the three migrations, so the test cannot
// take a cache miss as evidence that a rename or drop ran.
func rolloutTreeTableState(t *testing.T, ctx context.Context, database *store.Store) rolloutTreeTable {
	t.Helper()
	var state rolloutTreeTable
	if err := database.Pool.QueryRow(ctx, `
		select to_regclass('text_trees')::oid,
		       exists (select 1 from pg_index where indrelid = to_regclass('text_trees')
		               and indexrelid = to_regclass('text_trees_created_at') and indisvalid),
		       to_regclass('text_trees_retired') is not null,
		       (select count(*) from schema_migrations
		        where version in (20261202100001, 20261202100002, 20261202100003))
	`).Scan(&state.oid, &state.indexed, &state.retired, &state.migrations); err != nil {
		t.Fatalf("read the text_trees relation and migrations: %v", err)
	}
	return state
}

const rolloutFillMessage = `msg="dispatch: display tree fill"`

// requireNoRolloutFill checks that the process did no batches after the first start matching
// lines. The same-build lane logs even a pass that finds the done cursor and does no work.
func requireNoRolloutFill(t *testing.T, stage string, process *dispatchProcess, start int) {
	t.Helper()
	for _, line := range process.logLines(rolloutFillMessage)[start:] {
		if !strings.Contains(line, "batches=0 finished=true") {
			t.Errorf("%s filled display trees again: %s", stage, line)
		}
	}
}
