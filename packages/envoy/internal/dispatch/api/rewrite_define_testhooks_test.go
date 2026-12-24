//go:build testhooks

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A person's Rewrite of a decision block whose document a newer build wrote an element into fails
// with the document's own refusal (409 DOC_NEWER_CONTENT), in the words the edit route answers it
// with, and the block keeps its question: the person is told to try again rather than that
// Dispatch could not write the rewrite. Writing that element is docs.InjectUnknownElementForTest,
// which only the testhooks build declares.
func TestARewriteOfADocumentANewerBuildWroteFailsWithTheDocumentsWords(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.uploadBlock(rewriteDocument("Wait."))
	original := rig.question(id)
	var document string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select block_artifact_id::text from asks where id = $1::uuid`, id).Scan(&document); err != nil {
		t.Fatalf("read the decision block's document: %v", err)
	}
	if err := rig.served.deps.Docs.(*docs.Service).InjectUnknownElementForTest(context.Background(), document); err != nil {
		t.Fatalf("write an element this build does not know: %v", err)
	}
	rig.rewrite(id)
	reason := rig.waitRewrite(id, model.RewriteFailed)
	if !strings.Contains(reason, "Try again in one minute. Do not replace or rebuild the document") || !strings.Contains(reason, docs.UnknownElementForTest) {
		t.Fatalf("the failed rewrite's reason is %q, want the document's own DOC_NEWER_CONTENT words naming the element", reason)
	}
	if got := rig.question(id); got != original {
		t.Fatalf("the block asks %q after a rewrite that was not applied", got)
	}
}
