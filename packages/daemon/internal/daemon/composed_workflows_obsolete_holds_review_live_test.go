//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func assertObsoleteReviewBeforeBoot(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, old obsoleteReviewHandoff) {
	t.Helper()
	got := readObsoleteReviewHandoff(t, pool, f, old.Repo)
	if !sameObsoleteReviewHandoff(old, got) || got.PullHead != old.PullHead ||
		got.Verdict != old.Verdict || got.VerdictHead != old.VerdictHead ||
		got.PullVerdict != old.PullVerdict || got.PullVerdictHead != old.PullVerdictHead {
		t.Fatal("obsolete-holds migration changed the accepted review handoff or decided the review round before boot")
	}
}

func observeObsoleteReview(t *testing.T, r *stepRecordsRig, f obsoleteHoldsFixture, saved obsoleteReviewHandoff, episode int64) int {
	t.Helper()
	pool := r.st.Pool()
	var launches int
	var deliveredEntry int64
	var phaseAtObservation phase.Phase
	if episode <= 0 {
		t.Fatal("obsolete-holds review boot has no exact saved review debt")
	}
	switch f.Form {
	case "review-handoff-undecided":
		phaseAtObservation = phase.Reviewing
		deliveredEntry = f.Entry.Entry
		launches = observeObsoleteHoldsLaunch(t, r, f, nil, episode)
		assertObsoleteReviewBeforeBoot(t, pool, f, saved)
	case "review-handoff-approved":
		r.waitPhase(phase.Accepting)
		phaseAtObservation = phase.Accepting
		testwait.Eventually(t, "the approved review to close its obsolete debt without a delivery", func() bool {
			var open bool
			if err := pool.QueryRow(t.Context(), `select exists (select from core_live_obligations where core='workflow'
				and project=$1 and issue=$2 and generation=$3 and subject=$4 and episode=$5)`,
				f.Project, f.Issue, f.Generation, obsoleteHoldsSubject(f), episode).Scan(&open); err != nil {
				t.Fatal(err)
			}
			return !open
		})
		r.d.stop()
		if launches = len(launchesSince(r.rt, f.Entry.Claim, 0)); launches != 0 ||
			len(roleStartRows(t, pool, f.Issue, claim.RoleReviewer)) != 0 ||
			coreKeySpent(t, pool, f.Issue, fmt.Sprintf("delivered:%d", episode)) {
			t.Fatal("obsolete-holds launched or queued the reviewer of a round already approved at the current head")
		}
		if got := readObsoleteReviewHandoff(t, pool, f, saved.Repo); !sameObsoleteReviewHandoff(saved, got) {
			t.Fatal("settling the approved review changed the accepted technical handoff")
		}
	case "review-handoff-stale-approval":
		worker := r.workerForObsoleteHoldsClaim(f.Entry)
		worker.take()
		delivery := obsoleteHoldsDelivery(t, pool, worker.token)
		if delivery.Task != f.Task || delivery.Generation != f.Generation || delivery.Entry < f.Entry.Entry {
			t.Fatal("obsolete-holds stale approval did not leave a review to take on the original issue and task")
		}
		deliveredEntry = delivery.Entry
		var currentHead, currentVerdict string
		if err := pool.QueryRow(t.Context(), `select head_sha, coalesce(review_decision->>'state','') from pull_requests
			where lower(repo)=lower($1) and number=$2 and issue=$3`, saved.Repo, f.Pull, f.Issue).Scan(&currentHead, &currentVerdict); err != nil ||
			currentHead != saved.PullHead || currentVerdict == "approved" || r.d.state().Issues[f.Issue].Phase != phase.Reviewing {
			t.Fatalf("obsolete-holds credited stale approval for the new head: head=%q verdict=%q: %v", currentHead, currentVerdict, err)
		}
		phaseAtObservation = phase.Reviewing
		r.d.stop()
		if launches = len(launchesSince(r.rt, f.Entry.Claim, 0)); launches != 1 {
			t.Fatalf("obsolete-holds launched the reviewer of the new unapproved head %d times, want one", launches)
		}
	default:
		t.Fatalf("unknown review-hold live case %q", f.Form)
	}
	status, raw := r.agent(http.MethodGet, "/api/v1/issues/"+f.Issue+"/handoffs/review/latest", nil)
	var handoff handoffRecord
	if status != http.StatusOK || json.Unmarshal(raw, &handoff) != nil || handoff.ID != saved.Handoff ||
		handoff.Version != saved.Version || handoff.StepSession != saved.Session ||
		fmt.Sprintf("%x", sha256.Sum256([]byte(handoff.Body))) != saved.ReportSHA256 {
		t.Fatal("the restored Dispatch did not serve the original accepted reviewer handoff")
	}
	composedCapture(t, f.Form+"-review-outcome.json", map[string]any{
		"saved_review": saved, "episode": episode, "reviewer_launches": launches, "reviewer_delivery_entry": deliveredEntry,
		"phase": phaseAtObservation, "complete": true,
	})
	return launches
}
