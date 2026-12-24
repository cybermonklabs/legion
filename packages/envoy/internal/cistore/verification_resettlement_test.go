package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestAMarkedVerificationRunSettlesASettledHeadAgain(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	h.answer(t, h.request, h.ciOK, h.window)
	h.pass()
	settled, _ := recordRunsStored(t, h.s)
	h.observe(t, verificationObservation(3, "completed", "success", "2026-11-22T00:08:00Z", windowApp))
	requireVerificationResettlement(t, h, settled, "success")
}

func TestAConclusionUpdateOfAMarkedVerificationRunSettlesAgain(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
	h.observe(t, run)
	h.answer(t, h.request, h.ciOK, h.window, run)
	h.pass()
	settled, _ := recordRunsStored(t, h.s)
	// GitHub can keep completed_at when a completed check run's conclusion is patched.
	run.Conclusion = "failure"
	if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks[verificationName].Conclusion == "failure" }, h.s)
	requireVerificationResettlement(t, h, settled, "failure")
	if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("duplicate conclusion published %d settlements, want still 2", got)
	}
}

func TestASecondaryMarkedVerificationRunRepublishesWithoutAnotherRequest(t *testing.T) {
	for _, timing := range []string{"after_settlement", "during_publication"} {
		t.Run(timing, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
			older := verificationObservation(3, "completed", "success", "2026-11-22T00:07:00Z", windowApp)
			newer := verificationObservation(9, "completed", "success", "2026-11-22T00:08:00Z", foreignApp)
			h.observe(t, older)
			h.observe(t, newer)
			h.answer(t, h.request, h.ciOK, h.window, older, newer)
			failed := older
			failed.Conclusion = "failure"
			if timing == "during_publication" {
				// A different run ID does not set the current claim's same-ID change flag.
				// After choosing its first payload, the publisher must notice the new App run.
				failed.CheckRunID = 4
				h.pub.onPublish = func(contracts.Envelope) {
					h.pub.onPublish = nil
					if err := h.s.Record(t.Context(), failed); err != nil {
						t.Fatal(err)
					}
					current, _ := recordRunsStored(t, h.s)
					if current.Claim == nil || current.Claim.VerificationChanged || current.Generation != h.claimed.Generation {
						t.Fatalf("secondary run must leave the current claim unchanged: %+v", current.Claim)
					}
				}
			}
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("settlements = %d, want the first verified settlement", h.pub.count())
			}
			first := h.settlement(t)
			before := CheckRunRef{Name: verificationName, ID: 3, Conclusion: "success", AppID: 5341305}
			if !slices.Contains(first.CheckRunsByApp, before) {
				t.Fatalf("first settlement did not show the earlier success: %+v", first.CheckRunsByApp)
			}
			if timing == "after_settlement" {
				if err := h.s.Record(t.Context(), failed); err != nil {
					t.Fatal(err)
				}
			}
			armed, _ := recordRunsStored(t, h.s)
			if armed.SettledEmitted || armed.Generation <= first.Generation || armed.SettledHash != first.Snapshot {
				t.Fatalf("secondary verification did not re-arm on the verified snapshot: settled=%v generation=%d verified=%q",
					armed.SettledEmitted, armed.Generation, armed.SettledHash)
			}
			waitHeadCached(t, func(st State) bool { return st.Generation == armed.Generation }, h.s)
			h.pass()
			if revision, held := heldRequest(t, h.s); held || h.pub.count() != 2 {
				t.Fatalf("request %d present=%v, settlements=%d; want no request and two settlements", revision, held, h.pub.count())
			}
			after := h.settlement(t)
			want := CheckRunRef{Name: verificationName, ID: failed.CheckRunID, Conclusion: "failure", AppID: 5341305}
			if after.Generation != armed.Generation || after.Snapshot != first.Snapshot || after.Failed.Count != 0 ||
				!slices.Contains(after.CheckRunsByApp, want) {
				t.Fatalf("second settlement did not carry the secondary failure without changing CI: %+v", after)
			}
		})
	}
}

func TestAMarkedConclusionChangeKeepsTheClaimAndResettles(t *testing.T) {
	checkMarkedCompletionUnderClaim(t, false)
}

func TestTheVerifyAnswerThatRecordsAMarkedCompletionPublishesWithoutASecondRequest(t *testing.T) {
	checkMarkedCompletionUnderClaim(t, true)
}

func checkMarkedCompletionUnderClaim(t *testing.T, verifyAnswerWritesRun bool) {
	t.Helper()
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "in_progress", "", "2026-11-22T00:07:00Z", windowApp)
	h.observe(t, run)
	h.requireClaimStands(t, h.claimed, h.request, "the unfinished marked run")

	run.Status, run.Conclusion = "completed", "failure"
	if verifyAnswerWritesRun {
		changed, err := h.writer.RecordRuns(t.Context(), []contracts.CIObservation{h.ciOK, h.window, run})
		if err != nil || !changed {
			t.Fatalf("verify read did not write the completion: changed=%t, error=%v", changed, err)
		}
	} else if err := h.s.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	waitHeadCached(t, func(st State) bool { return st.Checks[verificationName].Conclusion == "failure" }, h.s)
	h.pass()
	claim := h.claimed.Claim
	_, held, err := h.s.ClaimStillHeld(verifyRecordKey, claim.Generation, claim.Hash, claim.ID, claim.ClaimedAt, 0, h.fake.Now().UnixMilli(), 0)
	revision, requested := heldRequest(t, h.s)
	if err != nil || !held || !requested || revision != h.request {
		t.Fatalf("original verify claim held = %t (%v), request %d (present %t); want the original claim and request %d", held, err, revision, requested, h.request)
	}
	if h.pub.count() != 0 {
		t.Fatal("the listener settled before Dispatch answered")
	}

	if verifyAnswerWritesRun {
		answer(t, h.writer, h.request, h.s)
	} else {
		h.answer(t, h.request, h.ciOK, h.window, run)
	}
	h.pass()
	if got := h.pub.count(); got != 1 || h.settlement(t).Generation != claim.Generation {
		t.Fatalf("after answer: %d settlements; want one at generation %d", got, claim.Generation)
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("published %d settlements after the next pass, want a second at generation %d", got, claim.Generation+1)
	}
	got := h.settlement(t)
	if got.Generation != claim.Generation+1 || got.Snapshot != claim.Hash ||
		!slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: "failure", AppID: 5341305}) {
		t.Fatalf("second settlement = %+v; want the concluded run at generation %d on snapshot %s", got, claim.Generation+1, claim.Hash)
	}
	reader := &Reader{bucket: h.s.kv()}
	state, found, err := reader.Head(t.Context(), recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	if err != nil || !found {
		t.Fatalf("read the window's CI record: found=%t, error=%v", found, err)
	}
	window := SummaryOf(state, false)
	if window.Generation != got.Generation || window.Snapshot != got.Snapshot || !slices.Equal(window.Failed.Checks, []string{verificationName}) {
		t.Fatalf("window with no App at the new generation did not see the failure: %+v", window)
	}
	h.pass()
	revision, requested = heldRequest(t, h.s)
	if requested || h.pub.count() != 2 {
		t.Fatalf("after re-settlement: request %d (present %t), settlements %d; want no request and still two settlements", revision, requested, h.pub.count())
	}
}

func requireVerificationResettlement(t *testing.T, h *windowHead, before State, conclusion string) {
	t.Helper()
	if !before.SettledEmitted || before.SettledHash == "" || h.pub.count() != 1 {
		t.Fatalf("head was not verified and settled once: %+v, %d settlements", before, h.pub.count())
	}
	h.pass()
	if got := h.pub.count(); got != 2 {
		t.Fatalf("settlements = %d, want 2 after the verification run", got)
	}
	if revision, held := heldRequest(t, h.s); held {
		t.Fatalf("verification run wrote a verify request at %d, want none", revision)
	}
	after, _ := recordRunsStored(t, h.s)
	if !after.SettledEmitted || after.Generation <= before.Generation || after.SettledHash != before.SettledHash {
		t.Fatalf("verification run moved the verified snapshot: generation %d -> %d, hash %q -> %q", before.Generation, after.Generation, before.SettledHash, after.SettledHash)
	}
	if got := h.settlement(t); !slices.Contains(got.CheckRuns, CheckRunRef{Name: verificationName, ID: 3, Conclusion: conclusion, AppID: 5341305}) || got.Failed.Count != 0 {
		t.Fatalf("new settlement does not show the verification conclusion without CI failure: %+v", got)
	}
}
