package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestANoAppReadOfABranchCheckNamesTheStampOfAnUnprovenMerge: d1, a default_branch check, m1, an
// after_merge check, and d2 and m2, the same checks scoped by ci_repo to the issue's own repository
// acme/widgets, each hold a pass at a commit of main. Dispatch holds no GitHub App, so no read names
// acme/widgets' default branch, and no read reads again pull request 62, merged, credited to the
// issue by a commit trailer no whole read proved, and stamped with the read that left it so. Where
// 62 is the issue's only merge, whether the issue merged at all is not known; where 62 merged beside
// a proven merge, which of the two is the newest is not known. In either case each check reads not
// known, and one cause line of 62's history names that read (its id, its moment and its error) and
// all four checks. Control: a merge read that meets an unproven credit only once it compares merges
// on a named default branch (the line names no check, or names neither m1 nor m2).
func TestANoAppReadOfABranchCheckNamesTheStampOfAnUnprovenMerge(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	const (
		by, cause  = "the read that left #62 unproven", "the history read stopped"
		provenHead = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	)
	checks := []string{"d1", "d2", "m1", "m2"}
	verification := parityDefaultBranchCheck + "\n" + parityAfterMergeCheck + "\n" +
		ciCheckBlock("d2", `when="default_branch" ci_repo="`+parityRepo+`"`) + "\n" +
		ciCheckBlock("m2", `when="after_merge" ci_repo="`+parityRepo+`"`)
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	for _, test := range []struct {
		name   string
		proven bool
	}{
		{"62 alone", false},
		{"62 beside a proven merge", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "UMD", func(options *testServerOptions) { options.app = nil })
				rig.upload(t, verification)
				for _, check := range checks {
					rig.record(t, check+"'s pass on main", check, "pass", diagnosticsOnMain)
				}
				database := rig.stack.rig.database
				if test.proven {
					writeHeadOnBase(t, database, parityRepo, 61, provenHead, "merged", rig.issue, "main")
				}
				storeUnprovenHead(t, database, parityRepo, 62, "merged", unheadedCommit, rig.issue)
				at := rig.clock.now().Add(-10 * time.Minute).Truncate(time.Microsecond)
				if _, err := database.Pool.Exec(t.Context(), `
					update pull_request_heads set attribution_incomplete_by = $3, attribution_incomplete_cause = $4,
						attribution_incomplete_at = $5
					where repo = $1 and number = $2`, parityRepo, 62, by, cause, at); err != nil {
					t.Fatalf("stamp #62 with the read that left it unproven: %v", err)
				}
				read, id, lines := rig.readLogged(t, caller, "the read of the branch checks")
				for _, check := range checks {
					wantNotKnown(t, read, check)
				}
				want := causeWant{dependencyHistory, row, errStillUnproven.Error()}
				wantEarlier(t, lines, id, want, earlierAt(by, at, cause))
				wantCauseOnceFor(t, lines, id, want, slices.Clone(checks)...)
			})
		})
	}
}

func TestAnIndependentlyValidMiddleMergePreventsKnownDefaultBranchAbsence(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"only the middle credit could select main",
			[]issueMerge{
				{69, unprovenOlderHead, "work/69", "side-a", afterMergeC0, true, false, 9 * time.Hour},
				{70, afterMergeH1, "work/70", "main", afterMergeM, true, true, 10 * time.Hour},
				{71, unprovenSideHead, "work/71", "side-b", unprovenSideMerge, true, true, 11 * time.Hour},
			}, comparedWithNothing, comparedWithMainAlone},
	})
}

func TestALinkedPassCannotHideAFailureAtAnIndependentlyValidMiddleMerge(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	const linkedMerge = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
	const linkedHead = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	handler, database := linkedRepositoriesGitHub(t, &linkedGitHub{
		held:     map[string][]string{own: {afterMergeM}, linked: {linkedMerge, linkedHead}},
		pulls:    map[string]string{linked + "#9": "merged"},
		branches: map[string][]string{own + ":main": {afterMergeM}, linked + ":main": {linkedMerge}},
		erroring: []string{own},
	})
	issue := issueInRepository(t, handler, "MID", own, "The middle uncertain credit could select a failure").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k6", `when="default_branch"`))
	linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	writeKnownMergeOnBase(t, database, linked, 9, linkedHead, "", "main", linkedMerge)
	for _, merged := range []issueMerge{
		{69, unprovenOlderHead, "work/69", "side-a", afterMergeC0, true, false, 9 * time.Hour},
		{70, afterMergeH1, "work/70", "main", afterMergeM, true, true, 10 * time.Hour},
		{71, unprovenSideHead, "work/71", "side-b", unprovenSideMerge, true, true, 11 * time.Hour},
	} {
		storeIssueMerge(t, database, own, issue, merged)
	}
	recordAfterMerge(t, handler, issue, "k6", "tester", "pass", linkedMerge)
	fail := recordAfterMerge(t, handler, issue, "k6", "tester", "fail", afterMergeM)
	read := readAfterMerge(t, handler, issue)["k6"]
	if read.PassStands.Answer != "unknown" {
		t.Errorf("k6 stands %+v, want unknown: the middle credit could make the newer failure relevant", read.PassStands)
	}
	if result := read.result(t, fail); result.CommitStands.Answer != "unknown" {
		t.Errorf("the failure at M stands %+v, want unknown rather than known absence", result.CommitStands)
	}
	response := closeCheckPatch(t, handler, issue, "done")
	if response.Code != http.StatusConflict && response.Code != http.StatusServiceUnavailable {
		t.Fatalf("close answered %d %s, want a refusal while the middle credit is unresolved", response.Code, response.Body.String())
	}
	closeCheckStatus(t, database, issue, "triage", false)
}

func TestAnUnlandedSideMergeCauseOnlyTiesToDefaultBranchChecks(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "SIDECH", nil)
		rig.upload(t, scopedBranchChecks)
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			rig.record(t, check+"'s pass at the middle merge", check, "pass", afterMergeM)
		}
		rig.stack.github.answersCompare(func(base, head string) (int, string) {
			if base == "main" && head == afterMergeM {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		for _, merged := range []issueMerge{
			{69, unprovenOlderHead, "work/69", "side-a", afterMergeC0, true, false, 9 * time.Hour},
			{70, afterMergeH1, "work/70", "main", afterMergeM, true, true, 10 * time.Hour},
			{71, unprovenSideHead, "work/71", "side-b", unprovenSideMerge, true, true, 11 * time.Hour},
		} {
			storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue, merged)
		}
		rig.github.answer(parityPull+" of "+parityRepo, discoveryBadGateway)
		read, id, lines := rig.readLogged(t, caller, "the read of an unlanded unproven side merge beside a main merge")
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			wantNotKnown(t, read, check)
		}
		wantCauseOnceFor(t, lines, id, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(70)}, "502"}, "k5", "k6", "k7", "k8")
		wantCauseOnceFor(t, lines, id, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(71)}, "502"}, "k6", "k8")
	})
}

func TestMergeDisagreementRecordsUnprovenCausesThroughTheFirstProvenBoundary(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	const (
		commitN       = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
		commitO       = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
		headN         = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
		headO         = "f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4"
		refusedBy     = "the read whose refusal stamped #70"
		refusedReason = "pull request 70 was refused"
	)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "BOUNDARY", nil)
		rig.upload(t, parityDefaultBranchCheck)
		rig.record(t, "pass at the stamped middle merge", "d1", "pass", afterMergeM)
		rig.stack.github.answersCompare(func(base, head string) (int, string) {
			if base == "main" && (head == afterMergeM || head == commitN || head == commitO) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		for _, merged := range []issueMerge{
			{68, unprovenLandingHead, "work/68", "main", unprovenOlderMerge, true, true, 8 * time.Hour},
			{69, unprovenOlderHead, "work/69", "side-a", afterMergeC0, true, false, 9 * time.Hour},
			{70, afterMergeH1, "work/70", "main", afterMergeM, true, true, 10 * time.Hour},
			{71, headN, "work/71", "main", commitN, true, true, 11 * time.Hour},
			{72, headO, "work/72", "main", commitO, true, true, 12 * time.Hour},
		} {
			storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue, merged)
		}
		stampedAt := rig.clock.now().Add(-10 * time.Minute).Truncate(time.Microsecond)
		if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `
			update pull_request_heads
			   set attribution_incomplete_by = $3,
			       attribution_incomplete_cause = $4,
			       attribution_incomplete_at = $5,
			       checked_at = $5,
			       attribution_rule = $6
			 where repo = $1 and number = $2`,
			parityRepo, 70, refusedBy, refusedReason, stampedAt, delivery.AttributionRuleVersion); err != nil {
			t.Fatalf("stamp #70 refused recently: %v", err)
		}
		rig.github.answer(parityPull+" of "+parityRepo, discoveryBadGateway)
		read, id, lines := rig.readLogged(t, caller, "the read of three unproven merges before the proven boundary")
		wantNotKnown(t, read, "d1")
		wantStamped := causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(70)}, errRefusedRecently.Error()}
		wantEarlier(t, lines, id, wantStamped, earlierAt(refusedBy, stampedAt, refusedReason))
		wantCauseOnceFor(t, lines, id, wantStamped, "d1")
		wantCauseOnceFor(t, lines, id, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(71)}, "502"}, "d1")
		wantCauseOnceFor(t, lines, id, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(72)}, "502"}, "d1")
		if causes := causeLines(lines, id, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(68)}, ""}); len(causes) != 0 {
			t.Errorf("the merge older than the first proven boundary caused uncertainty: %v", causes)
		}
	})
}

func TestAnOlderUnprovenMergeBelowAProvenLandingDoesNotCauseAfterMergeUncertainty(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "OLDERCAUSE", nil)
		rig.upload(t, scopedBranchChecks)
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			rig.record(t, check+"'s pass at the middle merge", check, "pass", afterMergeM)
		}
		rig.stack.github.answersCompare(func(base, head string) (int, string) {
			if base == "main" && head == afterMergeM {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		for _, merged := range []issueMerge{
			{69, unprovenOlderHead, "work/69", "main", afterMergeC0, true, false, 9*time.Hour + 30*time.Minute},
			{70, unprovenLandingHead, "work/70", "main", unprovenOlderMerge, true, true, 9 * time.Hour},
			{71, afterMergeH1, "work/71", "main", afterMergeM, true, true, 10 * time.Hour},
		} {
			storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue, merged)
		}
		rig.github.answer(parityPull+" of "+parityRepo, discoveryBadGateway)
		read, id, lines := rig.readLogged(t, caller, "the read of an uncertain main merge older than a proven one")
		for _, check := range []string{"k5", "k6", "k7", "k8"} {
			wantNotKnown(t, read, check)
		}
		if causes := causeLines(lines, id, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(70)}, "502"}); len(causes) != 0 {
			t.Errorf("the dominated merge #70 caused uncertainty: %v", causes)
		}
		wantCauseOnceFor(t, lines, id, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(71)}, "502"}, "k5", "k6", "k7", "k8")
	})
}

func TestALinkedPassAtTheDecidingCommitKeepsAnUncertainOwnFailure(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	for _, when := range []string{"after_merge", "default_branch"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			handler, database := linkedRepositoriesGitHub(t, &linkedGitHub{
				held:     map[string][]string{own: {afterMergeM}, linked: {afterMergeM, afterMergeH1}},
				pulls:    map[string]string{linked + "#9": "merged"},
				branches: map[string][]string{own + ":main": {afterMergeM}, linked + ":main": {afterMergeM}},
				erroring: []string{own},
			})
			issue := issueInRepository(t, handler, "SAME", own, "An uncertain failure beside a linked pass").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k6", `when="`+when+`"`))
			linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			writeKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "main", afterMergeM)
			storeIssueMerge(t, database, own, issue, issueMerge{70, afterMergeH1, "work/70", "main", afterMergeM, true, true, 10 * time.Hour})
			fail := recordAfterMerge(t, handler, issue, "k6", "tester", "fail", afterMergeM)
			pass := recordAfterMerge(t, handler, issue, "k6", "tester", "pass", afterMergeM)
			if _, err := database.Pool.Exec(t.Context(), `update check_results set commit_repo = $2 where id = $1::uuid`, pass, linked); err != nil {
				t.Fatal(err)
			}
			read := readAfterMerge(t, handler, issue)["k6"]
			if result := read.result(t, fail); result.CommitStands.Answer != "unknown" {
				t.Fatalf("own failure stands %+v, want unknown before judging the aggregate", result.CommitStands)
			}
			if result := read.result(t, pass); result.CommitStands.Answer != "at_basis" {
				t.Fatalf("linked pass stands %+v, want at_basis at the same deciding commit", result.CommitStands)
			}
			if read.PassStands.Answer != "unknown" {
				t.Errorf("k6 stands %+v, want unknown while the failure at its deciding commit is unresolved", read.PassStands)
			}
			response := closeCheckPatch(t, handler, issue, "done")
			if response.Code != http.StatusConflict && response.Code != http.StatusServiceUnavailable {
				t.Errorf("close answered %d %s, want refusal", response.Code, response.Body.String())
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestACloseRevalidatesAStoredHeadItExcluded(t *testing.T) {
	t.Parallel()
	for _, loseProof := range []bool{false, true} {
		name := "stable exclusion"
		if loseProof {
			name = "exclusion loses proof"
		}
		t.Run(name, func(t *testing.T) {
			options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, "discovery unavailable", http.StatusBadGateway)
				}})
			handler, database, _, served := newRegisteredTestServer(t, options)
			settlement := &afterCloseSettlementDocs{API: served.deps.Docs}
			served.deps.Docs = settlement
			issue := issueInRepository(t, handler, "EXCLUDE", closeCheckRepo, name).Key
			other := issueInRepository(t, handler, "ELSE", closeCheckRepo, "A separate proven credit").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
			closeCheckStoredMerge(t, database, issue)
			writeHead(t, database, closeCheckRepo, 62, headCommit, "open", issue)
			writeHead(t, database, closeCheckRepo, 63, unheadedCommit, "open", other)
			closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
			closeCheckResult(t, handler, issue, "k1", "fail", unheadedCommit)
			if stands := checkOf(t, readResults(t, handler, issue), "k1").PassStands; stands.Answer != "yes" {
				t.Fatalf("initial comparison stands %+v, want yes after excluding the other issue's head", stands)
			}
			reached := false
			settlement.after = func() {
				reached = true
				if loseProof {
					if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
						set attribution_complete = false, attribution_whole_read_at = null
						where repo = $1 and number = 63`, closeCheckRepo); err != nil {
						t.Fatal(err)
					}
				}
			}
			response := closeCheckPatch(t, handler, issue, "done")
			if !reached {
				t.Fatal("close did not reach the settlement boundary")
			}
			if !loseProof {
				requireTaken(t, "close with stable exclusion proof", response, http.StatusOK)
				closeCheckStatus(t, database, issue, "done", true)
				return
			}
			closeCheckRefusal(t, response, http.StatusServiceUnavailable, closeCheckUnreadable, "k1")
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}
