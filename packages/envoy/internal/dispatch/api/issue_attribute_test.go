//go:build testhooks

package api

//ci:reads packages/contracts/fixtures/dispatch-version-blocks/* TestAVersionsBlocksCarryTheIssueOfATaskBlock

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const qualifiedIssuePlan = ":::plan_task{#child steps=\"implementer\" issue=\"dispatch://ACME-2\"}\nBuild the parser.\n:::\n"

// The fixture is an actual handler response, recorded only by -update, as the owner and parent
// fixtures are. Each service stops before a different build's manifest is installed.
func TestAVersionsBlocksCarryTheIssueOfATaskBlock(t *testing.T) {
	// Not parallel: each process installs its build's process-wide manifest.
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restoreWriter, err := pmdoc.UseManifestForTest(manifestAsOf(t, 18))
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

	restoreReader, err := pmdoc.UseManifestForTest(manifestAsOf(t, 17))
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

	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, 16))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	newer := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	expectRefusal(t, "older reader", newer, http.StatusConflict, "DOC_NEWER_CONTENT")
	// The refusal names the declared schema, not issue, so a plan without issue must still read:
	// only issue lifts this document above the older build's schema.
	if control := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plain.ID+"/versions/1?blocks=true", nil, "alice"); control.Code != http.StatusOK {
		t.Fatalf("older reader refused a plan without issue: %d %s", control.Code, control.Body.String())
	}
	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-issue.json", read.Body.Bytes(), sameVersionRead)
}

// A different schema release must defer unactivated issue writers, in stored nodes as well as
// the file. Install reads those real nodes, and actual document writes must keep refusing it.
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
	if _, err := database.Pool.Exec(ctx, `
update graph_nodes set attributes = jsonb_set(attributes, '{version}', '18') where kind = 'supertag' and attributes->>'block_type' = 'true';
update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', '19') where (kind, id) in (('attribute', 'plan_task/issue'), ('attribute', 'check/ci_repo'), ('supertag', 'plan_role'));
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'version', 'value', '18', now(), '{"kind":"system","id":"unrelated-schema-test"}'::jsonb, 0, null, true
from graph_nodes where kind = 'supertag' and attributes->>'block_type' = 'true';
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '19', now(), '{"kind":"system","id":"unrelated-schema-test"}'::jsonb, 0, null, true
from graph_nodes where (kind, id) in (('attribute', 'plan_task/issue'), ('attribute', 'check/ci_repo'), ('supertag', 'plan_role'));
`); err != nil {
		t.Fatal(err)
	}
	schema, err := schemanodes.Read(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if schema.Version != 18 {
		t.Fatalf("stored schema version = %d", schema.Version)
	}
	if err := pmdoc.Install(schema); err != nil {
		t.Fatal(err)
	}
	if versions, ok := (pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "issue"}).Versions(); !ok || versions.CreatableSince != 19 {
		t.Fatalf("store installation activated issue: %+v, %t", versions, ok)
	}
	var own pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &own); err != nil {
		t.Fatal(err)
	}
	schema.Nodes, schema.Marks = own.Nodes, own.Marks
	// This process models that unrelated release, which reads version 18 but creates issue only
	// at 19. Its manifest comes from the real stored schema, not a hand-built response, and it is
	// installed as that build's own (pmdoctest.UseBlockSchema), so GET /api/v1/schema/blocks
	// serves it too: UseManifestForTest would keep serving the capped one Install left.
	pmdoctest.UseBlockSchema(t, schema)
	handler, _ := versionBlocksProcess(t, database)
	_, body := readBlockSchemaRoute(t, handler)
	var served pmdoc.BlockSchema
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatal(err)
	}
	if served.Version != 18 {
		t.Fatalf("served version = %d", served.Version)
	}
	for _, typ := range served.Types {
		if typ.Name != "plan_task" {
			continue
		}
		attribute, ok := typ.Attributes.Lookup("issue")
		if !ok || attribute.Kind != pmdoc.BlockAttributeIssue || attribute.Since != 17 || attribute.CreatableSince != 19 {
			t.Fatalf("unrelated raise lost staging: %+v, %t", attribute, ok)
		}
	}
	issue := createPlainIssue(t, handler, "ACME")
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := dispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{"name": "plan.md", "content": qualifiedIssuePlan}, "alice")
	expectRefusal(t, "unrelated release introducing issue", refused, http.StatusBadRequest, "INVALID_MARKDOWN", `cannot write it yet`)
	createIssueDocument(t, handler, issue, "legacy.md", ":::plan_task{#build steps=\"implementer\"}\nBuild.\n:::\n")
}
