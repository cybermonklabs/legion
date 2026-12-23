//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// obsoleteReviewQuiet is how long the booted daemon is watched for a reviewer start or launch it
// must not make.
const obsoleteReviewQuiet = 30 * time.Second

func assertObsoleteReviewBeforeBoot(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, old obsoleteReviewHandoff) {
	t.Helper()
	got := readObsoleteReviewHandoff(t, pool, f, old.Repo)
	if !sameObsoleteReviewHandoff(old, got) || got.PullHead != old.PullHead ||
		got.Verdict != old.Verdict || got.VerdictHead != old.VerdictHead ||
		got.PullVerdict != old.PullVerdict || got.PullVerdictHead != old.PullVerdictHead {
		t.Fatal("obsolete-holds migration changed the accepted review handoff or decided the review round before boot")
	}
}

// observeObsoleteReview holds the booted daemon to what follows the release of a reviewer whose
// handoff stood when the writer held it, in each of the three forms. The migration wrote no debt
// for that reviewer, so nothing owes its failed claim an entry, and no reviewer start or launch
// comes while the daemon runs, until a `legion claims retry` [INFERENCE from code reading of the
// entry sweep: with no obligation the claim's given and served entry equal the run's, so it owes
// nothing]. The accepted handoff stays as it was.
func observeObsoleteReview(t *testing.T, r *stepRecordsRig, f obsoleteHoldsFixture, saved obsoleteReviewHandoff) int {
	t.Helper()
	pool := r.st.Pool()
	switch f.Form {
	case "review-handoff-undecided", "review-handoff-approved", "review-handoff-stale-approval":
	default:
		t.Fatalf("unknown review-hold live case %q", f.Form)
	}
	testwait.Eventually(t, "the booted daemon to serve the released review", func() bool {
		_, served := r.d.state().Issues[f.Issue]
		return served
	})
	if testwait.Holds(obsoleteReviewQuiet, testwait.Poll, func() bool {
		return len(launchesSince(r.rt, f.Entry.Claim, 0)) != 0 || len(roleStartRows(t, pool, f.Issue, claim.RoleReviewer)) != 0
	}) {
		t.Fatal("obsolete-holds launched or queued the reviewer whose handoff stands, with no debt for it")
	}
	phaseAtObservation := r.d.state().Issues[f.Issue].Phase
	r.d.stop()
	launches := len(launchesSince(r.rt, f.Entry.Claim, 0))
	if launches != 0 || len(roleStartRows(t, pool, f.Issue, claim.RoleReviewer)) != 0 {
		t.Fatalf("obsolete-holds launched the reviewer whose handoff stands %d times, or queued its start, want neither", launches)
	}
	if got := readObsoleteReviewHandoff(t, pool, f, saved.Repo); !sameObsoleteReviewHandoff(saved, got) {
		t.Fatal("the booted daemon changed the accepted technical handoff")
	}
	status, raw := r.agent(http.MethodGet, "/api/v1/issues/"+f.Issue+"/handoffs/review/latest", nil)
	var handoff handoffRecord
	if status != http.StatusOK || json.Unmarshal(raw, &handoff) != nil || handoff.ID != saved.Handoff ||
		handoff.Version != saved.Version || handoff.StepSession != saved.Session ||
		fmt.Sprintf("%x", sha256.Sum256([]byte(handoff.Body))) != saved.ReportSHA256 {
		t.Fatal("the restored Dispatch did not serve the original accepted reviewer handoff")
	}
	composedCapture(t, f.Form+"-review-outcome.json", map[string]any{
		"saved_review": saved, "reviewer_launches": launches, "phase": phaseAtObservation, "complete": true,
	})
	return launches
}
