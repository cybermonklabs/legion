//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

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
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "issue"; the version declares schema version %d, and this build reads schema version %d and below`, versions.Since, versions.Since-1))
	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-issue.json", read.Body.Bytes(), sameVersionRead)
	requireCommittedFixture(t, versionBlocksFixtures, "older-build-issue-newer-content.json", newer.Body.Bytes(), func(fixture, answer []byte) bool {
		var a, b any
		return json.Unmarshal(fixture, &a) == nil && json.Unmarshal(answer, &b) == nil && reflect.DeepEqual(a, b)
	})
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
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "pull_request"; the version declares schema version %d, and this build reads schema version %d and below`, attribute.Since, attribute.Since-1))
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

	// The reader is the build just before attests becomes creatable: it reads attests but cannot
	// write it.
	restoreReader, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.CreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreReader)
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
	restoreReader()
	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, attribute.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	expectRefusal(t, "earlier reader", dispatchRequest(t, older, http.MethodGet, versions+"1?blocks=true", nil, "alice"),
		http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "attests"; the version declares schema version %d, and this build reads schema version %d and below`, attribute.Since, attribute.Since-1))
	requireTaskAttribute(t, "earlier reader's existing plan", readVersionBlocks(t, older, notesVersions+"1?blocks=true"),
		"attests", pmdoc.BlockAttributeBlockList, map[string]string{"build": "", "verify": ""})
}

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

//nolint:paralleltest // each process installs its build's process-wide manifest.
func TestStagedTaskAttributesPassFromTheBuildBeforeThisOneToTheNext(t *testing.T) {
	const plain = ":::plan_task{#build}\nBuild the parser.\n:::\n\n:::plan_task{#check}\nCheck the parser.\n:::\n"
	built := pmdoc.BuiltSchemaVersion()
	type attribute struct {
		name, value string
		kind        pmdoc.BlockAttributeKind
	}
	staged := func(document string) []attribute {
		return []attribute{
			{"attests", "dispatch://ACME-1/artifact/" + document + "#b-build", pmdoc.BlockAttributeBlockList},
			{"fixes_defect", "13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c", pmdoc.BlockAttributeString},
			{"role", "tester", pmdoc.BlockAttributeString},
			{"agent", "parser-checks", pmdoc.BlockAttributeString},
			{"model", "sonnet", pmdoc.BlockAttributeString},
		}
	}
	with := func(attributes ...attribute) string {
		var written strings.Builder
		for _, each := range attributes {
			fmt.Fprintf(&written, " %s=%q", each.name, each.value)
		}
		return strings.Replace(plain, "#check", "#check"+written.String(), 1)
	}
	for _, each := range staged("plan-md") {
		if versions := taskAttributeVersions(t, each.name); versions.CreatableSince != built+1 {
			t.Errorf("%s is created from %d, want the version after this build's %d", each.name, versions.CreatableSince, built)
		}
	}

	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	serve := func(manifest []byte) (http.Handler, func()) {
		t.Helper()
		restore, err := pmdoc.UseManifestForTest(manifest)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, restore)
		handler, stop := versionBlocksProcess(t, database)
		return handler, func() { stop(); restore() }
	}
	holds := func(handler http.Handler, what, artifactID string, version int, attributes []attribute) {
		t.Helper()
		answer := readVersionBlocks(t, handler, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", artifactID, version))
		for _, each := range attributes {
			requireTaskAttribute(t, what, answer, each.name, each.kind, map[string]string{"build": "", "check": each.value})
		}
	}

	before, stop := serve(pmdoctest.BeforeLinkedImagesManifest(t))
	issue := createPlainIssue(t, before, "ACME")
	planned := staged("plan-md")
	plan := createIssueDocument(t, before, issue, "plan.md", with(planned...))
	stop()

	this, stop := serve(manifestAsOf(t, built))
	holds(this, "this build reads the plan", plan.ID, 1, planned)
	uploadIssueDocument(t, this, issue, "plan.md", with(planned...))
	holds(this, "this build's upload of the same text", plan.ID, 2, planned)
	markdown := func(version int) string {
		return readVersionBlocks(t, this, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", plan.ID, version)).Markdown
	}
	if stored, again := markdown(1), markdown(2); again != stored {
		t.Errorf("this build's upload of the same text stored\n%s\nwant what the build before stored\n%s", again, stored)
	}
	editToVersion(t, this, plan.ID, 3, map[string]any{"op": "replace", "find": "Check the parser.", "with": "Check the parser and its tests."})
	holds(this, "this build's edit of the task's text", plan.ID, 3, planned)
	editToVersion(t, this, plan.ID, 4, map[string]any{"op": "replace", "find": "Build the parser.", "with": "Build the parser first."})
	holds(this, "this build's edit of another block", plan.ID, 4, planned)
	task := func(own attribute) map[string]any {
		return map[string]any{"op": "insert", "after": "end", "markdown": fmt.Sprintf(":::plan_task{#more %s=%q}\nMeasure the parser.\n:::\n", own.name, own.value)}
	}
	edit := func(handler http.Handler, artifactID string, op map[string]any) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{"ops": []map[string]any{op}}, "alice")
	}
	notes := map[string]string{}
	for _, each := range staged("") {
		name := strings.ReplaceAll(each.name, "_", "-") + ".md"
		note := createIssueDocument(t, this, issue, name, plain)
		notes[each.name] = note.ID
		for _, own := range staged(note.Slug) {
			if own.name == each.name {
				reads := fmt.Sprintf(`this Dispatch build reads attribute %q of typed block "plan_task" but cannot write it yet`, own.name)
				from := fmt.Sprintf("once Dispatch serves block schema version %d", built+1)
				expectRefusal(t, "this build giving a task "+own.name, issueDocumentUpload(t, this, issue, name, with(own)),
					http.StatusBadRequest, "INVALID_MARKDOWN", reads, from)
				expectRefusal(t, "this build inserting a task with "+own.name, edit(this, note.ID, task(own)),
					http.StatusBadRequest, "INVALID_OP", reads, from)
			}
		}
		if version := dispatchRequest(t, this, http.MethodGet, "/api/v1/artifacts/"+note.ID+"/versions/2", nil, "alice"); version.Code != http.StatusNotFound {
			t.Fatalf("the refused %s left a version: %d %s", each.name, version.Code, version.Body.String())
		}
	}
	stop()

	next, stop := serve(manifestAsOf(t, built+1))
	for name, id := range notes {
		file := strings.ReplaceAll(name, "_", "-")
		for _, own := range staged(file + "-md") {
			if own.name == name {
				uploadIssueDocument(t, next, issue, file+".md", with(own))
				holds(next, "the next build gives a task "+name, id, 2, []attribute{own})
				editToVersion(t, next, id, 3, task(own))
				requireTaskAttribute(t, "the next build inserts a task with "+name, readVersionBlocks(t, next, "/api/v1/artifacts/"+id+"/versions/3?blocks=true"),
					own.name, own.kind, map[string]string{"build": "", "check": own.value, "more": own.value})
			}
		}
	}
	holds(next, "the next build reads the plan", plan.ID, 4, planned)
	stop()

	before, _ = serve(pmdoctest.BeforeLinkedImagesManifest(t))
	editToVersion(t, before, plan.ID, 5, map[string]any{"op": "replace", "find": "Build the parser first.", "with": "Build the parser."})
	holds(before, "the build before this one after both", plan.ID, 5, planned)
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
