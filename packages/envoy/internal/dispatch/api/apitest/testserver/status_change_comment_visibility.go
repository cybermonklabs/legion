//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func StoreLegacyStatusComment(t *testing.T, rig *PrivateProjectRig, parent, body string) string {
	t.Helper()
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, ledger := rig.Deps.Docs.Join(t.Context(), tx)
	defer ledger.Discard()
	if err := issuekit.LockPatchOwnersForTest(t.Context(), tx, parent); err != nil {
		t.Fatal(err)
	}
	event, _, err := api.ServerQueueIssueCommentForTest(rig.Served, t.Context(), tx, ledger, core.IssueOwnerForTest(parent), core.ParentStatusRuleActorForTest, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	payload, ok := event.Payload.(model.CommentEventPayload)
	if !ok || payload.ID == "" {
		t.Fatalf("earlier comment has no stored ID: %+v", event)
	}
	return payload.ID
}
