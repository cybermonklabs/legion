//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SettleClosedEdit(t *testing.T, f ClosedEditFixture, edit func(*pmdoc.Node) error) int {
	t.Helper()
	stored := StoredUpdateCount(t, f.Database, f.Spec)
	f.Peer.Edit(t, edit)
	f.Peer.Barrier(t)
	AwaitStoredUpdates(t, f.Database, f.Spec, stored+1)
	if err := f.Documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	AwaitOwingNothingOn(t, f.Database, f.Spec, f.Clocks...)
	return ReadApproval(t, f.Handler, f.Spec).Approval.LatestVersion
}

func ReopenIssue(t *testing.T, f ClosedEditFixture, issue string) {
	t.Helper()
	ChangeIssue(t, f.Handler, issue, map[string]string{"status": "todo"}, "alice")
}

func ReopenAndSettle(t *testing.T, f ClosedEditFixture, issue string) {
	t.Helper()
	ReopenIssue(t, f, issue)
	SettleReopened(t, f)
}

func SettleReopened(t *testing.T, f ClosedEditFixture) {
	t.Helper()
	if err := f.Documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	AwaitOwingNothingOn(t, f.Database, f.Spec, f.Clocks...)
}

type ClosedEditFixture struct {
	Handler   http.Handler
	Database  *store.Store
	Documents *docs.Service
	Spec      string
	Peer      *SyncedPeer
	Clocks    []*clocktest.Fake
}
