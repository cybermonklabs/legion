package api

import (
	"context"
	"encoding/json"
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
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "issue"}.Versions()
	if !declared {
		t.Fatal("the manifest declares no plan_task.issue")
	}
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
	expectRefusal(t, "older reader", newer, http.StatusConflict, "DOC_NEWER_CONTENT", "issue")
	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-issue.json", read.Body.Bytes(), sameVersionRead)
	requireCommittedFixture(t, versionBlocksFixtures, "older-build-issue-newer-content.json", newer.Body.Bytes(), func(fixture, answer []byte) bool {
		var a, b any
		return json.Unmarshal(fixture, &a) == nil && json.Unmarshal(answer, &b) == nil && reflect.DeepEqual(a, b)
	})
}

// A later unrelated schema raise must defer unactivated issue writers, in stored nodes as well as
// the file: this build's raise to 19, whose migration 20261219150000 moves issue's creatable_since
// to 20. Install reads those real nodes, and actual document writes must keep refusing it.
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
	schema, err := schemanodes.Read(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if schema.Version != 19 {
		t.Fatalf("stored schema version = %d", schema.Version)
	}
	if err := pmdoc.Install(schema); err != nil {
		t.Fatal(err)
	}
	if versions, ok := (pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "issue"}).Versions(); !ok || versions.CreatableSince != 20 {
		t.Fatalf("store installation activated issue: %+v, %t", versions, ok)
	}
	var own pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &own); err != nil {
		t.Fatal(err)
	}
	schema.Nodes, schema.Marks = own.Nodes, own.Marks
	// This process serves the real stored schema, which reads version 19 but creates issue only at
	// 20, not a hand-built response, installed as the build's own (pmdoctest.UseBlockSchema), so
	// GET /api/v1/schema/blocks serves it too: UseManifestForTest would keep serving the capped one
	// Install left.
	pmdoctest.UseBlockSchema(t, schema)
	handler, _ := versionBlocksProcess(t, database)
	_, body := readBlockSchemaRoute(t, handler)
	var served pmdoc.BlockSchema
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatal(err)
	}
	if served.Version != 19 {
		t.Fatalf("served version = %d", served.Version)
	}
	for _, typ := range served.Types {
		if typ.Name != "plan_task" {
			continue
		}
		attribute, ok := typ.Attributes.Lookup("issue")
		if !ok || attribute.Kind != pmdoc.BlockAttributeIssue || attribute.Since != 17 || attribute.CreatableSince != 20 {
			t.Fatalf("unrelated raise lost staging: %+v, %t", attribute, ok)
		}
	}
	issue := createPlainIssue(t, handler, "ACME")
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{"name": "plan.md", "content": qualifiedIssuePlan}, "alice")
	expectRefusal(t, "unrelated release introducing issue", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `cannot write it yet`)
	createIssueDocument(t, handler, issue, "legacy.md", ":::plan_task{#build steps=\"implementer\"}\nBuild.\n:::\n")
}

// An unrelated raise of the store's schema keeps the content capability uncreatable: a store whose
// block types a later migration raised to the version after this build's, with requirement's
// content_versions entry still null, is read and installed, both at this build's version (Install)
// and as the build's own at the raised version, and an API write that puts a list into a
// requirement of a new document is refused, 400 INVALID_MARKDOWN, while a paragraph-only one is
// written.
func TestAnUnrelatedSchemaRaiseKeepsTheContentCapabilityUncreatable(t *testing.T) {
	// Not parallel: it installs the schema read from a real store.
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
	element := pmdoc.Element{Kind: pmdoc.ContentElement, Block: "requirement", Name: string(pmdoc.BlockContentBlocks)}
	for _, typ := range schema.Types {
		if typ.Name != element.Block {
			continue
		}
		if entry, ok := typ.ContentVersions[element.Name]; !ok || entry.Since != 19 || entry.CreatableSince != nil {
			t.Fatalf("the raised store holds requirement's content_versions %+v, want block+ read from 19 and created by none", typ.ContentVersions)
		}
	}
	if err := pmdoc.Install(schema); err != nil {
		t.Fatal(err)
	}
	if pmdoc.ContentCreatable(element) {
		t.Fatalf("the install of the raised store at version %d makes %s creatable", pmdoc.SchemaVersion(), element)
	}
	var own pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &own); err != nil {
		t.Fatal(err)
	}
	schema.Nodes, schema.Marks = own.Nodes, own.Marks
	pmdoctest.UseBlockSchema(t, schema)
	if pmdoc.SchemaVersion() != raised || pmdoc.ContentCreatable(element) {
		t.Fatalf("the raised store installed as the build's own = version %d, %s creatable %t; want version %d and not creatable",
			pmdoc.SchemaVersion(), element, pmdoc.ContentCreatable(element), raised)
	}
	handler, _ := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, handler, "ACME")
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := dispatchRequest(t, handler, http.MethodPost, artifacts,
		map[string]any{"name": "rules.md", "content": ":::requirement{#r1}\nThe rule.\n\n- late-requirement-1\n:::\n"}, "alice")
	expectRefusal(t, "an unrelated raise introducing a list in a requirement", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		"this Dispatch build reads "+element.String()+" but cannot write it yet")
	createIssueDocument(t, handler, issue, "plain.md", ":::requirement{#r1}\nThe rule.\n:::\n")
}
