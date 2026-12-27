package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type closeTries struct {
	docs.API
	after func(try int)
	tries int
}

func (c *closeTries) SpellingTries(ctx context.Context, prelock func(context.Context), try func(context.Context)) error {
	return c.API.SpellingTries(ctx, prelock, func(ctx context.Context) {
		c.tries++
		try(ctx)
		c.after(c.tries)
	})
}

func TestACloseIsJudgedByTheChecksApprovedWhileItTries(t *testing.T) {
	t.Parallel()
	const never, beforeClose, betweenTries = "never", "before the close", "after its first try"
	for _, row := range []struct {
		approved string
		status   int
	}{
		{never, http.StatusOK},
		{beforeClose, http.StatusConflict},
		{betweenTries, http.StatusConflict},
	} {
		t.Run("the changed check is approved "+row.approved, func(t *testing.T) {
			t.Parallel()
			options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			options.settle = 24 * time.Hour
			handler, database, _, served := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A close beside an approval").Key
			createIssueDocument(t, handler, issue, "notes.md", guardedRequestDocument)
			publishGatedSteps(t, handler, "CLOSE", []string{model.GatedStepSpec})
			document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", ciCheckBlock("k1", ciCheckOrdinary)).Artifact.ID
			settleIssue(t, routedDocuments(t, served), issue)
			approveVersion(t, handler, document, "alice", 1)
			closeCheckResult(t, handler, issue, "k1", "pass", closeCheckStoredMerge(t, database, issue))
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
				":::check{#k1 "+ciCheckOrdinary+"}\nThe server builds at the head and prints a receipt.\n:::\n")
			settleIssue(t, routedDocuments(t, served), issue)
			approve := func() { approveVersion(t, handler, document, "alice", 2) }
			if row.approved == beforeClose {
				approve()
			}
			tries := &closeTries{API: served.deps.Docs}
			tries.after = func(try int) {
				if try == 1 && row.approved == betweenTries {
					approve()
				}
			}
			served.deps.Docs = tries
			answer := closeCheckPatch(t, handler, issue, "done")
			served.deps.Docs = tries.API
			if answer.Code != row.status {
				t.Errorf("the close answered %d, want %d: %s", answer.Code, row.status, answer.Body)
			}
			if row.approved == betweenTries && tries.tries < 2 {
				t.Errorf("the close ran %d try, so nothing was approved between two of them", tries.tries)
			}
			var closed bool
			if err := database.Pool.QueryRow(t.Context(), `select closed_at is not null from issues where key = $1`, issue).Scan(&closed); err != nil {
				t.Fatal(err)
			}
			if closed != (row.status == http.StatusOK) {
				t.Errorf("the issue is closed %t after an answer of %d", closed, answer.Code)
			}
		})
	}
}
