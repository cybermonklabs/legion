package api

import (
	"net/http"
	"slices"
	"testing"
	"time"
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
