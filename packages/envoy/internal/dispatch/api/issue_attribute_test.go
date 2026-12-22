package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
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
func TestAVersionsBlocksCarryTheIssueOfATaskBlock(t *testing.T) {
	// Not parallel: each process installs its build's process-wide manifest.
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

func TestAVersionsBlocksCarryATasksPullRequest(t *testing.T) {
	// Not parallel: each process installs its build's process-wide manifest. The writer is the
	// build that creates pull_request and the reader the release before it, which reads it.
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

	restoreReader, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.CreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreReader)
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
	restoreReader()
	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	expectRefusal(t, "earlier reader", dispatchRequest(t, older, http.MethodGet, versions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT", fmt.Sprintf("the version declares schema version %d", attribute.Since))
	requireTaskAttribute(t, "earlier reader's existing plan", readVersionBlocks(t, older, "/api/v1/artifacts/"+notes.ID+"/versions/1?blocks=true"),
		"pull_request", pmdoc.BlockAttributeString, map[string]string{"task": ""})
}

func TestAVersionsBlocksCarryATasksAttestationTargets(t *testing.T) {
	// Not parallel: the writer swaps in the process-wide manifest of a future build.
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
		http.StatusConflict, "DOC_NEWER_CONTENT", fmt.Sprintf("the version declares schema version %d", attribute.Since))
	requireTaskAttribute(t, "earlier reader's existing plan", readVersionBlocks(t, older, notesVersions+"1?blocks=true"),
		"attests", pmdoc.BlockAttributeBlockList, map[string]string{"build": "", "verify": ""})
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

// This build creates plan_task's pull_request (pmdoc/schema/blocks.json), so under its own manifest,
// with no other manifest swapped in, a new version of a plan whose task names no pull request puts
// one into it, a write into a document that holds none, and the write is taken; the version it
// wrote lists the task's pull request as the string it names.
func TestThisBuildWritesATasksPullRequestIntoAPlanThatHoldsNone(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "ACME")
	const plain = ":::plan_task{#update steps=\"reviewer acceptance:owner\"}\nReview and merge the dependency update.\n:::\n"
	plan := createIssueDocument(t, handler, issue, "plan.md", plain)
	withPullRequest := strings.Replace(plain, "#update", `#update pull_request="acme/widgets#41"`, 1)
	if written := issueDocumentUpload(t, handler, issue, "plan.md", withPullRequest); written.Code != http.StatusCreated {
		t.Fatalf("this build putting pull_request into a plan that holds none: status=%d body=%s, want 201", written.Code, written.Body.String())
	}
	version := readVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	requireTaskAttribute(t, "version 2 of the plan", version, "pull_request", pmdoc.BlockAttributeString, map[string]string{"update": "acme/widgets#41"})
}

// A later unrelated schema raise must defer the writers this build stages, in stored nodes as
// well as the file. The store here is raised one version above this build's, with plan_task's
// issue and plan_role staged one version further, as that release's migration would leave them.
// Install reads those real nodes, and that release's document writes must keep refusing both,
// while the elements this build creates stay creatable there.
func TestAnUnrelatedSchemaRaiseKeepsIssueStaged(t *testing.T) {
	// Not parallel: it installs the schema read from a real store.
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
