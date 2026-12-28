//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// TestTheBlockSchemaWhoseClaimServesRequirements runs, beside each other, the tests that read and
// write by one block schema for their whole run: the schema in use with a test type claim whose
// serves attribute points only at requirements (pmdoctest.BlockPointerSchema(nil)). The block
// schema is the process's, so this test installs it once, before any subtest builds a server or
// service, and puts the one in use before back only once every subtest has ended:
// pmdoctest.UseBlockSchema's cleanup is this test's, and a test's cleanups run after its parallel
// subtests. A test that installs another block schema, or this one for part of its run, is not
// one of them.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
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

	deletes := map[string]int{}
	insertNeedAs := func(issue model.Issue, need, login string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodPost, planPath(issue)+"/edits", map[string]any{
			"delete_count": deletes[issue.Key],
			"summary":      "Add a task",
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

	var shipped pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &shipped); err != nil {
		t.Fatal(err)
	}
	creates := 0
	for _, typ := range shipped.Types {
		if needs, declared := typ.Attributes.Lookup("needs"); typ.Name == "plan_task" && declared {
			creates = needs.IssueTreeCreatableSince
		}
	}
	if creates <= pmdoc.BuiltSchemaVersion() {
		t.Fatalf("plan_task.needs creates issue-tree needs from %d, want a version above this build's %d", creates, pmdoc.BuiltSchemaVersion())
	}
	var writer pmdoc.BlockSchema
	if err := json.Unmarshal(manifestAsOf(t, creates), &writer); err != nil {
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
	deletes[sibling.Key] = 1 // The restore retains the deletion count.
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
