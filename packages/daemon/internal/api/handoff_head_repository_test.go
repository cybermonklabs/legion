package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const forkHeadSHA = "f0f0000000000000000000000000000000000f0f"

// A branch name alone cannot distinguish a pull request from a fork from one in the served repository.
func TestHandoffCompleteTakesNoPullRequestOfAFork(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fork, g.pullState = true, "closed" })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 1)
	recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written})

	at, row, pr := handoffRecord(t, h, "LEGION-208")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("the completion with only the fork's pull request open answered %d %s, want 409 HANDOFF_NO_PULL_REQUEST; the record holds %+v",
			recorder.Code, recorder.Body, pr)
	}
	refused(t, recorder, http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
	if at != phase.Implementing || row != nil || pr != nil {
		t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with neither", at, row, pr)
	}
}

func TestAStaleReviewHeadNeverWritesAHandoff(t *testing.T) {
	for _, moving := range []bool{false, true} {
		name := "the same pull request has a new head"
		if moving {
			name = "the new head is on its way"
		}
		t.Run(name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			reviewer := reviewCompletionWorker(t, h)
			run := entryRunOf(t, h, reviewer.issue, claim.RoleReviewer)
			given := record.PullRequestSnapshot{Known: true, Repo: "acme/widgets", Number: 42}
			if run.Mark != record.RunOpen || run.Entry.Entry != 1 || run.Claim != reviewer.token {
				t.Fatalf("review run = %+v, want the reviewer's open entry 1", run)
			}
			pull := record.PullRequest{Issue: reviewer.issue, Repo: given.Repo, Number: given.Number,
				Branch: claim.IssueBranch(reviewer.issue), Base: "main", State: record.PullRequestOpen, HeadSHA: pushedSHA}
			if moving {
				pull.HeadSHA = headSHA
				pull.Pushes = []record.ClassifiedPush{{Before: headSHA, SHA: pushedSHA}}
			}
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if err := records.GiveRunTask(ctx, tx, run.Ref, run.Entry.Task, given); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, pull)
			})
			complete := func(head string) *httptest.ResponseRecorder {
				return h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "approved", Verdict: "approve", Commit: head,
					Report: fmt.Sprintf(`{"head":%q,"decision":"approve"}`, head)})
			}
			writes := 0
			h.handoffs.beforeHandoff = func(dispatch.HandoffWrite) { writes++ }

			answer := complete(headSHA)
			if writes != 0 || len(h.handoffs.written) != 0 {
				t.Errorf("stale review made %d Dispatch handoff writes and left %d records; want zero (HTTP %d)", writes, len(h.handoffs.written), answer.Code)
			}
			refused(t, answer, http.StatusConflict, "REVIEW_HEAD_MOVED")
			if keys := completionKeys(t, h, reviewer.issue); len(keys) != 0 {
				t.Fatalf("stale review spent keys %v; want none", keys)
			}
			if decision := reviewerDecision(t, h); decision != nil {
				t.Fatalf("stale review stored a decision: %+v", decision)
			}

			if moving {
				pull.HeadSHA, pull.Pushes = pushedSHA, nil
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					return records.PutPullRequest(ctx, tx, pull)
				})
			}
			completion(t, complete(pushedSHA))
			if writes != 1 || len(h.handoffs.written) != 1 {
				t.Fatalf("the corrected review left %d records after %d writes; want one of each", len(h.handoffs.written), writes)
			}
			if decision := reviewerDecision(t, h); decision == nil || decision.State != "approved" || decision.Head != pushedSHA || decision.Entry != 1 {
				t.Fatalf("corrected review decision = %+v; want approval at %s for entry 1", decision, pushedSHA)
			}
		})
	}
}
