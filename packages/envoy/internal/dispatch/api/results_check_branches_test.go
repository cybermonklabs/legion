package api

import (
	"fmt"
	"net/http"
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
	if !slices.Equal(compared, bases) || !slices.Equal(tested, subjects) || check.ComparedNothing != reason ||
		check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Errorf("%s, check %s: compared %v (%q), subjects %v, pass_stands %q (%q); want compared %v (%q), subjects %v, pass_stands %q (%q)",
			phase, check.BlockID, compared, check.ComparedNothing, tested, check.PassStands.Answer, check.PassStands.Reason, bases, reason, subjects, answer, reason)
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

	read := readResults(t, handler, issue.Key)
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
