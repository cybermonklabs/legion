package api

// The stopped reviewer's recorded approval, ported from the reviewed recovery source
// fix/infra-7150-main-forward at cfd316b131528. These tests need the daemon's PostgreSQL store
// (LEGION_TEST_PG_DSN), so they run on the build service, not on a developer box.

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func stoppedReviewerRound(t *testing.T) (*harness, *workflow.Engine, *reviewGitHub, liveClaim, int64) {
	t.Helper()
	h, engine, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	entry := roleEntry(t, h, "LEGION-208", claim.RoleReviewer)
	_, _, pr := handoffRecord(t, h, "LEGION-208")
	if pr == nil || entry == 0 {
		t.Fatalf("review round fixture has pull request %+v, entry %d", pr, entry)
	}
	completed := time.Now().UTC().Add(-time.Minute)
	row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer)
	if row == nil {
		t.Fatal("review round fixture has no reviewer phase row")
	}
	row.HandoffCommit, row.CompletedAt = headSHA, completed
	pr.MergeState, pr.Mergeability = record.MergeStateClean, record.MergeabilityMergeable
	c := h.stored(reviewer.token)
	c.State, c.Locator = supervise.StateQueued, nil
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if err := records.PutPhase(ctx, tx, *row); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, *pr)
	})
	return h, engine, github, reviewer, entry
}

func TestStoppedReviewersRecordedApprovalEndsItsRound(t *testing.T) {
	h, engine, github, reviewer, entry := stoppedReviewerRound(t)
	assertUndecided := func() {
		t.Helper()
		assertIssuePhase(t, h, phase.Reviewing)
		if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
			t.Fatalf("review round holds %+v, want no decision", decision)
		}
	}
	footer := fmt.Sprintf(`<!-- legion: {"session":%q,"phase":"reviewing","head":%q,"entry":"%d"} -->`, reviewer.session, headSHA, entry)
	event := intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 7001, SubmittedAt: time.Now().UTC(),
		State: "approved", CommitID: headSHA, HeadSHA: headSHA, Author: owedReviewApp, Body: footer}
	applyEntryFact(t, h, engine, "stopped-review-raw-app-approval", event)
	assertUndecided()

	event.ID++
	other := claim.Token("another-claim")
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutSubmittedReview(ctx, tx, record.SubmittedReview{Request: strings.Repeat("a", 64), Issue: "LEGION-208",
			Repo: event.Repo, Number: event.Number, Head: headSHA, Event: record.ReviewApprove, Claim: other, Session: reviewer.session,
			Entry: entry, RecordedAt: event.SubmittedAt, ReviewID: event.ID, SubmittedAt: event.SubmittedAt})
	})
	applyEntryFact(t, h, engine, "stopped-review-wrong-claim", event)
	assertUndecided()

	submitter, ok := h.handler.(interface {
		SubmitStoppedApproval(context.Context, string, claim.Token, string, ReviewSubmitRequest) (ReviewSubmitResponse, error)
	})
	if !ok {
		t.Fatal("the daemon has no recorded submission path for an approval from a stopped answer")
	}
	answer, err := submitter.SubmitStoppedApproval(t.Context(), "LEGION-208", reviewer.token, reviewer.session,
		ReviewSubmitRequest{Head: headSHA, Event: record.ReviewApprove, PullRequest: &ReviewPullRequest{Repo: "acme/widgets", Number: 42}, Body: footer})
	if err != nil {
		t.Fatalf("submit stopped approval: %v", err)
	}
	if answer.ReviewID != 4201 || answer.Head != headSHA {
		t.Fatalf("approval answered %+v, want review 4201 at %s", answer, headSHA)
	}
	if creates := github.creates(); len(creates) != 1 || creates[0]["pull"] != "42" || creates[0]["event"] != "APPROVE" ||
		creates[0]["commit_id"] != headSHA || creates[0]["body"] != footer {
		t.Fatalf("GitHub creates = %+v, want one APPROVE with body and head on acme/widgets#42", creates)
	}
	github.mu.Lock()
	bearers := append([]string(nil), github.bearers...)
	github.mu.Unlock()
	if want := []string{"GET review-token-for-acme-read", "POST review-write-for-acme/widgets"}; !reflect.DeepEqual(bearers, want) {
		t.Fatal("GET did not use the read credential or POST did not use the scoped write credential")
	}
	assertIssuePhase(t, h, phase.Accepting)
	if decision := reviewerDecision(t, h); decision == nil || decision.State != "approved" || decision.Head != headSHA {
		t.Fatalf("review decision = %+v; want the stopped reviewer's approval at %s", decision, headSHA)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		got, err := records.SubmittedReviewOf(ctx, tx, "acme/widgets", answer.ReviewID)
		if err != nil {
			return err
		}
		if got == nil || got.Claim != reviewer.token || got.Session != reviewer.session || got.Entry != entry ||
			got.Head != headSHA || got.Issue != "LEGION-208" || got.Number != 42 || got.Event != record.ReviewApprove {
			t.Fatalf("recorded approval = %+v, want the stopped reviewer's claim, session, entry, issue, pull request and exact head", got)
		}
		return nil
	})
}

func TestStoppedApprovalRetryRecoversThenReplayUsesOnlyRecordedReview(t *testing.T) {
	h, _, github, reviewer, _ := stoppedReviewerRound(t)
	submitter := h.handler.(StoppedApprovalSubmitter)
	lookup, ok := h.handler.(interface {
		LookupStoppedApproval(context.Context, string, claim.Token, string, ReviewSubmitRequest, time.Time) (ReviewSubmitResponse, error)
	})
	if !ok {
		t.Fatal("the daemon cannot look up a committed stopped approval")
	}
	started := time.Now().UTC()
	req := ReviewSubmitRequest{Head: headSHA, Event: record.ReviewApprove, PullRequest: &ReviewPullRequest{Repo: "acme/widgets", Number: 42},
		Body: "Approved.\n\n<!-- legion: {\"session\":\"recorded-reviewer\"} -->"}
	github.lose = true
	if _, err := submitter.SubmitStoppedApproval(t.Context(), "LEGION-208", reviewer.token, reviewer.session, req); err == nil {
		t.Fatal("GitHub took the approval but lost the response; want an uncertain outcome")
	}
	assertIssuePhase(t, h, phase.Reviewing)
	if pending, err := lookup.LookupStoppedApproval(t.Context(), "LEGION-208", reviewer.token, reviewer.session, req, started); err != nil || pending.ReviewID != 0 {
		t.Fatalf("lookup without committed provenance = %+v, %v; want no recorded approval", pending, err)
	}
	answer, err := submitter.SubmitStoppedApproval(t.Context(), "LEGION-208", reviewer.token, reviewer.session, req)
	if err != nil || answer.ReviewID != 4201 || answer.Head != headSHA {
		t.Fatalf("retry = %+v, %v; want GitHub's first approval 4201 at %s", answer, err, headSHA)
	}
	assertIssuePhase(t, h, phase.Accepting)
	github.mu.Lock()
	github.listFail = true
	github.mu.Unlock()
	again, err := lookup.LookupStoppedApproval(t.Context(), "LEGION-208", reviewer.token, reviewer.session, req, started)
	if err != nil || again != answer {
		t.Fatalf("lookup after the round advanced = %+v, %v; want recorded approval %+v", again, err, answer)
	}
	req.Body = "Another approval"
	if other, err := lookup.LookupStoppedApproval(t.Context(), "LEGION-208", reviewer.token, reviewer.session, req, started); err != nil || other.ReviewID != 0 {
		t.Fatalf("lookup with another body = %+v, %v; want no recorded approval", other, err)
	}
	if creates := github.creates(); len(creates) != 1 {
		t.Fatalf("GitHub took %d approvals; want one", len(creates))
	}
}
