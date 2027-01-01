//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func WriteTaskApprovalSpec(t *testing.T, rig TaskWorkflowRig, issue apitest.TourIssue, number int, words string) {
	t.Helper()
	body := ":::requirement{#limit}\n" + words + "\n:::\n"
	written := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue.Key, "spec.md", body)
	if written.Artifact.ID != issue.Document || written.Version.Number != number {
		t.Fatalf("write %s Spec v%d: got %s v%d, want document %s", issue.Key, number, written.Artifact.ID, written.Version.Number, issue.Document)
	}
	AwaitSettled(t, rig.Database, issue.Document)
}
