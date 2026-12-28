package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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
	nothing := reason
	if len(bases) > 0 {
		nothing = ""
	}
	if !slices.Equal(compared, bases) || !slices.Equal(tested, subjects) || check.ComparedNothing != nothing ||
		check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Errorf("%s, check %s: compared %v (%q), subjects %+v, pass_stands %q (%q); want compared %v (%q), subjects at %v, pass_stands %q (%q)",
			phase, check.BlockID, compared, check.ComparedNothing, check.PassStands.Subjects, check.PassStands.Answer, check.PassStands.Reason, bases, reason, subjects, answer, reason)
	}
}

func readResultsWithApplicability(t *testing.T, handler http.Handler, issue string) issueResults {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	request.Header.Set("Dispatch-Check-Applicability", "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	requireTaken(t, "read check applicability", response, http.StatusOK)
	return decodeBody[issueResults](t, response)
}

func TestACheckOfAPartIsComparedWithTheHeadsOfItsBranches(t *testing.T) {
	t.Parallel()
	text := ciCheckBlock("part", `branches="`+partRef+`"`) + "\n" + ciCheckBlock("whole", "")
	rig := newCheckStatesRig(t, text)
	heads := headRuleRig{database: rig.database, issue: rig.issue}
	writeBranchCheckHead(t, heads, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, heads, 2, wholeIssueRef, ciJobHead, nil)
	eachHeadResult(t, rig.handler, rig.issue, "part", "tester", "pass", ciJobCommit)
	eachHeadResult(t, rig.handler, rig.issue, "whole", "tester", "pass", ciJobHead)
	events := settleOwed(t, rig)

	partCommits := []string{ciJobCommit}
	wholeHead := []string{ciJobHead}
	both := []string{ciJobCommit, ciJobHead}
	read := readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "both pull requests open", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "both pull requests open", checkOf(t, read, "whole"), both, wholeHead, "yes", "")
	for _, want := range []struct{ check, head, otherHead string }{
		{"part", ciJobCommit, ciJobHead},
		{"whole", ciJobHead, ciJobCommit},
	} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, want.head, want.check); !held || row.state != model.PassStandsYes {
			t.Errorf("both pull requests open: %s at %s has state %q (present %t), want yes", want.check, want.head, row.state, held)
		}
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, want.otherHead, want.check); held {
			t.Errorf("both pull requests open: %s at %s has state %q/%q, want no state", want.check, want.otherHead, row.state, row.reason)
		}
	}
	t.Run("state events while both pull requests are open", func(t *testing.T) {
		states := slices.DeleteFunc(events, func(event checkStatesEvent) bool { return event.check() == "" })
		wantEventSet(t, "the two passes", states,
			stateWant{"part", ciJobCommit, "yes", ""}, stateWant{"whole", ciJobHead, "yes", ""})
		for _, event := range states {
			if event.Issue != rig.issue || event.Payload.Repo != ciJobRepository {
				t.Errorf("state event %s, want issue %s in %s", event.line(), rig.issue, ciJobRepository)
			}
		}
	})

	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, heads, 1, partRef, ciJobCommit, &partMerged)
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "part merged", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
	requireBranchCheck(t, "part merged", checkOf(t, read, "whole"), both, wholeHead, "yes", "")

	wholeMerged := partMerged.Add(time.Hour)
	writeBranchCheckHead(t, heads, 2, wholeIssueRef, finalHead, &wholeMerged)
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	mergedHeads := []string{ciJobCommit, finalHead}
	// The settlement rig cannot place an older pass through GitHub comparison.
	// The new head still has a definite no_result subject while the overall answer is unknown.
	for _, want := range []struct {
		check, head, aggregate, answer, reason string
		bases                                  []string
		number                                 int
	}{
		{"part", ciJobCommit, model.PassStandsYes, model.PassStandsYes, "", partCommits, 1},
		{"whole", finalHead, model.PassStandsUnknown, model.PassStandsNo, model.PassSubjectReasonNoResult, mergedHeads, 2},
	} {
		check := checkOf(t, read, want.check)
		requireBranchCheck(t, "both merged without a new result", check, want.bases, []string{want.head}, want.aggregate, "")
		for _, basis := range check.ComparedWith {
			number := 1
			if basis.Commit == finalHead {
				number = 2
			}
			if !basis.Merged || basis.PullRequest == nil || *basis.PullRequest != number {
				t.Errorf("%s comparison basis %+v, want merged pull request #%d", want.check, basis, number)
			}
		}
		subjects := check.PassStands.Subjects
		if len(subjects) != 1 || subjects[0].Basis.Commit != want.head || !subjects[0].Basis.Merged ||
			subjects[0].Basis.PullRequest == nil || *subjects[0].Basis.PullRequest != want.number ||
			subjects[0].Answer != want.answer || subjects[0].Reason != want.reason {
			t.Errorf("%s subjects %+v, want only merged pull request #%d at %s with %q/%q",
				want.check, subjects, want.number, want.head, want.answer, want.reason)
		}
	}

	t.Run("a fresh pass at the whole pull request's final head", func(t *testing.T) {
		recordStored(t, rig.handler, rig.issue, "whole", finalHead)
		read := readResultsWithApplicability(t, rig.handler, rig.issue)
		requireBranchCheck(t, "both pull requests merged", checkOf(t, read, "part"), partCommits, partCommits, "yes", "")
		whole := checkOf(t, read, "whole")
		requireBranchCheck(t, "both pull requests merged", whole, mergedHeads, []string{finalHead}, "yes", "")
		if len(whole.PassStands.Subjects) == 1 && whole.PassStands.Subjects[0].Answer != model.PassStandsYes {
			t.Errorf("whole's final head answer = %q, want yes", whole.PassStands.Subjects[0].Answer)
		}
	})

	lastMerged := wholeMerged.Add(time.Hour)
	writeBranchCheckHead(t, heads, 3, partRef, eachHeadH3, &lastMerged)
	all := []string{ciJobCommit, finalHead, eachHeadH3}
	final := []string{finalHead}
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	whole := checkOf(t, read, "whole")
	requireBranchCheck(t, "a newer scoped merge preserves the last applicable whole-issue pass", whole, all, final, "yes", "")
	recordStored(t, rig.handler, rig.issue, "whole", eachHeadH3)
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "a whole-issue result on the scoped merge does not change standing", checkOf(t, read, "whole"), all, final, "yes", "")

	t.Run("repository-qualified branches", checkQualifiedBranchesAcrossRepositories)
}

func TestResultsKeepAKnownForkOffTheTargetsBranches(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	text := ciCheckBlock("p1", `branches="`+partRef+`"`) + "\n" + ciCheckBlock("w1", "")
	if w := uploadVerification(t, rig.handler, rig.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, partRef, ciJobHead, nil)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $1, false from pull_request_heads where repo = $2 and number = 2`,
		rig.issue, ciJobRepository); err != nil {
		t.Fatal(err)
	}
	recordStored(t, rig.handler, rig.issue, "p1", ciJobCommit)
	recordStored(t, rig.handler, rig.issue, "w1", ciJobHead)

	read := readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "in-repo", checkOf(t, read, "p1"), []string{ciJobCommit}, []string{ciJobCommit}, "yes", "")
	both := []string{ciJobCommit, ciJobHead}
	requireBranchCheck(t, "the whole-issue check applies only to the fork", checkOf(t, read, "w1"), both, []string{ciJobHead}, "yes", "")
}

func TestExcludedHeadsRequireAnApplicabilityRequest(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	whole := ciCheckBlock("whole", "")
	part := ciCheckBlock("part", `branches="`+partRef+`"`)
	requireTaken(t, "write checks", uploadVerification(t, rig.handler, rig.issue, whole+"\n"+part), http.StatusCreated)
	older := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	included := older.Add(time.Hour)
	excluded := included.Add(time.Hour)
	writeBranchCheckHead(t, rig, 9, "legion/ACME-1-other", ciJobCommit, &older)
	writeBranchCheckHead(t, rig, 8, wholeIssueRef, ciJobHead, &included)
	writeBranchCheckHead(t, rig, 7, partRef, ciJobCommit, &excluded)
	recordStored(t, rig.handler, rig.issue, "whole", ciJobCommit)
	recordStored(t, rig.handler, rig.issue, "part", ciJobCommit)
	eachHeadResult(t, rig.handler, rig.issue, "whole", "tester", "fail", ciJobHead)

	const header = "Dispatch-Check-Applicability"
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			endpoint := "/api/" + version + "/issues/" + rig.issue + "/"
			read := func(t *testing.T, values ...string) displaymodel.CheckBlock {
				t.Helper()
				path := endpoint + "results"
				if version == "v2" {
					path = endpoint + "checks"
				}
				request := httptest.NewRequest(http.MethodGet, path, nil)
				request.Header.Set("X-Dispatch-User", "alice")
				for _, value := range values {
					request.Header.Add(header, value)
				}
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				requireTaken(t, "read the checks", response, http.StatusOK)
				if !slices.Contains(response.Header().Values("Vary"), header) {
					t.Errorf("Vary = %q, want %s on every representation", response.Header().Values("Vary"), header)
				}
				if version == "v1" {
					return checkOf(t, decodeBody[issueResults](t, response), "whole")
				}
				for _, check := range decodeBody[issueChecksV2](t, response).Items {
					if check.BlockID == "whole" {
						return check.CheckBlock
					}
				}
				t.Fatal("v2 returned no whole check")
				return displaymodel.CheckBlock{}
			}
			for _, values := range [][]string{nil, {"0"}, {"1", "0"}} {
				defaultRead := read(t, values...)
				requireBranchCheck(t, "an earlier client cannot select a shared excluded commit", defaultRead,
					[]string{ciJobHead}, []string{ciJobHead}, model.PassStandsNo, "")
			}
			full := read(t, "1")
			requireBranchCheck(t, "the opted-in client can distinguish the pulls that share a commit", full,
				[]string{ciJobCommit, ciJobCommit, ciJobHead}, []string{ciJobHead}, model.PassStandsNo, "")
			for _, basis := range full.ComparedWith {
				if basis.PullRequest == nil || (basis.Applicability == model.CheckBasisExcluded) != (*basis.PullRequest == 7) {
					t.Errorf("unexpected applicability for this comparison: %+v", basis)
				}
			}
			if len(full.PassStands.Subjects) != 1 || full.PassStands.Subjects[0].Answer != model.PassStandsNo ||
				full.PassStands.Subjects[0].Reason != model.PassStandsReasonFail {
				t.Errorf("the included failure must still decide standing: %+v", full.PassStands)
			}
		})
	}
	closeCheckRefusal(t, closeCheckPatch(t, rig.handler, rig.issue, "done"), http.StatusConflict, closeCheckNotPassing, "whole (no, fail)")
}

func TestAWholeIssueCheckKeepsMergedHeadsInItsComparison(t *testing.T) {
	t.Parallel()
	rig := newHeadRuleRig(t)
	text := ciCheckBlock("part", `branches="`+partRef+`"`) + "\n" + ciCheckBlock("whole", "")
	if w := uploadVerification(t, rig.handler, rig.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	writeBranchCheckHead(t, rig, 3, "legion/ACME-1-other", eachHeadH3, nil)
	recordStored(t, rig.handler, rig.issue, "whole", ciJobHead)
	recordStored(t, rig.handler, rig.issue, "whole", eachHeadH3)

	unnamed := []string{eachHeadH3, ciJobHead}
	slices.Sort(unnamed)
	all := []string{ciJobCommit, eachHeadH3, ciJobHead}
	read := readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "all open, with no whole-issue pass on the part", checkOf(t, read, "whole"), all, unnamed, "yes", "")

	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &partMerged)
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "named branch merged", checkOf(t, read, "whole"), all, unnamed, "yes", "")

	wholeMerged := partMerged.Add(time.Hour)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, &wholeMerged)
	read = readResultsWithApplicability(t, rig.handler, rig.issue)
	requireBranchCheck(t, "one unnamed branch merged", checkOf(t, read, "whole"), all, []string{eachHeadH3}, "yes", "")
}

func TestAWholeIssueCheckReadsItsOnlyHeadWhenAnotherCheckNamesTheBranch(t *testing.T) {
	t.Parallel()
	text := ciCheckBlock("part", `branches="`+partRef+`"`) + "\n" + ciCheckBlock("whole", "")
	withHead := newHeadRuleRig(t)
	if w := uploadVerification(t, withHead.handler, withHead.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, withHead, 1, partRef, ciJobCommit, nil)
	read := readResultsWithApplicability(t, withHead.handler, withHead.issue)
	part := []string{ciJobCommit}
	requireBranchCheck(t, "only a named branch", checkOf(t, read, "whole"), part, nil, "no", model.ReasonNoPullRequestOnBranches)

	noHead := newHeadRuleRig(t)
	if w := uploadVerification(t, noHead.handler, noHead.issue, text); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	read = readResults(t, noHead.handler, noHead.issue)
	comparedNothing(t, read, "whole", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
	whole := checkOf(t, read, "whole")
	if whole.PassStands.Reason != "" || len(whole.PassStands.Subjects) != 0 {
		t.Errorf("no pull request: pass_stands = %+v, want no reason and no subjects", whole.PassStands)
	}
}

func TestBranchScopedChecksUseTheirHeadsAcrossRepositories(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	const one, two = "acme/one", "acme/two"
	handler, database, served := resultsGitHubServed(t, map[string]bool{one: true, two: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "SCOPE", one, "A part in one repository")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		ciCheckBlock("part", `ci_repo="`+one+`" branches="`+partRef+`" run="Read the matching head."`)+"\n"+
			ciCheckBlock("foreign", `ci_repo="`+two+`" branches="`+partRef+`"`)+"\n"+
			ciCheckBlock("other", `ci_repo="`+one+`" branches="`+wholeIssueRef+`"`)+"\n"+
			ciCheckBlock("whole", ""))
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
	foreignFail := eachHeadResult(t, handler, issue.Key, "whole", "tester", "fail", eachHeadH1)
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

	applicable := delivery.PullRequestHead{Repo: one, Number: 6, HeadRef: "legion/work", HeadSHA: eachHeadH1}
	store(applicable, nil)
	localPass := recordStored(t, handler, issue.Key, "whole", eachHeadH1)
	if repo := storedCommitRepo(t, database, localPass); repo != nil {
		t.Fatalf("the applicable result must belong to the issue's repository, got %s", *repo)
	}
	served.resultsReadingThrough = func(_ context.Context, repo, commit string) {
		if repo == two && commit == eachHeadH1 {
			t.Error("a known inventory-only head was sent through commit discovery")
		}
	}
	read = readResultsWithApplicability(t, handler, issue.Key)
	whole := checkOf(t, read, "whole")
	want := []string{eachHeadH1, eachHeadH1, eachHeadH1, eachHeadH2, eachHeadH3}
	requireBranchCheck(t, "a foreign fail at the same SHA does not cancel the applicable pass",
		whole, want, []string{eachHeadH1}, "yes", "")
	standsAt(t, read, "whole", foreignFail, "the visible foreign result", model.CommitOtherCommit, false)
	standsAt(t, read, "whole", localPass.ID, "the applicable repository result", model.CommitAtBasis, false)

	for _, route := range []struct{ prefix, suffix string }{
		{"/api/v1/issues/", "/results"},
		{"/api/v2/issues/", "/checks"},
	} {
		endpoint := route.prefix + issue.Key + route.suffix
		path := endpoint + "?at=" + eachHeadH1
		for _, invalid := range []string{
			path + "&at_repo=acme%ZZwidgets",
			path + "&at_repo=" + url.QueryEscape(one) + "&at_repo=acme%ZZwidgets",
			path + "&at_repo=" + url.QueryEscape(one) + "&at_repo=" + url.QueryEscape(two),
			path + "&at_repo=",
			path + "&at_repo=not-a-repository",
			endpoint + "?at_repo=" + url.QueryEscape(one),
		} {
			refused := dispatchRequest(t, handler, http.MethodGet, invalid, nil, "alice")
			requireTaken(t, "refuse an invalid repository selector", refused, http.StatusBadRequest)
			if code, _ := refusalOf(t, refused); code != "INVALID_QUERY" {
				t.Fatalf("the malformed repository selector returned %s, want INVALID_QUERY", code)
			}
		}
		for _, tc := range []struct{ repo, verdict, id string }{
			{one, "yes", localPass.ID},
			{two, "no", foreignFail},
		} {
			response := dispatchRequest(t, handler, http.MethodGet, path+"&at_repo="+url.QueryEscape(tc.repo), nil, "alice")
			requireTaken(t, "read the named result from one repository", response, http.StatusOK)
			var got displaymodel.CheckBlock
			if route.suffix == "/results" {
				got = checkOf(t, decodeBody[issueResults](t, response), "whole")
			} else {
				rows := decodeBody[issueChecksV2](t, response).Items
				i := slices.IndexFunc(rows, func(row checkV2) bool { return row.BlockID == "whole" })
				if i < 0 {
					t.Fatalf("the v2 scoped answer omitted the whole check: %+v", rows)
				}
				got = rows[i].CheckBlock
			}
			if len(got.ComparedWith) != 1 || got.ComparedWith[0].Repo != tc.repo ||
				got.PassStands.Answer != tc.verdict || !slices.Equal(got.PassStands.Results, []string{tc.id}) {
				t.Fatalf("the named result at %s in %s used a different repository: %+v", eachHeadH1, tc.repo, got)
			}
		}
	}
}

func TestWholeIssueResultsKeepTheirHeadsAcrossBranchAndRepositoryScopes(t *testing.T) {
	t.Parallel()
	const two = "acme/two"
	for _, tc := range []struct {
		name, scope, branch string
		names               bool
	}{
		{name: "an unqualified branch in its declared repository", scope: ciJobRepository, branch: partRef, names: true},
		{name: "a qualified branch in its declared repository", scope: ciJobRepository, branch: ciJobRepository + ":" + partRef, names: true},
		{name: "a qualified branch contradicts its declared repository", scope: ciJobRepository, branch: two + ":" + partRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database := resultsGitHubAnswering(t, map[string]bool{ciJobRepository: true, two: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			issue := issueInRepository(t, handler, "SCOPE", ciJobRepository, "A named branch applies within its repository")
			rig := headRuleRig{handler: handler, database: database, issue: issue.Key}
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("part", `ci_repo="`+tc.scope+`" branches="`+tc.branch+`"`)+"\n"+
					ciCheckBlock("foreign-whole", `ci_repo="`+two+`"`)+"\n"+
					ciCheckBlock("all", ""))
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
			read = readResultsWithApplicability(t, handler, issue.Key)
			requireBranchCheck(t, "the other repository still has no applicable part", checkOf(t, read, "foreign-whole"),
				[]string{eachHeadH2}, []string{eachHeadH2}, "yes", "")
			all := []string{eachHeadH1, eachHeadH2, eachHeadH3}
			subjects := all
			if tc.names {
				subjects = all[:2]
			}
			requireBranchCheck(t, "the whole-issue inventory retains all three deliveries", checkOf(t, read, "all"), all, subjects, "yes", "")
			part := checkOf(t, read, "part")
			if tc.names {
				head := []string{eachHeadH3}
				requireBranchCheck(t, "the explicit selector only reads the branch in its repository", part, head, head, "no", "")
			} else {
				requireBranchCheck(t, "the repository and qualified branch have no intersection", part, nil, nil, "no", model.ReasonNoPullRequestOnBranches)
			}
		})
	}
}

func TestAWholeIssueCheckComparesWithAllDeliveriesInItsCIRepository(t *testing.T) {
	t.Parallel()
	const one, two = "acme/one", "acme/two"
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{one: true, two: true}, github)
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
	github.deliver(t, one, eachHeadH1, completedRun(61, ciCheckRun, "success"))
	github.deliver(t, two, eachHeadH2, completedRun(62, ciCheckRun, "failure"))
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

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store(partInTwo, &merged)
	store(delivery.PullRequestHead{Repo: one, Number: 2, HeadRef: part, HeadSHA: eachHeadH3}, nil)
	read = readResultsWithApplicability(t, handler, issue.Key)
	r = checkOf(t, read, "r")
	headsOfOne := []string{eachHeadH1, eachHeadH3}
	requireBranchCheck(t, "the scoped part remains visible without contributing CI", r, headsOfOne, headOfOne, "yes", "")
	requireBranchCheck(t, "the ordinary check passes at the applicable head", checkOf(t, read, "ordinary"),
		headsOfOne, headOfOne, "yes", "")
	if r.CI == nil || r.CI.Commit != eachHeadH1 || r.CI.Repo != one || len(r.Results) != 1 {
		t.Errorf("with the part open in acme/one, R's CI = %+v, want one result at %s", r.CI, eachHeadH1)
	}
	github.requireNoCIRead(t, "the reads of R with the part open in acme/two and then in acme/one")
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

	read := readResultsWithApplicability(t, handler, issue.Key)
	qHead, cHead := []string{eachHeadH2}, []string{eachHeadH3}
	requireBranchCheck(t, "all pull requests open", checkOf(t, read, "q"), qHead, qHead, "yes", "")
	consumer := checkOf(t, read, "c")
	requireBranchCheck(t, "all pull requests open", consumer, cHead, cHead, "no", "")
	if len(consumer.PassStands.Subjects) == 1 && consumer.PassStands.Subjects[0].Reason != model.PassSubjectReasonNoResult {
		t.Errorf("C's head reason = %q, want no_result", consumer.PassStands.Subjects[0].Reason)
	}
	all := []string{eachHeadH1, eachHeadH2, eachHeadH3}
	requireBranchCheck(t, "all pull requests open, with a whole-issue pass only on the first", checkOf(t, read, "whole"), all, []string{eachHeadH1}, "yes", "")

	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, head := range heads[1:] {
		writeHead(head, &merged)
	}
	read = readResultsWithApplicability(t, handler, issue.Key)
	requireBranchCheck(t, "only the same-named branch in acme/one is open", checkOf(t, read, "q"), qHead, qHead, "yes", "")
	requireBranchCheck(t, "only the same-named branch in acme/one is open", checkOf(t, read, "whole"),
		all, []string{eachHeadH1}, "yes", "")
}

func TestCheckBranchesSchemaServesNamesAndRefusesInvalidValues(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{ciJobRepository: true}, github)
	issue := issueInRepository(t, handler, "ACME", ciJobRepository, "CI checks a part and the work as a whole")
	rig := headRuleRig{handler: handler, database: database, issue: issue.Key}
	text := ciCheckBlock("part", ciCheckKept+` branches="`+ciJobRepository+":"+partRef+`"`) + "\n" + ciCheckBlock("whole", ciCheckKept)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", text)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, ciJobHead, nil)
	github.deliver(t, ciJobRepository, ciJobCommit, completedRun(51, ciCheckRun, "success"))
	github.deliver(t, ciJobRepository, ciJobHead, completedRun(52, ciCheckRun, "success"))

	read := readResultsWithApplicability(t, handler, issue.Key)
	part, whole := checkOf(t, read, "part"), checkOf(t, read, "whole")
	if part.CI == nil || part.CI.Commit != ciJobCommit || len(part.Results) != 1 || part.PassStands.Answer != "yes" {
		t.Errorf("part's CI = %+v, %d results, pass_stands %q; want one result and a pass at %s", part.CI, len(part.Results), part.PassStands.Answer, ciJobCommit)
	}
	both := []string{ciJobCommit, ciJobHead}
	requireBranchCheck(t, "CI proves the whole check at its applicable head", whole, both, []string{ciJobHead}, "yes", "")
	if whole.CI == nil || whole.CI.Commit != ciJobHead || len(whole.Results) != 1 {
		t.Errorf("whole's CI = %+v, %d results; want one result at %s", whole.CI, len(whole.Results), ciJobHead)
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
	github.requireNoCIRead(t, "the reads of the part and the whole")
}

func TestAFailedDiscoveryLeavesABranchCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	const (
		branchCheck = ":::check{#b1 surface=\"cli\" run=\"go test ./...\" branches=\"" + partRef + "\"}\nThe server records a result against a check.\n:::\n"
		branchPass  = "b1's pass at a commit no head names"
	)
	for _, row := range []struct {
		name                  string
		fails                 bool
		attempts              int
		nothing, pass, stands string
	}{
		{"control: the discovery answers, naming no pull request", false, 1, model.ReasonNoPullRequestOnBranches,
			model.PassStandsNo + " (" + model.ReasonNoPullRequestOnBranches + ")", model.CommitOtherCommit},
		{"commit-pulls answers 502 until its retries are spent", true, pageAttempts, model.ReasonReadFailed, notKnownPass, notKnownResult},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, caller := range discoveryCallers {
				t.Run(caller.who, func(t *testing.T) {
					rig := newDiscoveryRig(t, appKey, "FDR")
					rig.upload(t, branchCheck)
					storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
					rig.record(t, branchPass, "b1", "pass", unheadedCommit)
					if row.fails {
						rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					}
					read, asked := rig.read(t, caller, row.name)
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), row.attempts)
					if nothing := checkOf(t, read, "b1").ComparedNothing; nothing != row.nothing {
						t.Errorf("b1 compares with nothing for %q, want %q", nothing, row.nothing)
					}
					wantComparedWith(t, read, "b1")
					rig.wantStands(t, read, "b1", branchPass, row.stands)
					wantPass(t, read, "b1", row.pass)
				})
			}
		})
	}
	for _, row := range []struct {
		name          string
		fails         bool
		attempts      int
		nothing, pass string
	}{
		{"unnamed check with answered discovery", false, 1, model.ReasonNoPullRequestOnBranches, model.PassStandsNo + " (" + model.ReasonNoPullRequestOnBranches + ")"},
		{"unnamed check with failed discovery", true, pageAttempts, model.ReasonReadFailed, notKnownPass},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, caller := range discoveryCallers {
				t.Run(caller.who, func(t *testing.T) {
					rig := newDiscoveryRig(t, appKey, "FDR")
					rig.upload(t, ciCheckBlock("named", `branches="legion/work"`)+"\n"+ciCheckBlock("whole", ""))
					storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
					rig.record(t, "whole pass", "whole", "pass", unheadedCommit)
					if row.fails {
						rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					}
					read, asked := rig.read(t, caller, row.name)
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), row.attempts)
					if nothing := checkOf(t, read, "whole").ComparedNothing; nothing != row.nothing {
						t.Errorf("whole compares with nothing for %q, want %q", nothing, row.nothing)
					}
					wantComparedWith(t, read, "whole")
					wantPass(t, read, "whole", row.pass)
				})
			}
		})
	}
}
