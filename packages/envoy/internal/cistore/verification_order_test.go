package cistore

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestReplayingAnUnstampedVerificationRunDoesNotRearmCI(t *testing.T) {
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	store := openStore(t, conn, WithVerify(true))
	run := verificationObservation(2, "completed", "success", "2026-11-22T00:06:00Z", windowApp)
	for _, observation := range []contracts.CIObservation{
		recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"), run,
	} {
		if err := store.Record(t.Context(), observation); err != nil {
			t.Fatal(err)
		}
	}
	// The previous release persisted ordinary runs without an update stamp.
	if _, err := store.update(t.Context(), run.Owner, run.Repo, run.Number, run.SHA, "", func(st *State) bool {
		check := st.Checks[verificationName]
		check.VerificationUpdatedAt = 0
		st.Checks[verificationName] = check
		st.SettledEmitted, st.SettledHash = true, st.Hash()
		return true
	}); err != nil {
		t.Fatal(err)
	}
	before, revision := recordRunsStored(t, store)
	if before.SettledHash == "" || !before.SettledEmitted {
		t.Fatalf("want a settled snapshot before replay: %+v", before)
	}
	if err := store.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	after, written := recordRunsStored(t, store)
	if written != revision || !after.SettledEmitted || after.Generation != before.Generation ||
		after.SettledHash != before.SettledHash || after.Checks[verificationName].VerificationUpdatedAt != 0 {
		t.Fatalf("unchanged legacy run re-armed CI: revision %d→%d, generation %d→%d, settled=%t, stamp=%d",
			revision, written, before.Generation, after.Generation, after.SettledEmitted, after.Checks[verificationName].VerificationUpdatedAt)
	}
	run.Conclusion = "failure"
	if err := store.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	after, _ = recordRunsStored(t, store)
	if got := after.Checks[verificationName]; got.Conclusion != "failure" || got.Verification || got.VerificationUpdatedAt == 0 {
		t.Fatalf("changed ordinary result = %+v, want a failure with its first order stamp", got)
	}
}

func TestAMarkedPassWaitsForTheClaimGenerationToAdvance(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
	run := verificationObservation(3, "completed", "failure", "", windowApp)
	other := verificationObservation(9, "completed", "success", "2026-11-22T00:09:00Z", foreignApp)
	h.observe(t, run)
	before, _ := recordRunsStored(t, h.s)
	run.Conclusion, run.ObservedAt = "success", "2026-11-22T00:10:00Z"
	h.observe(t, run)
	pending, _ := recordRunsStored(t, h.s)
	if pending.Generation != before.Generation || pending.Claim == nil {
		t.Fatalf("pass replaced the original claim: generation %d, claim %+v", pending.Generation, pending.Claim)
	}
	for _, readMarks := range []bool{false, true} {
		summary := SummaryOf(pending, readMarks)
		ref := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: "failure"}
		if !slices.Contains(summary.CheckRuns, ref) || slices.Contains(summary.Passed.Checks, verificationName) ||
			slices.Contains(summary.Failed.Checks, verificationName) == readMarks ||
			summary.VerificationUpdates[3].ObservedAt != before.Checks[verificationName].ObservedAt ||
			summary.VerificationUpdates[3].UpdatedAt != before.Checks[verificationName].VerificationUpdatedAt {
			t.Fatalf("pending pass did not keep the prior failure and its ordering: %+v", summary)
		}
	}
	h.observe(t, other)
	pending, _ = recordRunsStored(t, h.s)
	checkConclusion := func(summary Summary, want string) {
		t.Helper()
		ref := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: want}
		if !slices.Contains(summary.CheckRunsByApp, ref) {
			t.Fatalf("App results = %+v, want %+v", summary.CheckRunsByApp, ref)
		}
	}
	checkConclusion(SummaryOf(pending, true), "failure")
	checkConclusion(SummaryOf(pending, false), "failure")
	h.answer(t, h.request, h.ciOK, h.window, run, other)
	h.pub.onPublish = func(contracts.Envelope) {
		h.pub.onPublish = nil
		during, _ := recordRunsStored(t, h.s)
		if during.Claim == nil || during.Generation != before.Generation {
			t.Fatalf("publisher no longer holds the original generation: %+v", during)
		}
		checkConclusion(h.settlement(t), "failure")
		checkConclusion(SummaryOf(during, true), "failure")
	}
	h.pass()
	checkConclusion(h.settlement(t), "failure")
	next, _ := recordRunsStored(t, h.s)
	waitHeadCached(t, func(st State) bool { return st.Generation == next.Generation }, h.s)
	h.pass()
	after := h.settlement(t)
	if h.pub.count() != 2 || after.Generation <= before.Generation || after.Snapshot != before.Hash() {
		t.Fatalf("want publication at the next generation on the original snapshot: %+v", after)
	}
	checkConclusion(after, "success")
	if revision, held := heldRequest(t, h.s); held {
		t.Fatalf("a second verification request was written at revision %d", revision)
	}
}

func TestANewerTimeOfAMarkedVerificationRunRepublishes(t *testing.T) {
	for _, location := range []string{"primary", "secondary"} {
		t.Run(location, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
			failure := verificationObservation(3, "completed", "failure", "2026-11-22T00:10:00Z", windowApp)
			h.observe(t, failure)
			runs := []contracts.CIObservation{h.ciOK, h.window, failure}
			if location == "secondary" {
				newer := verificationObservation(9, "completed", "success", "2026-11-22T00:20:00Z", foreignApp)
				h.observe(t, newer)
				runs = append(runs, newer)
			}
			h.answer(t, h.request, runs...)
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("settlements = %d, want the first verified settlement", h.pub.count())
			}
			first := h.settlement(t)
			original := first.VerificationUpdates[failure.CheckRunID]
			if original.Repo != recordRunsOwner+"/"+recordRunsRepo || original.Generation != first.Generation ||
				original.ObservedAt != failure.ObservedAt || original.UpdatedAt == 0 {
				t.Fatalf("initial ordering data = %+v, want the published record and GitHub time", original)
			}
			failure.ObservedAt = "2026-11-22T00:30:00Z"
			if err := h.s.Record(t.Context(), failure); err != nil {
				t.Fatal(err)
			}
			updated, _ := recordRunsStored(t, h.s)
			if updated.SettledEmitted || updated.Generation <= first.Generation || updated.SettledHash != first.Snapshot {
				t.Fatalf("new GitHub time did not re-arm the verified snapshot: settled=%v generation=%d hash=%q",
					updated.SettledEmitted, updated.Generation, updated.SettledHash)
			}
			waitHeadCached(t, func(st State) bool { return st.Generation == updated.Generation }, h.s)
			h.pass()
			if rev, requested := heldRequest(t, h.s); requested || h.pub.count() != 2 {
				t.Fatalf("request %d present=%v, settlements=%d; want no request and two settlements", rev, requested, h.pub.count())
			}
			last := h.settlement(t)
			order := last.VerificationUpdates[failure.CheckRunID]
			if order.Repo != original.Repo || order.Generation != last.Generation || order.Generation <= original.Generation ||
				order.ObservedAt != failure.ObservedAt || order.UpdatedAt <= original.UpdatedAt || last.Snapshot != first.Snapshot {
				t.Fatalf("second settlement's order = %+v; want the new GitHub time and generation on the original snapshot", order)
			}
			// A repeated observation, an alternative text for the same instant, and a stale time are not news.
			for _, at := range []string{failure.ObservedAt, "2026-11-22T01:30:00+01:00", "2026-11-22T00:10:00Z"} {
				failure.ObservedAt = at
				if err := h.s.Record(t.Context(), failure); err != nil {
					t.Fatal(err)
				}
				st, _ := recordRunsStored(t, h.s)
				if st.Generation != last.Generation || !st.SettledEmitted {
					t.Fatalf("timestamp %s re-armed the published result: generation=%d, settled=%v", at, st.Generation, st.SettledEmitted)
				}
			}
			h.pass()
			if h.pub.count() != 2 {
				t.Fatalf("settlements = %d, want no third publication", h.pub.count())
			}
		})
	}
}

func TestAnUndatedMarkedFailureReplacesADatedPass(t *testing.T) {
	for _, location := range []string{"primary", "secondary"} {
		t.Run(location, func(t *testing.T) {
			h := claimVerificationHead(t, WithVerificationApps([]string{windowApp, foreignApp}))
			run := verificationObservation(3, "completed", "success", "2026-11-22T00:10:00Z", windowApp)
			h.observe(t, run)
			runs := []contracts.CIObservation{h.ciOK, h.window, run}
			if location == "secondary" {
				other := verificationObservation(9, "completed", "success", "2026-11-22T00:20:00Z", foreignApp)
				h.observe(t, other)
				runs = append(runs, other)
			}
			h.answer(t, h.request, runs...)
			h.pass()
			if h.pub.count() != 1 {
				t.Fatalf("settlements = %d, want the first verified settlement", h.pub.count())
			}
			before, revision := recordRunsStored(t, h.s)
			next := run
			next.ObservedAt, next.Conclusion = "", "neutral"
			if err := h.s.Record(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			if _, written := recordRunsStored(t, h.s); written != revision {
				t.Fatalf("undated pass-equivalent observation rewrote the dated pass")
			}
			next.Conclusion = "failure"
			if err := h.s.Record(t.Context(), next); err != nil {
				t.Fatal(err)
			}
			after, _ := recordRunsStored(t, h.s)
			got := after.Checks[verificationName].appRun()
			if location == "secondary" {
				got = after.ChecksByApp[verificationName][windowApp]
			}
			if got.CheckRunID != 3 || !got.Verification || got.Conclusion != "failure" || got.ObservedAt != "" ||
				after.Generation <= before.Generation || after.SettledEmitted || after.SettledHash != before.SettledHash {
				t.Fatalf("undated marked failure was not retained on the verified snapshot: run=%+v, generation=%d", got, after.Generation)
			}
			waitHeadCached(t, func(st State) bool { return st.Generation == after.Generation }, h.s)
			h.pass()
			summary := h.settlement(t)
			want := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: "failure"}
			if h.pub.count() != 2 || !slices.Contains(append(summary.CheckRuns, summary.CheckRunsByApp...), want) {
				t.Fatalf("want a second settlement with the undated failure, got %d: %+v", h.pub.count(), summary)
			}
			if rev, requested := heldRequest(t, h.s); requested {
				t.Fatalf("wrote a second verification request at revision %d", rev)
			}
		})
	}
}

func TestAnUndatedMarkedFailureIsVisibleBeforeTheClaimAdvances(t *testing.T) {
	h := claimVerificationHead(t, WithVerificationApps([]string{windowApp}))
	run := verificationObservation(3, "completed", "success", "2026-11-22T00:10:00Z", windowApp)
	h.observe(t, run)
	before, _ := recordRunsStored(t, h.s)
	// Do not advance the clock: the second committed write must still get a larger stamp.
	run.Conclusion, run.ObservedAt = "failure", ""
	h.observe(t, run)
	failed, revision := recordRunsStored(t, h.s)
	stamp := failed.Checks[verificationName].VerificationUpdatedAt
	if failed.Claim == nil || failed.Generation != before.Generation ||
		stamp != before.Checks[verificationName].VerificationUpdatedAt+1 {
		t.Fatalf("same-generation failure did not advance its stamp by one: before=%+v, after=%+v", before, failed)
	}
	h.observe(t, run)
	if _, replayRevision := recordRunsStored(t, h.s); replayRevision != revision {
		t.Fatalf("duplicate failure changed record revision from %d to %d", revision, replayRevision)
	}
	for _, copies := range [][2]State{{before, failed}, {failed, before}} {
		if got := MergeStates(copies[:]...).Checks[verificationName]; verificationMayPass(got.Conclusion) || got.VerificationUpdatedAt != stamp {
			t.Fatalf("same-generation fold did not keep the failure's stamp: %+v", got)
		}
	}
	h.answer(t, h.request, h.ciOK, h.window, run)
	h.pass()
	next, _ := recordRunsStored(t, h.s)
	check := func(generation uint64) {
		t.Helper()
		summary := h.settlement(t)
		ref := CheckRunRef{Name: verificationName, ID: 3, AppID: 5341305, Conclusion: "failure"}
		if summary.Generation != generation || summary.VerificationUpdates[3].UpdatedAt != stamp ||
			!slices.Contains(summary.CheckRuns, ref) {
			t.Fatalf("want failure with the same stamp at generation %d: %+v", generation, summary)
		}
	}
	check(before.Generation)
	if next.Generation <= before.Generation {
		t.Fatalf("the first publication did not re-arm: %+v", next)
	}
	waitHeadCached(t, func(st State) bool { return st.Generation == next.Generation }, h.s)
	h.pass()
	check(next.Generation)
	if rev, held := heldRequest(t, h.s); held || h.pub.count() != 2 {
		t.Fatalf("verification request %d present=%v, got %d settlements", rev, held, h.pub.count())
	}
}
