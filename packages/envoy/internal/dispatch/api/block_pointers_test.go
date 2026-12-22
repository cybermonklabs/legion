package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pointerSpec is an issue whose spec holds a requirement r1, a callout k1 and a paragraph, and
// the paragraph's block id, read from GET …/blocks.
func pointerSpec(t *testing.T, handler http.Handler) (model.Issue, string) {
	t.Helper()
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nA requirement.\n:::\n\n"+
		":::callout{#k1 kind=\"note\" title=\"\"}\nA callout.\n:::\n\nA paragraph.\n")
	for text, id := range blockIDsByText(t, handler, issue.PrimaryArtifactID) {
		if strings.TrimSpace(text) == "A paragraph." {
			return issue, id
		}
	}
	t.Fatal("GET …/blocks lists no block for the spec's own paragraph")
	return model.Issue{}, ""
}

func claimMarkdown(id, serves string) string {
	return ":::claim{#" + id + " serves=\"" + serves + "\"}\nIt holds.\n:::\n"
}

// uploadChecks uploads checks.md to the issue, naming the token of the version it replaces where
// the issue already holds one, as every replacement does.
func uploadChecks(t *testing.T, handler http.Handler, issueKey, content string) *httptest.ResponseRecorder {
	t.Helper()
	owner := "/api/v1/issues/" + issueKey + "/artifacts"
	return dispatchRequest(t, handler, http.MethodPost, owner, map[string]any{
		"name": "checks.md", "content": content,
		"precondition": uploadBaseNamed(t, handler, owner, "checks.md"),
	}, "alice")
}

// checksState is what a refused write must leave of checks.md: its artifact (absent: ""), its
// versions, and the block links it writes.
type checksState struct {
	ID       string
	Versions int
	Links    []blockRefRow
}

func readChecks(t *testing.T, database *store.Store, issueKey string) checksState {
	t.Helper()
	var state checksState
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select id::text from artifacts where issue_key = $1 and slug = 'checks-md'), '')
	`, issueKey).Scan(&state.ID); err != nil {
		t.Fatalf("read checks.md: %v", err)
	}
	if state.ID == "" {
		return state
	}
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, state.ID).Scan(&state.Versions); err != nil {
		t.Fatalf("count the versions of checks.md: %v", err)
	}
	state.Links = readBlockRefs(t, database, state.ID)
	return state
}

// TestTheBlockSchemaWhoseClaimServesRequirements runs, beside each other, the tests that read and
// write by one block schema for their whole run: the schema in use with a test type claim whose
// serves attribute points only at requirements (pmdoctest.BlockPointerSchema(nil)). The block
// schema is the process's, so this test installs it once, before any subtest builds a server or
// service, and puts the one in use before back only once every subtest has ended:
// pmdoctest.UseBlockSchema's cleanup is this test's, and a test's cleanups run after its parallel
// subtests. A test that installs another block schema, or this one for part of its run, is not
// one of them.
//
//nolint:paralleltest // it installs pmdoctest.BlockPointerSchema(nil) as pmdoc's block schema for the whole process (pmdoctest.UseBlockSchema) while its subtests run beside each other under it.
func TestTheBlockSchemaWhoseClaimServesRequirements(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"TestAWriteRefusesABlockPointerToADisallowedType", testAWriteRefusesABlockPointerToADisallowedType},
		{"TestANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock", testANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock},
		{"TestAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped", testAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped},
		{"TestARebuildFromMarkdownRefusesABlockPointerToADisallowedType", testARebuildFromMarkdownRefusesABlockPointerToADisallowedType},
		{"TestAWriteRefusesABlockPointerOutsideItsIssueOrDocument", testAWriteRefusesABlockPointerOutsideItsIssueOrDocument},
		{"TestABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved", testABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved},
		{"TestALiveRoomWriteRefusesABlockPointerItMayNotHold", testALiveRoomWriteRefusesABlockPointerItMayNotHold},
		{"TestASavedBlockPointerIsALinkNamedByItsAttribute", testASavedBlockPointerIsALinkNamedByItsAttribute},
		{"TestABlockPointerAttributeLinksEachDistinctTargetOnce", testABlockPointerAttributeLinksEachDistinctTargetOnce},
		{"TestABlockPointerIsListedOnlyWhileItsTargetHasAnAllowedType", testABlockPointerIsListedOnlyWhileItsTargetHasAnAllowedType},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			test.run(t)
		})
	}
}

// An agent's or API write introducing a pointer to a block of a type the attribute does not allow
// is refused, naming the attribute, the target's type and the allowed type, and writes nothing,
// whether it creates the document, replaces it or edits it. A target the same write adds is read
// as the write leaves it, and a target no document holds is refused too. It runs under
// TestTheBlockSchemaWhoseClaimServesRequirements's block schema.
func testAWriteRefusesABlockPointerToADisallowedType(t *testing.T) {
	handler, database := blockIndexHandler(t)
	issue, paragraph := pointerSpec(t, handler)
	spec := "dispatch://" + issue.Key + "/spec"
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"

	expectRefusal(t, "a new document pointing at a paragraph", uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-"+paragraph)), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, spec+"#b-"+paragraph, `"paragraph"`, "requirement")
	expectRefusal(t, "a new document pointing at a callout", uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-k1")), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, spec+"#b-k1", `"callout"`, "requirement")
	if state := readChecks(t, database, issue.Key); state.ID != "" {
		t.Fatalf("refused uploads left checks.md %+v, want no document", state)
	}

	expectRefusal(t, "a new document pointing at a block no document holds", uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-nowhere")), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, spec+"#b-nowhere", "no document holds")
	if state := readChecks(t, database, issue.Key); state.ID != "" {
		t.Fatalf("the refused upload left checks.md %+v, want no document", state)
	}

	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-r1")); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to the spec's requirement: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved := readChecks(t, database, issue.Key)
	if saved.ID == "" || saved.Versions == 0 {
		t.Fatalf("checks.md after the accepted upload = %+v, want a version", saved)
	}

	expectRefusal(t, "a replacement pointing at a paragraph", uploadChecks(t, handler, issue.Key, claimMarkdown("c1", spec+"#b-"+paragraph)), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, `"paragraph"`, "requirement")
	inserted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+saved.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c2", spec+"#b-k1")}},
	}, "alice")
	expectRefusal(t, "an inserted claim pointing at a callout", inserted, http.StatusBadRequest, "INVALID_OP", `field "attributes"`, `"serves"`, `"callout"`, "requirement")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after refused writes = %+v, want %+v unchanged", after, saved)
	}

	// Same-document targets are the blocks the write leaves, not the ones stored before it.
	if response := uploadChecks(t, handler, issue.Key, ":::requirement{#r2}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-r2")); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to a requirement the same upload adds: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved = readChecks(t, database, issue.Key)
	expectRefusal(t, "a pointer to a callout the same upload adds",
		uploadChecks(t, handler, issue.Key, ":::callout{#k2 kind=\"note\" title=\"\"}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-k2")),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, checks+"#b-k2", `"callout"`, "requirement")
	expectRefusal(t, "a pointer to a requirement the same upload makes a callout",
		uploadChecks(t, handler, issue.Key, ":::callout{#r2 kind=\"note\" title=\"\"}\nOurs.\n:::\n\n"+claimMarkdown("c3", checks+"#b-r2")),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, checks+"#b-r2", `"callout"`, "requirement")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after refused same-document writes = %+v, want %+v unchanged", after, saved)
	}
}

// The document an upload creates has no artifacts row to read until the upload commits, and a
// pointer at a block of that same document is still resolved from the blocks the upload writes:
// a claim pointing at a callout the new document adds is refused and nothing is written, while
// one pointing at a requirement it adds is created. It runs under
// TestTheBlockSchemaWhoseClaimServesRequirements's block schema.
func testANewDocumentIsRefusedAPointerToItsOwnDisallowedBlock(t *testing.T) {
	handler, database := blockIndexHandler(t)
	issue, _ := pointerSpec(t, handler)
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"

	expectRefusal(t, "a new document pointing at a callout of its own",
		uploadChecks(t, handler, issue.Key, ":::callout{#k2 kind=\"note\" title=\"\"}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-k2")),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, checks+"#b-k2", `"callout"`, "requirement")
	if state := readChecks(t, database, issue.Key); state.ID != "" {
		t.Fatalf("the refused upload left checks.md %+v, want no document", state)
	}
	if response := uploadChecks(t, handler, issue.Key, ":::requirement{#r2}\nOurs.\n:::\n\n"+claimMarkdown("c1", checks+"#b-r2")); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to a requirement the same new document adds: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
}

// A pointer a write leaves as it was is never refused, so retyping its target elsewhere to a type
// the attribute does not allow blocks neither the retype nor an unrelated edit of the citing
// document, while a new pointer to the retyped target is refused. It runs under
// TestTheBlockSchemaWhoseClaimServesRequirements's block schema.
func testAnUnchangedPointerIsNotRefusedWhenItsTargetIsRetyped(t *testing.T) {
	handler, _ := blockIndexHandler(t)
	issue, _ := pointerSpec(t, handler)
	r1 := "dispatch://" + issue.Key + "/spec#b-r1"
	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1)); response.Code != http.StatusCreated {
		t.Fatalf("a pointer to a requirement: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	editSpec(t, handler, issue.Key, []map[string]any{{"op": "retype", "block": "r1", "type": "callout"}})
	editIssueDocument(t, handler, issue.Key, "checks-md", []map[string]any{{"op": "insert", "after": "end", "markdown": "More.\n"}})
	if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", r1)+"\nReworded.\n"); response.Code != http.StatusCreated {
		t.Fatalf("a replacement keeping the pointer: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	// The control: r1 is a callout now, so a pointer to it a write introduces is refused.
	inserted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/checks-md/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c2", r1)}},
	}, "alice")
	expectRefusal(t, "a new pointer to the retyped target", inserted, http.StatusBadRequest, "INVALID_OP", `"serves"`, `"callout"`, "requirement")
}

// A rebuild from supplied markdown writes that markdown, so a pointer it introduces to a block of
// a type the attribute does not allow is refused before anything is written, and one to an
// allowed block is rebuilt. It runs under TestTheBlockSchemaWhoseClaimServesRequirements's block
// schema.
func testARebuildFromMarkdownRefusesABlockPointerToADisallowedType(t *testing.T) {
	handler, database, broken := newBrokenTestServer(t)
	issue, _ := pointerSpec(t, handler)
	if response := uploadChecks(t, handler, issue.Key, "Before.\n"); response.Code != http.StatusCreated {
		t.Fatalf("upload checks.md: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved := readChecks(t, database, issue.Key)
	rebuild := func(markdown string) *httptest.ResponseRecorder {
		broken.failNextLoad(saved.ID)
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+saved.ID+"/rebuild", map[string]any{"markdown": markdown}, "alice")
	}

	k1 := "dispatch://" + issue.Key + "/spec#b-k1"
	expectRefusal(t, "a rebuild pointing at a callout", rebuild(claimMarkdown("c1", k1)), http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, k1, `"callout"`, "requirement")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after a refused rebuild = %+v, want %+v unchanged", after, saved)
	}

	// The control: the same rebuild pointing at the requirement is written.
	if rebuilt := rebuild(claimMarkdown("c1", "dispatch://"+issue.Key+"/spec#b-r1")); rebuilt.Code != http.StatusOK {
		t.Fatalf("a rebuild pointing at a requirement: status=%d body=%s, want 200", rebuilt.Code, rebuilt.Body.String())
	}
}

// A pointer names a block of the writing document's own issue or of an issue above it; one in a
// sibling tree is refused, as is a needs naming a plan task of another document, and a document
// its project holds points only inside itself. Every refusal names the reference and writes
// nothing. It runs under TestTheBlockSchemaWhoseClaimServesRequirements's block schema.
func testAWriteRefusesABlockPointerOutsideItsIssueOrDocument(t *testing.T) {
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	requirement := ":::requirement{#r1}\nA requirement.\n:::\n"
	root := createSpecIssue(t, handler, "CORE", requirement)
	middle := createChildIssue(t, handler, "CORE", root.Key, requirement)
	issue := createChildIssue(t, handler, "CORE", middle.Key, requirement+"\n:::plan_task{#t9}\nTheirs.\n:::\n")
	sibling := createChildIssue(t, handler, "CORE", middle.Key, requirement)
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"

	// A requirement of the issue's own spec, of its parent's and of its root's is named.
	for _, key := range []string{issue.Key, middle.Key, root.Key} {
		if response := uploadChecks(t, handler, issue.Key, claimMarkdown("c1", "dispatch://"+key+"/spec#b-r1")); response.Code != http.StatusCreated {
			t.Fatalf("a pointer at the requirement of %s: status=%d body=%s, want 201", key, response.Code, response.Body.String())
		}
	}
	saved := readChecks(t, database, issue.Key)

	siblingR1 := "dispatch://" + sibling.Key + "/spec#b-r1"
	expectRefusal(t, "a pointer into a sibling tree", uploadChecks(t, handler, issue.Key, claimMarkdown("c1", siblingR1)), http.StatusBadRequest,
		"INVALID_MARKDOWN", `"serves"`, siblingR1, sibling.Key, issue.Key)
	theirTask := "dispatch://" + issue.Key + "/spec#b-t9"
	ourTask := ":::plan_task{#t1}\nOurs.\n:::\n"
	expectRefusal(t, "a needs naming a plan task of another document",
		uploadChecks(t, handler, issue.Key, ourTask+"\n:::plan_task{#t2 needs=\""+theirTask+"\"}\nAfter theirs.\n:::\n"),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"needs"`, theirTask, "its own document")
	if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
		t.Fatalf("checks.md after refused writes = %+v, want %+v unchanged", after, saved)
	}

	// The control: a needs naming a plan task of the same document is written.
	if response := uploadChecks(t, handler, issue.Key, ourTask+"\n:::plan_task{#t2 needs=\""+checks+"#b-t1\"}\nAfter ours.\n:::\n"); response.Code != http.StatusCreated {
		t.Fatalf("a needs naming a plan task of the same document: status=%d body=%s, want 201", response.Code, response.Body.String())
	}

	// A document its project holds, and no issue does, points only at a block of itself.
	handbook := createProjectDocument(t, handler, "CORE", "handbook.md", requirement)
	notes := createProjectDocument(t, handler, "CORE", "notes.md", "Before.\n")
	handbookR1 := "dispatch://CORE/artifact/" + handbook.Slug + "#b-r1"
	outside := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c1", handbookR1)}},
	}, "alice")
	expectRefusal(t, "a project document pointing at another document", outside, http.StatusBadRequest,
		"INVALID_OP", `field "attributes"`, `"serves"`, handbookR1, "a block of itself")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": claimMarkdown("c1", handbookR1)}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("a project document pointing at a requirement of its own: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

//nolint:paralleltest // it installs the following release's block schema while writing the plans.
func TestTaskNeedDocumentWritePreservesChildAndParentRefs(t *testing.T) {
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "HIDE")
	newIssue := func(project, title, parent string) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "spec": "# Scope", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return requireCreatedIssue(t, createIssueRequest(t, handler, body))
	}
	root := newIssue("CORE", "Composition root", "")
	child := newIssue("CORE", "First child", root.Key)
	sibling := newIssue("CORE", "Second child", root.Key)
	other := newIssue("CORE", "Separate root", "")
	hidden := newIssue("HIDE", "Later private child", root.Key)

	planPath := func(issue model.Issue) string { return "/api/v1/issues/" + issue.Key + "/artifacts/plan-md" }
	taskRef := func(issue model.Issue, block string) string {
		return "dispatch://" + issue.Key + "/artifact/plan-md#b-" + block
	}
	for _, issue := range []model.Issue{root, child, sibling, other, hidden} {
		path := "/api/v1/issues/" + issue.Key + "/artifacts"
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": "plan.md", "precondition": uploadBaseNamed(t, handler, path, "plan.md"),
			"content": ":::plan_task{#build}\nBuild the part.\n:::\n\n:::requirement{#rule}\nThe part holds.\n:::\n",
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("seed %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
		}
	}

	insertNeedAs := func(issue model.Issue, need, login string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodPost, planPath(issue)+"/edits", map[string]any{
			"summary": "Add a task",
			"ops": []map[string]any{{"op": "insert", "after": "end",
				"markdown": ":::plan_task{#after-build needs=\"" + need + "\"}\nUse the build.\n:::\n"}},
		}, login)
	}
	insertNeed := func(issue model.Issue, need string) *httptest.ResponseRecorder {
		return insertNeedAs(issue, need, "bob")
	}
	readNeeds := func(issue model.Issue, version int, needs string) {
		t.Helper()
		read := dispatchRequest(t, handler, http.MethodGet, planPath(issue)+"/versions/"+strconv.Itoa(version)+"?blocks=true", nil, "bob")
		if read.Code != http.StatusOK {
			t.Fatalf("read saved version: status=%d body=%s", read.Code, read.Body.String())
		}
		saved := decodeBody[versionBlocksAnswer](t, read)
		if saved.Blocks == nil {
			t.Fatal("saved version listed no blocks")
		}
		requireTaskAttribute(t, issue.Key, saved, "needs", pmdoc.BlockAttributeBlockList, map[string]string{
			"build": "", "after-build": needs,
		})
	}
	writeNeed := func(from model.Issue, needs string) int {
		t.Helper()
		response := insertNeed(from, needs)
		if response.Code != http.StatusOK {
			t.Fatalf("write %s needs %s: status=%d body=%s", from.Key, needs, response.Code, response.Body.String())
		}
		edit := decodeBody[struct{ Version *model.Version }](t, response)
		if edit.Version == nil {
			t.Fatal("structured write returned no version")
		}
		return edit.Version.Number
	}

	rootNeeds := taskRef(child, "build")
	childNeeds := taskRef(root, "build") + " " + taskRef(sibling, "build")
	expectRefusal(t, "the reader introduces no qualified need", insertNeed(root, rootNeeds),
		http.StatusBadRequest, "INVALID_OP", "cannot introduce")

	var writer pmdoc.BlockSchema
	if err := json.Unmarshal(manifestAsOf(t, 22), &writer); err != nil {
		t.Fatal(err)
	}
	restore, err := pmdoc.SetBlockSchemaForTest(writer)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	rootVersion := writeNeed(root, rootNeeds)
	seedExec(t, database, "mark the sibling plan deleted", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from artifacts where ref_key = $1
	`, sibling.Key+"/plan-md")
	expectRefusal(t, "a need into a deleted plan", insertNeed(child, childNeeds),
		http.StatusBadRequest, "INVALID_OP", taskRef(sibling, "build"), "no document holds")
	seedExec(t, database, "restore the sibling plan without removing its deletion history", `
		update artifact_deletions set deleted_at = null, deleted_by = null
		where artifact_id = (select id from artifacts where ref_key = $1)
	`, sibling.Key+"/plan-md")
	childVersion := writeNeed(child, childNeeds)
	expectRefusal(t, "a need into a separate tree", insertNeed(sibling, taskRef(other, "build")), http.StatusBadRequest, "INVALID_OP", "this issue tree")
	expectRefusal(t, "a need into a requirement", insertNeed(sibling, taskRef(child, "rule")), http.StatusBadRequest, "INVALID_OP", `"requirement"`)
	seedExec(t, database, "make one child project private", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
	var missing string
	for _, block := range []string{"absent", "build", "rule"} {
		ref := taskRef(hidden, block)
		refused := insertNeed(sibling, ref)
		expectRefusal(t, "a need into a private issue", refused, http.StatusBadRequest, "INVALID_OP", ref, "no document holds")
		message := strings.ReplaceAll(decodeBody[apiErrorBody](t, refused).Error, ref, "<target>")
		if block == "absent" {
			missing = message
		} else if message != missing {
			t.Fatalf("refusal for unreadable %s = %q, want the missing-target refusal %q", block, message, missing)
		}
	}
	if read := dispatchRequest(t, handler, http.MethodGet, planPath(sibling)+"/versions/2", nil, "bob"); read.Code != http.StatusNotFound {
		t.Fatalf("refused writes left a version: status=%d body=%s", read.Code, read.Body.String())
	}
	if visible := insertNeedAs(sibling, taskRef(hidden, "build"), "alice"); visible.Code != http.StatusOK {
		t.Fatalf("private target visible to its owner: status=%d body=%s", visible.Code, visible.Body.String())
	}

	restore()
	readNeeds(root, rootVersion, rootNeeds)
	readNeeds(child, childVersion, childNeeds)
	revised := editIssueDocumentAs(t, handler, root.Key, "plan-md", "bob", []map[string]any{
		{"op": "insert", "after": "end", "markdown": "Notes."},
	})
	readNeeds(root, revised.Number, rootNeeds)
}

// An issue created in one request seeds its spec inside the transaction that creates the issue,
// so neither the spec's artifacts row nor the issue's own row is readable while the seed runs:
// the pointer the spec introduces is held to the address the ledger carries - the spec's key,
// the issue, the parent the create already holds, and the issues above that parent, walked from
// it (refs.IssueAncestors) since no read of the transaction can see the issue's own row. A plan
// task serving a requirement of the parent's spec is created, and so is one serving a
// requirement of the grandparent's, each edge in the block index afterwards. The refusals that
// do not turn on the issue still stand: the same seeded shape pointing at a block no document
// holds is refused, as is one pointing at a requirement of an issue outside the new issue's own
// chain, which the walk above the parent must not reach. The shipped types carry this test, a
// plan task's `serves` pointing at requirements, so it swaps no schema.
func TestASeededSpecPointsIntoItsParentsSpec(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	requirement := ":::requirement{#r1}\nA requirement.\n:::\n"
	root := createSpecIssue(t, handler, "CORE", requirement)
	middle := createChildIssue(t, handler, "CORE", root.Key, "Nothing of its own.\n")
	outside := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "CORE", "title": "Telemetry retention windows", "spec": requirement,
	}))
	// Each create needs a title of its own: two near-identical titles in a row are refused
	// 409 POSSIBLE_DUPLICATE before the markdown is read at all, which would hide the pointer.
	seed := func(title, parent, serves string) *httptest.ResponseRecorder {
		return createIssueRequest(t, handler, map[string]any{
			"project": "CORE", "title": title, "parent": parent,
			"spec": ":::plan_task{#t1 serves=\"" + serves + "\"}\nServe it.\n:::\n",
		})
	}
	// requireSeededServes asserts the create was accepted and the block index holds the seeded
	// task's serves edge at target, the node id of the requirement the spec named.
	requireSeededServes := func(t *testing.T, created *httptest.ResponseRecorder, target string) {
		t.Helper()
		if created.Code != http.StatusCreated {
			t.Fatalf("a seeded spec pointing at %s: status=%d body=%s, want 201", target, created.Code, created.Body.String())
		}
		issue := decodeBody[model.Issue](t, created)
		rows := readBlockRefs(t, database, issue.PrimaryArtifactID)
		for _, row := range rows {
			if row.BlockID == "t1" && row.Kind == "serves" && row.ToID == target {
				return
			}
		}
		t.Fatalf("block_refs of the seeded spec = %#v, want t1's serves edge at %s", rows, target)
	}
	rootR1 := "dispatch://" + root.Key + "/spec#b-r1"

	t.Run("a requirement of its parent's spec", func(t *testing.T) {
		requireSeededServes(t, seed("A seeded child spec pointing into its parent", root.Key, rootR1), root.Key+"/spec#r1")
	})

	// The grandchild's parent is the pending one, so the root is reached only by the walk above
	// it: this is the case that fails when that walk is dropped.
	t.Run("a requirement of its grandparent's spec", func(t *testing.T) {
		requireSeededServes(t, seed("Grandchild plan serving the oldest requirement", middle.Key, rootR1), root.Key+"/spec#r1")
	})

	t.Run("a block no document holds", func(t *testing.T) {
		nowhere := "dispatch://" + root.Key + "/spec#b-nope"
		expectRefusal(t, "a seeded spec pointing at a block no document holds",
			seed("Zeta omega lambda sigma phantom", root.Key, nowhere),
			http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, nowhere, "no document holds")
	})

	t.Run("a requirement of an issue outside its own chain", func(t *testing.T) {
		outsideR1 := "dispatch://" + outside.Key + "/spec#b-r1"
		expectRefusal(t, "a seeded spec pointing into an issue above neither it nor its parent",
			seed("Rainfall gauge calibration backlog", middle.Key, outsideR1),
			http.StatusBadRequest, "INVALID_MARKDOWN", `"serves"`, outsideR1, outside.Key, "or of an issue above it")
	})
}

// A browser's write is never refused: a settled browser tree whose pointer names a block no
// document holds writes its version and stores the pointer, which stays an unresolved reference,
// as any citation of an absent block is. It runs under
// TestTheBlockSchemaWhoseClaimServesRequirements's block schema.
func testABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved(t *testing.T) {
	// The service's clock stands still but where settleIssueDocumentsOn moves it, so no wall-clock
	// budget of the service decides the settlement below.
	settles := clocktest.New(time.Now())
	documents, handler, database := browserDocumentServiceOn(t, settles)
	issue, _ := pointerSpec(t, handler)
	if response := uploadChecks(t, handler, issue.Key, "Before.\n"); response.Code != http.StatusCreated {
		t.Fatalf("upload checks.md: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	checks := readChecks(t, database, issue.Key)
	missing := "dispatch://" + issue.Key + "/spec#b-nowhere"

	writeBrowserDocument(t, documents, checks.ID, claimMarkdown("c1", missing))
	// Settled by SettleIssueDocuments (settleIssueDocumentsOn), not through SettleNow's timer,
	// which the browser's update can outrun: the room arms the settlement that update owes, at the
	// hour-long settle window, as it drains the update, which can come after the text is live. That
	// arming replaces SettleNow's timer before it fires or moves the generation under its
	// settlement, which then writes nothing. SettleIssueDocuments runs the owed settlement itself,
	// and again when a write supersedes it. The upload's live write already owes it, so the call
	// cannot find none owed.
	var owed bool
	if err := database.Pool.QueryRow(context.Background(), `select exists(select 1 from doc_settlements_pending where artifact_id = $1)`, checks.ID).Scan(&owed); err != nil {
		t.Fatalf("read checks.md's pending settlement: %v", err)
	}
	if !owed {
		t.Fatal("checks.md owes no settlement, want the upload's still owed")
	}
	settleIssueDocumentsOn(t, documents, issue.Key, settles)
	if version := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+checks.ID+"/versions/2", nil, "alice"); version.Code != http.StatusOK {
		t.Fatalf("checks.md version 2 once settled: status=%d body=%s, want 200", version.Code, version.Body.String())
	}

	stored := readBlockRefs(t, database, checks.ID)
	if len(stored) != 1 || stored[0].BlockID != "c1" || stored[0].Kind != "serves" || stored[0].ToID != issue.Key+"/spec#nowhere" {
		t.Fatalf("block_refs of checks.md = %#v, want c1's serves row at the missing block", stored)
	}
	requireReferenceNotFound(t, handler, url.Values{"to": {missing}}, `no block "nowhere" in dispatch://`+issue.Key+"/spec")
}

// settleIssueDocumentsOn runs the settlement each document of issueKey owes
// (docs.Service.SettleIssueDocuments) on a goroutine of its own, waits for the call to return, and
// fails the test with its error. Meanwhile it moves settles, the service's fake clock
// (browserDocumentServiceOn), to each deadline armed within reach (awaitSettledOn): the pause the
// call takes before it runs again a settlement that stopped short (issueSettleRetryPause, 20 ms),
// which only such a move ends. The settlements the room arms stand an hour ahead, out of reach.
// Nothing else moves settles, so only those pauses, at most two a document, spend the call's
// budget for the issue (issueSettleBudget, 3 s on settles), and its end, which also bounds each
// attempt's wait for the room's appends, stays out of reach: however long a loaded machine takes
// over an attempt, that time neither skips a retry nor ends such a wait. Its one bound is the
// shared wait's (testwait.Until).
func settleIssueDocumentsOn(t *testing.T, documents *docs.Service, issueKey string, settles *clocktest.Fake) {
	t.Helper()
	var err error
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		err = documents.SettleIssueDocuments(context.Background(), issueKey)
	}()
	awaitSettledOn(t, "the settlement of "+issueKey+"'s documents to return (whether it had)", func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, false
		}
	}, settles)
	if err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
}

// insertLiveBlocks inserts markdown at the end of the document through the live room's own
// service call, as the edits route does (ApplyOps): inside a transaction joined with Docs.Join, the
// only way a document write runs, committed when the write succeeds. It returns ApplyOps' own
// error, which a caller testing a refusal asserts on.
func insertLiveBlocks(database *store.Store, documentService docs.API, artifactID, markdown string, actor model.Actor) error {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documentService.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := documentService.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, actor, nil); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// A server write of a typed block's `block[]` value into the live room - an edit's insert, the
// write that remains now that no route writes a block's attributes on their own - meets both
// refusals such a value is held to there: one naming a block of a type the attribute's targets do
// not allow, refused against the block index (refuseBlockPointers), and one naming a part of an
// ask, which is no block of a document, refused as the write reads the value
// (validateBlockPointerValues). The room keeps nothing of a refused write, and a pointer at an
// allowed block is taken. A browser's write is never refused
// (testABrowserWritePointingAtAMissingBlockIsSavedAndUnresolved). It runs under
// TestTheBlockSchemaWhoseClaimServesRequirements's block schema.
func testALiveRoomWriteRefusesABlockPointerItMayNotHold(t *testing.T) {
	// newTestServer, not blockIndexHandler: the document service this test calls is the
	// dependencies', the very one the handlers write through. Its documents never settle during
	// the test, as blockIndexHandler's do not.
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue, paragraph := pointerSpec(t, handler)
	spec := "dispatch://" + issue.Key + "/spec"
	checks := "dispatch://" + issue.Key + "/artifact/checks-md"
	ask := "dispatch://" + issue.Key + "/ask/22222222-2222-4222-8222-222222222222#b-b2"
	actor := model.Actor{Kind: "user", ID: "alice"}
	if response := uploadChecks(t, handler, issue.Key, ":::requirement{#r2}\nOurs.\n:::\n\n"+claimMarkdown("c1", spec+"#b-r1")); response.Code != http.StatusCreated {
		t.Fatalf("upload checks.md: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	saved := readChecks(t, database, issue.Key)
	before := documentMarkdown(t, handler, saved.ID)

	for _, test := range []struct {
		name string
		// serves is the one pointer the write sets, and target is true when it is refused for
		// the type of the block it names, not for naming something no pointer may name.
		serves string
		target bool
		wants  []string
	}{
		{name: "a pointer at a paragraph", serves: spec + "#b-" + paragraph, target: true, wants: []string{`"serves"`, spec + "#b-" + paragraph, `"paragraph"`, "requirement"}},
		{name: "a pointer at a callout", serves: spec + "#b-k1", target: true, wants: []string{`"serves"`, spec + "#b-k1", `"callout"`, "requirement"}},
		{name: "a pointer at a part of an ask", serves: ask, wants: []string{`"serves"`, ask}},
		{name: "a pointer at a pinned part of an ask", serves: ask + "@v1", wants: []string{`"serves"`, ask + "@v1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := insertLiveBlocks(database, deps.Docs, saved.ID, claimMarkdown("c2", test.serves), actor)
			if err == nil {
				t.Fatal("the write was accepted, want it refused")
			}
			if test.target {
				if !errors.Is(err, pmdoc.ErrBlockPointer) {
					t.Fatalf("error = %v, want a block pointer refusal", err)
				}
			} else {
				// The value is refused where the write reads it: the caller's markdown
				// (docs.ErrInvalidMarkdown), which the edit reports as an invalid operation on its
				// markdown, so the room never records it and then answers for its own document as
				// one outside the schema.
				var invalid *docs.ErrInvalidOp
				if !errors.As(err, &invalid) || invalid.Field != "markdown" || !errors.Is(err, docs.ErrInvalidMarkdown) || errors.Is(err, docs.ErrDocSchema) {
					t.Fatalf("error = %v, want the markdown refused (%v), not the document (%v)", err, docs.ErrInvalidMarkdown, docs.ErrDocSchema)
				}
				const sentence = "is a block of an ask: a block[] attribute points only at a block of a document"
				if !strings.HasSuffix(err.Error(), sentence) {
					t.Fatalf("error = %v, want it to end %q", err, sentence)
				}
			}
			for _, want := range test.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want it to name %s", err, want)
				}
			}
			if after := documentMarkdown(t, handler, saved.ID); after != before {
				t.Fatalf("the room after a refused write = %q, want %q unchanged", after, before)
			}
			if after := readChecks(t, database, issue.Key); !reflect.DeepEqual(after, saved) {
				t.Fatalf("checks.md after a refused write = %+v, want %+v unchanged", after, saved)
			}
		})
	}

	if err := insertLiveBlocks(database, deps.Docs, saved.ID, claimMarkdown("c2", checks+"#b-r2"), actor); err != nil {
		t.Fatalf("a pointer at a requirement: %v, want the write accepted", err)
	}
	want := before + "\n" + claimMarkdown("c2", checks+"#b-r2")
	if after := documentMarkdown(t, handler, saved.ID); after != want {
		t.Fatalf("the room after the accepted write = %q, want %q", after, want)
	}
}
