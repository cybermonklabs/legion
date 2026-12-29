package dispatch

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

func TestPlanDocumentKeepsQualifiedWorkflowBinding(t *testing.T) {
	t.Parallel()
	body := versionBlocksFixture(t, "plan-with-issue.json")
	if got, want := fixtureAttribute(t, body, "issue"), (map[string]string{"child": "issue dispatch://ACME-2"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("fixture issue = %v, want %v", got, want)
	}
	document, err := New(servingVersion(t, http.StatusOK, body).URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).PlanDocument(context.Background(), "plan-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	blocks := make([]plan.Block, len(document.Blocks))
	for i, block := range document.Blocks {
		blocks[i] = plan.Block(block)
	}
	read, err := plan.FromBlocks("plan-1", DocumentRef(document.IssueKey, false, "plan-md"), document.Version, blocks)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Tasks) != 1 || read.Tasks[0].ID != "child" || read.Tasks[0].IssueRef != "dispatch://ACME-2" || read.Tasks[0].Text != "Build the parser." || len(read.Tasks[0].Steps) != 1 || read.Tasks[0].Steps[0].Role != "implementer" {
		t.Fatalf("client lost qualified source or older fields: %+v", read)
	}
	refusals := plan.Supported(read, plan.Deployment{Roles: plan.BuiltinRoles()})
	if !slices.ContainsFunc(refusals, func(refusal plan.Refusal) bool {
		return strings.Contains(refusal.Reason, "dispatch://ACME-2")
	}) {
		t.Fatalf("reader activated an unsupported binding: %+v", refusals)
	}
}
