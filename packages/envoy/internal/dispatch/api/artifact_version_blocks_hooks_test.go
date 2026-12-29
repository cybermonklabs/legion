//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/blockwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A version written by a build that creates merges lists the attribute when this build reads it.
//
//nolint:paralleltest // the writer installs a process-wide manifest at the version that creates merges.
func TestAVersionReadListsATaskThatMerges(t *testing.T) {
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
	if !slices.ContainsFunc(block.Attributes, func(attribute blockwire.BlockAttributeValue) bool {
		return attribute.Name == "merges" && attribute.Value == "true"
	}) {
		t.Fatalf("version 1 lists task b with attributes %+v, want merges=\"true\"", block.Attributes)
	}
}

// A plan document can define a role with a plan_role block, and a version read lists it beside the
// plan's tasks: the role's name as the block's id, its type and model as its attributes, and a
// byte range whose markdown holds its body, the role's prompt, headings and lists included. This
// build reads plan_role from version 13 and creates it (pmdoc/schema/blocks.json), so it takes the
// upload and the read is proved on the version it wrote. The build before the one that creates it
// reads the same block and refuses that upload: 400 INVALID_MARKDOWN, saying it cannot write it
// yet.
//
//nolint:paralleltest // the build before the raise installs a process-wide manifest.
func TestAVersionReadListsAPlanRoleWithItsAttributes(t *testing.T) {
	const role = ":::plan_role{#prober type=\"testing\" model=\"listed-model\"}\n# Prober\n\nProbe the change.\n\n- one\n- two\n:::\n"
	const planText = role + "\n:::plan_task{#a steps=\"implementer prober\"}\nDo it.\n:::\n"
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	handler, stop := versionBlocksProcess(t, database)
	issue := createArtifactIssue(t, handler)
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
	stop()

	before := theBuildBefore(t, database, pmdoc.Element{Kind: pmdoc.TypedBlockElement, Name: "plan_role"})
	refused := postUpload(t, before, issue.Key, map[string]any{"name": "role.md", "content": planText})
	expectRefusal(t, "the upload of a plan that defines a role, at the build before the one that creates it", refused,
		http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads typed block "plan_role" but cannot write it yet`)
}

func manifestAsOf(t *testing.T, version int) []byte {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(version)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func theBuildBefore(t *testing.T, database *store.Store, element pmdoc.Element) http.Handler {
	t.Helper()
	versions, declared := element.Versions()
	if !declared {
		t.Fatalf("this build's manifest does not declare %s", element)
	}
	restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, versions.CreatableSince-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", versions.CreatableSince-1, err)
	}
	testcleanup.Add(t, restore)
	handler, _ := versionBlocksProcess(t, database)
	return handler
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
// the plan's version 409 DOC_NEWER_CONTENT: the version declares schema version N, the one that
// reads parent, and that build refuses the declaration before it parses the version
// (pmdoc.AdmitDeclared), naming the declaration and the version it reads. The test changes the
// manifest, a package variable, so it stays serial.
//
//nolint:paralleltest // it changes pmdoc's schema manifest, a package variable, for the whole process.
func TestAVersionsBlocksCarryTheParentOfATaskBlock(t *testing.T) {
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
	expectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", n, n-1))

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
// DOC_NEWER_CONTENT: the version declares schema version N, the one that reads owner, and that
// build refuses the declaration before it parses the version (pmdoc.AdmitDeclared), naming the
// declaration and the version it reads. The test changes the manifest, a package variable, so it
// stays serial.
//
//nolint:paralleltest // it changes pmdoc's schema manifest, a package variable, for the whole process.
func TestAVersionsBlocksCarryTheOwnerOfATaskBlock(t *testing.T) {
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
	expectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", n, n-1))

	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-owner.json", read.Body.Bytes(), sameVersionRead)
}

func manifestHoldingAnyBlockIn(t *testing.T, types ...string) []byte {
	t.Helper()
	var manifest map[string]any
	if err := json.Unmarshal(manifestAsOf(t, paragraphsOnlyManifest), &manifest); err != nil {
		t.Fatalf("decode the manifest at version %d: %v", paragraphsOnlyManifest, err)
	}
	declared, typed := manifest["types"].([]any)
	if !typed {
		t.Fatalf("the manifest at version %d declares no types array", paragraphsOnlyManifest)
	}
	manifest["version"] = paragraphsOnlyManifest + 1
	held := 0
	for _, entry := range declared {
		typ, ok := entry.(map[string]any)
		if name, named := typ["name"].(string); ok && named && slices.Contains(types, name) {
			typ["content"] = string(pmdoc.BlockContentBlocks)
			held++
		}
	}
	if held != len(types) {
		t.Fatalf("the manifest at version %d declares %d of the typed blocks %v", paragraphsOnlyManifest, held, types)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}
	return encoded
}

// A requirement and a check that each hold a bullet list are listed by a version read of a build
// whose manifest lets them hold one (manifestHoldingAnyBlockIn): each under the id its opening line
// writes, the check with the requirement it serves, and each block's byte range indexing its list.
// ACME-1's primary document marks, at version 2, p2 and p:4, whose id a reference percent-encodes,
// each holding a list; the verification.md of ACME-2, under ACME-1, holds, at version 1, k1
// serving p2 and k2 serving p:4, each holding a list. The build at paragraphsOnlyManifest, on the
// same database after it, answers the read of ACME-1's version 2 409 DOC_SCHEMA. Both builds are
// fixed versions of the manifest, so the answers hold whether this build embeds that manifest or a
// later one. The Legion daemon's tests read the answers through its own Dispatch client
// (packages/daemon/internal/api/gate_basis_test.go and
// packages/daemon/internal/daemon/hash_gate_seed_test.go): a reader of the version's Markdown with a
// reader of the build at paragraphsOnlyManifest drops each of the four blocks.
func TestAVersionReadListsRequirementsAndChecksThatHoldAList(t *testing.T) {
	// Not parallel: it changes pmdoc's schema manifest, a package variable, for the whole process.
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(manifestHoldingAnyBlockIn(t, "requirement", "check"))
	if err != nil {
		t.Fatalf("install the manifest whose requirement and check hold any block: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, stop := versionBlocksProcess(t, database)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := func(title, spec string, extra map[string]any) model.Issue {
		t.Helper()
		fields := map[string]any{"project": "ACME", "title": title, "spec": spec}
		maps.Copy(fields, extra)
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created)
	}
	billing := issue("Invoices name their customer", "# Billing\n\n:::requirement{#p2}\n**P2.** Each invoice names its customer:\n\n- by the account's legal name;\n- by its billing address.\n:::\n", nil)
	if billing.Key != "ACME-1" || billing.PrimaryArtifactID == "" {
		t.Fatalf("the issue is %s with primary document %q, want ACME-1, which the checks name, with one", billing.Key, billing.PrimaryArtifactID)
	}
	editToVersion(t, handler, billing.PrimaryArtifactID, 2, map[string]any{"op": "insert", "after": "end",
		"markdown": ":::requirement{#p:4}\n**P4.** A refund names what it returns:\n\n- the invoice it refunds;\n- the amount.\n:::\n"})
	view := issue("Read invoices back", "# Read invoices back\n", map[string]any{"parent": billing.Key, "force": true})
	verification := createIssueDocument(t, handler, view.Key, "verification.md", "# Verification\n\n"+
		":::check{#k1 serves=\"dispatch://ACME-1/spec#b-p2\" surface=\"api\"}\nRead an invoice back:\n\n- its customer's legal name;\n- its billing address.\n:::\n\n"+
		":::check{#k2 serves=\"dispatch://ACME-1/spec#b-p%3A4\" surface=\"api\"}\nRead a refund back:\n\n- the invoice it refunds;\n- the amount.\n:::\n")

	for _, read := range []struct {
		what, target, fixture string
		want                  map[string]string
	}{
		{what: "version 2 of ACME-1's primary document", target: "/api/v1/artifacts/" + billing.PrimaryArtifactID + "/versions/2?blocks=true",
			fixture: "requirements-holding-lists.json", want: map[string]string{"p2": "requirement", "p:4": "requirement"}},
		{what: "version 1 of ACME-2's verification.md", target: "/api/v1/artifacts/" + verification.ID + "/versions/1?blocks=true",
			fixture: "checks-holding-lists.json", want: map[string]string{"k1": "check dispatch://ACME-1/spec#b-p2", "k2": "check dispatch://ACME-1/spec#b-p%3A4"}},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", read.what, response.Code, response.Body.String())
		}
		answer := decodeBody[versionBlocksAnswer](t, response)
		listed := map[string]string{}
		for _, block := range *answer.Blocks {
			listed[block.ID] = strings.TrimSpace(block.Type + " " + blockAttributes(block)["serves"])
			if rendering := answer.Markdown[block.From:block.To]; !strings.Contains(rendering, "\n\n- ") {
				t.Errorf("%s lists block %s over %q, want the rendering of a block that holds a list", read.what, block.ID, rendering)
			}
		}
		if !maps.Equal(listed, read.want) {
			t.Fatalf("%s lists the blocks %v, want %v (markdown %q)", read.what, listed, read.want, answer.Markdown)
		}
		requireCommittedFixture(t, versionBlocksFixtures, read.fixture, response.Body.Bytes(), sameVersionRead)
	}
	stop()
	restore()

	restore, err = pmdoc.UseManifestForTest(manifestAsOf(t, paragraphsOnlyManifest))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", paragraphsOnlyManifest, err)
	}
	testcleanup.Add(t, restore)
	older, _ := versionBlocksProcess(t, database)
	refused := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+billing.PrimaryArtifactID+"/versions/2?blocks=true", nil, "alice")
	expectRefusal(t, "the build at version 19 reading version 2 of ACME-1's primary document", refused, http.StatusConflict, "DOC_SCHEMA", "requirement")
	requireCommittedFixture(t, versionBlocksFixtures, "older-build-list-refusal.json", refused.Body.Bytes(), func(fixture, answer []byte) bool {
		var held, served any
		return json.Unmarshal(fixture, &held) == nil && json.Unmarshal(answer, &served) == nil && reflect.DeepEqual(held, served)
	})
}

// Each read that lists a typed block's attributes gives a task's size as the JSON number of whole
// minutes the plan document spells (size="90"), and every other attribute as a JSON string: GET
// /api/v1/artifacts/{id}/blocks, GET /api/v1/artifacts/{id}/versions/{n}?blocks=true, and /api/v2's
// version and document reads with include=blocks. This build reads size from version 16 and
// creates it (pmdoc/schema/blocks.json), so it takes the upload of a task sized as a base-10
// integer from 1 to contracts.MinutesAttributeMax, 90 and the most among them, each read as its
// count, and refuses, naming size, every other size: a unit (90m, 1h30m, 2d), a fraction, a sign,
// zero and more than the most. The build before the one that creates size takes an upload of a
// size as the version-16 build of the release before does, 1h30m among them, and writes it as that
// build does (size="90m").
//
//nolint:paralleltest // the build before the raise installs a process-wide manifest.
func TestAVersionReadListsTaskSizeSkillsAndDocs(t *testing.T) {
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	handler, stop := versionBlocksProcess(t, database)
	issue := createArtifactIssue(t, handler)
	for _, size := range []string{"90m", "1h30m", "2d", "1.5", "+5", "-5", "0", fmt.Sprint(contracts.MinutesAttributeMax + 1), "30s", "-1", "0m"} {
		refused := postUpload(t, handler, issue.Key, map[string]any{"name": "plan.md", "content": sizedPlanText(size)})
		expectRefusal(t, "the upload of a task of size "+size, refused, http.StatusBadRequest, "INVALID_MARKDOWN", fmt.Sprintf(`attribute "size" must be a whole number of minutes from 1 to %d`, contracts.MinutesAttributeMax))
	}
	sized := func(size string) map[string]string {
		return map[string]string{"size": size, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
	}
	for name, size := range map[string]string{"plan.md": "90", "most.md": fmt.Sprint(contracts.MinutesAttributeMax)} {
		plan := createIssueDocument(t, handler, issue.Key, name, sizedPlanText(size))
		for _, target := range []string{
			"/api/v1/artifacts/" + plan.ID + "/blocks",
			"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
			"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
			"/api/v2/artifacts/" + plan.ID + "?include=blocks",
		} {
			if got, want := servedTaskAttributes(t, handler, target), sized(size); !maps.Equal(got, want) {
				t.Errorf("GET %s of the plan written with size=%q lists the task's attributes %v, want %v", target, size, got, want)
			}
		}
	}
	want := sized("90")
	stop()

	before := theBuildBefore(t, database, pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "size"})
	bridged := createIssueDocument(t, before, issue.Key, "plan-before-the-raise.md", sizedPlanText("1h30m"))
	if live, _ := documentTexts(t, before, bridged.ID); !strings.Contains(live, ` size="90m" `) {
		t.Errorf("the text read, at the build before the raise, of the plan uploaded with size=\"1h30m\" answers:\n%s\nwant the size written as size=\"90m\"", live)
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + bridged.ID + "/blocks",
		"/api/v1/artifacts/" + bridged.ID + "/versions/1?blocks=true",
	} {
		if got := servedTaskAttributes(t, before, target); !maps.Equal(got, want) {
			t.Errorf("GET %s, at the build before the raise, lists the task's attributes %v, want %v", target, got, want)
		}
	}
}

var versionBlocksFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks")

const paragraphsOnlyManifest = 19

func versionBlocksProcess(t *testing.T, database *store.Store) (http.Handler, func()) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database, Origins: testOrigins, Settle: 20 * time.Millisecond})
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs:        service,
		ServerURL:   testServerURL,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	lifetime, end := context.WithCancel(t.Context())
	mux := http.NewServeMux()
	background := Register(mux, lifetime, deps)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			end()
			background.Wait()
			if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
				t.Errorf("shut down the process's document service: %v", err)
			}
		})
	}
	testcleanup.Add(t, stop)
	return mux, stop
}

func blocksBesideTheirTokens(blocks []model.ArtifactBlock) []model.ArtifactBlock {
	stripped := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		block.Token = ""
		stripped[index] = block
	}
	return stripped
}

func sameVersionRead(fixture, answer []byte) bool {
	var held, served versionBlocksAnswer
	if json.Unmarshal(fixture, &held) != nil || json.Unmarshal(answer, &served) != nil || held.Blocks == nil || served.Blocks == nil {
		return false
	}
	return held.Markdown == served.Markdown && reflect.DeepEqual(blocksBesideTheirTokens(*held.Blocks), blocksBesideTheirTokens(*served.Blocks))
}
