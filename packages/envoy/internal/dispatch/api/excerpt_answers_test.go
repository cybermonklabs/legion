package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type excerptRouteAnswer struct {
	Status int
	Node   model.GraphNode
	Edges  []model.GraphEdge
}

func readBothReferencesRoutes(t *testing.T, handler http.Handler, login string, query url.Values) excerptRouteAnswer {
	t.Helper()
	encoded := query.Encode()
	v1Resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?"+encoded, nil, login)
	v2Resp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+encoded, nil, login)
	if v1Resp.Code != v2Resp.Code {
		t.Fatalf("%s ?%s: /api/v1 status=%d, /api/v2 status=%d\nv1=%s\nv2=%s",
			login, encoded, v1Resp.Code, v2Resp.Code, v1Resp.Body.String(), v2Resp.Body.String())
	}
	if v1Resp.Code != http.StatusOK {
		return excerptRouteAnswer{Status: v1Resp.Code}
	}
	var v1 model.GraphReferences
	if err := json.Unmarshal(v1Resp.Body.Bytes(), &v1); err != nil {
		t.Fatalf("decode v1 references: %v\nbody=%s", err, v1Resp.Body.String())
	}
	var v2 struct {
		Node  model.GraphNode   `json:"node"`
		Items []model.GraphEdge `json:"items"`
	}
	if err := json.Unmarshal(v2Resp.Body.Bytes(), &v2); err != nil {
		t.Fatalf("decode v2 references: %v\nbody=%s", err, v2Resp.Body.String())
	}
	if len(v1.Edges) != len(v2.Items) {
		t.Fatalf("%s ?%s: v1 listed %d edges, v2 listed %d\nv1=%#v\nv2=%#v",
			login, encoded, len(v1.Edges), len(v2.Items), v1.Edges, v2.Items)
	}
	for i := range v1.Edges {
		if v1.Edges[i].Kind != v2.Items[i].Kind ||
			v1.Edges[i].Direction != v2.Items[i].Direction ||
			v1.Edges[i].Node.Kind != v2.Items[i].Node.Kind ||
			v1.Edges[i].Node.ID != v2.Items[i].Node.ID ||
			v1.Edges[i].Node.BlockID != v2.Items[i].Node.BlockID {
			t.Fatalf("%s ?%s: edge[%d] differs between v1 and v2:\nv1=%#v\nv2=%#v",
				login, encoded, i, v1.Edges[i], v2.Items[i])
		}
		if (v1.Edges[i].Excerpt == nil) != (v2.Items[i].Excerpt == nil) ||
			(v1.Edges[i].Excerpt != nil && *v1.Edges[i].Excerpt != *v2.Items[i].Excerpt) {
			t.Fatalf("%s ?%s: edge[%d] excerpt differs between v1 (%#v) and v2 (%#v)",
				login, encoded, i, v1.Edges[i].Excerpt, v2.Items[i].Excerpt)
		}
	}
	return excerptRouteAnswer{Status: v1Resp.Code, Node: v1.Node, Edges: v1.Edges}
}

func withHiddenDocument(t *testing.T, database *store.Store, refKey string, fn func()) {
	t.Helper()
	ctx := context.Background()
	setVisibility := func(visibility string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			update graph_nodes set visibility = $2
			where (kind = 'artifact' and id = $1) or (kind = 'block' and starts_with(id, $1 || '#'))
		`, refKey, visibility); err != nil {
			t.Fatalf("set visibility %q on %s: %v", visibility, refKey, err)
		}
	}
	setVisibility(graphstore.VisibilityAuthor)
	defer setVisibility(graphstore.VisibilityProject)
	fn()
}

func createExcerptTargetIssue(t *testing.T, handler http.Handler, project, title string) model.Issue {
	t.Helper()
	return createdIssue(t, fmt.Sprintf("create target issue %q in %s", title, project), createIssueUnder(t, handler, project, title, "", nil))
}

type storedExcerptRow struct {
	BlockID *string
	Text    *string
	Version *int
	Seq     *int64
}

func readArtifactRefRows(t *testing.T, database *store.Store, artifactID string) map[refs.Target]storedExcerptRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version, source_seq
		from refs where from_kind = 'artifact' and from_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read refs of %s: %v", artifactID, err)
	}
	defer rows.Close()
	out := map[refs.Target]storedExcerptRow{}
	for rows.Next() {
		var target refs.Target
		var row storedExcerptRow
		if err := rows.Scan(&target.Kind, &target.ID, &row.BlockID, &row.Text, &row.Version, &row.Seq); err != nil {
			t.Fatalf("scan ref of %s: %v", artifactID, err)
		}
		out[target] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs of %s: %v", artifactID, err)
	}
	return out
}

func readExcerptFreshness(t *testing.T, database *store.Store, artifactID string) *int {
	t.Helper()
	var version int
	err := database.Pool.QueryRow(context.Background(),
		`select version from reference_excerpt_freshness where artifact_id = $1`, artifactID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the excerpt freshness of %s: %v", artifactID, err)
	}
	return &version
}

// TestTheReferencesRoutesAnswerEachExcerptState proves that GET /api/v1/references and
// GET /api/v2/references answer every excerpt state for a reader who sees all (alice) and a reader
// who may not see the citing document (bob): an unmentioned target, a recorded artifact mention
// and rendered block mention, a version that leaves excerpts unchanged, one that changes an
// excerpt, an upload over 2,000 blocks before and after its drains, an edit of a document over
// 2,000 blocks through POST /api/v1/artifacts/{id}/edits, an unrendered upload before and after
// its drains, a deleted target block, and a document behind its latest version before and after
// MarkStaleExcerpts and reconciliation.
func TestTheReferencesRoutesAnswerEachExcerptState(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	service := deps.Docs.(*docs.Service)
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "OPS")
	holder := createExcerptTargetIssue(t, handler, "OPS", "Citing documents holder")
	owner := "/api/v1/issues/" + holder.Key

	targetCount := 0
	newTarget := func(label string) model.Issue {
		t.Helper()
		targetCount++
		return createExcerptTargetIssue(t, handler, "CORE", fmt.Sprintf("Target %d %s", targetCount, label))
	}

	assertMention := func(stage, toRef, citingRefKey, wantNodeKind, wantArtifactID, wantBlockID, wantExcerptText string) {
		t.Helper()
		query := url.Values{"to": {toRef}, "kind": {"mentions"}}
		verify := func() {
			alice := readBothReferencesRoutes(t, handler, "alice", query)
			if alice.Status != http.StatusOK {
				t.Fatalf("%s: alice status=%d, want 200", stage, alice.Status)
			}
			if wantNodeKind == "" {
				if len(alice.Edges) != 0 {
					t.Fatalf("%s: alice edges = %#v, want none", stage, alice.Edges)
				}
			} else {
				if len(alice.Edges) != 1 {
					t.Fatalf("%s: alice edges = %#v, want 1 edge", stage, alice.Edges)
				}
				edge := alice.Edges[0]
				if edge.Kind != "mentions" || edge.Direction != "in" {
					t.Fatalf("%s: alice edge kind=%q direction=%q, want mentions/in", stage, edge.Kind, edge.Direction)
				}
				if edge.Node.Kind != wantNodeKind {
					t.Fatalf("%s: alice edge node.kind=%q, want %q (edge=%#v)", stage, edge.Node.Kind, wantNodeKind, edge)
				}
				switch wantNodeKind {
				case "artifact":
					if edge.Node.ID != wantArtifactID {
						t.Fatalf("%s: alice artifact edge node.id=%q, want %q", stage, edge.Node.ID, wantArtifactID)
					}
				case "block":
					if wantBlockID != "" && edge.Node.BlockID != wantBlockID {
						t.Fatalf("%s: alice block edge block_id=%q, want %q", stage, edge.Node.BlockID, wantBlockID)
					}
					if !strings.HasPrefix(edge.Node.ID, citingRefKey+"#") {
						t.Fatalf("%s: alice block edge node.id=%q, want prefix %q", stage, edge.Node.ID, citingRefKey+"#")
					}
				}
				if edge.Excerpt == nil {
					t.Fatalf("%s: alice edge has nil excerpt, want %q", stage, wantExcerptText)
				}
				if edge.Excerpt.Text != wantExcerptText {
					t.Fatalf("%s: alice excerpt text = %q, want %q", stage, edge.Excerpt.Text, wantExcerptText)
				}
				if wantBlockID != "" && edge.Excerpt.BlockID != wantBlockID {
					t.Fatalf("%s: alice excerpt block_id = %q, want %q", stage, edge.Excerpt.BlockID, wantBlockID)
				}
				if wantNodeKind == "artifact" && wantBlockID == "" && edge.Excerpt.BlockID != "" {
					t.Fatalf("%s: alice artifact fallback excerpt has block_id = %q, want empty", stage, edge.Excerpt.BlockID)
				}
			}

			bob := readBothReferencesRoutes(t, handler, "bob", query)
			if bob.Status != http.StatusOK {
				t.Fatalf("%s: bob status=%d, want 200", stage, bob.Status)
			}
			if len(bob.Edges) != 0 {
				t.Fatalf("%s: bob (hidden citing document) edges = %#v, want none", stage, bob.Edges)
			}
		}
		if citingRefKey != "" {
			withHiddenDocument(t, database, citingRefKey, verify)
		} else {
			verify()
		}
	}

	unmentioned := newTarget("unmentioned")
	assertMention("unmentioned target", "dispatch://"+unmentioned.Key, "", "", "", "", "")

	tSmall := newTarget("small")
	smallRef := "dispatch://" + tSmall.Key
	smallText1 := "The plan lives in " + smallRef + " today."
	smallText3 := "The plan now lives in " + smallRef + " tomorrow."
	notes := uploadDocument(t, handler, owner, "notes.md",
		"# Notes\n\n"+smallText1+"\n\nAn uncited paragraph.\n").Artifact
	wantBlock1 := blockIDsByText(t, handler, notes.ID)[smallText1]
	if wantBlock1 == "" {
		t.Fatalf("notes v1 missing block for %q", smallText1)
	}
	assertMention("recorded mention (v1 block edge)", smallRef, notes.RefKey, "block", notes.ID, wantBlock1, smallText1)
	if row := readArtifactRefRows(t, database, notes.ID)[refs.Target{Kind: "issue", ID: tSmall.Key}]; row.Version == nil || *row.Version != 1 || row.Text == nil || *row.Text != smallText1 {
		t.Fatalf("notes v1 stored row = %+v, want version 1 and text %q", row, smallText1)
	}

	uploadDocument(t, handler, owner, "notes.md",
		"# Notes\n\n"+smallText1+"\n\nAnother uncited paragraph.\n")
	assertMention("version changing no excerpt (v2)", smallRef, notes.RefKey, "block", notes.ID, wantBlock1, smallText1)
	if row := readArtifactRefRows(t, database, notes.ID)[refs.Target{Kind: "issue", ID: tSmall.Key}]; row.Version == nil || *row.Version != 1 {
		t.Fatalf("notes v2 stored row version = %v, want 1 (unchanged)", row.Version)
	}
	if fresh := readExcerptFreshness(t, database, notes.ID); fresh == nil || *fresh != 2 {
		t.Fatalf("notes v2 freshness = %v, want 2", fresh)
	}

	uploadDocument(t, handler, owner, "notes.md",
		"# Notes\n\n"+smallText3+"\n\nAnother uncited paragraph.\n")
	wantBlock3 := blockIDsByText(t, handler, notes.ID)[smallText3]
	if wantBlock3 == "" {
		t.Fatalf("notes v3 missing block for %q", smallText3)
	}
	assertMention("version changing excerpt (v3)", smallRef, notes.RefKey, "block", notes.ID, wantBlock3, smallText3)
	if row := readArtifactRefRows(t, database, notes.ID)[refs.Target{Kind: "issue", ID: tSmall.Key}]; row.Version == nil || *row.Version != 3 || row.Text == nil || *row.Text != smallText3 {
		t.Fatalf("notes v3 stored row = %+v, want version 3 and text %q", row, smallText3)
	}

	tLargeKeep := newTarget("large-keep")
	tLargeEdit := newTarget("large-edit")
	largeKeepRef := "dispatch://" + tLargeKeep.Key
	largeEditRef := "dispatch://" + tLargeEdit.Key
	largeKeepText := "Kept passage cites " + largeKeepRef + "."
	largeEditBefore := "Initial passage cites " + largeEditRef + "."
	largeEditAfter := "Edited passage cites " + largeEditRef + "."
	var largeTail strings.Builder
	for i := 1; i <= itemsOverTheBlockBound; i++ {
		fmt.Fprintf(&largeTail, "- item %d\n", i)
	}
	heavy := uploadDocument(t, handler, owner, "heavy.md",
		"# Heavy\n\n"+largeKeepText+"\n\n"+largeEditBefore+"\n\n"+largeTail.String()).Artifact
	if indexed := blockIndexVersion(t, database, heavy.ID); indexed != nil {
		t.Fatalf("large upload indexed blocks at %d, want nil (deferred past %d)", *indexed, itemsOverTheBlockBound)
	}
	assertMention("large upload before drains (keep)", largeKeepRef, heavy.RefKey, "artifact", heavy.ID, "", "heavy.md")
	assertMention("large upload before drains (edit)", largeEditRef, heavy.RefKey, "artifact", heavy.ID, "", "heavy.md")

	if docsRec, _, err := service.ReconcileReferenceExcerpts(ctx); err != nil || docsRec != 1 {
		t.Fatalf("reconcile large upload excerpts = %d, %v; want 1", docsRec, err)
	}
	heavyBlocks := blockIDsByText(t, handler, heavy.ID)
	keepBlock := heavyBlocks[largeKeepText]
	editBlock := heavyBlocks[largeEditBefore]
	if keepBlock == "" || editBlock == "" {
		t.Fatalf("heavy.md blocks missing keep=%q edit=%q", keepBlock, editBlock)
	}
	assertMention("recorded artifact mention after excerpt reconciliation (keep)", largeKeepRef, heavy.RefKey, "artifact", heavy.ID, keepBlock, largeKeepText)
	assertMention("recorded artifact mention after excerpt reconciliation (edit)", largeEditRef, heavy.RefKey, "artifact", heavy.ID, editBlock, largeEditBefore)

	if tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil || tick.Documents != 1 {
		t.Fatalf("reconcile large upload block index = %+v, %v; want 1 document", tick, err)
	}
	requireIndexedAt(t, database, heavy.ID, 1)
	assertMention("large upload after drains (keep)", largeKeepRef, heavy.RefKey, "block", heavy.ID, keepBlock, largeKeepText)
	assertMention("large upload after drains (edit)", largeEditRef, heavy.RefKey, "block", heavy.ID, editBlock, largeEditBefore)

	editedLarge := editDocument(t, handler, heavy.ID, map[string]any{
		"ops":     []map[string]any{{"op": "replace", "find": "Initial passage", "with": "Edited passage"}},
		"summary": "Edit one cited paragraph of a large document",
	})
	if editedLarge.Code != http.StatusOK {
		t.Fatalf("edit large document: status=%d body=%s", editedLarge.Code, editedLarge.Body.String())
	}
	assertMention("large document edit (unchanged target)", largeKeepRef, heavy.RefKey, "block", heavy.ID, keepBlock, largeKeepText)
	assertMention("large document edit (edited target)", largeEditRef, heavy.RefKey, "block", heavy.ID, editBlock, largeEditAfter)
	if drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, 50, nil); err != nil || len(drifted) != 0 {
		t.Fatalf("DriftedExcerptsAt after large document edit = %+v, %v; want none", drifted, err)
	}
	heavyRows := readArtifactRefRows(t, database, heavy.ID)
	keepRow := heavyRows[refs.Target{Kind: "issue", ID: tLargeKeep.Key}]
	editRow := heavyRows[refs.Target{Kind: "issue", ID: tLargeEdit.Key}]
	if keepRow.Version == nil || *keepRow.Version != 1 {
		t.Fatalf("large edit unchanged row stamp = %v, want 1", keepRow.Version)
	}
	if editRow.Version == nil || *editRow.Version != 2 || editRow.Text == nil || *editRow.Text != largeEditAfter {
		t.Fatalf("large edit changed row = %+v, want stamp 2 and text %q", editRow, largeEditAfter)
	}
	if fresh := readExcerptFreshness(t, database, heavy.ID); fresh == nil || *fresh != 2 {
		t.Fatalf("large edit freshness = %v, want 2", fresh)
	}

	tUnrendered := newTarget("unrendered")
	unrenderedRef := "dispatch://" + tUnrendered.Key
	unrenderedText := "Unrendered line cites " + unrenderedRef + "."
	sameDoc := uploadDocument(t, handler, owner, "same.md", "# Same\n\n"+unrenderedText+"\n").Artifact
	sameMarkdown := versionText(t, database, sameDoc.ID, 1)
	if _, err := database.Pool.Exec(ctx, `delete from block_refs where artifact_id = $1`, sameDoc.ID); err != nil {
		t.Fatalf("clear block_refs before unrendered upload: %v", err)
	}
	uploadDocument(t, handler, owner, "same.md", sameMarkdown)
	if indexed := blockIndexVersion(t, database, sameDoc.ID); indexed != nil {
		t.Fatalf("unrendered upload block index = %d, want nil", *indexed)
	}
	if row := readArtifactRefRows(t, database, sameDoc.ID)[refs.Target{Kind: "issue", ID: tUnrendered.Key}]; row.Version == nil || *row.Version != 1 {
		t.Fatalf("unrendered upload refs row stamp = %v, want 1: the upload writes no mention row and owes the document in one row", row.Version)
	}
	var owedVersion int
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(version), 0) from reference_excerpt_owed where artifact_id = $1::uuid`, sameDoc.ID).Scan(&owedVersion); err != nil || owedVersion != 2 {
		t.Fatalf("unrendered upload owed row = %d, %v; want version 2", owedVersion, err)
	}
	assertMention("unrendered upload before drains", unrenderedRef, sameDoc.RefKey, "artifact", sameDoc.ID, "", "same.md")
	if docsRec, _, err := service.ReconcileReferenceExcerpts(ctx); err != nil || docsRec != 1 {
		t.Fatalf("reconcile unrendered upload excerpts = %d, %v; want 1", docsRec, err)
	}
	sameBlock := blockIDsByText(t, handler, sameDoc.ID)[unrenderedText]
	assertMention("unrendered upload after excerpt reconciliation", unrenderedRef, sameDoc.RefKey, "artifact", sameDoc.ID, sameBlock, unrenderedText)
	if tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil || tick.Documents != 1 {
		t.Fatalf("reconcile unrendered upload block index = %+v, %v; want 1", tick, err)
	}
	requireIndexedAt(t, database, sameDoc.ID, 2)
	assertMention("unrendered upload after drains", unrenderedRef, sameDoc.RefKey, "block", sameDoc.ID, sameBlock, unrenderedText)

	cited := uploadDocument(t, handler, owner, "cited.md", "# Cited\n\nThe cited passage.\n\nKeep this passage.\n").Artifact
	citedBlockID := blockIDsByText(t, handler, cited.ID)["The cited passage."]
	if citedBlockID == "" {
		t.Fatalf("cited.md missing block for 'The cited passage.'")
	}
	targetBlockRef := refs.BlockRef("dispatch://"+holder.Key+"/artifact/"+cited.Slug, citedBlockID)
	citingText := "Referencing " + targetBlockRef + " directly."
	citingDoc := uploadDocument(t, handler, owner, "citing.md", "# Citing\n\n"+citingText+"\n").Artifact
	citingBlockID := blockIDsByText(t, handler, citingDoc.ID)[citingText]
	assertMention("target block before deletion", targetBlockRef, citingDoc.RefKey, "block", citingDoc.ID, citingBlockID, citingText)

	uploadDocument(t, handler, owner, "cited.md", "# Cited\n\nKeep this passage.\n")
	withHiddenDocument(t, database, citingDoc.RefKey, func() {
		for _, login := range []string{"alice", "bob"} {
			unpinned := readBothReferencesRoutes(t, handler, login, url.Values{"to": {targetBlockRef}, "kind": {"mentions"}})
			if unpinned.Status != http.StatusNotFound {
				t.Fatalf("deleted target block unpinned (%s): status=%d, want 404", login, unpinned.Status)
			}
			pinned := readBothReferencesRoutes(t, handler, login, url.Values{"to": {targetBlockRef + "@v1"}, "kind": {"mentions"}})
			if pinned.Status != http.StatusOK {
				t.Fatalf("deleted target block pinned @v1 (%s): status=%d, want 200", login, pinned.Status)
			}
			if pinned.Node.Pin == nil || pinned.Node.Pin.State != "removed" {
				t.Fatalf("deleted target block pinned @v1 (%s): pin=%#v, want state removed", login, pinned.Node.Pin)
			}
			if len(pinned.Edges) != 0 {
				t.Fatalf("deleted target block pinned @v1 (%s): edges=%#v, want none", login, pinned.Edges)
			}
		}
	})

	tBehind := newTarget("behind")
	behindRef := "dispatch://" + tBehind.Key
	behindOld := "The older plan is " + behindRef + "."
	behindNew := "The newer plan is " + behindRef + "."
	behindDoc := uploadDocument(t, handler, owner, "behind.md", "# Behind\n\n"+behindOld+"\n").Artifact
	prevRow := readArtifactRefRows(t, database, behindDoc.ID)[refs.Target{Kind: "issue", ID: tBehind.Key}]
	if prevRow.BlockID == nil || prevRow.Text == nil || *prevRow.Text != behindOld {
		t.Fatalf("behind.md v1 row = %+v, want text %q", prevRow, behindOld)
	}
	editedBehind := editDocument(t, handler, behindDoc.ID, map[string]any{
		"ops":     []map[string]any{{"op": "replace", "find": "older", "with": "newer"}},
		"summary": "Advance behind.md to version 2",
	})
	if editedBehind.Code != http.StatusOK {
		t.Fatalf("edit behind.md: status=%d body=%s", editedBehind.Code, editedBehind.Body.String())
	}
	newBehindBlock := blockIDsByText(t, handler, behindDoc.ID)[behindNew]
	if newBehindBlock == "" {
		t.Fatalf("behind.md v2 missing block for %q", behindNew)
	}
	if _, err := database.Pool.Exec(ctx, `delete from block_refs where artifact_id = $1`, behindDoc.ID); err != nil {
		t.Fatalf("delete block_refs of behind.md: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update refs set excerpt_block_id = $2, excerpt_text = $3, excerpt_version = 1
		where from_kind = 'artifact' and from_id = $1
	`, behindDoc.ID, *prevRow.BlockID, *prevRow.Text); err != nil {
		t.Fatalf("set behind.md mention back to v1: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update reference_excerpt_freshness set version = 1 where artifact_id = $1
	`, behindDoc.ID); err != nil {
		t.Fatalf("set behind.md freshness back to v1: %v", err)
	}

	assertMention("behind latest version before MarkStaleExcerpts", behindRef, behindDoc.RefKey, "artifact", behindDoc.ID, *prevRow.BlockID, behindOld)

	if marked, err := refs.MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 1 {
		t.Fatalf("MarkStaleExcerpts = %d, %v; want 1", marked, err)
	}
	assertMention("behind latest version after MarkStaleExcerpts", behindRef, behindDoc.RefKey, "artifact", behindDoc.ID, "", "behind.md")

	if docsRec, _, err := service.ReconcileReferenceExcerpts(ctx); err != nil || docsRec != 1 {
		t.Fatalf("ReconcileReferenceExcerpts for behind.md = %d, %v; want 1", docsRec, err)
	}
	assertMention("behind latest version after reconciliation", behindRef, behindDoc.RefKey, "artifact", behindDoc.ID, newBehindBlock, behindNew)
}

type apiRefsUpdate struct {
	FromKind       string
	FromID         string
	ToKind         string
	ToID           string
	ChangedColumns []string
}

func installAPIRefsUpdateTrigger(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select attname from pg_attribute
		where attrelid = 'refs'::regclass and attnum > 0 and not attisdropped
		order by attname
	`)
	if err != nil {
		t.Fatalf("read refs columns: %v", err)
	}
	var gotColumns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan refs column: %v", err)
		}
		gotColumns = append(gotColumns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs columns: %v", err)
	}
	wantColumns := []string{
		"created_at",
		"excerpt_block_id",
		"excerpt_text",
		"excerpt_version",
		"from_id",
		"from_kind",
		"kind",
		"source_seq",
		"to_id",
		"to_kind",
	}
	if !slices.Equal(gotColumns, wantColumns) {
		t.Fatalf("refs columns = %v, want %v; update installAPIRefsUpdateTrigger", gotColumns, wantColumns)
	}
	if _, err := database.Pool.Exec(ctx, `
		create table test_api_refs_updates (
			seq bigserial primary key,
			from_kind text not null,
			from_id text not null,
			to_kind text not null,
			to_id text not null,
			changed_columns text[] not null
		);
		create function test_api_record_refs_update() returns trigger language plpgsql as $$
		declare
			cols text[] := array[]::text[];
		begin
			if old.from_kind is distinct from new.from_kind then cols := array_append(cols, 'from_kind'); end if;
			if old.from_id is distinct from new.from_id then cols := array_append(cols, 'from_id'); end if;
			if old.to_kind is distinct from new.to_kind then cols := array_append(cols, 'to_kind'); end if;
			if old.to_id is distinct from new.to_id then cols := array_append(cols, 'to_id'); end if;
			if old.kind is distinct from new.kind then cols := array_append(cols, 'kind'); end if;
			if old.created_at is distinct from new.created_at then cols := array_append(cols, 'created_at'); end if;
			if old.source_seq is distinct from new.source_seq then cols := array_append(cols, 'source_seq'); end if;
			if old.excerpt_block_id is distinct from new.excerpt_block_id then cols := array_append(cols, 'excerpt_block_id'); end if;
			if old.excerpt_text is distinct from new.excerpt_text then cols := array_append(cols, 'excerpt_text'); end if;
			if old.excerpt_version is distinct from new.excerpt_version then cols := array_append(cols, 'excerpt_version'); end if;
			insert into test_api_refs_updates (from_kind, from_id, to_kind, to_id, changed_columns)
			values (new.from_kind, new.from_id, new.to_kind, new.to_id, cols);
			return null;
		end $$;
		create trigger test_api_record_refs_update
			after update on refs for each row
			execute function test_api_record_refs_update();
	`); err != nil {
		t.Fatalf("install refs update trigger: %v", err)
	}
}

func latestAPIRefsUpdateSeq(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from test_api_refs_updates`).Scan(&seq); err != nil {
		t.Fatalf("read latest refs update seq: %v", err)
	}
	return seq
}

func apiRefsUpdatesSince(t *testing.T, database *store.Store, afterSeq int64) []apiRefsUpdate {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_kind, from_id, to_kind, to_id, changed_columns
		from test_api_refs_updates where seq > $1 order by seq
	`, afterSeq)
	if err != nil {
		t.Fatalf("read refs updates after %d: %v", afterSeq, err)
	}
	defer rows.Close()
	var out []apiRefsUpdate
	for rows.Next() {
		var u apiRefsUpdate
		if err := rows.Scan(&u.FromKind, &u.FromID, &u.ToKind, &u.ToID, &u.ChangedColumns); err != nil {
			t.Fatalf("scan refs update: %v", err)
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs updates: %v", err)
	}
	return out
}

func latestArtifactEventID(t *testing.T, database *store.Store, issueKey, eventType, artifactID string, versionNumber int) int64 {
	t.Helper()
	var id int64
	var err error
	if eventType == "artifact.created" {
		err = database.Pool.QueryRow(context.Background(), `
			select id from events
			where issue_key = $1 and type = 'artifact.created' and payload->'artifact'->>'id' = $2
			order by id desc limit 1
		`, issueKey, artifactID).Scan(&id)
	} else {
		err = database.Pool.QueryRow(context.Background(), `
			select id from events
			where issue_key = $1 and type = 'artifact.version'
			  and payload->>'artifact_id' = $2 and payload->'version'->>'number' = $3
			order by id desc limit 1
		`, issueKey, artifactID, strconv.Itoa(versionNumber)).Scan(&id)
	}
	if err != nil {
		t.Fatalf("read %s event for %s v%d: %v", eventType, artifactID, versionNumber, err)
	}
	return id
}

// TestARebuiltMentionsSourceSeqIsTheOneColumnTheNextVersionWrites proves that a mention
// rebuild-refs or a re-index inserts has no source_seq and that the next write of the document
// stamps it once, as the last step of that mention's creation: the one write of another column
// that a version may make to a mention row whose excerpt it leaves as it was. It does so across
// all three paths that insert a mention of a bare issue key created after the document:
//  1. refs.RebuildAll inserts the mention with no source_seq and null excerpt_version; excerpt
//     reconciliation records its excerpt; the next rendered version upload that leaves its excerpt
//     unchanged updates that row once, changing source_seq alone (and no other row), and a ?since=
//     read before that version's event lists the block edge holding the bare key in place of the
//     document's artifact mention.
//  2. A document version over 2,000 blocks leaves its block index and forms queue owed; after the
//     target issue is created, the forms drain (ReconcileRefsForms) inserts the mention and
//     publishes it at its own event, so the next rendered version leaving its excerpt unchanged
//     changes no column of that row.
//  3. Same as (2), using a block-index pass (ReconcileBlockIndex) instead of the forms drain.
func TestARebuiltMentionsSourceSeqIsTheOneColumnTheNextVersionWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("ready creation and new citation insert the cut and stamp only provenance", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.Held()})
		installAPIRefsUpdateTrigger(t, database)
		createReferenceAPIProject(t, handler, "CORE")
		createReferenceAPIProject(t, handler, "OPS")
		holder := createExcerptTargetIssue(t, handler, "OPS", "Ready document owner")
		first := createExcerptTargetIssue(t, handler, "CORE", "First ready target")
		second := createExcerptTargetIssue(t, handler, "CORE", "Added ready target")
		owner := "/api/v1/issues/" + holder.Key
		firstLine := "First cites dispatch://" + first.Key + "."
		secondLine := "Independent paragraph cites dispatch://" + second.Key + "."
		seq := latestAPIRefsUpdateSeq(t, database)
		doc := uploadDocument(t, handler, owner, "ready.md", "# Ready\n\n"+firstLine+"\n\nUncited paragraph.\n").Artifact
		firstEvent := latestArtifactEventID(t, database, holder.Key, "artifact.created", doc.ID, 1)
		assertReadyArtifactMentionStamp(t, database, seq, doc.ID, first.Key, firstLine, 1, firstEvent)
		seq = latestAPIRefsUpdateSeq(t, database)
		uploadDocument(t, handler, owner, "ready.md", "# Ready\n\n"+firstLine+"\n\nUncited paragraph.\n\n"+secondLine+"\n")
		secondEvent := latestArtifactEventID(t, database, holder.Key, "artifact.version", doc.ID, 2)
		assertReadyArtifactMentionStamp(t, database, seq, doc.ID, second.Key, secondLine, 2, secondEvent)
		kept := readArtifactRefRows(t, database, doc.ID)[refs.Target{Kind: "issue", ID: first.Key}]
		if kept.Seq == nil || *kept.Seq != firstEvent || kept.Version == nil || *kept.Version != 1 {
			t.Fatalf("new citation changed the surviving mention: %+v, want creation event %d and excerpt version 1", kept, firstEvent)
		}
		var payload model.ReferenceChangesPayload
		var encoded []byte
		if err := database.Pool.QueryRow(ctx, `select payload from events where id = $1`, secondEvent).Scan(&encoded); err != nil {
			t.Fatalf("read new-citation event: %v", err)
		}
		if err := json.Unmarshal(encoded, &payload); err != nil {
			t.Fatalf("decode new-citation event: %v", err)
		}
		var named bool
		for _, changed := range payload.ReferencesChanged {
			if changed.Kind == "issue" && changed.ID == second.Key {
				named = true
			}
		}
		if !named {
			t.Fatalf("new-citation event does not name %s: %s", second.Key, encoded)
		}
	})

	t.Run("rebuild-refs inserts with no source_seq and next version stamps source_seq alone", func(t *testing.T) {
		handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.Held()})
		service := deps.Docs.(*docs.Service)
		installAPIRefsUpdateTrigger(t, database)

		createReferenceAPIProject(t, handler, "CORE")
		createReferenceAPIProject(t, handler, "OPS")
		holder := createExcerptTargetIssue(t, handler, "OPS", "Document owner")
		owner := "/api/v1/issues/" + holder.Key

		const targetKey = "CORE-1"
		targetRef := "dispatch://" + targetKey
		citedLine := "Track " + targetKey + " closely."
		doc := uploadDocument(t, handler, owner, "notes.md",
			"# Notes\n\n"+citedLine+"\n\nUncited paragraph one.\n").Artifact
		if rows := readArtifactRefRows(t, database, doc.ID); len(rows) != 0 {
			t.Fatalf("before %s exists, refs = %+v, want none", targetKey, rows)
		}

		created := createExcerptTargetIssue(t, handler, "CORE", "Future target")
		if created.Key != targetKey {
			t.Fatalf("created target key = %q, want %q", created.Key, targetKey)
		}
		if rows := readArtifactRefRows(t, database, doc.ID); len(rows) != 0 {
			t.Fatalf("after %s created and before RebuildAll, refs = %+v, want none", targetKey, rows)
		}

		if _, err := refs.RebuildAll(ctx, database.Pool, testOrigins); err != nil {
			t.Fatalf("refs.RebuildAll: %v", err)
		}
		afterRebuild := readArtifactRefRows(t, database, doc.ID)
		rebuiltRow, ok := afterRebuild[refs.Target{Kind: "issue", ID: targetKey}]
		if !ok {
			t.Fatalf("after RebuildAll, %s mention missing from %+v", targetKey, afterRebuild)
		}
		if rebuiltRow.Version != nil {
			t.Fatalf("after RebuildAll, excerpt_version = %d, want nil (owed)", *rebuiltRow.Version)
		}
		if rebuiltRow.Seq != nil {
			t.Fatalf("after RebuildAll, source_seq = %d, want nil", *rebuiltRow.Seq)
		}

		inbound := readBothReferencesRoutes(t, handler, "alice", url.Values{"to": {targetRef}, "kind": {"mentions"}})
		if len(inbound.Edges) != 1 || inbound.Edges[0].Node.Kind != "artifact" || inbound.Edges[0].Node.ID != doc.ID {
			t.Fatalf("after RebuildAll inbound edges = %#v, want 1 artifact edge from %s", inbound.Edges, doc.ID)
		}
		if inbound.Edges[0].Excerpt == nil || inbound.Edges[0].Excerpt.Text != "notes.md" {
			t.Fatalf("after RebuildAll inbound excerpt = %#v, want document name notes.md", inbound.Edges[0].Excerpt)
		}
		wholeSinceRead(t, "after RebuildAll ?since=0 ?to="+targetRef+", wanting no edge (no source_seq)", handler,
			func(bounded http.Handler) model.GraphReferences {
				return graphEdges(t, bounded, url.Values{"to": {targetRef}, "kind": {"mentions"}, "since": {"0"}})
			},
			func(read model.GraphReferences) bool { return len(read.Edges) == 0 })

		if docsRec, _, err := service.ReconcileReferenceExcerpts(ctx); err != nil || docsRec != 1 {
			t.Fatalf("ReconcileReferenceExcerpts after RebuildAll = %d, %v; want 1", docsRec, err)
		}
		afterReconcile := readArtifactRefRows(t, database, doc.ID)[refs.Target{Kind: "issue", ID: targetKey}]
		if afterReconcile.Version == nil || *afterReconcile.Version != 1 || afterReconcile.Text == nil || *afterReconcile.Text != citedLine {
			t.Fatalf("after reconciliation row = %+v, want version 1 and text %q", afterReconcile, citedLine)
		}
		if afterReconcile.Seq != nil {
			t.Fatalf("after reconciliation source_seq = %d, want still nil", *afterReconcile.Seq)
		}

		seq := latestAPIRefsUpdateSeq(t, database)
		uploadDocument(t, handler, owner, "notes.md",
			"# Notes\n\n"+citedLine+"\n\nUncited paragraph two.\n")
		v2EventID := latestArtifactEventID(t, database, holder.Key, "artifact.version", doc.ID, 2)
		updates := apiRefsUpdatesSince(t, database, seq)
		if len(updates) != 1 {
			t.Fatalf("version 2 updated %d refs rows, want 1: %+v", len(updates), updates)
		}
		u := updates[0]
		if u.FromKind != "artifact" || u.FromID != doc.ID || u.ToKind != "issue" || u.ToID != targetKey {
			t.Fatalf("version 2 updated (%s, %s, %s, %s), want (artifact, %s, issue, %s)",
				u.FromKind, u.FromID, u.ToKind, u.ToID, doc.ID, targetKey)
		}
		if !slices.Equal(u.ChangedColumns, []string{"source_seq"}) {
			t.Fatalf("version 2 changed columns = %v, want [source_seq] alone", u.ChangedColumns)
		}
		afterV2 := readArtifactRefRows(t, database, doc.ID)[refs.Target{Kind: "issue", ID: targetKey}]
		if afterV2.Seq == nil || *afterV2.Seq != v2EventID {
			t.Fatalf("after version 2 source_seq = %v, want %d", afterV2.Seq, v2EventID)
		}
		if afterV2.Version == nil || *afterV2.Version != 1 {
			t.Fatalf("after version 2 excerpt_version = %v, want 1 (unchanged)", afterV2.Version)
		}

		holdingBlock := blockIDsByText(t, handler, doc.ID)[citedLine]
		if holdingBlock == "" {
			t.Fatalf("notes.md v2 missing block holding %q", citedLine)
		}
		sinceRead := wholeSinceRead(t, "after v2 ?since=before-v2 ?to="+targetRef+", wanting block edge", handler,
			func(bounded http.Handler) model.GraphReferences {
				return graphEdges(t, bounded, url.Values{
					"to": {targetRef}, "kind": {"mentions"}, "since": {strconv.FormatInt(v2EventID-1, 10)},
				})
			},
			func(read model.GraphReferences) bool { return len(read.Edges) == 1 })
		edge := sinceRead.Edges[0]
		if edge.Node.Kind != "block" {
			t.Fatalf("since edge node.kind = %q, want block (edge=%#v)", edge.Node.Kind, edge)
		}
		if edge.Node.BlockID != holdingBlock {
			t.Fatalf("since edge block_id = %q, want %q", edge.Node.BlockID, holdingBlock)
		}
		if edge.SourceSeq == nil || *edge.SourceSeq != v2EventID {
			t.Fatalf("since edge source_seq = %v, want %d", edge.SourceSeq, v2EventID)
		}
	})

	for _, drain := range []struct {
		name      string
		formsPass bool
	}{
		{name: "forms drain stamps inserted mention so next version writes no column", formsPass: true},
		{name: "block-index pass stamps inserted mention so next version writes no column", formsPass: false},
	} {
		t.Run(drain.name, func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.Held()})
			service := deps.Docs.(*docs.Service)
			installAPIRefsUpdateTrigger(t, database)

			createReferenceAPIProject(t, handler, "CORE")
			createReferenceAPIProject(t, handler, "OPS")
			holder := createExcerptTargetIssue(t, handler, "OPS", "Large document owner")
			owner := "/api/v1/issues/" + holder.Key

			const targetKey = "CORE-1"
			citedLine := "Track " + targetKey + " closely."
			var tail strings.Builder
			for i := 1; i <= itemsOverTheBlockBound; i++ {
				fmt.Fprintf(&tail, "- item %d\n", i)
			}
			doc := uploadDocument(t, handler, owner, "heavy.md",
				"# Heavy\n\n"+citedLine+"\n\nUncited paragraph one.\n\n"+tail.String()).Artifact
			v1EventID := latestArtifactEventID(t, database, holder.Key, "artifact.created", doc.ID, 1)
			if indexed := blockIndexVersion(t, database, doc.ID); indexed != nil {
				t.Fatalf("large document indexed at %d, want nil (owed)", *indexed)
			}
			var formsOwed bool
			if err := database.Pool.QueryRow(ctx,
				`select exists (select 1 from refs_forms_owed where kind = 'artifact' and id = $1::uuid)`, doc.ID).Scan(&formsOwed); err != nil || !formsOwed {
				t.Fatalf("large document in refs_forms_owed = %v (%v), want true", formsOwed, err)
			}

			created := createExcerptTargetIssue(t, handler, "CORE", "Future target")
			if created.Key != targetKey {
				t.Fatalf("created target key = %q, want %q", created.Key, targetKey)
			}
			if rows := readArtifactRefRows(t, database, doc.ID); len(rows) != 0 {
				t.Fatalf("after %s created and before drain, refs = %+v, want none", targetKey, rows)
			}

			insertSeq := latestAPIRefsUpdateSeq(t, database)
			if drain.formsPass {
				tick, err := service.ReconcileRefsForms(ctx, refs.RefsFormsOwed, refs.Owed{}, zeroFormsMemo(service.ReconcileRefsForms))
				if err != nil {
					t.Fatalf("ReconcileRefsForms: %v", err)
				}
				if tick.Documents < 1 {
					t.Fatalf("ReconcileRefsForms indexed %d documents (%+v), want >= 1", tick.Documents, tick)
				}
			} else {
				tick, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
				if err != nil {
					t.Fatalf("ReconcileBlockIndex: %v", err)
				}
				if tick.Documents < 1 {
					t.Fatalf("ReconcileBlockIndex indexed %d documents (%+v), want >= 1", tick.Documents, tick)
				}
			}
			requireIndexedAt(t, database, doc.ID, 1)
			var publicationID int64
			var payload model.ReferencesPublishedEventPayload
			if err := database.Pool.QueryRow(ctx, `
				select id, payload from events
				where type = 'references.published' and payload->>'artifact_id' = $1
				order by id desc limit 1
			`, doc.ID).Scan(&publicationID, &payload); err != nil {
				t.Fatalf("read drain publication: %v", err)
			}
			if publicationID <= v1EventID || payload.ArtifactID != doc.ID || payload.Version != 1 ||
				payload.VersionEventID == nil || *payload.VersionEventID != v1EventID {
				t.Fatalf("drain publication %d payload %+v; want document v1 and event %d", publicationID, payload, v1EventID)
			}
			assertReadyArtifactMentionStamp(t, database, insertSeq, doc.ID, targetKey, citedLine, 1, publicationID)
			afterDrain := readArtifactRefRows(t, database, doc.ID)
			row, ok := afterDrain[refs.Target{Kind: "issue", ID: targetKey}]
			if !ok {
				t.Fatalf("after drain, %s mention missing from %+v", targetKey, afterDrain)
			}
			if row.Seq == nil || *row.Seq != publicationID {
				t.Fatalf("after drain source_seq = %v, want publication %d", row.Seq, publicationID)
			}
			if row.Version == nil || *row.Version != 1 || row.Text == nil || *row.Text != citedLine {
				t.Fatalf("after drain, excerpt = (%v, %v), want (1, %q)", row.Version, row.Text, citedLine)
			}

			seq := latestAPIRefsUpdateSeq(t, database)
			edited := editDocument(t, handler, doc.ID, map[string]any{
				"ops":     []map[string]any{{"op": "replace", "find": "Uncited paragraph one.", "with": "Uncited paragraph two."}},
				"summary": "Edit uncited paragraph",
			})
			if edited.Code != http.StatusOK {
				t.Fatalf("edit uncited paragraph: status=%d body=%s", edited.Code, edited.Body.String())
			}
			updates := apiRefsUpdatesSince(t, database, seq)
			if len(updates) != 0 {
				t.Fatalf("next rendered version updated %d refs rows, want 0: %+v", len(updates), updates)
			}
			if fresh := readExcerptFreshness(t, database, doc.ID); fresh == nil || *fresh != 2 {
				t.Fatalf("freshness after rendered edit = %v, want 2", fresh)
			}
		})
	}
}

func assertReadyArtifactMentionStamp(t *testing.T, database *store.Store, afterSeq int64, document, target, text string, version int, event int64) {
	t.Helper()
	updates := apiRefsUpdatesSince(t, database, afterSeq)
	if len(updates) != 1 {
		t.Fatalf("ready insertion updated %d refs rows, want one source_seq stamp and zero excerpt UPDATEs: %+v", len(updates), updates)
	}
	u := updates[0]
	if u.FromKind != "artifact" || u.FromID != document || u.ToKind != "issue" || u.ToID != target ||
		!slices.Equal(u.ChangedColumns, []string{"source_seq"}) {
		t.Fatalf("ready insertion update = %+v, want (artifact, %s, issue, %s) changing [source_seq] alone", u, document, target)
	}
	row, ok := readArtifactRefRows(t, database, document)[refs.Target{Kind: "issue", ID: target}]
	if !ok || row.Version == nil || *row.Version != version || row.BlockID == nil || *row.BlockID == "" ||
		row.Text == nil || *row.Text != text || row.Seq == nil || *row.Seq != event {
		t.Fatalf("ready artifact mention = %+v (present=%t), want version %d, text %q and source event %d", row, ok, version, text, event)
	}
	var kind string
	var created, versionAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select r.kind, r.created_at, v.created_at from refs r
		join artifact_versions v on v.artifact_id = r.from_id::uuid and v.number = $3
		where r.from_kind = 'artifact' and r.from_id = $1 and r.to_kind = 'issue' and r.to_id = $2
	`, document, target, version).Scan(&kind, &created, &versionAt); err != nil {
		t.Fatalf("read ready artifact mention identity: %v", err)
	}
	if kind != "mentions" || !created.Equal(versionAt) {
		t.Fatalf("ready artifact mention kind/time = %q/%s, want mentions/%s", kind, created, versionAt)
	}
}
