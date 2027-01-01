//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	CloseCheckRepo       = "acme/widgets"
	CloseCheckNotPassing = "ISSUE_CHECKS_NOT_PASSING"
	CloseCheckUnreadable = "ISSUE_CHECKS_UNREADABLE"
)

func CloseCheckDocument(t *testing.T, handler http.Handler, issue, text string) {
	t.Helper()
	RequireTaken(t, "upload verification.md", UploadVerification(t, handler, issue, text), http.StatusCreated)
}

func CloseCheckStoredMerge(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	WritePullRequestHeads(t, database, PullRequestHead{
		Repo: CloseCheckRepo, Number: 12, State: "merged", Issue: issue, MergedAt: &MergedHeadsAt,
	})
	return fmt.Sprintf("%040d", 12)
}

func CloseCheckStatus(t *testing.T, database *store.Store, issue, wantStatus string, wantClosed bool) {
	t.Helper()
	var status string
	var closed bool
	if err := database.Pool.QueryRow(t.Context(), `select status, closed_at is not null from issues where key = $1`, issue).Scan(&status, &closed); err != nil {
		t.Fatalf("read %s status and closed_at: %v", issue, err)
	}
	if status != wantStatus || closed != wantClosed {
		t.Errorf("%s: status = %q, closed_at set = %t; want %q, %t", issue, status, closed, wantStatus, wantClosed)
	}
}
