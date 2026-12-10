package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func createTestFolder(t *testing.T, handler http.Handler, issueKey, name string, parentID *string) folderV2 {
	t.Helper()
	body := map[string]any{"name": name}
	if parentID != nil {
		body["parent_id"] = *parentID
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issueKey+"/folders", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create folder %q on %s: status=%d body=%s", name, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[folderV2](t, response)
}

func placeTestArtifact(t *testing.T, handler http.Handler, artifactID string, folderID *string) artifactPlacementV2 {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+artifactID+"/folder", map[string]any{
		"folder_id": folderID,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("place artifact %s in %v: status=%d body=%s", artifactID, folderID, response.Code, response.Body.String())
	}
	return decodeBody[artifactPlacementV2](t, response)
}

func readTestArtifactFolder(t *testing.T, handler http.Handler, artifactID string) artifactPlacementV2 {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"/folder", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("get folder of artifact %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return decodeBody[artifactPlacementV2](t, response)
}

func TestAFolderMoveKeepsTheDocumentsIdentityAddressVersionsCommentsAndLinks(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "FMV", "Folder move preserves document identity", "See dispatch://FMV-1/artifact/notes-md.\n")
	v1 := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n\nVersion one.\n")
	v2 := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n\nVersion two.\n")
	if v1.Artifact.ID != v2.Artifact.ID || v2.Version.Number != 2 {
		t.Fatalf("expected two versions on one document: v1=%+v v2=%+v", v1, v2)
	}
	doc := v2.Artifact
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Reviewing dispatch://" + issue.Key + "/artifact/" + doc.Slug + ".",
	}, "alice")

	alpha := createTestFolder(t, handler, issue.Key, "Alpha", nil)
	beta := createTestFolder(t, handler, issue.Key, "Beta", nil)

	// Move document into Alpha, then Beta, then back to top level, and also verify /api/v1 serves the same row.
	placedAlpha := placeTestArtifact(t, handler, doc.ID, &alpha.ID)
	if placedAlpha.FolderID == nil || *placedAlpha.FolderID != alpha.ID || placedAlpha.RefKey != doc.RefKey {
		t.Fatalf("placement in Alpha = %+v, want folder %s and ref_key %s", placedAlpha, alpha.ID, doc.RefKey)
	}
	v1Read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+doc.ID+"/folder", nil, "alice")
	if v1Read.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/artifacts/{id}/folder: status=%d body=%s", v1Read.Code, v1Read.Body.String())
	}
	if v1Placed := decodeBody[artifactPlacementV2](t, v1Read); v1Placed.FolderID == nil || *v1Placed.FolderID != alpha.ID {
		t.Fatalf("/api/v1 placement = %+v, want folder %s", v1Placed, alpha.ID)
	}

	placedBeta := placeTestArtifact(t, handler, doc.ID, &beta.ID)
	if placedBeta.FolderID == nil || *placedBeta.FolderID != beta.ID {
		t.Fatalf("placement in Beta = %+v, want folder %s", placedBeta, beta.ID)
	}

	// Verify document identity, ref_key, versions, comments, and references are unchanged.
	docResp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+doc.ID, nil, "alice")
	if docResp.Code != http.StatusOK {
		t.Fatalf("read moved document: status=%d body=%s", docResp.Code, docResp.Body.String())
	}
	afterDoc := decodeBody[artifactV2](t, docResp)
	if afterDoc.ID != doc.ID || afterDoc.RefKey != doc.RefKey || afterDoc.Slug != doc.Slug || afterDoc.VersionCount != 2 {
		t.Fatalf("document identity or versions changed after move: got %+v, want id=%s ref_key=%s slug=%s versions=2",
			afterDoc, doc.ID, doc.RefKey, doc.Slug)
	}
	versionsResp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+doc.ID+"/versions", nil, "alice")
	if versionsResp.Code != http.StatusOK {
		t.Fatalf("read versions after move: status=%d body=%s", versionsResp.Code, versionsResp.Body.String())
	}
	versions := decodeBody[page[model.Version]](t, versionsResp)
	if versions.Total != 2 || len(versions.Items) != 2 {
		t.Fatalf("versions after move = %+v, want 2 versions", versions)
	}
	refsResp := dispatchReferences(t, handler, "dispatch://"+issue.Key+"/artifact/"+doc.Slug, "alice")
	if refsResp.Code != http.StatusOK || !strings.Contains(refsResp.Body.String(), comment.ID) {
		t.Fatalf("references after move = %d %s, want 200 naming comment %s", refsResp.Code, refsResp.Body.String(), comment.ID)
	}

	// Verify graph_edges never surfaces folder_of, in_folder, or folder nodes.
	var leaked int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_edges
		where from_kind = $1 or to_kind = $1 or kind in ($2, $3)
	`, graphstore.KindFolder, graphstore.TupleFolderOf, graphstore.TupleInFolder).Scan(&leaked); err != nil {
		t.Fatalf("check graph_edges exclusion: %v", err)
	}
	if leaked != 0 {
		t.Fatalf("graph_edges returned %d folder/placement edge(s), want 0", leaked)
	}
}

func TestDeletingAFolderReparentsOnlyItsDirectChildren(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "FDL", "Deleting a folder reparents direct children only", "Spec.\n")

	grandparent := createTestFolder(t, handler, issue.Key, "Grandparent", nil)
	parent := createTestFolder(t, handler, issue.Key, "Parent", &grandparent.ID)
	child := createTestFolder(t, handler, issue.Key, "Child", &parent.ID)
	grandchild := createTestFolder(t, handler, issue.Key, "Grandchild", &child.ID)

	directDoc := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "direct.md", "# Direct\n").Artifact
	deepDoc := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "deep.md", "# Deep\n").Artifact
	deepestDoc := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "deepest.md", "# Deepest\n").Artifact

	placeTestArtifact(t, handler, directDoc.ID, &parent.ID)
	placeTestArtifact(t, handler, deepDoc.ID, &child.ID)
	placeTestArtifact(t, handler, deepestDoc.ID, &grandchild.ID)

	deletedResp := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/folders/"+parent.ID, nil, "alice")
	if deletedResp.Code != http.StatusOK {
		t.Fatalf("delete folder %s: status=%d body=%s", parent.ID, deletedResp.Code, deletedResp.Body.String())
	}
	removed := decodeBody[folderRemovedV2](t, deletedResp)
	if removed.Folder.ID != parent.ID || removed.ParentID == nil || *removed.ParentID != grandparent.ID {
		t.Fatalf("removed = %+v, want folder %s parent %s", removed, parent.ID, grandparent.ID)
	}
	if !slices.Equal(removed.MovedFolders, []string{child.ID}) {
		t.Fatalf("moved_folders = %v, want [%s]", removed.MovedFolders, child.ID)
	}
	if !slices.Equal(removed.MovedArtifacts, []string{directDoc.ID}) {
		t.Fatalf("moved_artifacts = %v, want [%s]", removed.MovedArtifacts, directDoc.ID)
	}

	// Verify live folder list: parent is gone, child moved to grandparent, grandchild still under child.
	listResp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/folders", nil, "alice")
	if listResp.Code != http.StatusOK {
		t.Fatalf("list folders after delete: status=%d body=%s", listResp.Code, listResp.Body.String())
	}
	listed := decodeBody[page[folderV2]](t, listResp)
	byID := map[string]folderV2{}
	for _, f := range listed.Items {
		byID[f.ID] = f
	}
	if _, stillLive := byID[parent.ID]; stillLive {
		t.Fatalf("deleted folder %s is still listed live", parent.ID)
	}
	if got := byID[child.ID]; got.ParentID == nil || *got.ParentID != grandparent.ID {
		t.Fatalf("child folder parent = %v, want grandparent %s", got.ParentID, grandparent.ID)
	}
	if got := byID[grandchild.ID]; got.ParentID == nil || *got.ParentID != child.ID {
		t.Fatalf("grandchild folder parent = %v, want unchanged child %s", got.ParentID, child.ID)
	}

	// Verify directDoc moved to grandparent, while deepDoc and deepestDoc stayed in child and grandchild.
	if got := readTestArtifactFolder(t, handler, directDoc.ID); got.FolderID == nil || *got.FolderID != grandparent.ID {
		t.Fatalf("directDoc folder = %+v, want grandparent %s", got, grandparent.ID)
	}
	if got := readTestArtifactFolder(t, handler, deepDoc.ID); got.FolderID == nil || *got.FolderID != child.ID {
		t.Fatalf("deepDoc folder = %+v, want unchanged child %s", got, child.ID)
	}
	if got := readTestArtifactFolder(t, handler, deepestDoc.ID); got.FolderID == nil || *got.FolderID != grandchild.ID {
		t.Fatalf("deepestDoc folder = %+v, want unchanged grandchild %s", got, grandchild.ID)
	}

	// Deleting the top-level grandparent moves its direct children to top level (parent_id null).
	delTop := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/folders/"+grandparent.ID, nil, "alice")
	if delTop.Code != http.StatusOK {
		t.Fatalf("delete grandparent: status=%d body=%s", delTop.Code, delTop.Body.String())
	}
	if got := readTestArtifactFolder(t, handler, directDoc.ID); got.FolderID != nil {
		t.Fatalf("directDoc after grandparent delete = %+v, want top-level null", got)
	}
}

func TestAMoveOfADocumentPastTheAddressBoundIsRefusedAndPlacesNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "FBD", "Folder address bound test", "Spec.\n")
	folder := createTestFolder(t, handler, issue.Key, "Bounded", nil)

	// ref_key is "<issueKey>/<slug>". Build documents whose ref_key lengths are exactly 1024, 1025, and 2692 bytes.
	prefixLen := len(issue.Key) + 1
	makeDocOfRefLen := func(targetLen int) model.Artifact {
		t.Helper()
		slugLen := targetLen - prefixLen
		name := strings.Repeat("a", slugLen)
		uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, name, "# Content\n")
		if len(uploaded.Artifact.RefKey) != targetLen {
			t.Fatalf("uploaded ref_key len = %d, want %d (ref_key=%q)", len(uploaded.Artifact.RefKey), targetLen, uploaded.Artifact.RefKey)
		}
		return uploaded.Artifact
	}

	atBound := makeDocOfRefLen(graphstore.MaxAddressBytes)
	oneOver := makeDocOfRefLen(graphstore.MaxAddressBytes + 1)
	maxKey := makeDocOfRefLen(maxNewArtifactKeyBytes)

	// 1,024 bytes fits the store address bound and succeeds.
	placed := placeTestArtifact(t, handler, atBound.ID, &folder.ID)
	if placed.FolderID == nil || *placed.FolderID != folder.ID {
		t.Fatalf("1024-byte document placement = %+v, want folder %s", placed, folder.ID)
	}

	// 1,025 and 2,692 bytes are refused 400 INVALID_FOLDER naming id, slug, address length, and 1024,
	// writing no tuple and appending no event.
	for _, doc := range []model.Artifact{oneOver, maxKey} {
		var beforeTuples, beforeEvents int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from graph_tuples where from_kind = 'artifact' and from_id = $1`, doc.RefKey).Scan(&beforeTuples); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from events where issue_key = $1 and type = 'artifact.placed' and payload->'artifact'->>'id' = $2`,
			issue.Key, doc.ID).Scan(&beforeEvents); err != nil {
			t.Fatal(err)
		}

		refused := dispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+doc.ID+"/folder", map[string]any{
			"folder_id": folder.ID,
		}, "alice")
		if refused.Code != http.StatusBadRequest || responseCode(t, refused) != "INVALID_FOLDER" {
			t.Fatalf("move %d-byte doc: status=%d body=%s, want 400 INVALID_FOLDER", len(doc.RefKey), refused.Code, refused.Body.String())
		}
		bodyText := refused.Body.String()
		for _, want := range []string{doc.ID, doc.Slug, strconv.Itoa(len(doc.RefKey)), strconv.Itoa(graphstore.MaxAddressBytes)} {
			if !strings.Contains(bodyText, want) {
				t.Errorf("refusal for %d-byte doc = %s, want it to name %q", len(doc.RefKey), bodyText, want)
			}
		}

		var afterTuples, afterEvents int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from graph_tuples where from_kind = 'artifact' and from_id = $1`, doc.RefKey).Scan(&afterTuples); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from events where issue_key = $1 and type = 'artifact.placed' and payload->'artifact'->>'id' = $2`,
			issue.Key, doc.ID).Scan(&afterEvents); err != nil {
			t.Fatal(err)
		}
		if afterTuples != beforeTuples || afterEvents != beforeEvents {
			t.Fatalf("refused %d-byte move wrote tuples (%d->%d) or events (%d->%d)",
				len(doc.RefKey), beforeTuples, afterTuples, beforeEvents, afterEvents)
		}
		if readBack := readTestArtifactFolder(t, handler, doc.ID); readBack.FolderID != nil {
			t.Fatalf("read back %d-byte doc placement = %+v, want nil", len(doc.RefKey), readBack)
		}
	}
}

func TestAFolderWriteAndItsEventCommitTogetherOrNotAtAll(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "FAT", "Folder write and event atomicity", "Spec.\n")

	// Success case: folder node, tuples and folder.created share one cause event id.
	created := createTestFolder(t, handler, issue.Key, "Atomic", nil)
	var eventID int64
	if err := database.Pool.QueryRow(ctx, `
		select id from events
		where issue_key = $1 and type = 'folder.created' and payload->'folder'->>'id' = $2
	`, issue.Key, created.ID).Scan(&eventID); err != nil {
		t.Fatalf("read folder.created event: %v", err)
	}
	var nodeEvent int64
	if err := database.Pool.QueryRow(ctx, `
		select source_event from graph_nodes where kind = $1 and id = $2
	`, graphstore.KindFolder, created.ID).Scan(&nodeEvent); err != nil {
		t.Fatalf("read folder node source_event: %v", err)
	}
	if nodeEvent != eventID {
		t.Fatalf("folder node source_event = %d, want folder.created event %d", nodeEvent, eventID)
	}

	// Failure case: abort the transaction when events insert fails (via temporary trigger) and verify
	// neither the folder node, nor any tuple, nor any event persists.
	if _, err := database.Pool.Exec(ctx, `
		create or replace function fail_folder_created_event() returns trigger language plpgsql as $$
		begin
			if new.type = 'folder.created' and new.payload->'folder'->>'name' = 'RollbackMe' then
				raise exception 'forced folder event failure';
			end if;
			return new;
		end $$;
		create trigger trg_fail_folder_created before insert on events
		for each row execute function fail_folder_created_event();
	`); err != nil {
		t.Fatalf("install rollback trigger: %v", err)
	}
	defer func() {
		_, _ = database.Pool.Exec(ctx, `drop trigger if exists trg_fail_folder_created on events; drop function if exists fail_folder_created_event();`)
	}()

	failed := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/folders", map[string]any{
		"name": "RollbackMe",
	}, "alice")
	if failed.Code < 500 {
		t.Fatalf("expected 5xx on forced event failure, got %d %s", failed.Code, failed.Body.String())
	}
	var leftoverNodes, leftoverTuples, leftoverEvents int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from graph_nodes where kind = 'folder' and attributes->>'name' = 'RollbackMe'`).Scan(&leftoverNodes); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from graph_tuples where from_kind = 'folder' and kind = 'name' and to_id = 'RollbackMe'`).Scan(&leftoverTuples); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from events where issue_key = $1 and type = 'folder.created' and payload->'folder'->>'name' = 'RollbackMe'`,
		issue.Key).Scan(&leftoverEvents); err != nil {
		t.Fatal(err)
	}
	if leftoverNodes != 0 || leftoverTuples != 0 || leftoverEvents != 0 {
		t.Fatalf("failed transaction left state behind: nodes=%d tuples=%d events=%d", leftoverNodes, leftoverTuples, leftoverEvents)
	}
}

func TestAFolderCannotMoveIntoItselfOrItsDescendant(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "FCY", "Folder cycle refusal", "Spec.\n")

	root := createTestFolder(t, handler, issue.Key, "Root", nil)
	mid := createTestFolder(t, handler, issue.Key, "Mid", &root.ID)
	leaf := createTestFolder(t, handler, issue.Key, "Leaf", &mid.ID)

	beforeEvents := len(issueEvents(t, handler, issue.Key))

	for _, tc := range []struct {
		name     string
		folderID string
		parentID string
	}{
		{"into itself", root.ID, root.ID},
		{"into direct child", root.ID, mid.ID},
		{"into deep descendant", root.ID, leaf.ID},
	} {
		resp := dispatchRequest(t, handler, http.MethodPut, "/api/v2/folders/"+tc.folderID+"/parent", map[string]any{
			"parent_id": tc.parentID,
		}, "alice")
		if resp.Code != http.StatusBadRequest || responseCode(t, resp) != "INVALID_FOLDER" {
			t.Errorf("move %s: status=%d body=%s, want 400 INVALID_FOLDER", tc.name, resp.Code, resp.Body.String())
		}
	}
	if afterEvents := len(issueEvents(t, handler, issue.Key)); afterEvents != beforeEvents {
		t.Fatalf("refused cycle moves appended %d event(s), want 0", afterEvents-beforeEvents)
	}
}

func TestFolderRoutesRefuseAMissingIssue(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "FMI", "Missing folder owner", "Spec.\n")
	missing := strings.Split(issue.Key, "-")[0] + "-999999"

	for _, version := range []string{"v1", "v2"} {
		for _, route := range []struct {
			method string
			suffix string
			body   any
		}{
			{http.MethodGet, "/folders", nil},
			{http.MethodGet, "/folder-entries", nil},
			{http.MethodPost, "/folders", map[string]any{"name": "Missing owner"}},
		} {
			t.Run(version+"/"+route.method+route.suffix, func(t *testing.T) {
				response := dispatchRequest(t, handler, route.method, "/api/"+version+"/issues/"+missing+route.suffix, route.body, "alice")
				if response.Code != http.StatusNotFound || responseCode(t, response) != "ISSUE_NOT_FOUND" {
					t.Fatalf("missing folder owner: status=%d body=%s, want 404 ISSUE_NOT_FOUND", response.Code, response.Body.String())
				}
			})
		}
	}
}

func TestFolderRoutesRefuseAnotherIssuesFolderAndANonIssueDocument(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issueA := createInteractionIssue(t, handler, "FXA", "Issue A", "Spec A.\n")
	issueB := createInteractionIssue(t, handler, "FXB", "Issue B", "Spec B.\n")

	folderA := createTestFolder(t, handler, issueA.Key, "Folder A", nil)
	folderB := createTestFolder(t, handler, issueB.Key, "Folder B", nil)
	docA := uploadDocument(t, handler, "/api/v1/issues/"+issueA.Key, "doc-a.md", "# A\n").Artifact
	projectDoc := uploadDocument(t, handler, "/api/v1/projects/FXA", "handbook.md", "# Handbook\n").Artifact

	// Create folder under issue A naming issue B's folder as parent -> 400 INVALID_FOLDER.
	crossCreate := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issueA.Key+"/folders", map[string]any{
		"name": "Cross", "parent_id": folderB.ID,
	}, "alice")
	if crossCreate.Code != http.StatusBadRequest || responseCode(t, crossCreate) != "INVALID_FOLDER" {
		t.Fatalf("cross-issue parent create: status=%d body=%s, want 400 INVALID_FOLDER", crossCreate.Code, crossCreate.Body.String())
	}

	// Move folder A under folder B -> 400 INVALID_FOLDER.
	crossMove := dispatchRequest(t, handler, http.MethodPut, "/api/v2/folders/"+folderA.ID+"/parent", map[string]any{
		"parent_id": folderB.ID,
	}, "alice")
	if crossMove.Code != http.StatusBadRequest || responseCode(t, crossMove) != "INVALID_FOLDER" {
		t.Fatalf("cross-issue folder move: status=%d body=%s, want 400 INVALID_FOLDER", crossMove.Code, crossMove.Body.String())
	}

	// Place issue A's document in issue B's folder -> 400 INVALID_FOLDER.
	crossPlace := dispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+docA.ID+"/folder", map[string]any{
		"folder_id": folderB.ID,
	}, "alice")
	if crossPlace.Code != http.StatusBadRequest || responseCode(t, crossPlace) != "INVALID_FOLDER" {
		t.Fatalf("cross-issue artifact place: status=%d body=%s, want 400 INVALID_FOLDER", crossPlace.Code, crossPlace.Body.String())
	}

	// List entries of issue A naming issue B's folder -> 404 FOLDER_NOT_FOUND.
	crossList := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueA.Key+"/folder-entries?folder="+url.QueryEscape(folderB.ID), nil, "alice")
	if crossList.Code != http.StatusNotFound || responseCode(t, crossList) != "FOLDER_NOT_FOUND" {
		t.Fatalf("cross-issue folder entries: status=%d body=%s, want 404 FOLDER_NOT_FOUND", crossList.Code, crossList.Body.String())
	}

	// Place a project document (no issue) in folder A -> 400 INVALID_FOLDER.
	nonIssue := dispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+projectDoc.ID+"/folder", map[string]any{
		"folder_id": folderA.ID,
	}, "alice")
	if nonIssue.Code != http.StatusBadRequest || responseCode(t, nonIssue) != "INVALID_FOLDER" {
		t.Fatalf("non-issue artifact place: status=%d body=%s, want 400 INVALID_FOLDER", nonIssue.Code, nonIssue.Body.String())
	}

	// Retired document cannot be filed -> 400 INVALID_FOLDER.
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_retirements (artifact_id, retired_at, last_retired_at)
		values ($1::uuid, now(), now())
	`, docA.ID); err != nil {
		t.Fatalf("retire docA: %v", err)
	}
	retiredPlace := dispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+docA.ID+"/folder", map[string]any{
		"folder_id": folderA.ID,
	}, "alice")
	if retiredPlace.Code != http.StatusBadRequest || responseCode(t, retiredPlace) != "INVALID_FOLDER" {
		t.Fatalf("retired document place: status=%d body=%s, want 400 INVALID_FOLDER", retiredPlace.Code, retiredPlace.Body.String())
	}
}

func TestTheFolderEntriesReadPagesOneCollectionCountingFoldersAndDocuments(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "FPG", "Mixed folder entries pagination", "Spec.\n")

	f1 := createTestFolder(t, handler, issue.Key, "Folder 1", nil)
	f2 := createTestFolder(t, handler, issue.Key, "Folder 2", nil)
	f3 := createTestFolder(t, handler, issue.Key, "Folder 3", nil)
	d1 := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "d1.md", "# D1\n").Artifact
	d2 := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "d2.md", "# D2\n").Artifact
	// File d2 inside f1 so top-level has 3 folders (f1, f2, f3) + 2 standing docs (spec, d1) = 5 total.
	placeTestArtifact(t, handler, d2.ID, &f1.ID)

	readPage := func(limit, offset int) page[folderEntryV2] {
		t.Helper()
		resp := dispatchRequest(t, handler, http.MethodGet,
			fmt.Sprintf("/api/v2/issues/%s/folder-entries?limit=%d&offset=%d", issue.Key, limit, offset), nil, "alice")
		if resp.Code != http.StatusOK {
			t.Fatalf("folder-entries limit=%d offset=%d: status=%d body=%s", limit, offset, resp.Code, resp.Body.String())
		}
		return decodeBody[page[folderEntryV2]](t, resp)
	}

	p1 := readPage(2, 0)
	if p1.Total != 5 || len(p1.Items) != 2 || p1.Items[0].Kind != "folder" || p1.Items[0].Folder.ID != f1.ID ||
		p1.Items[1].Kind != "folder" || p1.Items[1].Folder.ID != f2.ID {
		t.Fatalf("page 1 = %+v, want total=5 and [f1, f2]", p1)
	}

	// Page 2 straddles the boundary between folders and documents: [f3, spec].
	p2 := readPage(2, 2)
	if p2.Total != 5 || len(p2.Items) != 2 || p2.Items[0].Kind != "folder" || p2.Items[0].Folder.ID != f3.ID ||
		p2.Items[1].Kind != "artifact" || p2.Items[1].Artifact.ID != issue.PrimaryArtifactID {
		t.Fatalf("page 2 (straddling boundary) = %+v, want total=5 and [f3, spec]", p2)
	}

	p3 := readPage(2, 4)
	if p3.Total != 5 || len(p3.Items) != 1 || p3.Items[0].Kind != "artifact" || p3.Items[0].Artifact.ID != d1.ID {
		t.Fatalf("page 3 = %+v, want total=5 and [d1]", p3)
	}

	// Inside f1: 0 folders + 1 artifact (d2).
	inside := dispatchRequest(t, handler, http.MethodGet,
		"/api/v2/issues/"+issue.Key+"/folder-entries?folder="+url.QueryEscape(f1.ID), nil, "alice")
	if inside.Code != http.StatusOK {
		t.Fatalf("inside f1: status=%d body=%s", inside.Code, inside.Body.String())
	}
	inPage := decodeBody[page[folderEntryV2]](t, inside)
	if inPage.Total != 1 || len(inPage.Items) != 1 || inPage.Items[0].Kind != "artifact" || inPage.Items[0].Artifact.ID != d2.ID {
		t.Fatalf("inside f1 = %+v, want [d2]", inPage)
	}
}

func TestFolderEventsReachTheIssuesLiveFeedAfterCommit(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)

	issue := createInteractionIssue(t, handler, "FLV", "Folder live feed events", "Spec.\n")
	doc := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "live.md", "# Live\n").Artifact

	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live", withBearer("agent-token")).servedBy(database).read()
	subscribeEvents(t, client, "events", nil)

	parent := createTestFolder(t, handler, issue.Key, "Live Parent", nil)
	_, evCreated := eventOfType(t, client, "events", "folder.created")
	if evCreated.IssueKey == nil || *evCreated.IssueKey != issue.Key {
		t.Fatalf("folder.created issue_key = %v, want %s", evCreated.IssueKey, issue.Key)
	}

	child := createTestFolder(t, handler, issue.Key, "Live Child", nil)
	eventOfType(t, client, "events", "folder.created")

	if resp := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/folders/"+child.ID, map[string]any{"name": "Live Child Renamed"}, "alice"); resp.Code != http.StatusOK {
		t.Fatalf("rename folder: status=%d body=%s", resp.Code, resp.Body.String())
	}
	eventOfType(t, client, "events", "folder.renamed")

	if resp := dispatchRequest(t, handler, http.MethodPut, "/api/v2/folders/"+child.ID+"/parent", map[string]any{"parent_id": parent.ID}, "alice"); resp.Code != http.StatusOK {
		t.Fatalf("move folder: status=%d body=%s", resp.Code, resp.Body.String())
	}
	eventOfType(t, client, "events", "folder.moved")

	placeTestArtifact(t, handler, doc.ID, &child.ID)
	eventOfType(t, client, "events", "artifact.placed")

	if resp := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/folders/"+child.ID, nil, "alice"); resp.Code != http.StatusOK {
		t.Fatalf("delete folder: status=%d body=%s", resp.Code, resp.Body.String())
	}
	eventOfType(t, client, "events", "folder.removed")
}

func TestAPlacementIsReadByItsDocumentsCreateEvent(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "FPL", "Placement read by create event", "Spec.\n")
	folder := createTestFolder(t, handler, issue.Key, "Incarnation", nil)

	// 1. Replacement row with its own artifact.created and NO own state statement yet:
	// U1 is created and filed in folder; then removed as an earlier build (leaving U1's in_folder
	// tuple asserted and U1's live node standing); U2 is inserted directly with its own
	// artifact.created and NO state tuple of its own yet.
	u1 := emptyDocument(t, handler, issue.Key, "reused.md")
	placeTestArtifact(t, handler, u1.ID, &folder.ID)
	removeAsAnEarlierBuild(t, database, u1.ID)

	var u2ID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'FPL', $2, 'reused.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue.Key, u1.Slug).Scan(&u2ID); err != nil {
		t.Fatalf("insert replacement U2: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, (select last_seq + 1 from issues where key = $1), 'artifact.created',
		        '{"kind":"user","id":"alice"}',
		        jsonb_build_object('artifact', jsonb_build_object('id', $2::text)), false)
	`, issue.Key, u2ID); err != nil {
		t.Fatalf("insert U2 artifact.created event: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set last_seq = last_seq + 1 where key = $1`, issue.Key); err != nil {
		t.Fatalf("advance issue sequence after U2 artifact.created: %v", err)
	}

	gotU2 := readTestArtifactFolder(t, handler, u2ID)
	if gotU2.FolderID != nil {
		t.Fatalf("replacement U2 read folder %v, want nil (excluded by U2's own artifact.created)", *gotU2.FolderID)
	}

	// Control: with the cause-event boundary taken out, U2 reads U1's folder.
	var withoutBoundary *string
	if err := database.Pool.QueryRow(ctx, `
		select (
			select newest.to_id from (
				`+graphstore.CurrentTupleRead(
		`t.to_kind, t.to_id`,
		`t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = 'artifact' and t.from_id = a.ref_key and t.kind = 'in_folder' and t.to_kind <> 'value'`,
	)+`
			) newest where newest.asserted order by newest.seq desc limit 1
		) from artifacts a where a.id = $1::uuid
	`, u2ID).Scan(&withoutBoundary); err != nil {
		t.Fatalf("read control without boundary: %v", err)
	}
	if withoutBoundary == nil || *withoutBoundary != folder.ID {
		t.Fatalf("control without boundary = %v, want U1's folder %s", withoutBoundary, folder.ID)
	}

	// 2. The issue's spec (no artifact.created event) can be filed and read back.
	placeTestArtifact(t, handler, issue.PrimaryArtifactID, &folder.ID)
	if gotSpec := readTestArtifactFolder(t, handler, issue.PrimaryArtifactID); gotSpec.FolderID == nil || *gotSpec.FolderID != folder.ID {
		t.Fatalf("spec placement = %+v, want folder %s", gotSpec, folder.ID)
	}

	// 3. A legacy document row with no artifact.created event can be filed and read back.
	var legacyID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'FPL', 'legacy-md', 'legacy.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue.Key).Scan(&legacyID); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	placeTestArtifact(t, handler, legacyID, &folder.ID)
	if gotLegacy := readTestArtifactFolder(t, handler, legacyID); gotLegacy.FolderID == nil || *gotLegacy.FolderID != folder.ID {
		t.Fatalf("legacy placement = %+v, want folder %s", gotLegacy, folder.ID)
	}

	// 4. A later backfill restatement appended after placement under an older create event does not
	// disturb the document's placement.
	doc := emptyDocument(t, handler, issue.Key, "backfilled.md")
	placeTestArtifact(t, handler, doc.ID, &folder.ID)
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('artifact', $1, 'part_of', 'issue', $2, now(), '{"kind":"system","id":"backfill"}',
		        coalesce((select `+graphstore.OwnCreateEventSQL("a")+` from artifacts a where a.id = $3::uuid), 0), true)
	`, doc.RefKey, issue.Key, doc.ID); err != nil {
		t.Fatalf("append backfill restatement: %v", err)
	}
	if gotAfterBackfill := readTestArtifactFolder(t, handler, doc.ID); gotAfterBackfill.FolderID == nil || *gotAfterBackfill.FolderID != folder.ID {
		t.Fatalf("placement after backfill restatement = %+v, want folder %s", gotAfterBackfill, folder.ID)
	}
}

func TestFilingADocumentAnEarlierBuildMadeWritesItsOwnNodeFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, handler http.Handler, database *store.Store, issueKey string) model.Artifact
	}{
		{
			name: "missing document node",
			setup: func(t *testing.T, _ http.Handler, database *store.Store, issueKey string) model.Artifact {
				var id, refKey, slug string
				if err := database.Pool.QueryRow(ctx, `
					insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
					values ($1, 'FCU', 'missing-md', 'missing.md', 'doc', '{"kind":"user","id":"alice"}')
					returning id::text, ref_key, slug
				`, issueKey).Scan(&id, &refKey, &slug); err != nil {
					t.Fatal(err)
				}
				return model.Artifact{ID: id, RefKey: refKey, Slug: slug}
			},
		},
		{
			name: "gone document node",
			setup: func(t *testing.T, handler http.Handler, database *store.Store, issueKey string) model.Artifact {
				first := emptyDocument(t, handler, issueKey, "gone.md")
				if resp := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+first.ID, nil, "alice"); resp.Code != http.StatusNoContent {
					t.Fatalf("delete first: status=%d body=%s", resp.Code, resp.Body.String())
				}
				var id, refKey, slug string
				if err := database.Pool.QueryRow(ctx, `
					insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
					values ($1, 'FCU', $2, 'gone.md', 'doc', '{"kind":"user","id":"alice"}')
					returning id::text, ref_key, slug
				`, issueKey, first.Slug).Scan(&id, &refKey, &slug); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(ctx, `
					insert into events (issue_key, seq, type, actor, payload, notify)
					values ($1, (select last_seq + 1 from issues where key = $1), 'artifact.created',
					        '{"kind":"user","id":"alice"}',
					        jsonb_build_object('artifact', jsonb_build_object('id', $2::text)), false)
				`, issueKey, id); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(ctx, `update issues set last_seq = last_seq + 1 where key = $1`, issueKey); err != nil {
					t.Fatal(err)
				}
				return model.Artifact{ID: id, RefKey: refKey, Slug: slug}
			},
		},
		{
			name: "another rows live node",
			setup: func(t *testing.T, handler http.Handler, database *store.Store, issueKey string) model.Artifact {
				first := emptyDocument(t, handler, issueKey, "replaced.md")
				removeAsAnEarlierBuild(t, database, first.ID)
				var id, refKey, slug string
				if err := database.Pool.QueryRow(ctx, `
					insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
					values ($1, 'FCU', $2, 'replaced.md', 'doc', '{"kind":"user","id":"alice"}')
					returning id::text, ref_key, slug
				`, issueKey, first.Slug).Scan(&id, &refKey, &slug); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(ctx, `
					insert into events (issue_key, seq, type, actor, payload, notify)
					values ($1, (select last_seq + 1 from issues where key = $1), 'artifact.created',
					        '{"kind":"user","id":"alice"}',
					        jsonb_build_object('artifact', jsonb_build_object('id', $2::text)), false)
				`, issueKey, id); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(ctx, `update issues set last_seq = last_seq + 1 where key = $1`, issueKey); err != nil {
					t.Fatal(err)
				}
				return model.Artifact{ID: id, RefKey: refKey, Slug: slug}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "FCU", "Cure on file: "+tc.name, "Spec.\n")
			folder := createTestFolder(t, handler, issue.Key, "Cured", nil)
			doc := tc.setup(t, handler, database, issue.Key)

			placed := placeTestArtifact(t, handler, doc.ID, &folder.ID)
			if placed.FolderID == nil || *placed.FolderID != folder.ID {
				t.Fatalf("placed = %+v, want folder %s", placed, folder.ID)
			}
			// Right after filing, the project census must report complete with no missing/gone document node.
			requireProjectsComplete(t, database)
		})
	}
}

func TestEveryFolderWriterTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)

	folderNodeStep := func(name string) storeStep {
		return storeStep{
			name:  name,
			order: nodeStep,
			hold:  holdTableWrites("graph_nodes"),
			at:    nodeWriteStatement,
			takes: []tableLock{{"graph_nodes", rowExclusiveMode}},
		}
	}

	writers := []storeWriter{
		{
			name:  "createFolderV2 (queueFolderOp)",
			steps: []storeStep{ownerLockStep(store.IssueOwner(rig.issue)), folderNodeStep("the folder's node"), eventAppendStep(), tupleAppendStep()},
			ready: func(t *testing.T, _ context.Context) storeWriterRun {
				name := rig.fresh("lock-create")
				return storeWriterRun{write: func() error {
					return statusOrError(dispatchRequest(t, rig.call, http.MethodPost, "/api/v2/issues/"+rig.issue+"/folders",
						map[string]any{"name": name}, "alice"), http.StatusCreated)
				}}
			},
		},
		{
			name:  "renameFolderV2 (queueFolderOp)",
			steps: []storeStep{ownerLockStep(store.IssueOwner(rig.issue)), folderNodeStep("the folder's node"), eventAppendStep(), tupleAppendStep()},
			ready: func(t *testing.T, _ context.Context) storeWriterRun {
				folder := createTestFolder(t, rig.handler, rig.issue, rig.fresh("lock-rename-before"), nil)
				after := rig.fresh("lock-rename-after")
				return storeWriterRun{write: func() error {
					return statusOrError(dispatchRequest(t, rig.call, http.MethodPatch, "/api/v2/folders/"+folder.ID,
						map[string]any{"name": after}, "alice"), http.StatusOK)
				}}
			},
		},
		{
			name:  "moveFolderV2 (queueFolderOp)",
			steps: []storeStep{ownerLockStep(store.IssueOwner(rig.issue)), eventAppendStep(), plainTupleAppendStep()},
			ready: func(t *testing.T, _ context.Context) storeWriterRun {
				parent := createTestFolder(t, rig.handler, rig.issue, rig.fresh("lock-move-parent"), nil)
				child := createTestFolder(t, rig.handler, rig.issue, rig.fresh("lock-move-child"), nil)
				return storeWriterRun{write: func() error {
					return statusOrError(dispatchRequest(t, rig.call, http.MethodPut, "/api/v2/folders/"+child.ID+"/parent",
						map[string]any{"parent_id": parent.ID}, "alice"), http.StatusOK)
				}}
			},
		},
		{
			name:  "deleteFolderV2 (queueFolderOp)",
			steps: []storeStep{ownerLockStep(store.IssueOwner(rig.issue)), folderNodeStep("the folder's node"), eventAppendStep(), tupleAppendStep()},
			ready: func(t *testing.T, _ context.Context) storeWriterRun {
				folder := createTestFolder(t, rig.handler, rig.issue, rig.fresh("lock-delete"), nil)
				return storeWriterRun{write: func() error {
					return statusOrError(dispatchRequest(t, rig.call, http.MethodDelete, "/api/v2/folders/"+folder.ID, nil, "alice"), http.StatusOK)
				}}
			},
		},
		{
			name:  "placeArtifactV2 (queueFolderOp)",
			steps: []storeStep{ownerLockStep(store.IssueOwner(rig.issue)), eventAppendStep(), plainTupleAppendStep()},
			ready: func(t *testing.T, _ context.Context) storeWriterRun {
				folder := createTestFolder(t, rig.handler, rig.issue, rig.fresh("lock-place"), nil)
				doc := emptyDocument(t, rig.handler, rig.issue, rig.fresh("lock-doc")+".md")
				return storeWriterRun{write: func() error {
					return statusOrError(dispatchRequest(t, rig.call, http.MethodPut, "/api/v2/artifacts/"+doc.ID+"/folder",
						map[string]any{"folder_id": folder.ID}, "alice"), http.StatusOK)
				}}
			},
		},
	}

	for _, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			requireTheWrittenOrderAdmits(t, writer)
			requireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}
