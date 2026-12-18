//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//ci:reads packages/contracts/fixtures/dispatch-version-blocks/* TestAVersionsBlocksCarryTheParentOfATaskBlock and TestAVersionsBlocksCarryTheOwnerOfATaskBlock

// A version written by a build that creates merges lists the attribute when this build reads it.
func TestAVersionReadListsATaskThatMerges(t *testing.T) {
	// Not parallel: the writer installs a process-wide manifest at the version that creates merges.
	merges, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "merges"}.Versions()
	if !declared {
		t.Fatal("this build's manifest does not declare plan_task's merges")
	}
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	next, err := pmdoc.ManifestAsOfForTest(merges.CreatableSince)
	if err != nil {
		t.Fatalf("build the manifest at version %d: %v", merges.CreatableSince, err)
	}
	restore, err := pmdoc.UseManifestForTest(next)
	if err != nil {
		t.Fatalf("install the manifest at version %d: %v", merges.CreatableSince, err)
	}
	testcleanup.Add(t, restore)
	writer, stopWriter := versionBlocksProcess(t, database)
	issue := createArtifactIssue(t, writer)
	plan := createIssueDocument(t, writer, issue.Key, "plan.md", ":::plan_task{#b merges=\"true\" steps=\"implementer reviewer\"}\nDo the change.\n:::\n")
	stopWriter()
	restore()

	reader, _ := versionBlocksProcess(t, database)
	version := readVersionBlocks(t, reader, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true")
	block := onlyBlock(t, version, "plan_task")
	if block.ID != "b" {
		t.Fatalf("version 1 lists task %q, want b", block.ID)
	}
	if !slices.ContainsFunc(block.Attributes, func(attribute model.BlockAttributeValue) bool {
		return attribute.Name == "merges" && attribute.Value == "true"
	}) {
		t.Fatalf("version 1 lists task b with attributes %+v, want merges=\"true\"", block.Attributes)
	}
}

// A plan document can define a role with a plan_role block, and a version read lists it beside the
// plan's tasks: the role's name as the block's id, its type and model as its attributes, and a
// byte range whose markdown holds its body, the role's prompt, headings and lists included. This
// build reads plan_role from version 13 and creates it only from the version after its own
// (pmdoc/schema/blocks.json), so the upload is first refused as this release refuses it:
// 400 INVALID_MARKDOWN, saying this build reads the block but cannot write it yet. The same server
// then takes the upload once the process creates what its manifest stages for the next version
// (pmdoc.CreateStagedForTest), as the release that creates plan_role would, and the read is proved
// on the version it wrote.
func TestAVersionReadListsAPlanRoleWithItsAttributes(t *testing.T) {
	// Not parallel: the hook that lets the second upload create plan_role is process-wide.
	const role = ":::plan_role{#prober type=\"testing\" model=\"listed-model\"}\n# Prober\n\nProbe the change.\n\n- one\n- two\n:::\n"
	const planText = role + "\n:::plan_task{#a steps=\"implementer prober\"}\nDo it.\n:::\n"
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	refused := postUpload(t, handler, issue.Key, map[string]any{"name": "plan.md", "content": planText})
	expectRefusal(t, "the upload of a plan that defines a role, at this build", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads typed block "plan_role" but cannot write it yet`)

	testcleanup.Add(t, pmdoc.CreateStagedForTest())
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", planText)
	answer := readVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true")
	assertPlanTask(t, answer, "a", "implementer prober", "Do it.")
	listed := onlyBlock(t, answer, "plan_role")
	if listed.ID != "prober" {
		t.Fatalf("version 1 lists the plan_role %q, want prober (markdown %q)", listed.ID, answer.Markdown)
	}
	if attributes := blockAttributes(listed); attributes["type"] != "testing" || attributes["model"] != "listed-model" {
		t.Fatalf("the plan_role prober carries attributes %+v, want type testing and model listed-model", listed.Attributes)
	}
	if listed.From < 0 || listed.To > len(answer.Markdown) || listed.To < listed.From {
		t.Fatalf("the plan_role %+v does not index the markdown it came with (%q)", listed, answer.Markdown)
	}
	rendering := answer.Markdown[listed.From:listed.To]
	if !strings.HasPrefix(rendering, ":::plan_role{") || !strings.Contains(rendering, "# Prober") || !strings.Contains(rendering, "- two") || !strings.HasSuffix(rendering, ":::") {
		t.Fatalf("the plan_role prober spans %q, want its opening line, its prompt with its heading and its list, and its closing fence", rendering)
	}
}

// manifestAsOf is the embedded manifest as the build at version reads it
// (pmdoc.ManifestAsOfForTest), failing t where it cannot be built.
func manifestAsOf(t *testing.T, version int) []byte {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(version)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

// A plan's task blocks stand under their task by parent, which one release reads and the next one
// creates. N is the version that first reads parent, read off the manifest, and each build here is
// the embedded manifest as of its version (pmdoc.ManifestAsOfForTest), so the test holds whether
// this build is N or later. Three Dispatch processes share one database, one after another, each
// with a document service of its own, so no service runs while another manifest is installed:
// pmdoc's readers do not lock the manifest. The build at N+1 writes plan.md of ACME-1, default and
// t1, t2 and t3 under it. The build at N reads that version and lists each task block with its
// parent. It writes a later version of the plan, a fourth block under default included, since the
// plan holds parent already. It refuses a version that puts parent into a plan that holds none,
// and writes no version of that plan. The build at N-1, whose manifest declares no parent, answers
// the plan's version 409 DOC_NEWER_CONTENT. The test changes the manifest, a package variable, so
// it stays serial.
func TestAVersionsBlocksCarryTheParentOfATaskBlock(t *testing.T) {
	// Not parallel: it changes pmdoc's schema manifest, a package variable, for the whole process.
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	const parent = "dispatch://ACME-1/artifact/plan-md#b-default"
	under := func(id, text string) string {
		return ":::plan_task{#" + id + " parent=\"" + parent + "\"}\n" + text + "\n:::\n"
	}
	planText := ":::plan_task{#default}\nShip the parser.\n:::\n\n" + under("t1", "Read the grammar.") + "\n" +
		under("t2", "Write the parser.") + "\n" + under("t3", "Test the parser.")
	placed := map[string]string{"default": "", "t1": parent, "t2": parent, "t3": parent}
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "parent"}.Versions()
	if !declared || versions.CreatableSince != versions.Since+1 {
		t.Fatalf("plan_task.parent = %+v, %t; want it declared, created one version after it is read", versions, declared)
	}
	n := versions.Since

	restoreNewer, err := pmdoc.UseManifestForTest(manifestAsOf(t, n+1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n+1, err)
	}
	testcleanup.Add(t, restoreNewer)
	newer, stopNewer := versionBlocksProcess(t, database)
	if created := dispatchRequest(t, newer, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", created.Code, created.Body.String())
	}
	filed := dispatchRequest(t, newer, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": "A plan under its task"}, "alice")
	if filed.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", filed.Code, filed.Body.String())
	}
	issue := decodeBody[model.Issue](t, filed)
	if issue.Key != "ACME-1" {
		t.Fatalf("the issue is %s, want ACME-1, which the plan's parents name", issue.Key)
	}
	plan := createIssueDocument(t, newer, issue.Key, "plan.md", planText)
	stopNewer()
	restoreNewer()

	restoreCurrent, err := pmdoc.UseManifestForTest(manifestAsOf(t, n))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n, err)
	}
	testcleanup.Add(t, restoreCurrent)
	current, stopCurrent := versionBlocksProcess(t, database)
	read := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("this build reading version 1 of the plan the newer build wrote: status=%d body=%s", read.Code, read.Body.String())
	}
	requireTaskAttribute(t, "version 1, read by this build", decodeBody[versionBlocksAnswer](t, read), "parent", pmdoc.BlockAttributeBlockList, placed)
	uploadIssueDocument(t, current, issue.Key, "plan.md", planText+"\n"+under("t4", "Ship it."))
	placed["t4"] = parent
	requireTaskAttribute(t, "version 2, which this build wrote beside them", readVersionBlocks(t, current, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true"), "parent", pmdoc.BlockAttributeBlockList, placed)

	const notesText = ":::plan_task{#n1}\nNote it.\n:::\n"
	notes := createIssueDocument(t, current, issue.Key, "notes.md", notesText)
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"
	refused := dispatchRequest(t, current, http.MethodPost, artifacts, map[string]any{
		"name":         "notes.md",
		"content":      notesText + "\n:::plan_task{#n2 parent=\"dispatch://ACME-1/artifact/notes-md#b-n1\"}\nUnder it.\n:::\n",
		"precondition": uploadBaseNamed(t, current, artifacts, "notes.md"),
	}, "alice")
	expectRefusal(t, "this build putting parent into a plan that holds none", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`this Dispatch build reads attribute "parent" of typed block "plan_task" but cannot write it yet`)
	if second := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); second.Code != http.StatusNotFound {
		t.Fatalf("the refused write left version 2 of the plan that holds no parent: status=%d body=%s", second.Code, second.Body.String())
	}
	stopCurrent()
	restoreCurrent()

	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, n-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n-1, err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	newerContent := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	expectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT", "parent")

	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-parent.json", read.Body.Bytes(), sameVersionRead)
	requireCommittedFixture(t, versionBlocksFixtures, "older-build-newer-content.json", newerContent.Body.Bytes(), func(fixture, answer []byte) bool {
		var held, served any
		return json.Unmarshal(fixture, &held) == nil && json.Unmarshal(answer, &served) == nil && reflect.DeepEqual(held, served)
	})
}

// A task names the role of its sub-owner in owner, which one release reads and the next one
// creates, and each part of that task stands under it by parent. N is the version that first reads
// owner, read off the manifest, and each build here is the embedded manifest as of its version
// (pmdoc.ManifestAsOfForTest), so the test holds whether this build is N or later. Three Dispatch
// processes share one database, one after another, as in
// TestAVersionsBlocksCarryTheParentOfATaskBlock. The build at N+1 writes plan.md of ACME-1: task f,
// whose owner is architect, and f1 and f2 under it. The build at N reads that version and lists f
// with its owner, a string, and f1 and f2 with their parent. It writes a later version of the plan,
// a task g with an owner of its own included, since the plan holds owner already. It refuses a
// version that puts owner into a plan that holds none, and writes no version of that plan. The
// build at N-1, whose manifest declares no owner, answers the plan's version 409
// DOC_NEWER_CONTENT. The test changes the manifest, a package variable, so it stays serial.
func TestAVersionsBlocksCarryTheOwnerOfATaskBlock(t *testing.T) {
	// Not parallel: it changes pmdoc's schema manifest, a package variable, for the whole process.
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	const parent = "dispatch://ACME-1/artifact/plan-md#b-f"
	under := func(id, text string) string {
		return ":::plan_task{#" + id + " parent=\"" + parent + "\"}\n" + text + "\n:::\n"
	}
	planText := ":::plan_task{#f owner=\"architect\"}\nShip the parser.\n:::\n\n" + under("f1", "Read the grammar.") + "\n" +
		under("f2", "Write the parser.")
	owners := map[string]string{"f": "architect", "f1": "", "f2": ""}
	parents := map[string]string{"f": "", "f1": parent, "f2": parent}
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "owner"}.Versions()
	if !declared || versions.CreatableSince != versions.Since+1 {
		t.Fatalf("plan_task.owner = %+v, %t; want it declared, created one version after it is read", versions, declared)
	}
	n := versions.Since

	restoreNewer, err := pmdoc.UseManifestForTest(manifestAsOf(t, n+1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n+1, err)
	}
	testcleanup.Add(t, restoreNewer)
	newer, stopNewer := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, newer, "ACME")
	if issue != "ACME-1" {
		t.Fatalf("the issue is %s, want ACME-1, which the plan's parents name", issue)
	}
	plan := createIssueDocument(t, newer, issue, "plan.md", planText)
	stopNewer()
	restoreNewer()

	restoreCurrent, err := pmdoc.UseManifestForTest(manifestAsOf(t, n))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n, err)
	}
	testcleanup.Add(t, restoreCurrent)
	current, stopCurrent := versionBlocksProcess(t, database)
	read := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("this build reading version 1 of the plan the newer build wrote: status=%d body=%s", read.Code, read.Body.String())
	}
	first := decodeBody[versionBlocksAnswer](t, read)
	requireTaskAttribute(t, "version 1, read by this build", first, "owner", pmdoc.BlockAttributeString, owners)
	requireTaskAttribute(t, "version 1, read by this build", first, "parent", pmdoc.BlockAttributeBlockList, parents)
	uploadIssueDocument(t, current, issue, "plan.md", planText+"\n:::plan_task{#g owner=\"implementer\"}\nShip it.\n:::\n")
	owners["g"], parents["g"] = "implementer", ""
	second := readVersionBlocks(t, current, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	requireTaskAttribute(t, "version 2, which this build wrote beside them", second, "owner", pmdoc.BlockAttributeString, owners)
	requireTaskAttribute(t, "version 2, which this build wrote beside them", second, "parent", pmdoc.BlockAttributeBlockList, parents)

	const notesText = ":::plan_task{#n1}\nNote it.\n:::\n"
	notes := createIssueDocument(t, current, issue, "notes.md", notesText)
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := dispatchRequest(t, current, http.MethodPost, artifacts, map[string]any{
		"name":         "notes.md",
		"content":      ":::plan_task{#n1 owner=\"architect\"}\nNote it.\n:::\n",
		"precondition": uploadBaseNamed(t, current, artifacts, "notes.md"),
	}, "alice")
	expectRefusal(t, "this build putting owner into a plan that holds none", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`this Dispatch build reads attribute "owner" of typed block "plan_task" but cannot write it yet`)
	if again := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); again.Code != http.StatusNotFound {
		t.Fatalf("the refused write left version 2 of the plan that holds no owner: status=%d body=%s", again.Code, again.Body.String())
	}
	stopCurrent()
	restoreCurrent()

	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, n-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n-1, err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	newerContent := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	expectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT", "owner")

	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-owner.json", read.Body.Bytes(), sameVersionRead)
}

// Each read that lists a typed block's attributes gives a task's size as the JSON number of whole
// minutes the plan document spells (size="90"), and every other attribute as a JSON string: GET
// /api/v1/artifacts/{id}/blocks, GET /api/v1/artifacts/{id}/versions/{n}?blocks=true, and /api/v2's
// version and document reads with include=blocks. This build, at block schema version 18, reads
// size from version 16 and creates it in the integer form only from 19 (pmdoc/schema/blocks.json),
// so it takes an upload of a size as the version-16 build of the release before does, 1h30m among
// them, and writes it as that build does (size="90m"). The same server, once the process creates
// what its manifest stages (pmdoc.CreateStagedForTest), as the build that creates size would,
// refuses a size that is no whole number of minutes from 1 to contracts.MinutesAttributeMax, the
// unit form among them, and writes the plain integer.
func TestAVersionReadListsTaskSizeSkillsAndDocs(t *testing.T) {
	// Not parallel: the hook that lets the second upload create size is process-wide.
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	want := map[string]string{"size": `90`, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
	before := createIssueDocument(t, handler, issue.Key, "plan-before-the-raise.md", sizedPlanText("1h30m"))
	if live, _ := documentTexts(t, handler, before.ID); !strings.Contains(live, ` size="90m" `) {
		t.Errorf("the text read of the plan uploaded with size=\"1h30m\" answers:\n%s\nwant the size written as size=\"90m\"", live)
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + before.ID + "/blocks",
		"/api/v1/artifacts/" + before.ID + "/versions/1?blocks=true",
	} {
		if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
			t.Errorf("GET %s lists the task's attributes %v, want %v", target, got, want)
		}
	}
	testcleanup.Add(t, pmdoc.CreateStagedForTest())
	for _, size := range []string{"90m", "1h30m", "30s", "1.5", "-1", "+5", "0", fmt.Sprint(contracts.MinutesAttributeMax + 1)} {
		refused := postUpload(t, handler, issue.Key, map[string]any{"name": "plan.md", "content": sizedPlanText(size)})
		expectRefusal(t, "the upload of a task of size "+size, refused, http.StatusBadRequest, "INVALID_MARKDOWN", fmt.Sprintf("must be a whole number of minutes from 1 to %d", contracts.MinutesAttributeMax))
	}
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", sizedPlanText("90"))
	for _, target := range []string{
		"/api/v1/artifacts/" + plan.ID + "/blocks",
		"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
		"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
		"/api/v2/artifacts/" + plan.ID + "?include=blocks",
	} {
		if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
			t.Errorf("GET %s lists the task's attributes %v, want %v", target, got, want)
		}
	}
}

// A plan a build of block schema version 16 of the release before stored, at renderer version 9,
// holds its task's size as the total minutes followed by one `m` (size="90m"), any whole count
// (pmdoc's parseStoredTypedAttributeValue). Each read of that version lists the size as the JSON
// number of the count it spells, a count outside 1 to contracts.MinutesAttributeMax among them: GET
// /api/v1/artifacts/{id}/versions/{n}?blocks=true and /api/v2's version read with include=blocks.
// This build cannot create size yet, so it writes a size the document holds back in that stored
// form, and the document's text read spells it so, whether it serves the stored text or renders
// the document.
func TestAStoredUnitFormSizeReadsAsTheCountItSpells(t *testing.T) {
	// Not parallel: the hook that lets the upload create size is process-wide.
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createArtifactIssue(t, handler)
	stamp := pmdoc.RendererVersion
	for _, count := range []string{"90", "0", "12000"} {
		// Only a build that creates size writes one; the reads below are this build's.
		restore := pmdoc.CreateStagedForTest()
		testcleanup.Add(t, restore)
		plan := createIssueDocument(t, handler, issue.Key, "plan-"+count+".md", sizedPlanText("90"))
		restore()
		written := versionText(t, database, plan.ID, 1)
		stored := strings.Replace(written, `size="90"`, `size="`+count+`m"`, 1)
		if stored == written {
			t.Fatalf("version 1 of the plan holds no size=\"90\" to store in the unit form:\n%s", written)
		}
		storeVersionAs(t, database, plan.ID, 1, stored, &stamp)
		want := map[string]string{"size": count, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
		for _, target := range []string{
			"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
			"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
		} {
			if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
				t.Errorf("GET %s of the version stored with size=\"%sm\" lists the task's attributes %v, want %v", target, count, got, want)
			}
		}
		if count != "90" {
			continue
		}
		if live, _ := documentTexts(t, handler, plan.ID); !strings.Contains(live, ` size="90m" `) {
			t.Errorf("the text read of the plan stored with size=\"90m\" answers:\n%s\nwant the size written back as size=\"90m\"", live)
		}
	}
}
