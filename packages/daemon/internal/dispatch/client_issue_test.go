package dispatch

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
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
	child := document.Blocks[slices.IndexFunc(document.Blocks, func(block DocumentBlock) bool { return block.Type == "plan_task" })]
	if child.ID != "child" || child.Attributes["issue"] != "dispatch://ACME-2" || child.Text != "Build the parser." || child.Attributes["steps"] != "implementer" {
		t.Fatalf("client lost qualified source or older fields: %+v", child)
	}
}
