package api

import (
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	partRef       = "legion/ACME-1-p1"
	wholeIssueRef = "legion/ACME-1"
	finalHead     = "3333333333333333333333333333333333333333"
)

func writeBranchCheckHead(t *testing.T, rig headRuleRig, number int, branch, commit string, mergedAt *time.Time) {
	t.Helper()
	head := delivery.PullRequestHead{
		Repo: ciJobRepository, Number: number, HeadRef: branch, HeadSHA: commit, BaseRef: "main",
		IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true, State: "open",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", ciJobRepository, number),
	}
	if mergedAt != nil {
		head.State, head.MergedAt = "merged", mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, head); err != nil {
		t.Fatalf("store %s head of PR #%d: %v", branch, number, err)
	}
}

func requireBranchCheck(t *testing.T, phase string, check displaymodel.CheckBlock, bases, subjects []string, answer, reason string) {
	t.Helper()
	var compared, tested []string
	for _, basis := range check.ComparedWith {
		compared = append(compared, basis.Commit)
	}
	for _, subject := range check.PassStands.Subjects {
		tested = append(tested, subject.Basis.Commit)
	}
	slices.Sort(compared)
	slices.Sort(tested)
	if !slices.Equal(compared, bases) || !slices.Equal(tested, subjects) || check.ComparedNothing != reason ||
		check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Errorf("%s, check %s: compared %v (%q), subjects %v, pass_stands %q (%q); want compared %v (%q), subjects %v, pass_stands %q (%q)",
			phase, check.BlockID, compared, check.ComparedNothing, tested, check.PassStands.Answer, check.PassStands.Reason, bases, reason, subjects, answer, reason)
	}
}

func TestACheckOfAPartIsComparedWithTheHeadsOfItsBranches(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	rig := newHeadRuleRig(t)
	text := ciCheckBlock("part", `branches="`+partRef+`"`) + "\n" + ciCheckBlock("whole", "")
	if w := uploadVerification(t, rig.handler, rig.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	recordStored(t, rig.handler, rig.issue, "part", ciJobCommit)
	recordStored(t, rig.handler, rig.issue, "whole", ciJobHead)

	partCommits := []string{ciJobCommit}
	wholeBoth := []string{ciJobCommit, ciJobHead}
	read := readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "both pull requests open", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "both pull requests open", checkOf(t, read, "whole"), nil, nil, "no", model.ReasonNotYetDue)

	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &partMerged)
	read = readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "part merged", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "part merged", checkOf(t, read, "whole"), wholeBoth, []string{ciJobHead}, "yes", "")

	wholeMerged := partMerged.Add(time.Hour)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, finalHead, &wholeMerged)
	read = readResultsAfterDrain(t, rig.handler, rig.issue)
	requireBranchCheck(t, "both pull requests merged", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	whole := checkOf(t, read, "whole")
	requireBranchCheck(t, "both pull requests merged", whole, []string{ciJobCommit, finalHead}, []string{finalHead}, "no", "")
	if len(whole.PassStands.Subjects) == 1 && whole.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult {
		t.Errorf("whole's final head reason = %q, want no_result", whole.PassStands.Subjects[0].Reason)
	}

	t.Run("repository-qualified branches", checkQualifiedBranchesAcrossRepositories)
}

func TestBranchScopedChecksUseTheirHeadsAcrossRepositories(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const producer, consumer = "acme/widgets", "acme/infra"
	handler, database := resultsGitHubAnswering(t, map[string]bool{producer: true, consumer: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "RESCOPE", producer, "One release in two repositories")
	const control = `negative_control="The check refuses a failed build."`
	verification := ciCheckBlock("producer", control+` branches="test/exact-boot"`) + "\n\n" +
		ciCheckBlock("consumer", control+` branches="boot-reader"`) + "\n\n" +
		ciCheckBlock("wrong", control+` branches="boot-reader"`)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	for _, head := range []delivery.PullRequestHead{
		{Repo: producer, Number: 70, HeadRef: "test/exact-boot", HeadSHA: eachHeadH1, URL: "https://github.com/acme/widgets/pull/70"},
		{Repo: consumer, Number: 9, HeadRef: "boot-reader", HeadSHA: eachHeadH2, URL: "https://github.com/acme/infra/pull/9"},
	} {
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store %s head: %v", head.HeadRef, err)
		}
	}

	eachHeadResult(t, handler, issue.Key, "producer", "tester", "pass", eachHeadH1)
	eachHeadResult(t, handler, issue.Key, "consumer", "tester", "pass", eachHeadH2)
	eachHeadResult(t, handler, issue.Key, "wrong", "tester", "pass", eachHeadH1)
	readResultsAfterDrain(t, handler, issue.Key)

	for _, row := range []struct{ id, commit string }{{"producer", eachHeadH1}, {"consumer", eachHeadH2}} {
		check := eachHeadRead(t, handler, issue.Key, row.id, "")
		stands := check.PassStands
		if stands.Answer != "yes" || len(stands.Subjects) != 1 || stands.Subjects[0].Basis.Commit != row.commit {
			t.Errorf("%s: got %+v, want a standing pass only at %s", row.id, stands, row.commit)
		}
	}
	wrong := eachHeadRead(t, handler, issue.Key, "wrong", "")
	if wrong.PassStands.Answer != "no" || len(wrong.PassStands.Subjects) != 1 {
		t.Fatalf("the producer's recorded pass cannot qualify the consumer: %+v", wrong.PassStands)
	}
	eachHeadWants(t, "the consumer with only a producer pass", eachHeadAt(t, wrong, eachHeadH2), "no", "no_result")
}

func TestAnOrdinaryCheckIntersectsItsRepositoryAndBranches(t *testing.T) {
	// Not parallel: seeding temporarily swaps the process-global schema manifest.
	const one, two = "acme/one", "acme/two"
	handler, database := resultsGitHubAnswering(t, map[string]bool{one: true, two: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "SCOPE", one, "A part in one repository")
	seedRepositoryApplicability(t, func() {
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			ciCheckBlock("part", `ci_repo="`+one+`" branches="`+partRef+`" run="Read the matching head."`)+"\n"+
				ciCheckBlock("foreign", `ci_repo="`+two+`" branches="`+partRef+`"`)+"\n"+
				ciCheckBlock("other", `ci_repo="`+one+`" branches="`+wholeIssueRef+`"`))
	})
	store := func(head delivery.PullRequestHead, mergedAt *time.Time) {
		t.Helper()
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number)
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if mergedAt != nil {
			head.State, head.MergedAt = "merged", mergedAt
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
	foreign := delivery.PullRequestHead{Repo: two, Number: 1, HeadRef: partRef, HeadSHA: eachHeadH1}
	other := delivery.PullRequestHead{Repo: one, Number: 2, HeadRef: wholeIssueRef, HeadSHA: eachHeadH2}
	store(foreign, nil)
	store(other, nil)
	wrong := recordStored(t, handler, issue.Key, "part", eachHeadH1)
	if repo := storedCommitRepo(t, database, wrong); repo == nil || *repo != two {
		t.Fatalf("foreign result repository = %v, want %s", repo, two)
	}
	requireBranchCheck(t, "no head in the intersection", checkOf(t, readResults(t, handler, issue.Key), "part"),
		nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	local := delivery.PullRequestHead{Repo: one, Number: 3, HeadRef: partRef, HeadSHA: eachHeadH1}
	store(local, nil)
	read := readResults(t, handler, issue.Key)
	part := checkOf(t, read, "part")
	requireBranchCheck(t, "foreign result at the same SHA", part, []string{eachHeadH1}, []string{eachHeadH1}, "no", "")
	if part.CICheck != "" || part.CI != nil || part.CIRepo != one {
		t.Fatalf("ordinary scoped check = %+v, want repository scope without CI derivation", part)
	}
	if len(part.PassStands.Subjects) != 1 || part.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult ||
		part.PassStands.Subjects[0].Basis.Repo != "" || part.PassStands.Subjects[0].Basis.PullRequest == nil ||
		*part.PassStands.Subjects[0].Basis.PullRequest != 3 {
		t.Fatalf("foreign result decided the local subject: %+v", part.PassStands)
	}
	standsAt(t, read, "part", wrong.ID, "a foreign result at the local SHA", model.CommitOtherCommit, false)
	requireBranchCheck(t, "same branch in the other repository", checkOf(t, read, "foreign"),
		[]string{eachHeadH1}, []string{eachHeadH1}, "no", "")
	foreignCheck := checkOf(t, read, "foreign")
	if len(foreignCheck.ComparedWith) != 1 || foreignCheck.ComparedWith[0].Repo != two {
		t.Fatalf("repository scopes shared their comparison: %+v", foreignCheck.ComparedWith)
	}
	requireBranchCheck(t, "another branch in the scoped repository", checkOf(t, read, "other"),
		[]string{eachHeadH2}, []string{eachHeadH2}, "no", "")

	right := recordStored(t, handler, issue.Key, "part", eachHeadH1)
	if repo := storedCommitRepo(t, database, right); repo != nil {
		t.Fatalf("local result repository = %q, want the issue's repository", *repo)
	}
	read = readResults(t, handler, issue.Key)
	requireBranchCheck(t, "local result at the matching head", checkOf(t, read, "part"),
		[]string{eachHeadH1}, []string{eachHeadH1}, "yes", "")
	standsAt(t, read, "part", right.ID, "the local result", model.CommitAtBasis, false)

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store(local, &merged)
	requireBranchCheck(t, "only excluded heads remain open", checkOf(t, readResults(t, handler, issue.Key), "part"),
		[]string{eachHeadH1}, []string{eachHeadH1}, "yes", "")
	localLater := delivery.PullRequestHead{Repo: one, Number: 4, HeadRef: partRef, HeadSHA: eachHeadH3}
	mergedLater := merged.Add(time.Hour)
	store(localLater, &mergedLater)
	excludedLater := mergedLater.Add(time.Hour)
	store(other, &excludedLater)
	store(foreign, &excludedLater)
	read = readResults(t, handler, issue.Key)
	requireBranchCheck(t, "the last matching merge has no result", checkOf(t, read, "part"),
		[]string{eachHeadH1, eachHeadH3}, []string{eachHeadH3}, "no", "")
	recordStored(t, handler, issue.Key, "part", eachHeadH3)
	read = readResults(t, handler, issue.Key)
	part = checkOf(t, read, "part")
	requireBranchCheck(t, "the final head of the last matching merge", part,
		[]string{eachHeadH1, eachHeadH3}, []string{eachHeadH3}, "yes", "")
	if len(part.PassStands.Subjects) != 1 || !part.PassStands.Subjects[0].Basis.Merged {
		t.Fatalf("the final matching subject is not merged: %+v", part.PassStands.Subjects)
	}
}

func TestWholeIssueChecksWaitOnlyForPartsInTheirCombinedScope(t *testing.T) {
	// Not parallel: seeding temporarily swaps the process-global schema manifest.
	const two = "acme/two"
	for _, tc := range []struct {
		name, scope, branch string
		defers              bool
	}{
		{name: "an unqualified branch in its declared repository", scope: ciJobRepository, branch: partRef, defers: true},
		{name: "a qualified branch in its declared repository", scope: ciJobRepository, branch: ciJobRepository + ":" + partRef, defers: true},
		{name: "a qualified branch contradicts its declared repository", scope: ciJobRepository, branch: two + ":" + partRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, database := resultsGitHubAnswering(t, map[string]bool{ciJobRepository: true, two: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			issue := issueInRepository(t, handler, "SCOPE", ciJobRepository, "Only an applicable part defers the whole")
			rig := headRuleRig{handler: handler, database: database, issue: issue.Key}
			seedRepositoryApplicability(t, func() {
				uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
					ciCheckBlock("part", `ci_repo="`+tc.scope+`" branches="`+tc.branch+`"`)+"\n"+
						ciCheckBlock("foreign-whole", `ci_repo="`+two+`"`)+"\n"+
						ciCheckBlock("all", ""))
			})
			writeBranchCheckHead(t, rig, 1, wholeIssueRef, eachHeadH1, nil)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: two, Number: 2, HeadRef: partRef, HeadSHA: eachHeadH2, BaseRef: "main",
				IssueKey: &issue.Key, AttributionSource: "title", AttributionComplete: true, State: "open",
				URL: "https://github.com/" + two + "/pull/2",
			}); err != nil {
				t.Fatal(err)
			}
			recordStored(t, handler, issue.Key, "foreign-whole", eachHeadH2)
			recordStored(t, handler, issue.Key, "all", eachHeadH1)
			recordStored(t, handler, issue.Key, "all", eachHeadH2)
			read := readResults(t, handler, issue.Key)
			requireBranchCheck(t, "a branch match outside the part's repository", checkOf(t, read, "foreign-whole"),
				[]string{eachHeadH2}, []string{eachHeadH2}, "yes", "")
			requireBranchCheck(t, "no applicable part is open", checkOf(t, read, "all"),
				[]string{eachHeadH1, eachHeadH2}, []string{eachHeadH1, eachHeadH2}, "yes", "")

			writeBranchCheckHead(t, rig, 3, partRef, eachHeadH3, nil)
			recordStored(t, handler, issue.Key, "all", eachHeadH3)
			read = readResults(t, handler, issue.Key)
			requireBranchCheck(t, "the other repository still has no applicable part", checkOf(t, read, "foreign-whole"),
				[]string{eachHeadH2}, []string{eachHeadH2}, "yes", "")
			if tc.defers {
				requireBranchCheck(t, "an applicable part is open", checkOf(t, read, "all"),
					nil, nil, "no", model.ReasonNotYetDue)
			} else {
				requireBranchCheck(t, "the part's repository and qualified branch have no intersection", checkOf(t, read, "all"),
					[]string{eachHeadH1, eachHeadH2, eachHeadH3}, []string{eachHeadH1, eachHeadH2, eachHeadH3}, "yes", "")
			}
		})
	}
}

// TestACheckNamingItsCIRepositoryWaitsOnlyForAPartThere: check y names legion/KEY-y, so an open
// pull request on that branch is a part, and check R names acme/one in ci_repo and no branch. A
// part is open on legion/KEY-y in acme/two and a pull request on legion/KEY in acme/one, where R's
// CI run passed. R is compared with acme/one's head alone and its pass stands there: a part of
// another repository than the one R names does not hold R back (R3). Once that part has merged and
// a part opens on legion/KEY-y in acme/one, R is not yet due. R is a check CI proves, so its pass
// is the result its run at acme/one's head derived: Dispatch refuses a recorded result for such a
// check (refuseCheckProvedByCI).
func TestACheckNamingItsCIRepositoryWaitsOnlyForAPartThere(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const one, two = "acme/one", "acme/two"
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubServed(t, map[string]bool{one: true, two: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "KEY", one, "A check CI proves in one repository beside a part in another")
	work, part := "legion/"+issue.Key, "legion/"+issue.Key+"-y"
	text := ciCheckBlock("r", ciCheckKept+` ci_repo="`+one+`"`) + "\n" +
		ciCheckBlock("ordinary", `ci_repo="`+one+`" run="Read the heads of this repository."`) + "\n" +
		ciCheckBlock("y", `branches="`+part+`"`)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	store := func(head delivery.PullRequestHead, mergedAt *time.Time) {
		t.Helper()
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number)
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if mergedAt != nil {
			head.State, head.MergedAt = "merged", mergedAt
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
	partInTwo := delivery.PullRequestHead{Repo: two, Number: 1, HeadRef: part, HeadSHA: eachHeadH2}
	store(delivery.PullRequestHead{Repo: one, Number: 1, HeadRef: work, HeadSHA: eachHeadH1}, nil)
	store(partInTwo, nil)
	github.set(one, eachHeadH1, completedRun(61, ciCheckRun, "success"))
	github.set(two, eachHeadH2, completedRun(62, ciCheckRun, "failure"))
	recordStored(t, handler, issue.Key, "ordinary", eachHeadH1)

	read := readResults(t, handler, issue.Key)
	headOfOne := []string{eachHeadH1}
	r := checkOf(t, read, "r")
	requireBranchCheck(t, "the part open in acme/two", r, headOfOne, headOfOne, "yes", "")
	requireBranchCheck(t, "the ordinary check with the part open in acme/two", checkOf(t, read, "ordinary"),
		headOfOne, headOfOne, "yes", "")
	if r.CI == nil || r.CI.Commit != eachHeadH1 || r.CI.Repo != one {
		t.Errorf("with the part open in acme/two, R's CI = %+v, want the read of acme/one's head %s", r.CI, eachHeadH1)
	}
	if asked := github.requests(two, eachHeadH2); asked != 0 {
		t.Errorf("GitHub was asked %d times for the check runs at the part's head in acme/two, want never: it is no head of R", asked)
	}

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store(partInTwo, &merged)
	store(delivery.PullRequestHead{Repo: one, Number: 2, HeadRef: part, HeadSHA: eachHeadH3}, nil)
	read = readResults(t, handler, issue.Key)
	r = checkOf(t, read, "r")
	requireBranchCheck(t, "the part open in acme/one", r, nil, nil, "no", model.ReasonNotYetDue)
	requireBranchCheck(t, "the ordinary check with the part open in acme/one", checkOf(t, read, "ordinary"),
		nil, nil, "no", model.ReasonNotYetDue)
	if r.CI != nil {
		t.Errorf("with the part open in acme/one, R's CI = %+v, want none: a check that is not yet due reads no CI", r.CI)
	}
}

func checkQualifiedBranchesAcrossRepositories(t *testing.T) {
	const one, two = "acme/one", "acme/two"
	handler, database := resultsGitHubAnswering(t, map[string]bool{one: true, two: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "KEY", one, "Parts in two repositories")
	x, c := "legion/"+issue.Key+"-x", "legion/"+issue.Key+"-c"
	text := ciCheckBlock("q", `branches="Acme/TWO:`+x+`"`) + "\n" +
		ciCheckBlock("c", `branches="`+c+`"`) + "\n" + ciCheckBlock("whole", "")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)

	heads := []delivery.PullRequestHead{
		{Repo: one, Number: 1, HeadRef: x, HeadSHA: eachHeadH1},
		{Repo: two, Number: 1, HeadRef: x, HeadSHA: eachHeadH2},
		{Repo: two, Number: 2, HeadRef: c, HeadSHA: eachHeadH3},
	}
	writeHead := func(head delivery.PullRequestHead, mergedAt *time.Time) {
		head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", head.Repo, head.Number)
		head.BaseRef, head.IssueKey, head.AttributionSource, head.AttributionComplete, head.State = "main", &issue.Key, "title", true, "open"
		if mergedAt != nil {
			head.State, head.MergedAt = "merged", mergedAt
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, head); err != nil {
			t.Fatalf("store head of %s#%d: %v", head.Repo, head.Number, err)
		}
	}
	for _, head := range heads {
		writeHead(head, nil)
	}
	recordStored(t, handler, issue.Key, "q", eachHeadH2)
	recordStored(t, handler, issue.Key, "c", eachHeadH1)
	recordStored(t, handler, issue.Key, "whole", eachHeadH1)

	read := readResultsAfterDrain(t, handler, issue.Key)
	qHead, cHead := []string{eachHeadH2}, []string{eachHeadH3}
	requireBranchCheck(t, "all pull requests open", checkOf(t, read, "q"), qHead, qHead, "yes", "")
	consumer := checkOf(t, read, "c")
	requireBranchCheck(t, "all pull requests open", consumer, cHead, cHead, "no", "")
	if len(consumer.PassStands.Subjects) == 1 && consumer.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult {
		t.Errorf("C's head reason = %q, want no_result", consumer.PassStands.Subjects[0].Reason)
	}
	requireBranchCheck(t, "all pull requests open", checkOf(t, read, "whole"), nil, nil, "no", model.ReasonNotYetDue)

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, head := range heads[1:] {
		writeHead(head, &merged)
	}
	read = readResults(t, handler, issue.Key)
	requireBranchCheck(t, "only the same-named branch in acme/one is open", checkOf(t, read, "q"), qHead, qHead, "yes", "")
	requireBranchCheck(t, "only the same-named branch in acme/one is open", checkOf(t, read, "whole"),
		[]string{eachHeadH1, eachHeadH2, eachHeadH3}, []string{eachHeadH1}, "yes", "")
}

func TestCheckBranchesSchemaServesNamesAndRefusesInvalidValues(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	rig := newHeadRuleRig(t)
	writeBranchCheckHead(t, rig, 1, wholeIssueRef, ciJobCommit, nil)
	const qualified = "Acme/Other:release/part"
	if w := uploadVerification(t, rig.handler, rig.issue, ciCheckBlock("part", `branches="`+partRef+`   `+qualified+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("write valid branches: status %d: %s", w.Code, w.Body)
	}
	part := checkOf(t, readResults(t, rig.handler, rig.issue), "part")
	if !slices.Equal(part.Branches, []string{partRef, qualified}) {
		t.Errorf("branches = %q, want [%s %s]", part.Branches, partRef, qualified)
	}
	requireBranchCheck(t, "no matching pull request", part, nil, nil, "no", model.ReasonNoPullRequestOnBranches)

	for _, row := range []struct{ value, message string }{
		{"", "branches must name at least one branch"},
		{"   ", "branches must name at least one branch"},
		{partRef + " release/../broken", `invalid Git branch name "release/../broken"`},
		{"@", `invalid Git branch name "@"`},
		{"/one:main", `invalid repository-qualified branch "/one:main"`},
		{"acme/:main", `invalid repository-qualified branch "acme/:main"`},
		{"acme/one:", `invalid repository-qualified branch "acme/one:"`},
		{"acme/one:release/../broken", `invalid repository-qualified branch "acme/one:release/../broken"`},
		{"acme/widgets.git:main", `invalid repository-qualified branch "acme/widgets.git:main"`},
		{"Acme/Widgets.GIT:main", `invalid repository-qualified branch "Acme/Widgets.GIT:main"`},
	} {
		w := uploadVerification(t, rig.handler, rig.issue, ciCheckBlock("part", `branches="`+row.value+`"`))
		expectRefusal(t, fmt.Sprintf("write branches %q", row.value), w, http.StatusBadRequest, "INVALID_CHECK_BRANCHES", row.message)
	}
}

func TestAnIssueWhoseChecksNameNoBranchComparesEachCheckWithEachOpenHead(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	text := ciCheckBlock("first", "") + "\n" + ciCheckBlock("second", "")
	if w := uploadVerification(t, rig.handler, rig.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	for _, id := range []string{"first", "second"} {
		for _, commit := range []string{ciJobCommit, ciJobHead} {
			recordStored(t, rig.handler, rig.issue, id, commit)
		}
	}
	read := readResults(t, rig.handler, rig.issue)
	both := []string{ciJobCommit, ciJobHead}
	for _, id := range []string{"first", "second"} {
		check := checkOf(t, read, id)
		requireBranchCheck(t, "no checks name a branch", check, both, both, "yes", "")
		for _, subject := range check.PassStands.Subjects {
			if subject.Answer != "yes" || len(subject.Results) != 1 {
				t.Errorf("check %s subject at %s = %q with %v, want yes with one result", id, subject.Basis.Commit, subject.Answer, subject.Results)
			}
		}
	}
}

func TestACheckCIProvesUsesOnlyItsScopedSubjects(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubServed(t, map[string]bool{ciJobRepository: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "ACME", ciJobRepository, "CI checks a part and the work as a whole")
	rig := headRuleRig{handler: handler, database: database, issue: issue.Key}
	text := ciCheckBlock("part", ciCheckKept+` branches="`+ciJobRepository+":"+partRef+`"`) + "\n" + ciCheckBlock("whole", ciCheckKept)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	github.set(ciJobRepository, ciJobCommit, completedRun(51, ciCheckRun, "success"))
	github.set(ciJobRepository, ciJobHead, completedRun(52, ciCheckRun, "success"))

	read := readResults(t, handler, issue.Key)
	part, whole := checkOf(t, read, "part"), checkOf(t, read, "whole")
	if part.CI == nil || part.CI.Commit != ciJobCommit || len(part.Results) != 1 || part.PassStands.Answer != "yes" {
		t.Errorf("part's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", part.CI, len(part.Results), part.PassStands.Answer, ciJobCommit)
	}
	if whole.CI != nil || len(whole.Results) != 0 || whole.PassStands.Reason != model.ReasonNotYetDue {
		t.Errorf("whole's CI = %+v, %d results, reason %q; want no CI or result and not_yet_due", whole.CI, len(whole.Results), whole.PassStands.Reason)
	}
	if got := github.requests(ciJobRepository, ciJobHead); got != 0 {
		t.Errorf("GitHub reads at the whole issue's head = %d, want none", got)
	}

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &merged)
	read = readResults(t, handler, issue.Key)
	for id, commit := range map[string]string{"part": ciJobCommit, "whole": ciJobHead} {
		check := checkOf(t, read, id)
		if check.CI == nil || check.CI.Commit != commit || len(check.Results) != 1 || check.PassStands.Answer != "yes" {
			t.Errorf("after the part merged, %s's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", id, check.CI, len(check.Results), check.PassStands.Answer, commit)
		}
	}
}

// TestAMissingCommitPullsAnswerLeavesABranchCheckNotKnown reads a check that names a branch none
// of the issue's stored pull requests is on (pull request 41 is open at headCommit on legion/work)
// and that holds a pass at a commit no head names, whose pull requests GitHub failed to list when
// the pass was recorded. Until an answered read of that commit's pull requests is stored, the pull
// request Dispatch has not stored may be on the check's branch, so the check compares with nothing
// for read_failed and its pass is not known, never no_pull_request_on_branches, and the read asks
// GitHub nothing for it. A read-only caller reads the same (results_read_only_test.go). The control
// is the same read once the delivery reconcile has stored GitHub's answer naming no pull request:
// the check then compares with nothing for no_pull_request_on_branches and its pass answers no.
func TestAMissingCommitPullsAnswerLeavesABranchCheckNotKnown(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const (
		branchCheck = ":::check{#b1 surface=\"cli\" run=\"go test ./...\" branches=\"" + partRef + "\"}\nThe server records a result against a check.\n:::\n"
		unplaced    = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	)
	var asked atomic.Int64
	var failing atomic.Bool
	handler, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil,
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			if failing.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"message":"Server Error"}`)
				return
			}
			fmt.Fprint(w, `[]`)
		}})
	issue := issueInRepository(t, handler, "FDR", parityRepo, "Work whose result commit no head names")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", branchCheck)
	storeParityHead(t, database, 41, headCommit, issue.Key, time.Now().Add(-time.Hour))
	failing.Store(true)
	recorded := recordStored(t, handler, issue.Key, "b1", unplaced)
	failing.Store(false)
	wantCheck := func(read issueResults, phase, nothing, pass, reason, stands string) {
		t.Helper()
		check := checkOf(t, read, "b1")
		if check.ComparedNothing != nothing || len(check.ComparedWith) != 0 {
			t.Errorf("%s: b1 compares with %+v, nothing for %q; want nothing for %q", phase, check.ComparedWith, check.ComparedNothing, nothing)
		}
		if check.PassStands.Answer != pass || check.PassStands.Reason != reason {
			t.Errorf("%s: b1's pass_stands is %q (%q), want %q (%q)", phase, check.PassStands.Answer, check.PassStands.Reason, pass, reason)
		}
		standsAt(t, read, "b1", recorded.ID, phase, stands, false)
	}
	before := asked.Load()
	wantCheck(readResults(t, handler, issue.Key), "no answered read of the commit's pull requests is stored",
		model.ReasonReadFailed, model.PassStandsUnknown, model.PassStandsReasonReadFailed, model.CommitUnknown)
	if spent := asked.Load() - before; spent != 0 {
		t.Errorf("the read asked GitHub for the commit's pull requests %d times, want none: it owes the read", spent)
	}
	before = asked.Load()
	drainResultsComparisonPass(t, served)
	if asked.Load() == before {
		t.Fatal("the delivery reconcile never read the owed commit's pull requests")
	}
	wantCheck(readResults(t, handler, issue.Key), "control: the answered read names no pull request",
		model.ReasonNoPullRequestOnBranches, model.PassStandsNo, model.ReasonNoPullRequestOnBranches, model.CommitOtherCommit)
}
