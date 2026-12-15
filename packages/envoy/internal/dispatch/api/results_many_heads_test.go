package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_many_heads_test.go holds the head rule of a `before_merge` check over an issue whose
// work is in ten open pull requests across three repositories: its own and two it links pull
// requests in. Each open head is a subject of every such check, whichever repository holds it, so
// a pass at nine of them is no pass of the check, and a read at one head answers for that head
// alone.

// The three repositories of TestTenOpenHeadsInThreeRepositoriesAreEachASubject: the one its issue
// resolves to, and two it links pull requests in.
const (
	manyHeadsOwn   = "acme/widgets"
	manyHeadsTools = "acme/tools"
	manyHeadsInfra = "acme/infra"
)

// manyHead is one open pull request of the issue: its repository, its number and the commit it is
// open at.
type manyHead struct {
	repo   string
	number int
	commit string
}

// String is the head as a failure names it.
func (h manyHead) String() string {
	return fmt.Sprintf("%s#%d at %s", h.repo, h.number, h.commit)
}

// manyHeads is the ten open pull requests: four of the issue's own repository, attributed to the
// issue, and three of each linked repository, which only the issue's links make its own.
func manyHeads() []manyHead {
	var heads []manyHead
	for index, number := range []int{70, 71, 72, 73} {
		heads = append(heads, manyHead{repo: manyHeadsOwn, number: number, commit: fmt.Sprintf("a%039x", index+1)})
	}
	for index, number := range []int{7, 8, 9} {
		heads = append(heads, manyHead{repo: manyHeadsTools, number: number, commit: fmt.Sprintf("b%039x", index+1)})
	}
	for index, number := range []int{17, 18, 19} {
		heads = append(heads, manyHead{repo: manyHeadsInfra, number: number, commit: fmt.Sprintf("c%039x", index+1)})
	}
	return heads
}

// TestTenOpenHeadsInThreeRepositoriesAreEachASubject reads, through the route, an issue whose work
// is in ten open pull requests (manyHeads), where k1 holds a pass at each head and its sibling k3 a
// pass at each head but the tenth, the last of acme/infra. Each check compares with exactly the ten
// heads and names each of them as a subject, by repository, number and commit; k1 answers yes, and
// k3 no, its tenth head no for want of a result and each other yes. A read at one head, the second
// of acme/tools (`?at=`), compares each check with that commit alone and answers for that head,
// where k3 holds a pass: yes, never the whole issue's no, and no subject.
//
// The control is the list of heads the test expects: with one head dropped from it, or one subject
// dropped from the answer the test reads, the test fails.
func TestTenOpenHeadsInThreeRepositoriesAreEachASubject(t *testing.T) {
	t.Parallel()
	heads := manyHeads()
	handler, database := resultsGitHubAnswering(t,
		map[string]bool{manyHeadsOwn: true, manyHeadsTools: true, manyHeadsInfra: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	issue := issueInRepository(t, handler, "MANY", manyHeadsOwn, "Work in ten pull requests across three repositories").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", siblingChecks)
	var links []string
	for _, head := range heads {
		attributed := issue
		if head.repo != manyHeadsOwn {
			attributed = ""
			links = append(links, fmt.Sprintf("https://github.com/%s/pull/%d", head.repo, head.number))
		}
		writeHead(t, database, head.repo, head.number, head.commit, "open", attributed)
	}
	linkPullRequests(t, handler, issue, links...)
	tenth := heads[len(heads)-1]
	for _, head := range heads {
		eachHeadResult(t, handler, issue, "k1", "tester", "pass", head.commit)
		if head != tenth {
			eachHeadResult(t, handler, issue, "k3", "tester", "pass", head.commit)
		}
	}

	read := readResults(t, handler, issue)
	for _, check := range []string{"k1", "k3"} {
		answered := checkOf(t, read, check)
		if got := manyHeadsOf(answered.ComparedWith); !slices.Equal(got, manyHeadNames(heads)) {
			t.Errorf("%s compares with %q, want exactly the ten open heads %q", check, got, manyHeadNames(heads))
		}
		subjects := make([]model.CheckBasis, 0, len(answered.PassStands.Subjects))
		for _, subject := range answered.PassStands.Subjects {
			subjects = append(subjects, subject.Basis)
		}
		if got := manyHeadsOf(subjects); !slices.Equal(got, manyHeadNames(heads)) {
			t.Errorf("%s names the subjects %q, want exactly the ten open heads %q", check, got, manyHeadNames(heads))
		}
	}
	if stands := checkOf(t, read, "k1").PassStands; stands.Answer != model.PassStandsYes {
		t.Errorf("k1, with a pass at each of the ten heads, answers %s, want yes", passText(stands))
	}
	k3 := checkOf(t, read, "k3").PassStands
	if k3.Answer != model.PassStandsNo {
		t.Errorf("k3, with a pass at nine heads and none at %s, answers %s, want no", tenth, passText(k3))
	}
	for _, subject := range k3.Subjects {
		want, reason := model.PassStandsYes, ""
		if manyHeadOf(subject.Basis) == tenth.String() {
			want, reason = model.PassStandsNo, model.PassSubjectReasonNoResult
		}
		if subject.Answer != want || subject.Reason != reason {
			t.Errorf("k3's subject %s answers %q (reason %q), want %q (reason %q)", manyHeadOf(subject.Basis), subject.Answer, subject.Reason, want, reason)
		}
	}

	at := heads[5]
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results?at="+at.commit, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s at %s: status=%d body=%s", issue, at, response.Code, response.Body.String())
	}
	atHead := decodeBody[issueResults](t, response)
	for _, check := range []string{"k1", "k3"} {
		answered := checkOf(t, atHead, check)
		if len(answered.ComparedWith) != 1 || answered.ComparedWith[0].Kind != model.CheckBasisNamed || answered.ComparedWith[0].Commit != at.commit {
			t.Errorf("%s read at %s compares with %+v, want that one commit alone", check, at, answered.ComparedWith)
		}
		stands := answered.PassStands
		if stands.Answer != model.PassStandsYes || stands.Commit != at.commit || len(stands.Subjects) != 0 {
			t.Errorf("%s read at %s answers %s at %q with the subjects %+v, want yes at that commit, its pass there, with no subject",
				check, at, passText(stands), stands.Commit, stands.Subjects)
		}
	}
}

// manyHeadNames is each head's name (manyHead.String), sorted.
func manyHeadNames(heads []manyHead) []string {
	names := make([]string, 0, len(heads))
	for _, head := range heads {
		names = append(names, head.String())
	}
	slices.Sort(names)
	return names
}

// manyHeadsOf is the name of the head each of bases names (manyHeadOf), sorted.
func manyHeadsOf(bases []model.CheckBasis) []string {
	names := make([]string, 0, len(bases))
	for _, basis := range bases {
		names = append(names, manyHeadOf(basis))
	}
	slices.Sort(names)
	return names
}

// manyHeadOf is a basis as manyHead.String names a head: a basis that names no repository is of the
// issue's own (headBasis), and one that names no pull request is no head at all.
func manyHeadOf(basis model.CheckBasis) string {
	repo := basis.Repo
	if repo == "" {
		repo = manyHeadsOwn
	}
	if basis.PullRequest == nil {
		return fmt.Sprintf("%s %s at %s, no pull request", basis.Kind, repo, basis.Commit)
	}
	return manyHead{repo: repo, number: *basis.PullRequest, commit: basis.Commit}.String()
}

// passText is a check's answer to the gate's question in short: the answer, and its reason where
// it gives one.
func passText(stands displaymodel.CheckPassStands) string {
	if stands.Reason == "" {
		return stands.Answer
	}
	return stands.Answer + " (" + stands.Reason + ")"
}
