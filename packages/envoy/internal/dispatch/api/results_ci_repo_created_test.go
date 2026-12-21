// results_ci_repo_created_test.go holds that this build creates check's ci_repo, which block
// schema version 14 reads and version 19 creates: under this build's own manifest, with no other
// manifest swapped in, a new version of an issue's Verification document puts ci_repo into a check
// CI proves that held none, and the write is taken. The results read then reads that check at the
// heads of the repository its ci_repo names alone, so the open pull request of a linked repository
// is no subject of it and GitHub is asked nothing at that pull request's head. The test reads the
// route's answer as JSON into the types of this file, so it builds at a commit whose manifest
// creates no ci_repo and fails there on its own assertion, the write's 201.
package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

// ciRepoCreatedRead is GET /api/v1/issues/{key}/results with only the members this file reads.
type ciRepoCreatedRead struct {
	Checks []ciRepoCreatedCheck `json:"checks"`
}

// ciRepoCreatedCheck is one check of the results read: its block id, its ci_repo as served, and
// its pass_stands.
type ciRepoCreatedCheck struct {
	BlockID    string `json:"block_id"`
	CIRepo     string `json:"ci_repo"`
	PassStands struct {
		Answer   string                 `json:"answer"`
		Reason   string                 `json:"reason"`
		Subjects []ciRepoCreatedSubject `json:"subjects"`
	} `json:"pass_stands"`
}

// ciRepoCreatedSubject is one subject of a check's pass_stands: the head it is at and the CI read
// at that head.
type ciRepoCreatedSubject struct {
	Basis struct {
		Commit      string `json:"commit"`
		PullRequest *int   `json:"pull_request"`
		Repo        string `json:"repo"`
	} `json:"basis"`
	CI *struct {
		State  string `json:"state"`
		Commit string `json:"commit"`
		Repo   string `json:"repo"`
	} `json:"ci"`
}

// TestThisBuildWritesAChecksCIRepoAndReadsItAtThatRepositorysHeadsAlone: an issue of acme/widgets
// whose verification.md holds c1, a check CI proves (ci_check go-checks) that names no repository.
// This build, under its own manifest, takes a new version of verification.md that adds
// ci_repo="acme/widgets" to c1, a write that puts ci_repo into a document that holds none. Then #70
// of acme/widgets is open at ciEachHeadH1, where go-checks passed, and #9 of acme/infra, which the
// issue links, is open at ciEachHeadH3, which holds no run of that name. GitHub lists each head's
// runs, and the listener's CI record holds them as GitHub's webhooks deliver them (deliver), so
// the read has GitHub's runs and the record's suites at both heads. c1 reads pass_stands yes with
// one subject, #70's head, whose CI read names acme/widgets; the read serves c1's ci_repo as
// written; and GitHub is asked nothing for #9's head.
func TestThisBuildWritesAChecksCIRepoAndReadsItAtThatRepositorysHeadsAlone(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	issue := issueInRepository(t, handler, "RESCR", "acme/widgets", "A check whose CI repository this build writes")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", ciEachHeadVerification)

	if written := uploadVerification(t, handler, issue.Key, ciRepoVerification("acme/widgets")); written.Code != http.StatusCreated {
		t.Fatalf("this build adding ci_repo to c1, in a verification.md that holds none: status=%d body=%s, want 201", written.Code, written.Body.String())
	}

	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
	github.set("acme/widgets", ciEachHeadH1, completedRun(81, "go-checks", "success"))
	github.deliver(t, "acme/widgets", 70, ciEachHeadH1)
	github.set("acme/infra", ciEachHeadH3, completedRun(82, "lint", "success"))
	github.deliver(t, "acme/infra", 9, ciEachHeadH3)

	response := dispatchRequest(t, handler, http.MethodGet, owner+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue.Key, response.Code, response.Body.String())
	}
	var read ciRepoCreatedRead
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue.Key, err)
	}
	var c1 *ciRepoCreatedCheck
	for index := range read.Checks {
		if read.Checks[index].BlockID == "c1" {
			c1 = &read.Checks[index]
		}
	}
	if c1 == nil {
		t.Fatalf("the results of %s hold no check c1: %s", issue.Key, response.Body.String())
	}

	if c1.CIRepo != "acme/widgets" {
		t.Errorf("c1 serves ci_repo %q, want \"acme/widgets\" as written", c1.CIRepo)
	}
	if c1.PassStands.Answer != "yes" {
		t.Errorf("c1 reads pass_stands %q (reason %q), want yes: go-checks passed at the head of acme/widgets, the repository it names",
			c1.PassStands.Answer, c1.PassStands.Reason)
	}
	subjects := c1.PassStands.Subjects
	if len(subjects) != 1 {
		t.Fatalf("c1 has %d subjects, want one, the head of #70 of acme/widgets (%s): %s", len(subjects), ciEachHeadH1, response.Body.String())
	}
	subject := subjects[0]
	number := 0
	if subject.Basis.PullRequest != nil {
		number = *subject.Basis.PullRequest
	}
	if subject.Basis.Commit != ciEachHeadH1 || number != 70 {
		t.Errorf("c1's one subject is at %s, the head of %s#%d, want the head of #70 of acme/widgets (%s)", subject.Basis.Commit, subject.Basis.Repo, number, ciEachHeadH1)
	}
	switch {
	case subject.CI == nil:
		t.Errorf("c1's subject at %s carries no CI read, want one that names acme/widgets", subject.Basis.Commit)
	case subject.CI.Repo != "acme/widgets":
		t.Errorf("c1's subject at %s carries a CI read of %q (state %q at %s), want one that names acme/widgets", subject.Basis.Commit, subject.CI.Repo, subject.CI.State, subject.CI.Commit)
	}
	if asked := github.requests("acme/infra", ciEachHeadH3); asked != 0 {
		t.Errorf("GitHub was asked %d times for the check runs at the head of #9 of acme/infra, want never: it is no head of c1", asked)
	}
}
