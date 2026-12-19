//go:build testhooks

// results_ci_each_repository_test.go holds GET /api/v1/issues/{key}/results to R8 where two
// repositories hold one commit: Dispatch derives one result at the head of each open pull
// request, from that pull request's own repository, so two linked repositories at one commit give
// two results, and each head carries the read of its own repository. It also holds the members of
// a CI read that name its head and the result it derived (model.CheckCI: commit, repo, result),
// and R3: a check that names the repository its CI runs in (`ci_repo`) is read at the heads of
// that repository alone, its letter case aside, while a check that names none is read at every
// repository's (R4). The tests read the route's answer as JSON into the types of this file, so
// they build at a commit before the rule and fail there on their own assertions.
package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciRepositoryShared is the commit both #70 of acme/widgets and #9 of acme/infra are open at.
const ciRepositoryShared = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"

// ciRepositoryRead is c1 as the results read answers it, with only the members these tests read.
// Each CI read is a map, so a test sees a member the answer leaves out as absent.
type ciRepositoryRead struct {
	CI      map[string]any       `json:"ci"`
	Results []ciRepositoryResult `json:"results"`
	// ComparedWith is c1's compared_with: the bases its results are compared with.
	ComparedWith []struct {
		Commit string `json:"commit"`
		Repo   string `json:"repo"`
	} `json:"compared_with"`
	PassStands struct {
		Answer   string `json:"answer"`
		Reason   string `json:"reason"`
		Subjects []struct {
			Basis struct {
				Commit      string `json:"commit"`
				PullRequest *int   `json:"pull_request"`
				Repo        string `json:"repo"`
			} `json:"basis"`
			Answer  string         `json:"answer"`
			Reason  string         `json:"reason"`
			Results []string       `json:"results"`
			CI      map[string]any `json:"ci"`
		} `json:"subjects"`
	} `json:"pass_stands"`
}

// ciRepositoryResult is one result of c1, with only the members these tests read.
type ciRepositoryResult struct {
	ID           string `json:"id"`
	Verdict      string `json:"verdict"`
	CommitSHA    string `json:"commit_sha"`
	NotCounted   string `json:"not_counted"`
	CommitStands struct {
		Answer string `json:"answer"`
		Basis  *struct {
			PullRequest *int   `json:"pull_request"`
			Repo        string `json:"repo"`
		} `json:"basis"`
	} `json:"commit_stands"`
}

// ciRepositoryRig is a Dispatch whose issue lives in acme/widgets and links pull requests of
// acme/infra, whose Verification document is ciEachHeadVerification (c1, ci_check go-checks) or
// c1 naming a repository in ci_repo (ciRepoVerification), and whose GitHub lists check runs by
// repository and commit (ciEachHeadGitHub). write stores an open pull request of the issue, and
// database is the rig's store, for the tests that store merged ones (writeHead,
// writeKnownMergeOnBase).
type ciRepositoryRig struct {
	handler  http.Handler
	github   *ciEachHeadGitHub
	database *store.Store
	issue    string
	write    func(repo string, number int, sha string)
}

// ciRepoVerification is c1 of ciEachHeadVerification naming repo in ci_repo: the repository whose
// CI runs go-checks.
func ciRepoVerification(repo string) string {
	return strings.Replace(ciEachHeadVerification, `ci_check="go-checks"`, `ci_check="go-checks" ci_repo="`+repo+`"`, 1)
}

// read is c1 as the results read answers it.
func (r ciRepositoryRig) read(t *testing.T) ciRepositoryRead {
	t.Helper()
	return r.readAt(t, "")
}

// readAt is c1 as the results read at the commit at answers it (?at=), and as read answers it
// where at is "".
func (r ciRepositoryRig) readAt(t *testing.T, at string) ciRepositoryRead {
	t.Helper()
	path := "/api/v1/issues/" + r.issue + "/results"
	if at != "" {
		path += "?at=" + at
	}
	response := dispatchRequest(t, r.handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			ciRepositoryRead
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID == "c1" {
			return check.ciRepositoryRead
		}
	}
	t.Fatalf("the read of %s holds no check c1: %s", r.issue, response.Body.String())
	return ciRepositoryRead{}
}

// ciReadWants fails the test unless ci, a CI read as the answer carries it, has each member of
// want with its value, and holds no member want maps to nil.
func ciReadWants(t *testing.T, what string, ci map[string]any, want map[string]any) {
	t.Helper()
	for member, value := range want {
		got, held := ci[member]
		switch {
		case value == nil && held:
			t.Errorf("%s: the CI read %v holds %s=%v, want it left out", what, ci, member, got)
		case value != nil && got != value:
			t.Errorf("%s: the CI read %v holds %s=%v, want %v", what, ci, member, got, value)
		}
	}
}

// The commits of the tests of a check that names its repository whose pull requests merged: the
// final heads of #69 and #70 of acme/widgets and of #9 and #10 of acme/infra, and the merge commit
// of #69. Each test says itself which of those pull requests holds the time of its merge and which
// merged last.
const (
	ciRepoWidgetsNewest = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	ciRepoWidgetsOlder  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	ciRepoInfraTimed    = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	ciRepoInfraUntimed  = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	ciRepoWidgetsMerge  = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
)

// ciSubjectCommits is the commit of each of c1's subjects, in the order the answer names them.
func ciSubjectCommits(read ciRepositoryRead) []string {
	commits := make([]string, 0, len(read.PassStands.Subjects))
	for _, subject := range read.PassStands.Subjects {
		commits = append(commits, subject.Basis.Commit)
	}
	return commits
}

// writeWidgetsMergedLastAtTheLowerNumber stores #69 and #70 of acme/widgets as merged pull
// requests of the rig's issue, each holding the time of its merge: #69 merged last, at
// ciRepoWidgetsNewest (writeKnownMergeOnBase), and #70 before it, at ciRepoWidgetsOlder
// (writeHead), so an order by number would name #70 as the newest.
func writeWidgetsMergedLastAtTheLowerNumber(t *testing.T, rig ciRepositoryRig) {
	t.Helper()
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 69, ciRepoWidgetsNewest, rig.issue, "main", ciRepoWidgetsMerge)
	writeHead(t, rig.database, "acme/widgets", 70, ciRepoWidgetsOlder, "merged", rig.issue)
}
