package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const qualifiedIssuePlan = ":::plan_task{#child steps=\"implementer\" issue=\"dispatch://ACME-2\"}\nBuild the parser.\n:::\n"

func taskAttributeVersions(t *testing.T, name string) pmdoc.BlockElementVersions {
	t.Helper()
	attribute := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: name}
	versions, declared := attribute.Versions()
	if !declared {
		t.Fatalf("the manifest declares no %s", attribute)
	}
	return versions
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
