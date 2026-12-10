package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A review approval carries an open merge-forward ask into the owner's acceptance.
// Its sign-off must refuse before Dispatch sees an acceptance, not write retro and
// then undo it: those writes are visible to Dispatch's readers and event consumers.
func TestOwnerSignoffWaitsForMergeBeforeWritingDispatch(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, engine := newOwedHarness(t)
	seedIssueAt(t, h, key, phase.Admitted)
	seedOwnerPlan(t, h, key, "implementer:owner reviewer acceptance:owner", record.ReportedPlace(2))
	seedPullRequest(t, h, key, headSHA)
	if at := issuePhaseOf(t, h, key); at != phase.Reviewing {
		t.Fatalf("seed left %s in %s, want reviewing", key, at)
	}
	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	stepReported(t, h, engine, key, claim.RoleReviewer, "", headSHA, "review-1")
	first := time.Now()
	for i, at := range []time.Time{first, first.Add(time.Minute)} {
		applyEntryFact(t, h, engine, fmt.Sprintf("conflict-read-%d", i), intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main",
			HeadSHA: headSHA, Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, HeadChecks: record.HeadChecksConcluded,
			Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: at})
	}
	applyEntryFact(t, h, engine, "approved-at-the-conflicting-head", intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 1,
		State: "approved", CommitID: headSHA, HeadSHA: headSHA, Author: owedReviewApp, SubmittedAt: first.Add(2 * time.Minute),
		Body: fmt.Sprintf("ship it\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q} -->", reviewer.session, headSHA)})
	_, _, pr := handoffRecord(t, h, key)
	if at := issuePhaseOf(t, h, key); at != phase.Accepting || pr == nil || !pr.MergeForwardOpen() ||
		pr.MergeForward.Head != headSHA || pr.MergeForward.Agent != rootArchitect208 || pr.MergeForward.Own || pr.MergeForward.Phase != phase.Reviewing {
		t.Fatalf("after the approval, %s stands in %s with pull request %+v, want accepting with the owner's open merge-forward ask from reviewing", key, at, pr)
	}
	entry := openStepOf(t.Context(), t, h, key)
	if entry.Place.Kind != record.PlaceStep || entry.Place.Place != 3 {
		t.Fatalf("open run %+v, want the owner's acceptance at step 3", entry)
	}
	if h.handoffs.issues == nil {
		h.handoffs.issues = map[string]dispatch.Issue{}
	}
	h.handoffs.issues[key] = dispatch.Issue{Key: key, Status: "needs_review", LastSeq: 7}
	recordSaw(t, h, key, "needs_review", "needs_review", 7)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	before := phasesOf(t, h, key)
	writes, acceptances, outbox := len(h.handoffs.writes), len(h.handoffs.acceptanceCalls), outboxRowsOf(t, h, key)
	answer := h.request(http.MethodPost, "/legion/v1/signoff", SignOffRequest{GrantID: owner.grant(t), Issue: key}, nil)
	refusedChangingNothing(t, h, answer, "OWNER_STEP_WAITS_FOR_MERGE_FORWARD", key, phase.Accepting, before)
	if got := len(h.handoffs.acceptanceCalls); got != acceptances {
		t.Errorf("refused sign-off sent %d acceptance requests to Dispatch, want none", got-acceptances)
	}
	if got := len(h.handoffs.writes); got != writes {
		t.Errorf("refused sign-off wrote Dispatch status: %+v, want no write", h.handoffs.writes[writes:])
	}
	if shown := h.handoffs.issues[key]; shown.Status != "needs_review" || shown.LastSeq != 7 {
		t.Errorf("refused sign-off changed Dispatch's issue: status %s at sequence %d, want needs_review at sequence 7", shown.Status, shown.LastSeq)
	}
	if got := outboxRowsOf(t, h, key); got != outbox {
		t.Errorf("refused sign-off left %d new outbox rows, want none", got-outbox)
	}
	if now := openStepOf(t.Context(), t, h, key); now != entry {
		t.Errorf("refused sign-off changed the open run: got %+v, want %+v", now, entry)
	}
	// Once the merge lands, the same owner may accept the landed head.
	mergeForwardLands(t, h, engine)
	landed := forwardSHA
	answer = h.request(http.MethodPost, "/legion/v1/signoff", SignOffRequest{GrantID: owner.grant(t), Issue: key, Commit: &landed}, nil)
	taken(t, "sign-off naming the landed head", answer)
	if at := issuePhaseOf(t, h, key); at != phase.Retro {
		t.Errorf("after sign-off naming the landed head, %s stands in %s, want retro", key, at)
	}
}
