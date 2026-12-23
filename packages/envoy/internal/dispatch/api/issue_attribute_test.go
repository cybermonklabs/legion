package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const qualifiedIssuePlan = ":::plan_task{#child steps=\"implementer\" issue=\"dispatch://ACME-2\"}\nBuild the parser.\n:::\n"

// The fixtures are actual handler responses, recorded only by -update, as the owner and parent
// fixtures are. Each service stops before a different build's manifest is installed: the build
// that creates issue, the build that first reads it, and the release before that one. Each version
// is read off the manifest, so the test holds whatever version this build is.
//
//nolint:paralleltest // each process installs its build's process-wide manifest.
func TestAVersionsBlocksCarryTheIssueOfATaskBlock(t *testing.T) {
	versions := taskAttributeVersions(t, "issue")
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restoreWriter, err := pmdoc.UseManifestForTest(manifestAsOf(t, versions.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreWriter)
	writer, stopWriter := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, writer, "ACME")
	if issue != "ACME-1" {
		t.Fatalf("issue = %s", issue)
	}
	child := dispatchRequest(t, writer, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": "Build the parser"}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create child: %d %s", child.Code, child.Body.String())
	}
	plan := createIssueDocument(t, writer, issue, "plan.md", qualifiedIssuePlan)
	stopWriter()
	restoreWriter()

	restoreReader, err := pmdoc.UseManifestForTest(manifestAsOf(t, versions.Since))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreReader)
	reader, stopReader := versionBlocksProcess(t, database)
	read := dispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("reader: %d %s", read.Code, read.Body.String())
	}
	first := decodeBody[versionBlocksAnswer](t, read)
	requireTaskAttribute(t, "reader's issue", first, "issue", pmdoc.BlockAttributeIssue, map[string]string{"child": "dispatch://ACME-2"})
	requireTaskAttribute(t, "reader's retained steps", first, "steps", pmdoc.BlockAttributeString, map[string]string{"child": "implementer"})
	uploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(qualifiedIssuePlan, "Build the parser.", "Build and test the parser.", 1))
	second := readVersionBlocks(t, reader, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	requireTaskAttribute(t, "edited issue", second, "issue", pmdoc.BlockAttributeIssue, map[string]string{"child": "dispatch://ACME-2"})
	plain := createIssueDocument(t, reader, issue, "notes.md", ":::plan_task{#child}\nBuild.\n:::\n")
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := dispatchRequest(t, reader, http.MethodPost, artifacts, map[string]any{"name": "notes.md", "content": qualifiedIssuePlan, "precondition": uploadBaseNamed(t, reader, artifacts, "notes.md")}, "alice")
	expectRefusal(t, "reader introducing issue", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads attribute "issue" of typed block "plan_task" but cannot write it yet`)
	if version := dispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+plain.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("refused write left a version: %d %s", version.Code, version.Body.String())
	}
	stopReader()
	restoreReader()

	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, versions.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	newer := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	expectRefusal(t, "older reader", newer, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", versions.Since, versions.Since-1))
	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-issue.json", read.Body.Bytes(), sameVersionRead)
	requireCommittedFixture(t, versionBlocksFixtures, "older-build-issue-newer-content.json", newer.Body.Bytes(), func(fixture, answer []byte) bool {
		var a, b any
		return json.Unmarshal(fixture, &a) == nil && json.Unmarshal(answer, &b) == nil && reflect.DeepEqual(a, b)
	})
}

func taskAttributeVersions(t *testing.T, name string) pmdoc.BlockElementVersions {
	t.Helper()
	attribute := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: name}
	versions, declared := attribute.Versions()
	if !declared {
		t.Fatalf("the manifest declares no %s", attribute)
	}
	return versions
}

//nolint:paralleltest // the writer swaps in the process-wide manifest of a future build.
func TestAVersionsBlocksCarryATasksPullRequest(t *testing.T) {
	const value = "acme/widgets#41"
	const plain = ":::plan_task{#task}\nUpdate the dependency.\n:::\n"
	withPullRequest := strings.Replace(plain, "#task", `#task pull_request="`+value+`"`, 1)
	attribute := taskAttributeVersions(t, "pull_request")

	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
	writer, stopWriter := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, writer, "ACME")
	plan := createIssueDocument(t, writer, issue, "plan.md", withPullRequest)
	stopWriter()
	restore()

	reader, stopReader := versionBlocksProcess(t, database)
	versions := "/api/v1/artifacts/" + plan.ID + "/versions/"
	want := map[string]string{"task": value}
	requireTaskAttribute(t, "writer's version", readVersionBlocks(t, reader, versions+"1?blocks=true"), "pull_request", pmdoc.BlockAttributeString, want)

	uploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(withPullRequest, "Update the dependency.", "Review the update.", 1))
	requireTaskAttribute(t, "reader's prose edit", readVersionBlocks(t, reader, versions+"2?blocks=true"), "pull_request", pmdoc.BlockAttributeString, want)

	notes := createIssueDocument(t, reader, issue, "notes.md", plain)
	refused := issueDocumentUpload(t, reader, issue, "notes.md", withPullRequest)
	expectRefusal(t, "reader introducing pull_request", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads attribute "pull_request" of typed block "plan_task" but cannot write it yet`)
	if version := dispatchRequest(t, reader, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("refused write left a version: %d %s", version.Code, version.Body.String())
	}

	stopReader()
	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	expectRefusal(t, "earlier reader", dispatchRequest(t, older, http.MethodGet, versions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", attribute.Since, attribute.Since-1))
	requireTaskAttribute(t, "earlier reader's existing plan", readVersionBlocks(t, older, "/api/v1/artifacts/"+notes.ID+"/versions/1?blocks=true"),
		"pull_request", pmdoc.BlockAttributeString, map[string]string{"task": ""})
}

//nolint:paralleltest // the writer swaps in the process-wide manifest of a future build.
func TestAVersionsBlocksCarryATasksAttestationTargets(t *testing.T) {
	const task = ":::plan_task{#build}\nBuild the parser.\n:::\n"
	const plain = task + "\n:::requirement{#goal}\nParse the file.\n:::\n\n:::plan_task{#verify steps=\"reviewer\"}\nReview the parser.\n:::\n"
	withTarget := func(ref string) string {
		return strings.Replace(plain, `#verify steps="reviewer"`, `#verify steps="reviewer" attests="`+ref+`"`, 1)
	}
	attribute := taskAttributeVersions(t, "attests")

	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
	writer, stopWriter := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, writer, "ACME")
	other := createIssueDocument(t, writer, issue, "other.md", task)
	planRef := "dispatch://" + issue + "/artifact/plan-md"
	theirTask := "dispatch://" + issue + "/artifact/" + other.Slug + "#b-build"
	expectRefusal(t, "attests naming a task in another document", issueDocumentUpload(t, writer, issue, "plan.md", withTarget(theirTask)),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"attests"`, theirTask, "its own document")
	wrongKind := planRef + "#b-goal"
	expectRefusal(t, "attests naming a requirement", issueDocumentUpload(t, writer, issue, "plan.md", withTarget(wrongKind)),
		http.StatusBadRequest, "INVALID_MARKDOWN", `"attests"`, wrongKind, "plan_task")
	localTask := planRef + "#b-build"
	plan := createIssueDocument(t, writer, issue, "plan.md", withTarget(localTask))
	stopWriter()
	restore()

	reader, stopReader := versionBlocksProcess(t, database)
	versions := "/api/v1/artifacts/" + plan.ID + "/versions/"
	want := map[string]string{"build": "", "verify": localTask}
	requireTaskAttribute(t, "writer's version", readVersionBlocks(t, reader, versions+"1?blocks=true"), "attests", pmdoc.BlockAttributeBlockList, want)
	uploadIssueDocument(t, reader, issue, "plan.md", strings.Replace(withTarget(localTask), "Review the parser.", "Review the parser and the tests.", 1))
	requireTaskAttribute(t, "reader's prose edit", readVersionBlocks(t, reader, versions+"2?blocks=true"), "attests", pmdoc.BlockAttributeBlockList, want)

	notes := createIssueDocument(t, reader, issue, "notes.md", plain)
	notesVersions := "/api/v1/artifacts/" + notes.ID + "/versions/"
	requireTaskAttribute(t, "plain plan", readVersionBlocks(t, reader, notesVersions+"1?blocks=true"), "attests", pmdoc.BlockAttributeBlockList,
		map[string]string{"build": "", "verify": ""})
	refused := issueDocumentUpload(t, reader, issue, "notes.md", withTarget("dispatch://"+issue+"/artifact/"+notes.Slug+"#b-build"))
	expectRefusal(t, "reader introducing attests", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads attribute "attests" of typed block "plan_task" but cannot write it yet`)
	if version := dispatchRequest(t, reader, http.MethodGet, notesVersions+"2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("refused write left a version: %d %s", version.Code, version.Body.String())
	}

	stopReader()
	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	expectRefusal(t, "earlier reader", dispatchRequest(t, older, http.MethodGet, versions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", attribute.Since, attribute.Since-1))
	requireTaskAttribute(t, "earlier reader's existing plan", readVersionBlocks(t, older, notesVersions+"1?blocks=true"),
		"attests", pmdoc.BlockAttributeBlockList, map[string]string{"build": "", "verify": ""})
}

// This build, at version V, creates no entry the manifest stages above V. Under its own manifest,
// with no other manifest swapped in, each write that introduces one is refused as an entry the build
// reads but may not create yet, and writes no version: an upload of a plan whose task gives an
// attribute of plan_task created only above V (400 INVALID_MARKDOWN), and an insert of a task whose
// needs names a task of another issue of the tree while needs is created into the tree only above V
// (400 INVALID_OP). An insert of a task whose needs names a task of its own document is taken, and
// the version it writes holds that needs. pmdoc's TestABuildAtThisVersionCreatesNoneOfTheStagedEntries
// holds every other kind of staged entry.
func TestThisBuildCreatesNoneOfTheStagedEntries(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	root := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{"project": "CORE", "title": "Composition root", "spec": "# Scope", "force": true}))
	child := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{"project": "CORE", "title": "First child", "spec": "# Scope", "force": true, "parent": root.Key}))
	const task = ":::plan_task{#build}\nBuild the part.\n:::\n"
	plan := createIssueDocument(t, handler, root.Key, "plan.md", task)
	childPlan := createIssueDocument(t, handler, child.Key, "plan.md", task)
	ownTask := "dispatch://" + root.Key + "/artifact/" + plan.Slug + "#b-build"
	childTask := "dispatch://" + child.Key + "/artifact/" + childPlan.Slug + "#b-build"
	versions := "/api/v1/artifacts/" + plan.ID + "/versions/"

	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	version := pmdoc.SchemaVersion()
	index := slices.IndexFunc(schema.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "plan_task" })
	if index < 0 {
		t.Fatal("this build's manifest declares no plan_task")
	}
	treeStaged := false
	for _, attribute := range schema.Types[index].Attributes {
		treeStaged = treeStaged || attribute.Name == "needs" && attribute.IssueTreeCreatableSince > version
		if attribute.CreatableSince <= version {
			continue
		}
		var value string
		switch attribute.Kind {
		case pmdoc.BlockAttributeBlockList:
			value = ownTask
		case pmdoc.BlockAttributeString:
			value = "acme/widgets#41"
		case pmdoc.BlockAttributeEnum:
			value = attribute.Choices[0]
		default:
			t.Fatalf("plan_task's %s, of kind %s, is created from %d, and this row has no value of that kind: give it one", attribute.Name, attribute.Kind, attribute.CreatableSince)
		}
		markdown := task + "\n:::plan_task{#verify " + attribute.Name + "=\"" + value + "\"}\nReview the part.\n:::\n"
		expectRefusal(t, "this build introducing "+attribute.Name, issueDocumentUpload(t, handler, root.Key, "plan.md", markdown), http.StatusBadRequest,
			"INVALID_MARKDOWN", `this Dispatch build reads attribute "`+attribute.Name+`" of typed block "plan_task" but cannot write it yet`)
	}
	insertNeed := func(need string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": ":::plan_task{#after-build needs=\"" + need + "\"}\nUse the build.\n:::\n"}},
		}, "alice")
	}
	if treeStaged {
		expectRefusal(t, "this build introducing a needs into another issue of the tree", insertNeed(childTask), http.StatusBadRequest,
			"INVALID_OP", childTask, "this Dispatch build reads but cannot introduce needs into other issues")
	}
	if version := dispatchRequest(t, handler, http.MethodGet, versions+"2", nil, "alice"); version.Code != http.StatusNotFound {
		t.Fatalf("the refused writes left a version: %d %s", version.Code, version.Body.String())
	}
	if taken := insertNeed(ownTask); taken.Code != http.StatusOK {
		t.Fatalf("this build introducing a needs into its own document: status=%d body=%s, want 200", taken.Code, taken.Body.String())
	}
	requireTaskAttribute(t, "the version the own needs wrote", readVersionBlocks(t, handler, versions+"2?blocks=true"), "needs",
		pmdoc.BlockAttributeBlockList, map[string]string{"build": "", "after-build": ownTask})
}

// This build creates plan_task's issue (pmdoc/schema/blocks.json), so under its own manifest, with
// no other manifest swapped in, a new version of a plan whose task names no issue puts issue into
// it, a write into a document that holds none, and the write is taken; the version it wrote lists
// the task's issue as the issue scalar it names.
func TestThisBuildWritesATasksIssueIntoAPlanThatHoldsNone(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "ACME")
	if child := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": "Build the parser"}, "alice"); child.Code != http.StatusCreated {
		t.Fatalf("create %s's child: status=%d body=%s", issue, child.Code, child.Body.String())
	}
	plan := createIssueDocument(t, handler, issue, "plan.md", ":::plan_task{#child steps=\"implementer\"}\nBuild the parser.\n:::\n")
	if written := issueDocumentUpload(t, handler, issue, "plan.md", qualifiedIssuePlan); written.Code != http.StatusCreated {
		t.Fatalf("this build putting issue into a plan that holds none: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
	version := readVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	requireTaskAttribute(t, "version 2 of the plan", version, "issue", pmdoc.BlockAttributeIssue, map[string]string{"child": "dispatch://ACME-2"})
}

// A later unrelated schema raise must defer the writers this build stages, in stored nodes as
// well as the file. The store here is raised one version above this build's, with plan_task's
// issue and plan_role staged one version further, as that release's migration would leave them.
// Install reads those real nodes, and that release's document writes must keep refusing both,
// while the elements this build creates stay creatable there.
//
//nolint:paralleltest // it installs the schema read from a real store.
func TestAnUnrelatedSchemaRaiseKeepsIssueStaged(t *testing.T) {
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(pmdoc.SchemaJSON())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
	ctx := context.Background()
	raisedVersion := pmdoc.BuiltSchemaVersion() + 1
	deferredVersion := raisedVersion + 1
	// The elements this build creates, which the unrelated raise must leave creatable.
	created := map[pmdoc.Element]pmdoc.BlockElementVersions{}
	for _, element := range []pmdoc.Element{
		{Kind: pmdoc.AttributeElement, Block: "check", Name: "ci_repo"},
		{Kind: pmdoc.AttributeElement, Block: "check", Name: "branches"},
		{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "size"},
	} {
		versions, declared := element.Versions()
		if !declared || versions.CreatableSince > pmdoc.BuiltSchemaVersion() {
			t.Fatalf("%s is not created by this build: %+v, %t", element, versions, declared)
		}
		created[element] = versions
	}
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
update graph_nodes set attributes = jsonb_set(attributes, '{version}', '%[1]d') where kind = 'supertag' and attributes->>'block_type' = 'true';
update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', '%[2]d') where (kind, id) in (('attribute', 'plan_task/issue'), ('supertag', 'plan_role'));
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'version', 'value', '%[1]d', now(), '{"kind":"system","id":"unrelated-schema-test"}'::jsonb, 0, null, true
from graph_nodes where kind = 'supertag' and attributes->>'block_type' = 'true';
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '%[2]d', now(), '{"kind":"system","id":"unrelated-schema-test"}'::jsonb, 0, null, true
from graph_nodes where (kind, id) in (('attribute', 'plan_task/issue'), ('supertag', 'plan_role'));
`, raisedVersion, deferredVersion)); err != nil {
		t.Fatal(err)
	}
	schema, err := schemanodes.Read(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if schema.Version != raisedVersion {
		t.Fatalf("stored schema version = %d, want the unrelated raise's %d", schema.Version, raisedVersion)
	}
	if err := pmdoc.Install(schema); err != nil {
		t.Fatal(err)
	}
	for _, element := range []pmdoc.Element{
		{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "issue"},
		{Kind: pmdoc.TypedBlockElement, Name: "plan_role"},
	} {
		if versions, ok := element.Versions(); !ok || versions.CreatableSince != deferredVersion {
			t.Fatalf("store installation activated %s: %+v, %t", element, versions, ok)
		}
	}
	for element, want := range created {
		if versions, ok := element.Versions(); !ok || versions != want {
			t.Fatalf("store installation restaged %s: %+v, %t; want %+v", element, versions, ok, want)
		}
	}
	var own pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &own); err != nil {
		t.Fatal(err)
	}
	schema.Nodes, schema.Marks = own.Nodes, own.Marks
	// The unrelated release reads the raised version and defers the elements still staged there.
	// Its manifest comes from the real stored schema, not a hand-built response, and it is
	// installed as that build's own (pmdoctest.UseBlockSchema), so GET /api/v1/schema/blocks
	// serves it too: UseManifestForTest would keep serving the capped one Install left.
	pmdoctest.UseBlockSchema(t, schema)
	handler, _ := versionBlocksProcess(t, database)
	_, body := readBlockSchemaRoute(t, handler)
	var served pmdoc.BlockSchema
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatal(err)
	}
	if served.Version != raisedVersion {
		t.Fatalf("served version = %d, want the unrelated raise's %d", served.Version, raisedVersion)
	}
	for _, typ := range served.Types {
		if typ.Name != "plan_task" {
			continue
		}
		attribute, ok := typ.Attributes.Lookup("issue")
		if !ok || attribute.Kind != pmdoc.BlockAttributeIssue || attribute.Since != 17 || attribute.CreatableSince != deferredVersion {
			t.Fatalf("unrelated raise lost staging: %+v, %t", attribute, ok)
		}
	}
	issue := createPlainIssue(t, handler, "ACME")
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{"name": "plan.md", "content": qualifiedIssuePlan}, "alice")
	expectRefusal(t, "unrelated release introducing issue", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `cannot write it yet`)
	refusedRole := dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{"name": "role.md", "content": ":::plan_role{#prober type=\"testing\" model=\"m\"}\nProbe it.\n:::\n"}, "alice")
	expectRefusal(t, "unrelated release introducing plan_role", refusedRole, http.StatusBadRequest, "INVALID_MARKDOWN", `cannot write it yet`)
	createIssueDocument(t, handler, issue, "legacy.md", ":::plan_task{#build steps=\"implementer\"}\nBuild.\n:::\n")
	createIssueDocument(t, handler, issue, "ci.md", ":::check{#ci ci_repo=\"acme/parser\" branches=\"legion/ACME-1\"}\nCI.\n:::\n")
	createIssueDocument(t, handler, issue, "sized.md", ":::plan_task{#build size=\"90\"}\nBuild it.\n:::\n")
}

// An unrelated raise of the store's schema keeps the creation version: a store whose block types a
// later migration raised to the version after this build's keeps each of the four widened types'
// content_versions entry read and created from this build's version, as the migrations left it,
// and is read and installed, both at this build's version (Install) and as the build's own at the
// raised version, each creating the shape. An API write that puts a list into a requirement of a
// new document is written, as a paragraph-only one is.
//
//nolint:paralleltest // it installs the schema read from a real store.
func TestAnUnrelatedSchemaRaiseKeepsTheCreationVersion(t *testing.T) {
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(pmdoc.SchemaJSON())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
	ctx := context.Background()
	raised := pmdoc.BuiltSchemaVersion() + 1
	if tag, err := database.Pool.Exec(ctx, `
		update graph_nodes set attributes = attributes || jsonb_build_object('version', $2::int)
		where kind = $1 and state = 'live' and coalesce((attributes->>'block_type')::boolean, false)
	`, schemanodes.KindSupertag, raised); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("raise every block type to version %d: %v, %v", raised, tag, err)
	}
	schema, err := schemanodes.Read(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if schema.Version != raised {
		t.Fatalf("stored schema version = %d, want %d", schema.Version, raised)
	}
	created := pmdoc.BuiltSchemaVersion()
	widened := map[string]bool{"requirement": false, "check": false, "plan_task": false, "reading": false}
	for _, typ := range schema.Types {
		if _, listed := widened[typ.Name]; !listed {
			continue
		}
		entry, ok := typ.ContentVersions[string(pmdoc.BlockContentBlocks)]
		if !ok || entry.Since != created || entry.CreatableSince == nil || *entry.CreatableSince != created {
			t.Errorf("the raised store holds %s's content_versions %+v, want block+ read and created from %d", typ.Name, typ.ContentVersions, created)
		}
		widened[typ.Name] = true
	}
	for name, read := range widened {
		if !read {
			t.Errorf("the raised store holds no type %s", name)
		}
	}
	element := pmdoc.Element{Kind: pmdoc.ContentElement, Block: "requirement", Name: string(pmdoc.BlockContentBlocks)}
	if err := pmdoc.Install(schema); err != nil {
		t.Fatal(err)
	}
	if !pmdoc.ContentCreatable(element) {
		t.Fatalf("the install of the raised store at version %d makes %s uncreatable", pmdoc.SchemaVersion(), element)
	}
	var own pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &own); err != nil {
		t.Fatal(err)
	}
	schema.Nodes, schema.Marks = own.Nodes, own.Marks
	pmdoctest.UseBlockSchema(t, schema)
	if pmdoc.SchemaVersion() != raised || !pmdoc.ContentCreatable(element) {
		t.Fatalf("the raised store installed as the build's own = version %d, %s creatable %t; want version %d and creatable",
			pmdoc.SchemaVersion(), element, pmdoc.ContentCreatable(element), raised)
	}
	handler, _ := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, handler, "ACME")
	createIssueDocument(t, handler, issue, "rules.md", ":::requirement{#r1}\nThe rule.\n\n- late-requirement-1\n:::\n")
	createIssueDocument(t, handler, issue, "plain.md", ":::requirement{#r1}\nThe rule.\n:::\n")
}
