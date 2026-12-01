package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// registerVectorSet records a live set of the new store at text version version and dimension
// dimensions in the catalog, as vectorsets.Register records a next embedder's set, and answers its
// id (dispatch://INFRA-5538, migration 20261130135509). Its identity names the size, so the sets of
// one test are two identities or two text versions.
func registerVectorSet(t *testing.T, database *store.Store, version itemblocks.TextVersion, dimension int) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		insert into embedding_sets (store, identity, text_version, dimension)
		values ('embedding_set_rows', $1, $2, $3) returning id
	`, fmt.Sprintf("test:embedder-%d", dimension), version.Number(), dimension).Scan(&id); err != nil {
		t.Fatalf("register a vector set at text version %d and %d dimensions: %v", version.Number(), dimension, err)
	}
	return id
}

// vectorSetWindow is one window row as a set holds it: its text and its xmin, which any write of
// the row moves.
type vectorSetWindow struct{ text, xmin string }

// vectorSetWindows is every window row of owner ownerKey of window kind kind in set setID of the new
// store, or in the embeddings store for setID 0, by its id.
func vectorSetWindows(t *testing.T, database *store.Store, setID int64, kind, ownerKey string) map[string]vectorSetWindow {
	t.Helper()
	statement := `select id, text_snapshot, xmin::text from embedding_set_rows where set_id = $1 and kind = $2 and split_part(id, '#', 1) = $3`
	args := []any{setID, kind, ownerKey}
	if setID == 0 {
		statement = `select id, text_snapshot, xmin::text from embeddings where kind = $1 and split_part(id, '#', 1) = $2`
		args = args[1:]
	}
	rows, err := database.Pool.Query(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("read the windows of %s in set %d: %v", ownerKey, setID, err)
	}
	defer rows.Close()
	windows := map[string]vectorSetWindow{}
	for rows.Next() {
		var id string
		var window vectorSetWindow
		if err := rows.Scan(&id, &window.text, &window.xmin); err != nil {
			t.Fatalf("scan a window of %s in set %d: %v", ownerKey, setID, err)
		}
		windows[id] = window
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s in set %d: %v", ownerKey, setID, err)
	}
	return windows
}

// vectorSetMarks is every mark set setID holds in embedding_windows_owed, as "<kind> <owner key>",
// in order.
func vectorSetMarks(t *testing.T, database *store.Store, setID int64) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind || ' ' || owner_key from embedding_windows_owed where set_id = $1 order by 1`, setID)
	if err != nil {
		t.Fatalf("read the marks of set %d: %v", setID, err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks of set %d: %v", setID, err)
	}
	return marks
}

// renameReconcileTicks bounds the passes a fixture of this file takes to settle: far past what
// one document, its comment and its ask need, so a pass that never runs out of work fails the
// test rather than hang it.
const renameReconcileTicks = 20

// reconcileUntilIdle runs the block-index reconciliation until a pass does nothing at all, which
// is every write of the fixture indexed and every owner's windows written in every set owed them,
// and fails the test after ticks passes that still find work.
func reconcileUntilIdle(t *testing.T, service *docs.Service, ticks int) {
	t.Helper()
	for range ticks {
		tick, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("a pass of the block-index reconciliation: %v", err)
		}
		if tick.Documents+tick.Items+tick.ItemBlocks+tick.Texts+tick.Windows == 0 {
			return
		}
	}
	t.Fatalf("the block-index reconciliation still has work after %d passes", ticks)
}

// A rename of a project document through PATCH /api/v1/artifacts/{id} marks every passage whose
// context at text version 2 names the document - the document's own windows, and those of the
// comment and the ask on it - owed in the set of text version 2, and nothing in the set of text
// version 1 of the new store and nothing in the embeddings store, which holds main's text: no
// windows_owed_at, and no mark. The window arm then writes those passages again in the set of text
// version 2 under the new name, the ask's under the project's key and the new name, and rewrites no
// row of the embeddings store or of the set of text version 1 (RC1 of dispatch://INFRA-5538, the
// check cc-rename).
//
// A rename to the name the document holds marks nothing and rewrites no passage: the mark
// statement compares the name it writes with the row's own.
//
// The control is renameArtifactTo as it was, which writes the name alone: no mark below, and every
// passage of the set keeps the old name.
func TestARenameMarksEveryPassageUnderTheDocumentOwedInTheTextTwoSetAlone(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	service := deps.Docs.(*docs.Service)
	ctx := context.Background()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "RNAM", "name": "Rename project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	textOne := registerVectorSet(t, database, itemblocks.TextOne, 1024)
	textTwo := registerVectorSet(t, database, itemblocks.TextTwo, 1024)

	const quote = "Every passage names the document it stands in."
	document := createProjectDocument(t, handler, "RNAM", "Design notes",
		"# Design notes\n\n"+quote+"\n\n## Rollout\n\nThe rename marks each passage again.\n")
	waitForArtifactVersion(t, handler, document.ID, 1)
	anchor := map[string]any{"artifact": document.Slug, "quote": quote}
	commented := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "Does the rename reach this comment?", "anchor": anchor, "actor": sessionActor(),
	})
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment on the document: status=%d body=%s", commented.Code, commented.Body.String())
	}
	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Which name does the rollout keep?",
		"options":  []map[string]string{{"label": "The old one"}, {"label": "The new one"}},
		"anchor":   anchor, "actor": sessionActor(),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	type written struct {
		ID string `json:"id"`
	}
	owners := []struct{ kind, ownerKey, context string }{
		{refs.DocumentWindowKind, document.ID, "Rollout notes"},
		{refs.ItemComment.WindowKind(), refs.ItemComment.WindowOwnerKey(decodeBody[written](t, commented).ID), "Rollout notes\n\n"},
		{refs.ItemAsk.WindowKind(), refs.ItemAsk.WindowOwnerKey(decodeBody[written](t, asked).ID), "RNAM: Rollout notes\n\n"},
	}
	reconcileUntilIdle(t, service, renameReconcileTicks)
	var everyOwner []string
	before := map[string]map[string]vectorSetWindow{}
	for _, owner := range owners {
		everyOwner = append(everyOwner, owner.kind+" "+owner.ownerKey)
		for _, set := range []int64{0, textOne, textTwo} {
			windows := vectorSetWindows(t, database, set, owner.kind, owner.ownerKey)
			if len(windows) == 0 {
				t.Fatalf("%s holds no window in set %d before the rename", owner.ownerKey, set)
			}
			before[fmt.Sprint(set, owner.ownerKey)] = windows
		}
	}
	slices.Sort(everyOwner)
	for _, set := range []int64{textOne, textTwo} {
		if marks := vectorSetMarks(t, database, set); len(marks) != 0 {
			t.Fatalf("set %d is owed %v before the rename, want nothing", set, marks)
		}
	}

	if renamed := correctTitle(t, handler, document.ID, "Rollout notes"); renamed.Code != http.StatusOK {
		t.Fatalf("rename the document: status=%d body=%s", renamed.Code, renamed.Body.String())
	}
	if marks := vectorSetMarks(t, database, textTwo); !slices.Equal(marks, everyOwner) {
		t.Errorf("after the rename the set at text version 2 is owed %v, want every passage under the document %v", marks, everyOwner)
	}
	if marks := vectorSetMarks(t, database, textOne); len(marks) != 0 {
		t.Errorf("after the rename the set at text version 1 is owed %v, want nothing", marks)
	}
	owedDocuments, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(owedDocuments, document.ID) {
		t.Errorf("after the rename windows_owed_at owes the embeddings store the document's windows: %v", owedDocuments)
	}
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemAsk} {
		owed, err := refs.ItemsOwedWindows(ctx, database.Pool, kind, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(owed) != 0 {
			t.Errorf("after the rename windows_owed_at owes the embeddings store the windows of the %ss %v", kind, owed)
		}
	}

	reconcileUntilIdle(t, service, renameReconcileTicks)
	twos := map[string]map[string]vectorSetWindow{}
	for _, owner := range owners {
		for _, set := range []int64{0, textOne} {
			kept := before[fmt.Sprint(set, owner.ownerKey)]
			if after := vectorSetWindows(t, database, set, owner.kind, owner.ownerKey); !maps.Equal(kept, after) {
				t.Errorf("%s: the rename rewrote its windows in set %d: %v, then %v", owner.ownerKey, set, kept, after)
			}
		}
		// The windows of the set at text version 2 are the ones the owner held before the
		// rename, written again: a pass that deleted them all and cleared the mark would leave
		// the loop below nothing to read, and the rename would be held to nothing.
		kept := before[fmt.Sprint(textTwo, owner.ownerKey)]
		after := vectorSetWindows(t, database, textTwo, owner.kind, owner.ownerKey)
		twos[owner.ownerKey] = after
		if ids, keptIDs := slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(kept)); !slices.Equal(ids, keptIDs) {
			t.Errorf("%s holds the windows %v in the set at text version 2 after the rename, want the %v it held before", owner.ownerKey, ids, keptIDs)
			continue
		}
		for id, window := range after {
			if !strings.HasPrefix(window.text, owner.context) {
				t.Errorf("window %s of the set at text version 2 holds %q after the rename, want it to start with %q", id, window.text, owner.context)
			}
		}
	}
	if marks := vectorSetMarks(t, database, textTwo); len(marks) != 0 {
		t.Errorf("the set at text version 2 is still owed %v once the window arm has run", marks)
	}

	// A PATCH that sends the name the document now holds changes nothing, so it marks nothing:
	// marking every passage again would have each of them windowed and embedded for the text it
	// already holds.
	if again := correctTitle(t, handler, document.ID, "Rollout notes"); again.Code != http.StatusOK {
		t.Fatalf("rename the document to the name it holds: status=%d body=%s", again.Code, again.Body.String())
	}
	if marks := vectorSetMarks(t, database, textTwo); len(marks) != 0 {
		t.Errorf("a rename to the name the document holds owes the set at text version 2 %v, want nothing", marks)
	}
	reconcileUntilIdle(t, service, renameReconcileTicks)
	for _, owner := range owners {
		if after := vectorSetWindows(t, database, textTwo, owner.kind, owner.ownerKey); !maps.Equal(twos[owner.ownerKey], after) {
			t.Errorf("%s: a rename to the name the document holds rewrote its windows in the set at text version 2: %v, then %v",
				owner.ownerKey, twos[owner.ownerKey], after)
		}
	}
}
