package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A rebuild is only for a history ygo cannot load. A healthy, idle document can carry updates
// newer than its latest version, so the route refuses it without deleting any history. The route
// needs the person scope, which the deployment's shared token does not hold.
func TestRebuildArtifactRouteNeedsThePersonScopeAndRefusesADocumentThatLoads(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "healthy.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create healthy document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	documentService := deps.Docs.(*docs.Service)
	if _, err := replaceDocumentText(database, documentService, artifact.ID, "unsettled\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write unsettled document update: %v", err)
	}
	if err := documentService.Evict(context.Background(), artifact.ID); err != nil {
		t.Fatalf("evict healthy document: %v", err)
	}
	var before int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifact.ID).Scan(&before); err != nil {
		t.Fatalf("count document updates before rebuild: %v", err)
	}

	path := "/api/v1/artifacts/" + artifact.ID + "/rebuild"
	bearer := sessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": sessionActor()})
	if bearer.Code != http.StatusForbidden || !strings.Contains(bearer.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's rebuild: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	human := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{}, "alice")
	if human.Code != http.StatusConflict || !strings.Contains(human.Body.String(), `"code":"DOCUMENT_LOADS"`) || !strings.Contains(human.Body.String(), "latest saved version ") || !strings.Contains(human.Body.String(), "Stop. Ask a person what to do with this document") || strings.Contains(human.Body.String(), "either") || strings.Contains(human.Body.String(), "replace") {
		t.Fatalf("healthy document rebuild: status=%d body=%s, want 409 DOCUMENT_LOADS offering no repair and telling the caller to stop and ask a person", human.Code, human.Body.String())
	}
	var after int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifact.ID).Scan(&after); err != nil {
		t.Fatalf("count document updates after refused rebuild: %v", err)
	}
	if after != before {
		t.Fatalf("refused rebuild changed doc_updates from %d to %d", before, after)
	}
	if text, _, err := documentService.Text(context.Background(), artifact.ID); err != nil || text != "unsettled\n" {
		t.Fatalf("healthy document after refused rebuild: %q (%v), want its unsettled update", text, err)
	}
}

// invalidLoadOnceStore loads a document failNextLoad names once, for a room or a cold read, as a
// history that does not decode, at the head it stands at.
type invalidLoadOnceStore struct {
	docs.VersionedStore
	mu      sync.Mutex
	invalid map[string]bool
}

func (s *invalidLoadOnceStore) failNextLoad(room string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalid[room] = true
}

// takeInvalid reports whether the next load of room is to fail, and consumes that failure.
func (s *invalidLoadOnceStore) takeInvalid(room string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	invalid := s.invalid[room]
	delete(s.invalid, room)
	return invalid
}

func (s *invalidLoadOnceStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if s.takeInvalid(room) {
		head, err := s.VersionedStore.Head(ctx, room)
		if err != nil {
			return persistence.LoadResult{}, err
		}
		return persistence.LoadResult{Update: []byte{0xff}, Version: head}, nil
	}
	return s.VersionedStore.Load(ctx, room)
}

func (s *invalidLoadOnceStore) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	if s.takeInvalid(room) {
		return docs.LoadedDocument{}, fmt.Errorf("%w: decode live document: the history this test stored does not decode", docs.ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

// newBrokenTestServer is a test server whose document store hands a load the failNextLoad names a
// history that does not decode.
func newBrokenTestServer(t *testing.T) (http.Handler, *store.Store, *invalidLoadOnceStore) {
	t.Helper()
	var broken *invalidLoadOnceStore
	handler, database, _ := newTestServer(t, testServerOptions{
		settle: time.Hour,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	return handler, database, broken
}

// A stored history that does not decode is the one state a rebuild repairs, so a read of it says
// so with a code of its own, DOCUMENT_UNLOADABLE, rather than the 503 any failed room or store
// answers; the dashboard offers its rebuild on that code alone. The room it failed recovers, and
// once the history loads the same read answers the document.
func TestAHistoryThatCannotLoadReadsAsDocumentUnloadable(t *testing.T) {
	t.Parallel()
	handler, _, broken := newBrokenTestServer(t)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "unloadable.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	path := "/api/v1/artifacts/" + artifact.ID + "/text"
	broken.failNextLoad(artifact.ID)
	unloadable := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if unloadable.Code != http.StatusConflict || !strings.Contains(unloadable.Body.String(), `"code":"DOCUMENT_UNLOADABLE"`) || !strings.Contains(unloadable.Body.String(), "discards every edit made after that version") || !strings.Contains(unloadable.Body.String(), "A person decides whether to rebuild the document") {
		t.Fatalf("read a history that cannot load: status=%d body=%s, want 409 DOCUMENT_UNLOADABLE naming what a rebuild discards and that a person decides", unloadable.Code, unloadable.Body.String())
	}
	loads := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if loads.Code != http.StatusOK || !strings.Contains(loads.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("read once the history loads: status=%d body=%s, want the document", loads.Code, loads.Body.String())
	}
}

// A caller-supplied rebuild source is a document change: it writes the next immutable version,
// emits its artifact.version event, and moves the open approval request to that version, where it
// waits on its agent. Omitting markdown intentionally keeps the latest-version rebuild behavior,
// including its existing version and approval state.
func TestRebuildArtifactVersionsSuppliedMarkdownButNotTheLatestVersionSource(t *testing.T) {
	t.Parallel()
	handler, database, broken := newBrokenTestServer(t)
	issue := createArtifactIssue(t, handler)
	createBrokenDocument := func(t *testing.T, name, markdown string) model.Artifact {
		t.Helper()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": name, "content": markdown,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create document %q: status=%d body=%s", name, created.Code, created.Body.String())
		}
		artifact := decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, created).Artifact
		broken.failNextLoad(artifact.ID)
		return artifact
	}
	requestApproval := func(t *testing.T, artifactID string) {
		t.Helper()
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", map[string]any{
			"actor": sessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("request approval: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	count := func(t *testing.T, query, artifactID string) int {
		t.Helper()
		var value int
		if err := database.Pool.QueryRow(context.Background(), query, artifactID).Scan(&value); err != nil {
			t.Fatalf("count rows: %v", err)
		}
		return value
	}

	latest := createBrokenDocument(t, "latest.md", "latest source\n")
	requestApproval(t, latest.ID)
	rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+latest.ID+"/rebuild", map[string]any{}, "alice")
	if rebuilt.Code != http.StatusOK || !strings.Contains(rebuilt.Body.String(), `"source_version":1`) {
		t.Fatalf("rebuild from latest version: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}
	if versions := count(t, `select count(*) from artifact_versions where artifact_id = $1`, latest.ID); versions != 1 {
		t.Fatalf("latest-source rebuild versions = %d, want its original version only", versions)
	}
	if events := count(t, `select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1`, latest.ID); events != 0 {
		t.Fatalf("latest-source rebuild events = %d, want no content-change event", events)
	}
	if approval := readApproval(t, handler, latest.ID).Approval; approval == nil || approval.State != "awaiting" || approval.LatestVersion != 1 {
		t.Fatalf("latest-source rebuild approval = %#v, want its original awaiting approval", approval)
	}

	supplied := createBrokenDocument(t, "supplied.md", "before\n")
	requestApproval(t, supplied.ID)
	rebuilt = dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+supplied.ID+"/rebuild", map[string]any{
		"markdown": "",
	}, "alice")
	if rebuilt.Code != http.StatusOK || !strings.Contains(rebuilt.Body.String(), `"source_version":2`) {
		t.Fatalf("rebuild from supplied empty markdown: status=%d body=%s, want source_version 2, the version it wrote", rebuilt.Code, rebuilt.Body.String())
	}
	if versions := count(t, `select count(*) from artifact_versions where artifact_id = $1`, supplied.ID); versions != 2 {
		t.Fatalf("supplied rebuild versions = %d, want a new immutable version", versions)
	}
	if events := count(t, `select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1`, supplied.ID); events != 1 {
		t.Fatalf("supplied rebuild events = %d, want one artifact.version event", events)
	}
	if approval := readApproval(t, handler, supplied.ID).Approval; approval == nil || approval.State != "awaiting" || approval.LatestVersion != 2 || approval.WaitingOn != "agent" {
		t.Fatalf("supplied rebuild approval = %#v, want the request moved to version 2 and waiting on its agent", approval)
	}
	if moved := count(t, `select count(*) from asks where kind = 'approval' and state = 'open' and approval->>'artifact_id' = $1 and (approval->>'version')::int = 2 and (approval->>'requested_version')::int = 1`, supplied.ID); moved != 1 {
		t.Fatalf("supplied rebuild left %d open approval requests at version 2 requested at version 1, want the original request moved", moved)
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+supplied.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":""`) {
		t.Fatalf("read supplied empty rebuild: status=%d body=%s", text.Code, text.Body.String())
	}
}

// A rebuild from the latest saved version reads markdown the request did not send, so the route
// answers for what that version holds. A version holding an element this build does not know is
// 409 DOC_NEWER_CONTENT, as every other route over the document answers, and not 400
// INVALID_MARKDOWN. A version holding an element this build reads but may not create yet rebuilds:
// the seed only puts back content the document stored.
func TestARebuildFromTheLatestVersionAnswersForWhatThatVersionHolds(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest).
	restore, err := pmdoc.UseStagedBlockForTest("staged", false)
	if err != nil {
		t.Fatalf("stage a typed block this build reads and may not create: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, database, broken := newBrokenTestServer(t)
	issue := createArtifactIssue(t, handler)
	for _, c := range []struct {
		name, version, code string
		status              int
	}{
		{name: "newer content", version: "before\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n", code: "DOC_NEWER_CONTENT", status: http.StatusConflict},
		{name: "an element this build reads and cannot create", version: "before\n\n:::staged{#staged-1}\nBody.\n:::\n", status: http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": strings.ReplaceAll(c.name, " ", "-") + ".md", "content": "before\n",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
			}
			artifact := decodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifact.ID, c.version); err != nil {
				t.Fatalf("store the latest version: %v", err)
			}
			broken.failNextLoad(artifact.ID)
			rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/rebuild", map[string]any{}, "alice")
			if rebuilt.Code != c.status || (c.code != "" && !strings.Contains(rebuilt.Body.String(), `"code":"`+c.code+`"`)) {
				t.Fatalf("rebuild from the latest version: status=%d body=%s, want %d %s", rebuilt.Code, rebuilt.Body.String(), c.status, c.code)
			}
			if c.status != http.StatusOK {
				return
			}
			text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
			markdown := decodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, text).Markdown
			if text.Code != http.StatusOK || markdown != c.version {
				t.Fatalf("read the rebuilt document: status=%d body=%s, want the version's %q", text.Code, text.Body.String(), c.version)
			}
		})
	}
}

// On a Dispatch that may only read math, a rebuild from a latest version stamped
// pmdoc.MathRendererVersion, written in the math grammar, keeps that version's formulas: the
// rebuilt room holds the inline and the display formula as math nodes. A change of a
// word beside each formula in that room, saved through the edit route on the same Dispatch, is
// taken, and the text `dispatch doc-read` reads holds the changed words and each formula byte for
// byte; a creating build that then saves the room writes each formula byte for byte. A latest
// version this Dispatch wrote in the base grammar, one an older renderer wrote, one a newer renderer
// that creates no math wrote (stamped above pmdoc.RendererVersion, and the last stamp below
// pmdoc.MathRendererVersion) and one no renderer stamped may spell a text dollar bare, so a
// rebuild from one holding `$x$` holds `$x$` as text, as this build reads it.
func TestARebuildKeepsTheFormulasOfAVersionAMathRendererWroteAndReadsTheDollarsOfEveryOtherVersionAsText(t *testing.T) {
	// Not parallel: the creating build's read and save run under pmdoc.CreateStagedForTest, which
	// the whole process shares.
	const newer = "Before $x_1$ after.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n\nBeside the sum.\n"
	formulas := []string{"math_inline x_1", `math_block \sum_{i=1}^{n} a_i`}
	formulasOf := func(tree *pmdoc.Node) []string {
		var found []string
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "math_inline" || node.Type == "math_block" {
				found = append(found, node.Type+" "+pmdoc.TextContent(node))
			}
			return true
		})
		return found
	}
	var held *pmdoc.Node
	func() {
		defer pmdoc.CreateStagedForTest()()
		var err error
		if held, err = pmdoc.Parse(newer); err != nil {
			t.Fatalf("a creating build's read of the newer version: %v", err)
		}
		if written, err := pmdoc.Render(held); err != nil || written != newer || !slices.Equal(formulasOf(held), formulas) {
			t.Fatalf("a creating build writes the newer version's tree, holding the formulas %q, as %q (%v), want %q holding %q", formulasOf(held), written, err, newer, formulas)
		}
	}()

	handler, database, broken := newBrokenTestServer(t)
	issue := createArtifactIssue(t, handler)
	ctx := context.Background()
	// storeVersion creates a document named name and makes markdown its latest version, stamped
	// as the renderer whose version is renderer wrote it, or as no renderer stamped where renderer
	// is nil.
	storeVersion := func(t *testing.T, name, markdown string, renderer *int) string {
		t.Helper()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": name, "content": "Placeholder.\n",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create document %s: status=%d body=%s", name, created.Code, created.Body.String())
		}
		artifactID := decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, created).Artifact.ID
		if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2, renderer_version = $3 where artifact_id = $1`, artifactID, markdown, renderer); err != nil {
			t.Fatalf("store the latest version of %s: %v", name, err)
		}
		return artifactID
	}
	// roomTree is the tree the document's stored history holds, which its room loads.
	roomTree := func(t *testing.T, artifactID string) *pmdoc.Node {
		t.Helper()
		loaded, err := docs.NewPgVersioned(database).LoadDocument(ctx, artifactID)
		if err != nil {
			t.Fatalf("load the stored history of %s: %v", artifactID, err)
		}
		tree, err := pmdoc.Read(loaded.Doc.GetXmlFragment("prosemirror"))
		if err != nil {
			t.Fatalf("read the stored tree of %s: %v", artifactID, err)
		}
		return tree
	}
	rebuild := func(t *testing.T, artifactID string) *pmdoc.Node {
		t.Helper()
		broken.failNextLoad(artifactID)
		if rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/rebuild", map[string]any{}, "alice"); rebuilt.Code != http.StatusOK {
			t.Fatalf("rebuild %s from its latest version: status=%d body=%s", artifactID, rebuilt.Code, rebuilt.Body.String())
		}
		return roomTree(t, artifactID)
	}
	// docRead is the document's markdown as `dispatch doc-read` reads it.
	docRead := func(t *testing.T, artifactID string) string {
		t.Helper()
		read := textRead(t, handler, "/api/v1/artifacts/"+artifactID+"/text", true)
		if read.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", artifactID, read.Code, read.Body.String())
		}
		return decodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, read).Markdown
	}
	// save applies ops through the edit route and answers the markdown of the version it wrote.
	save := func(t *testing.T, artifactID string, ops ...map[string]string) string {
		t.Helper()
		edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{"ops": ops}, "alice")
		written := decodeBody[struct {
			Version *model.Version `json:"version"`
		}](t, edited).Version
		if edited.Code != http.StatusOK || written == nil {
			t.Fatalf("save %v over %s: status=%d body=%s, want 200 and the version it wrote", ops, artifactID, edited.Code, edited.Body.String())
		}
		version := dispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", artifactID, written.Number), nil, "alice")
		if version.Code != http.StatusOK {
			t.Fatalf("read version %d of %s: status=%d body=%s", written.Number, artifactID, version.Code, version.Body.String())
		}
		return decodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, version).Markdown
	}

	newerDocument := storeVersion(t, "newer-math.md", newer, new(pmdoc.MathRendererVersion))
	if rebuilt := rebuild(t, newerDocument); !slices.Equal(formulasOf(rebuilt), formulas) || !rebuilt.Equal(held) {
		rendered, _ := pmdoc.Render(rebuilt)
		t.Fatalf("the rebuilt room holds the formulas %q and renders %q, want the newer version's tree with the formulas %q", formulasOf(rebuilt), rendered, formulas)
	}
	edited := "Earlier $x_1$ after.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n\nUnder the sum.\n"
	if version := save(t, newerDocument,
		map[string]string{"op": "replace", "find": "Before", "with": "Earlier"},
		map[string]string{"op": "replace", "find": "Beside", "with": "Under"},
	); version != edited {
		t.Fatalf("the word edits wrote the version %q, want %q", version, edited)
	}
	if read := docRead(t, newerDocument); read != edited {
		t.Fatalf("dispatch doc-read after the word edits reads %q, want %q", read, edited)
	}
	room := roomTree(t, newerDocument)
	if rendered, err := pmdoc.Render(room); err != nil || rendered != edited || !slices.Equal(formulasOf(room), formulas) {
		t.Fatalf("the room after the word edits holds the formulas %q and renders %q (%v), want %q holding %q", formulasOf(room), rendered, err, edited, formulas)
	}
	creatingWrite := "Earlier $x_1$ later.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n\nUnder the sum.\n"
	func() {
		defer pmdoc.CreateStagedForTest()()
		if version := save(t, newerDocument, map[string]string{"op": "replace", "find": "after", "with": "later"}); version != creatingWrite {
			t.Fatalf("a creating build's save of the room wrote the version %q, want %q", version, creatingWrite)
		}
	}()

	const dollars = "Costs $x$ here.\n"
	base, err := pmdoc.ParseRendering(dollars)
	if err != nil {
		t.Fatalf("this build's read of a version holding a text dollar: %v", err)
	}
	if written, err := pmdoc.Render(base); err != nil || written != dollars || formulasOf(base) != nil {
		t.Fatalf("this build writes the version's tree, holding the formulas %q, as %q (%v), want %q and no formula", formulasOf(base), written, err, dollars)
	}
	for _, row := range []struct {
		name, file string
		renderer   *int
	}{
		{"this renderer", "this-renderer-dollars.md", new(pmdoc.RendererVersion)},
		{"an older renderer", "older-renderer-dollars.md", new(pmdoc.RendererVersion - 1)},
		{"a newer renderer that creates no math", "newer-renderer-dollars.md", new(pmdoc.RendererVersion + 1)},
		{"the last renderer below math", "last-renderer-below-math-dollars.md", new(pmdoc.MathRendererVersion - 1)},
		{"no renderer", "unstamped-dollars.md", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			document := storeVersion(t, row.file, dollars, row.renderer)
			if rebuilt := rebuild(t, document); formulasOf(rebuilt) != nil || !rebuilt.Equal(base) {
				rendered, _ := pmdoc.Render(rebuilt)
				t.Fatalf("the room rebuilt from the version %s wrote holds the formulas %q and renders %q, want the text %q", row.name, formulasOf(rebuilt), rendered, dollars)
			}
			if read := docRead(t, document); read != dollars {
				t.Fatalf("dispatch doc-read of the document rebuilt from the version %s wrote reads %q, want %q", row.name, read, dollars)
			}
		})
	}
}

// The close's settlement loads the document's room, and the close's commit closes it on every
// process (migration 20261101181500's trigger, which room sync hears), so the rebuild that follows
// meets no live room and is refused for the closed issue alone.
func TestClosedIssueRebuildRefusesBeforeChangingTheDocument(t *testing.T) {
	t.Parallel()
	var broken *invalidLoadOnceStore
	handler, database, deps := newTestServer(t, testServerOptions{
		settle: time.Hour,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	documentService := deps.Docs.(*docs.Service)
	runDocumentRoomSync(t, database, documentService)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "closed.md", "content": "before\n",
	}, "alice")
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	waitUntil(t, "the closed issue's document room to leave residency after the close", func() bool {
		return !slices.Contains(documentService.ResidentRooms(), artifact.ID)
	})
	broken.failNextLoad(artifact.ID)
	rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/rebuild", map[string]any{"markdown": "changed\n"}, "alice")
	if rebuilt.Code != http.StatusConflict || !strings.Contains(rebuilt.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("closed issue rebuild: status=%d body=%s, want 409 ISSUE_CLOSED", rebuilt.Code, rebuilt.Body.String())
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("closed document after refused rebuild: status=%d body=%s, want unchanged before text", text.Code, text.Body.String())
	}
}

// A rebuild from supplied markdown commits with its version: a failure after its destructive write
// and before the version is written leaves the document's history, versions and events as they
// were.
func TestSuppliedRebuildThatFailsBeforeItsVersionLeavesTheDocument(t *testing.T) {
	t.Parallel()
	handler, database, broken := newBrokenTestServer(t)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "failing.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	history := func(t *testing.T) string {
		t.Helper()
		var rows string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg(version::text || ':' || md5(update), ',' order by version), '')
			from doc_updates where artifact_id = $1
		`, artifact.ID).Scan(&rows); err != nil {
			t.Fatalf("read document history: %v", err)
		}
		return rows
	}
	before := history(t)
	if _, err := database.Pool.Exec(context.Background(), `
		create function dispatch_test_reject_rebuild_version() returns trigger language plpgsql as $$
		begin
			raise exception 'reject the rebuild version';
		end $$;
		create trigger dispatch_test_reject_rebuild_version
		before insert on artifact_versions for each row
		execute function dispatch_test_reject_rebuild_version();
	`); err != nil {
		t.Fatalf("make the version write fail: %v", err)
	}

	broken.failNextLoad(artifact.ID)
	rebuilt := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/rebuild", map[string]any{"markdown": "changed\n"}, "alice")
	if rebuilt.Code != http.StatusInternalServerError {
		t.Fatalf("rebuild whose version fails: status=%d body=%s, want 500", rebuilt.Code, rebuilt.Body.String())
	}
	if after := history(t); after != before {
		t.Fatalf("failed rebuild changed the document history from %q to %q", before, after)
	}
	var versions, events int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifact.ID).Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1`, artifact.ID).Scan(&events); err != nil {
		t.Fatalf("count version events: %v", err)
	}
	if versions != 1 || events != 0 {
		t.Fatalf("failed rebuild left %d versions and %d artifact.version events, want 1 and 0", versions, events)
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("document after failed rebuild: status=%d body=%s, want unchanged before text", text.Code, text.Body.String())
	}
}
