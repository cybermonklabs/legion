//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest"
)

// A schema install changes the ETag of an unchanged comment list, so neither a kept list answer
// nor a client's copy answers a list drawn under the previous schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACommentListAfterASchemaInstallAnswersANewETag(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "A list after an install", "Spec.\n")
	target := "/api/v1/issues/" + issue.Key + "/comments"
	if response := apitest.SessionRequest(t, handler, http.MethodPost, target, map[string]any{"body": ":::callout{#c1}\nInside the callout.\n:::\n", "actor": apitest.SessionActor()}); response.Code >= http.StatusMultipleChoices {
		t.Fatalf("post the comment: status=%d body=%s, want it written", response.Code, response.Body.String())
	}
	before := apitest.ListETagOf(t, apitest.SessionRequest(t, handler, http.MethodGet, target, nil), "the comment list before the install")
	if again := apitest.ListETagOf(t, apitest.SessionRequest(t, handler, http.MethodGet, target, nil), "the comment list read again"); again != before {
		t.Fatalf("an unchanged comment list answered ETag %s, then %s, want the same", before, again)
	}
	formatted := func() string {
		return testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true}).Body.String()
	}
	if held := formatted(); !strings.Contains(held, `"callout"`) || strings.Contains(held, `"kind":"note"`) {
		t.Fatalf("the formatted comment list before the install reads %s, want the callout with no kind", held)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes a callout's kind creatable: %v", err)
	}
	if after := apitest.ListETagOf(t, apitest.SessionRequest(t, handler, http.MethodGet, target, nil), "the comment list after the install"); after == before {
		t.Errorf("the comment list after the install answered the ETag %s it answered before it", after)
	}
	if after := formatted(); !strings.Contains(after, `"kind":"note"`) {
		t.Errorf("the formatted comment list after the install reads %s, want the callout with the kind of the installed schema", after)
	}
}
