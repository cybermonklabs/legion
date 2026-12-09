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
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func newCIRepositoryRig(t *testing.T) ciRepositoryRig {
	t.Helper()
	return newCIRepositoryRigOf(t, "")
}

// newCIRepositoryRigOf is a ciRepositoryRig whose c1 names ciRepo in ci_repo, and names none where
// ciRepo is "" (ciEachHeadVerification). A document naming one is written under the next
// release's manifest, the first that creates ci_repo (useTheNextReleasesManifest), and this
// build's manifest is put back before anything reads it, so each read is this build's own. The
// manifest is the package's, so a test that names a repository is serial. The App reads
// Acme/Widgets as well as acme/widgets and acme/infra, for the test of a row stored with capitals.
func newCIRepositoryRigOf(t *testing.T, ciRepo string) ciRepositoryRig {
	t.Helper()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubServed(t, map[string]bool{"acme/widgets": true, "Acme/Widgets": true, "acme/infra": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "RESRP", "acme/widgets", "A check CI proves in two repositories")
	if ciRepo == "" {
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	} else {
		restore := useTheNextReleasesManifest(t)
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciRepoVerification(ciRepo))
		restore()
	}
	return ciRepositoryRig{handler: handler, github: github, database: database, issue: issue.Key, write: func(repo string, number int, sha string) {
		writeHead(t, database, repo, number, sha, "open", issue.Key)
	}}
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

// TestEachRepositoryAtOneCommitDerivesItsOwnCIResult: R8 with two linked repositories at one
// commit. #70 of acme/widgets and #9 of acme/infra are open at ciRepositoryShared; go-checks
// passed there in acme/widgets and failed there in acme/infra. Each head's read derives a result
// of its own, so c1 holds the pass and the fail, both counted, and the commit holds a pass and a
// fail (R4): each head reads not known and names the two, and each carries the read of its own
// repository, so #9's reads the failure.
func TestEachRepositoryAtOneCommitDerivesItsOwnCIResult(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 70, ciRepositoryShared)
	rig.write("acme/infra", 9, ciRepositoryShared)
	rig.github.set("acme/widgets", ciRepositoryShared, completedRun(61, "go-checks", "success"))
	rig.github.set("acme/infra", ciRepositoryShared, completedRun(62, "go-checks", "failure"))
	read := rig.read(t)

	if widgets, infra := rig.github.requests("acme/widgets", ciRepositoryShared), rig.github.requests("acme/infra", ciRepositoryShared); widgets != 1 || infra != 1 {
		t.Fatalf("the commit was read %d times in acme/widgets and %d in acme/infra, want once in each", widgets, infra)
	}
	verdicts := map[string]string{}
	for _, result := range read.Results {
		if result.CommitSHA == ciRepositoryShared && result.NotCounted == "" {
			verdicts[result.ID] = result.Verdict
		}
	}
	if want := map[string]string{"ci-run:61": "pass", "ci-run:62": "fail"}; len(verdicts) != 2 || verdicts["ci-run:61"] != "pass" || verdicts["ci-run:62"] != "fail" {
		t.Fatalf("c1 counts the results %v at %s, want %v: one derived from each repository's run", verdicts, ciRepositoryShared, want)
	}
	if read.PassStands.Answer != "unknown" || read.PassStands.Reason != "pass_and_fail" {
		t.Fatalf("c1 reads %q (reason %q), want unknown for pass_and_fail", read.PassStands.Answer, read.PassStands.Reason)
	}
	ownRead := map[string]map[string]any{
		"acme/widgets": {"state": "pass", "repo": "acme/widgets", "commit": ciRepositoryShared, "result": "ci-run:61"},
		"acme/infra":   {"state": "fail", "repo": "acme/infra", "commit": ciRepositoryShared, "result": "ci-run:62"},
	}
	seen := map[string]bool{}
	for _, subject := range read.PassStands.Subjects {
		repo := subject.Basis.Repo
		if repo == "" {
			repo = "acme/widgets"
		}
		seen[repo] = true
		if subject.Answer != "unknown" || subject.Reason != "pass_and_fail" || !slices.Equal(subject.Results, []string{"ci-run:61", "ci-run:62"}) {
			t.Errorf("the head of %s#%d reads %q (reason %q) with results %v, want unknown for pass_and_fail, naming the pass ci-run:61 and the fail ci-run:62",
				repo, *subject.Basis.PullRequest, subject.Answer, subject.Reason, subject.Results)
		}
		ciReadWants(t, "the head of "+repo, subject.CI, ownRead[repo])
	}
	if len(read.PassStands.Subjects) != 2 || !seen["acme/widgets"] || !seen["acme/infra"] {
		t.Fatalf("c1's subjects are %+v, want the head of #70 of acme/widgets and of #9 of acme/infra", read.PassStands.Subjects)
	}
}

// TestEachHeadAtOneCommitNamesTheResultItsOwnRunDerived: #70 of acme/widgets and #9 of acme/infra
// are open at one commit, and go-checks concluded alike in both, acme/widgets' run the later. Each
// head reads the state of the results at the commit, and names as the result that decides it the
// one its own repository's run derived, never the other repository's newer one; each derived
// result stands at the pull request of its own head. The case runs with two passes and two fails.
func TestEachHeadAtOneCommitNamesTheResultItsOwnRunDerived(t *testing.T) {
	t.Parallel()
	for _, each := range []struct{ conclusion, answer, reason string }{
		{"success", "yes", ""},
		{"failure", "no", "fail"},
	} {
		t.Run(each.conclusion, func(t *testing.T) {
			t.Parallel()
			rig := newCIRepositoryRig(t)
			rig.write("acme/widgets", 70, ciRepositoryShared)
			rig.write("acme/infra", 9, ciRepositoryShared)
			widgets, infra := completedRun(71, "go-checks", each.conclusion), completedRun(72, "go-checks", each.conclusion)
			widgets["completed_at"], infra["completed_at"] = "2026-11-12T11:00:00Z", "2026-11-12T10:00:00Z"
			rig.github.set("acme/widgets", ciRepositoryShared, widgets)
			rig.github.set("acme/infra", ciRepositoryShared, infra)
			read := rig.read(t)

			own := map[string]string{"acme/widgets": "ci-run:71", "acme/infra": "ci-run:72"}
			number := map[string]int{"ci-run:71": 70, "ci-run:72": 9}
			if len(read.PassStands.Subjects) != 2 {
				t.Fatalf("c1's subjects are %+v, want the head of #70 of acme/widgets and of #9 of acme/infra", read.PassStands.Subjects)
			}
			for _, subject := range read.PassStands.Subjects {
				repo := subject.Basis.Repo
				if repo == "" {
					repo = "acme/widgets"
				}
				if subject.Answer != each.answer || subject.Reason != each.reason || !slices.Equal(subject.Results, []string{own[repo]}) {
					t.Errorf("the head of %s reads %q (reason %q) decided by %v, want %q (reason %q) decided by its own run's %s",
						repo, subject.Answer, subject.Reason, subject.Results, each.answer, each.reason, own[repo])
				}
			}
			for _, result := range read.Results {
				want, derived := number[result.ID]
				if !derived {
					continue
				}
				if basis := result.CommitStands.Basis; result.CommitStands.Answer != "at_basis" || basis == nil || basis.PullRequest == nil || *basis.PullRequest != want {
					t.Errorf("the result %s stands %+v at %+v, want at_basis at #%d, the head its run was read at", result.ID, result.CommitStands.Answer, basis, want)
				}
				delete(number, result.ID)
			}
			if len(number) != 0 {
				t.Errorf("c1's results hold no result %v", number)
			}
		})
	}
}

// TestTheCIReadNamesItsHeadAndTheResultItDerived: each CI read names the head it is of, its commit
// and its repository, and the read whose run passed or failed names the result it derived, so a
// reader finds that result by its id. #70 of acme/widgets passed, #71 of acme/widgets has a run
// still going, and #9 of acme/infra GitHub cannot be read for: the three name their heads, and
// only #70's names a result. An issue with no pull request names no head at all.
func TestTheCIReadNamesItsHeadAndTheResultItDerived(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/widgets", 71, ciEachHeadH2)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(63, "go-checks", "success"))
	rig.github.set("acme/widgets", ciEachHeadH2, map[string]any{"id": 64, "name": "go-checks", "status": "in_progress", "conclusion": nil})
	read := rig.read(t)

	if !slices.ContainsFunc(read.Results, func(result ciRepositoryResult) bool {
		return result.ID == "ci-run:63" && result.CommitSHA == ciEachHeadH1
	}) {
		t.Fatalf("c1's results %+v hold no result ci-run:63 at %s", read.Results, ciEachHeadH1)
	}
	want := map[string]map[string]any{
		ciEachHeadH1: {"state": "pass", "commit": ciEachHeadH1, "repo": "acme/widgets", "result": "ci-run:63"},
		ciEachHeadH2: {"state": "no_result", "case": "not_completed", "commit": ciEachHeadH2, "repo": "acme/widgets", "result": nil},
		ciEachHeadH3: {"state": "unread", "commit": ciEachHeadH3, "repo": "acme/infra", "result": nil},
	}
	for _, subject := range read.PassStands.Subjects {
		wanted, named := want[subject.Basis.Commit]
		if !named {
			t.Fatalf("c1 names a subject at %s, which no pull request of the test is open at", subject.Basis.Commit)
		}
		ciReadWants(t, "the head at "+subject.Basis.Commit, subject.CI, wanted)
		delete(want, subject.Basis.Commit)
	}
	if len(want) != 0 {
		t.Fatalf("c1 names no subject at %v", want)
	}
	// The check's own read is the open pull request's of the highest number, #71.
	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "no_result", "commit": ciEachHeadH2, "repo": "acme/widgets", "result": nil})

	t.Run("no head", func(t *testing.T) {
		t.Parallel()
		rig := newCIRepositoryRig(t)
		read := rig.read(t)
		ciReadWants(t, "c1's read with no pull request", read.CI,
			map[string]any{"state": "no_result", "case": "no_head", "commit": nil, "repo": nil, "result": nil})
	})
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

// TestACheckNamingItsRepositoryStandsOnThatRepositorysHeadAlone: R3. c1 names acme/widgets in
// ci_repo; #70 of acme/widgets is open at ciEachHeadH1, where go-checks passed, and #9 of
// acme/infra is open at ciEachHeadH3, which holds no run of that name. c1's one subject is #70's
// head, a pass of c1 stands there, and GitHub is asked nothing for #9's head. The read serves
// ci_repo as written.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryStandsOnThatRepositorysHeadAlone(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(81, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(82, "lint", "success"))
	read := rig.read(t)

	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the head of acme/widgets, the repository it names",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciEachHeadH1}) {
		t.Errorf("c1's subjects are at %v, want the head of #70 of acme/widgets (%s) alone", subjects, ciEachHeadH1)
	}
	if asked := rig.github.requests("acme/infra", ciEachHeadH3); asked != 0 {
		t.Errorf("GitHub was asked %d times for the check runs at the head of #9 of acme/infra, want never: it is no head of c1", asked)
	}
	requireCheckMember(t, servedCheckMembers(t, rig.handler, rig.issue), "c1", "ci_repo", `"acme/widgets"`)
}

// TestACheckNamingItsRepositoryReadsNoOnAFailThere: c1 names acme/widgets, and go-checks failed at
// the head of #70 of acme/widgets, while #9 of acme/infra is open with no run of that name. c1
// reads no, and its one subject, #70's head, reads no for fail.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryReadsNoOnAFailThere(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(81, "go-checks", "failure"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(82, "lint", "success"))
	read := rig.read(t)

	if read.PassStands.Answer != "no" {
		t.Errorf("c1 reads %q (reason %q), want no: go-checks failed at the head of acme/widgets", read.PassStands.Answer, read.PassStands.Reason)
	}
	subjects := read.PassStands.Subjects
	if len(subjects) != 1 || subjects[0].Basis.Commit != ciEachHeadH1 || subjects[0].Answer != "no" || subjects[0].Reason != "fail" {
		t.Fatalf("c1's subjects are %+v, want the head of #70 of acme/widgets (%s) alone, reading no for fail", subjects, ciEachHeadH1)
	}
}

// TestACheckNamingItsRepositoryDerivesNothingFromAnotherRepositorysRun: c1 names acme/widgets, and
// go-checks passed at the head of #70 of acme/widgets and failed at the head of #9 of acme/infra.
// c1 holds no result derived from acme/infra's run, and a pass of it stands on acme/widgets' run.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryDerivesNothingFromAnotherRepositorysRun(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(83, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(84, "go-checks", "failure"))
	read := rig.read(t)

	for _, result := range read.Results {
		if result.ID == "ci-run:84" {
			t.Errorf("c1 holds %+v, a result derived from the run of acme/infra, which is no repository of c1", result)
		}
	}
	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the head of acme/widgets, and the fail of acme/infra is no answer of c1",
			read.PassStands.Answer, read.PassStands.Reason)
	}
}

// TestACheckNamingItsRepositoryReadsItsOwnOpenHeadOfALowerNumber: c1 names acme/widgets, whose #5
// is open at ciEachHeadH1, and #9 of acme/infra, the higher number, is open at ciEachHeadH3, with
// go-checks passed at both. c1's own read is the read of #5's head in acme/widgets, the open pull
// request of the highest number in the repository c1 names.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryReadsItsOwnOpenHeadOfALowerNumber(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 5, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(85, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(86, "go-checks", "success"))
	read := rig.read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciEachHeadH1, "result": "ci-run:85"})
}

// TestAReadAtAnotherRepositorysHeadIsNotDerivedThere: c1 names acme/widgets; #70 of acme/widgets is
// open at ciEachHeadH1 and #9 of acme/infra at ciEachHeadH3. A read at #9's head (?at=) reads c1 as
// not_derived_at, whose detail names the head of #70 of acme/widgets as the one head c1 is derived
// at, and never the head of acme/infra.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestAReadAtAnotherRepositorysHeadIsNotDerivedThere(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(81, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(82, "go-checks", "success"))
	read := rig.readAt(t, ciEachHeadH3)

	ciReadWants(t, "c1's read at the head of acme/infra", read.CI, map[string]any{"state": "no_result", "case": "not_derived_at", "commit": ciEachHeadH3, "repo": nil})
	detail, _ := read.CI["detail"].(string)
	if !strings.Contains(detail, ciEachHeadH1+", the head of acme/widgets#70") || strings.Contains(detail, "acme/infra") {
		t.Errorf("c1's read at %s says %q, want it to name the head of acme/widgets#70 (%s) as the head c1 is derived at, and never acme/infra",
			ciEachHeadH3, detail, ciEachHeadH1)
	}
}

// TestACheckNamingItsRepositoryReadsItsRowsWhateverTheirCase: the repository c1 names and the
// repository its pull request's row is stored under are one repository whatever their letter
// case, each way round. #70 is open at ciEachHeadH1, where go-checks passed, and #9 of acme/infra
// at ciEachHeadH3, where it failed: c1 stands on #70's head, its one subject, whose read names the
// repository as the row stores it. The read serves ci_repo as written.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads; so neither case is either.
func TestACheckNamingItsRepositoryReadsItsRowsWhateverTheirCase(t *testing.T) {
	for _, each := range []struct{ name, ciRepo, row string }{
		{"a row with capitals", "acme/widgets", "Acme/Widgets"},
		{"a ci_repo with capitals", "Acme/Widgets", "acme/widgets"},
	} {
		t.Run(each.name, func(t *testing.T) {
			rig := newCIRepositoryRigOf(t, each.ciRepo)
			rig.write(each.row, 70, ciEachHeadH1)
			rig.write("acme/infra", 9, ciEachHeadH3)
			rig.github.set(each.row, ciEachHeadH1, completedRun(81, "go-checks", "success"))
			rig.github.set("acme/infra", ciEachHeadH3, completedRun(82, "go-checks", "failure"))
			read := rig.read(t)

			if read.PassStands.Answer != "yes" {
				t.Errorf("c1 (ci_repo %s) reads %q (reason %q), want yes: go-checks passed at the head of %s#70, of the repository it names",
					each.ciRepo, read.PassStands.Answer, read.PassStands.Reason, each.row)
			}
			if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciEachHeadH1}) {
				t.Errorf("c1's subjects are at %v, want the head of %s#70 (%s) alone", subjects, each.row, ciEachHeadH1)
			}
			ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": each.row, "commit": ciEachHeadH1})
			requireCheckMember(t, servedCheckMembers(t, rig.handler, rig.issue), "c1", "ci_repo", `"`+each.ciRepo+`"`)
		})
	}
}

// TestACheckNamingItsRepositoryReadsTheHeadThatMergedLastThere: only #9 of acme/infra is open, and
// acme/widgets, which c1 names, holds two merged pull requests, #69, which merged last, and #70,
// which merged before it. c1 is read at #69's final head alone: its read names that head of
// acme/widgets, it is c1's one subject, and GitHub is asked nothing at #70's final head, which an
// order by number would read, nor at #9's head.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryReadsTheHeadThatMergedLastThere(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	rig.write("acme/infra", 9, ciEachHeadH3)
	writeWidgetsMergedLastAtTheLowerNumber(t, rig)
	rig.github.set("acme/widgets", ciRepoWidgetsNewest, completedRun(87, "go-checks", "success"))
	rig.github.set("acme/widgets", ciRepoWidgetsOlder, completedRun(88, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(89, "go-checks", "success"))
	read := rig.read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciRepoWidgetsNewest, "result": "ci-run:87"})
	if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciRepoWidgetsNewest}) {
		t.Errorf("c1's subjects are at %v, want the final head of #69 of acme/widgets (%s) alone", subjects, ciRepoWidgetsNewest)
	}
	if older, infra := rig.github.requests("acme/widgets", ciRepoWidgetsOlder), rig.github.requests("acme/infra", ciEachHeadH3); older != 0 || infra != 0 {
		t.Errorf("GitHub was asked for the check runs at #70 of acme/widgets %d times and at #9 of acme/infra %d times, want neither", older, infra)
	}
}

// TestACheckNamingItsRepositoryReadAtAnOlderMergeThereReadsItsOwnRunAlone: R3. c1 names
// acme/widgets, which holds #69, which merged last, and #70, which merged before it, and #9 of
// acme/infra is open at #70's final head, ciRepoWidgetsOlder. go-checks passed at both final heads
// in acme/widgets and failed at ciRepoWidgetsOlder in acme/infra. A read at that commit (?at=)
// reads c1 there in acme/widgets alone: its `ci` is the pass of #70's final head, c1 holds the
// pass derived from that run and neither a result of acme/infra's run nor any fail, a pass of it
// stands there, and GitHub is asked nothing for acme/infra's runs.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryReadAtAnOlderMergeThereReadsItsOwnRunAlone(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	writeWidgetsMergedLastAtTheLowerNumber(t, rig)
	rig.write("acme/infra", 9, ciRepoWidgetsOlder)
	rig.github.set("acme/widgets", ciRepoWidgetsNewest, completedRun(101, "go-checks", "success"))
	rig.github.set("acme/widgets", ciRepoWidgetsOlder, completedRun(102, "go-checks", "success"))
	rig.github.set("acme/infra", ciRepoWidgetsOlder, completedRun(103, "go-checks", "failure"))
	read := rig.readAt(t, ciRepoWidgetsOlder)

	ciReadWants(t, "c1's read at the final head of #70 of acme/widgets", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciRepoWidgetsOlder, "result": "ci-run:102"})
	if !slices.ContainsFunc(read.Results, func(result ciRepositoryResult) bool {
		return result.ID == "ci-run:102" && result.Verdict == "pass" && result.CommitSHA == ciRepoWidgetsOlder
	}) {
		t.Errorf("c1 holds the results %+v, want among them ci-run:102, the pass derived from the run of acme/widgets at %s",
			read.Results, ciRepoWidgetsOlder)
	}
	for _, result := range read.Results {
		if result.ID == "ci-run:103" || result.Verdict == "fail" {
			t.Errorf("c1 holds %+v, want no result derived from the run of acme/infra (ci-run:103) and no fail: acme/infra is no repository of c1", result)
		}
	}
	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 at %s reads %q (reason %q), want yes: go-checks passed there in acme/widgets, and the fail of acme/infra there is no answer of c1",
			ciRepoWidgetsOlder, read.PassStands.Answer, read.PassStands.Reason)
	}
	if asked := rig.github.requests("acme/infra", ciRepoWidgetsOlder); asked != 0 {
		t.Errorf("GitHub was asked %d times for the check runs of acme/infra at %s, want never: acme/infra is no repository of c1", asked, ciRepoWidgetsOlder)
	}
}

// TestACheckNamingItsRepositoryIsNotHeldByAnotherRepositorysUnorderedMerges: no pull request of the
// issue is open. acme/widgets, which c1 names, holds #69 and #70, which can be ordered, and #69
// merged last; acme/infra holds #9 and #10, and #10 holds no time of its merge though the rule this
// build judges by has offered it, so no read gives it one and acme/infra's merges cannot be
// ordered. c1 does not read read_failed: it reads #69's final head, where go-checks passed, and a
// pass of it stands.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryIsNotHeldByAnotherRepositorysUnorderedMerges(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets")
	writeWidgetsMergedLastAtTheLowerNumber(t, rig)
	writeHead(t, rig.database, "acme/infra", 9, ciRepoInfraTimed, "merged", rig.issue)
	writeHead(t, rig.database, "acme/infra", 10, ciRepoInfraUntimed, "merged", rig.issue)
	// writeHead stores a merged row with a time of merge and this build's rule; #10 keeps the rule
	// and loses the time, as a row the reconcile offered and GitHub gave no time for.
	if _, err := rig.database.Pool.Exec(t.Context(),
		`update pull_request_heads set merged_at = null where repo = 'acme/infra' and number = 10`); err != nil {
		t.Fatalf("leave acme/infra#10 with no time of merge: %v", err)
	}
	rig.github.set("acme/widgets", ciRepoWidgetsNewest, completedRun(87, "go-checks", "success"))
	read := rig.read(t)

	if read.CI["case"] == "read_failed" {
		t.Fatalf("c1's read is %v, want no read_failed: the merges of acme/widgets, the repository c1 names, can be ordered", read.CI)
	}
	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciRepoWidgetsNewest})
	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the final head of #69 of acme/widgets, which merged last there",
			read.PassStands.Answer, read.PassStands.Reason)
	}
}

// TestACheckNamingItsRepositoryReadsReadFailedWhereItsOwnMergesCannotBeOrdered: R3, the mirror of
// TestACheckNamingItsRepositoryIsNotHeldByAnotherRepositorysUnorderedMerges. No pull request of the
// issue is open. acme/infra, which c1 does not name, holds #9 and #10, each with the time of its
// merge, so its merges can be ordered; acme/widgets, which c1 names, holds #69 and #70, and #70
// holds no time of its merge though the rule this build judges by has offered it, so no read gives
// it one and acme/widgets' merges cannot be ordered. go-checks passed at each of the four final
// heads. c1 reads read_failed, as an issue reads that case: its `ci` is unread and names no head,
// its detail names the issue in acme/widgets, no pass of it is known to stand (read_failed), and
// GitHub is asked nothing at any of the four heads. c1 is compared with the final heads of #69 and
// #70 of acme/widgets alone, and with no basis of acme/infra (R3): a check that names acme/widgets
// is compared with that repository's pull request heads alone. c1 naming no repository, over the
// same rows, reads them as the issue's: their merges, across both repositories, cannot be ordered,
// so it reads read_failed too, and its detail names the issue alone.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryReadsReadFailedWhereItsOwnMergesCannotBeOrdered(t *testing.T) {
	write := func(rig ciRepositoryRig) {
		t.Helper()
		writeWidgetsMergedLastAtTheLowerNumber(t, rig)
		writeHead(t, rig.database, "acme/infra", 9, ciRepoInfraTimed, "merged", rig.issue)
		writeHead(t, rig.database, "acme/infra", 10, ciRepoInfraUntimed, "merged", rig.issue)
		// writeHead stores a merged row with a time of merge and this build's rule; #70 keeps the rule
		// and loses the time, as a row the reconcile offered and GitHub gave no time for.
		if _, err := rig.database.Pool.Exec(t.Context(),
			`update pull_request_heads set merged_at = null where repo = 'acme/widgets' and number = 70`); err != nil {
			t.Fatalf("leave acme/widgets#70 with no time of merge: %v", err)
		}
		rig.github.set("acme/widgets", ciRepoWidgetsNewest, completedRun(104, "go-checks", "success"))
		rig.github.set("acme/widgets", ciRepoWidgetsOlder, completedRun(105, "go-checks", "success"))
		rig.github.set("acme/infra", ciRepoInfraTimed, completedRun(106, "go-checks", "success"))
		rig.github.set("acme/infra", ciRepoInfraUntimed, completedRun(107, "go-checks", "success"))
	}

	rig := newCIRepositoryRigOf(t, "acme/widgets")
	write(rig)
	read := rig.read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "unread", "case": "read_failed", "commit": nil, "repo": nil})
	if detail, _ := read.CI["detail"].(string); !strings.Contains(detail, " in acme/widgets") {
		t.Errorf("c1's read says %q, want it to name the issue in acme/widgets: the merges c1 cannot order are those of the repository it names", detail)
	}
	if read.PassStands.Answer != "unknown" || read.PassStands.Reason != "read_failed" {
		t.Errorf("c1 reads %q (reason %q), want unknown for read_failed: Dispatch cannot tell which merge of acme/widgets, the repository c1 names, is the newest",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	for _, head := range []struct{ repo, sha string }{
		{"acme/widgets", ciRepoWidgetsNewest}, {"acme/widgets", ciRepoWidgetsOlder},
		{"acme/infra", ciRepoInfraTimed}, {"acme/infra", ciRepoInfraUntimed},
	} {
		if asked := rig.github.requests(head.repo, head.sha); asked != 0 {
			t.Errorf("GitHub was asked %d times for the check runs of %s at %s, want never: c1 reads no head where it cannot order the merges of acme/widgets",
				asked, head.repo, head.sha)
		}
	}
	commits := make([]string, 0, len(read.ComparedWith))
	for _, basis := range read.ComparedWith {
		commits = append(commits, basis.Commit)
		if basis.Commit == ciRepoInfraTimed || basis.Commit == ciRepoInfraUntimed || basis.Repo == "acme/infra" {
			t.Errorf("c1 is compared with %+v, want no basis of acme/infra: R3, a check that names acme/widgets is compared with that repository's pull request heads alone", basis)
		}
	}
	slices.Sort(commits)
	if want := []string{ciRepoWidgetsNewest, ciRepoWidgetsOlder}; !slices.Equal(commits, want) {
		t.Errorf("c1 is compared with the commits %v, want exactly %v, the final heads of #69 and #70 of acme/widgets: R3, a check that names acme/widgets is compared with that repository's pull request heads alone",
			commits, want)
	}

	plain := newCIRepositoryRig(t)
	write(plain)
	read = plain.read(t)

	ciReadWants(t, "c1 naming no repository", read.CI, map[string]any{"state": "unread", "case": "read_failed", "commit": nil, "repo": nil})
	if detail, _ := read.CI["detail"].(string); strings.Contains(detail, " in acme/") {
		t.Errorf("c1 naming no repository says %q, want it to name the issue alone: it reads the merges of every repository", detail)
	}
	if read.PassStands.Answer != "unknown" || read.PassStands.Reason != "read_failed" {
		t.Errorf("c1 naming no repository reads %q (reason %q), want unknown for read_failed: Dispatch cannot tell which of the issue's merges is the newest",
			read.PassStands.Answer, read.PassStands.Reason)
	}
}

// TestACheckNamingNoRepositoryReadsEveryRepositorysOpenHead: R4. c1 names no repository; #70 of
// acme/widgets is open at ciEachHeadH1, where go-checks passed, and #9 of acme/infra at
// ciEachHeadH3, where it failed. c1's subjects are both heads, each carrying the read of its own
// repository, GitHub is asked once at each, and c1 reads no.
func TestACheckNamingNoRepositoryReadsEveryRepositorysOpenHead(t *testing.T) {
	t.Parallel()
	rig := newCIRepositoryRig(t)
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(91, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(92, "go-checks", "failure"))
	read := rig.read(t)

	want := map[string]map[string]any{
		ciEachHeadH1: {"state": "pass", "repo": "acme/widgets", "commit": ciEachHeadH1, "result": "ci-run:91"},
		ciEachHeadH3: {"state": "fail", "repo": "acme/infra", "commit": ciEachHeadH3, "result": "ci-run:92"},
	}
	for _, subject := range read.PassStands.Subjects {
		wanted, named := want[subject.Basis.Commit]
		if !named {
			t.Fatalf("c1 names a subject at %s, which no pull request of the test is open at", subject.Basis.Commit)
		}
		ciReadWants(t, "the head at "+subject.Basis.Commit, subject.CI, wanted)
		delete(want, subject.Basis.Commit)
	}
	if len(want) != 0 {
		t.Errorf("c1 names no subject at %v", want)
	}
	if widgets, infra := rig.github.requests("acme/widgets", ciEachHeadH1), rig.github.requests("acme/infra", ciEachHeadH3); widgets != 1 || infra != 1 {
		t.Errorf("GitHub was asked %d times at the head of acme/widgets and %d at the head of acme/infra, want once at each", widgets, infra)
	}
	if read.PassStands.Answer != "no" {
		t.Errorf("c1 reads %q (reason %q), want no: go-checks failed at the head of acme/infra", read.PassStands.Answer, read.PassStands.Reason)
	}
}

// TestACheckNamingARepositoryWithNoPullRequestReadsNoHead: c1 names acme/other, in which the issue
// has no pull request, while #70 of acme/widgets is open at ciEachHeadH1, where go-checks passed.
// c1's read is no_result for the case no_head, naming acme/other and no commit, GitHub is asked
// nothing at #70's head, and c1 reads no.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingARepositoryWithNoPullRequestReadsNoHead(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/other")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(93, "go-checks", "success"))
	read := rig.read(t)

	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "no_result", "case": "no_head", "repo": "acme/other", "commit": nil, "result": nil})
	if asked := rig.github.requests("acme/widgets", ciEachHeadH1); asked != 0 {
		t.Errorf("GitHub was asked %d times for the check runs at the head of #70 of acme/widgets, want never: it is no head of c1", asked)
	}
	if read.PassStands.Answer != "no" {
		t.Errorf("c1 reads %q (reason %q), want no: the issue has no pull request in acme/other", read.PassStands.Answer, read.PassStands.Reason)
	}
}

// TestACheckNamingARenamedRepositorysOldNameReadsItsRows: the deployment renamed oldco/widgets to
// acme/widgets, and Dispatch stores every pull request row under the new name. c1 names the old
// name in ci_repo; #70 of acme/widgets is open at ciEachHeadH1, where go-checks passed, and #9 of
// acme/infra is open at ciEachHeadH3, which holds no run of that name. c1 is read at #70's head
// alone, as a check naming acme/widgets is, and a pass of it stands there. Its ci_repo is served
// as written.
//
//nolint:paralleltest // it writes c1 under the next release's manifest, which every test of the package reads.
func TestACheckNamingARenamedRepositorysOldNameReadsItsRows(t *testing.T) {
	github := newCIEachHeadGitHub()
	options := resultsGitHubOptions(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	options.store, options.renames = renamedRepositoryStore(t, "RESRN", "oldco/widgets", "acme/widgets")
	handler, database, _ := newTestServer(t, options)
	setDefaultRepository(t, handler, "RESRN", "acme/widgets")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "RESRN", "title": "A check naming a renamed repository", "spec": "A spec\n"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[model.Issue](t, created)
	restore := useTheNextReleasesManifest(t)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciRepoVerification("oldco/widgets"))
	restore()
	rig := ciRepositoryRig{handler: handler, github: github, database: database, issue: issue.Key, write: func(repo string, number int, sha string) {
		writeHead(t, database, repo, number, sha, "open", issue.Key)
	}}
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(95, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(96, "lint", "success"))
	read := rig.read(t)

	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the head of acme/widgets, the new name of the repository it names",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciEachHeadH1}) {
		t.Errorf("c1's subjects are at %v, want the head of #70 of acme/widgets (%s) alone", subjects, ciEachHeadH1)
	}
	if asked := rig.github.requests("acme/infra", ciEachHeadH3); asked != 0 {
		t.Errorf("GitHub was asked %d times for the check runs at the head of #9 of acme/infra, want never: it is no head of c1", asked)
	}
	requireCheckMember(t, servedCheckMembers(t, handler, issue.Key), "c1", "ci_repo", `"oldco/widgets"`)
}

// TestACheckNamingItsRepositoryWithAGitSuffixReadsItsRows: c1 names acme/widgets.git, a name the
// rules of ci_repo take (refs.SplitGitHubRepo) and GitHub reads as acme/widgets, the name its rows
// are stored under. #70 of acme/widgets is open at ciEachHeadH1, where go-checks passed, and #9 of
// acme/infra at ciEachHeadH3, which holds no run of that name. c1 is read at #70's head alone and a
// pass of it stands there, as a check naming acme/widgets is. Its ci_repo is served as written.
//
//nolint:paralleltest // it writes c1 under the next release's manifest (newCIRepositoryRigOf), which every test of the package reads.
func TestACheckNamingItsRepositoryWithAGitSuffixReadsItsRows(t *testing.T) {
	rig := newCIRepositoryRigOf(t, "acme/widgets.git")
	rig.write("acme/widgets", 70, ciEachHeadH1)
	rig.write("acme/infra", 9, ciEachHeadH3)
	rig.github.set("acme/widgets", ciEachHeadH1, completedRun(97, "go-checks", "success"))
	rig.github.set("acme/infra", ciEachHeadH3, completedRun(98, "lint", "success"))
	read := rig.read(t)

	if read.PassStands.Answer != "yes" {
		t.Errorf("c1 reads %q (reason %q), want yes: go-checks passed at the head of acme/widgets, the repository acme/widgets.git names",
			read.PassStands.Answer, read.PassStands.Reason)
	}
	if subjects := ciSubjectCommits(read); !slices.Equal(subjects, []string{ciEachHeadH1}) {
		t.Errorf("c1's subjects are at %v, want the head of #70 of acme/widgets (%s) alone", subjects, ciEachHeadH1)
	}
	ciReadWants(t, "c1's own read", read.CI, map[string]any{"state": "pass", "repo": "acme/widgets", "commit": ciEachHeadH1, "result": "ci-run:97"})
	if asked := rig.github.requests("acme/infra", ciEachHeadH3); asked != 0 {
		t.Errorf("GitHub was asked %d times for the check runs at the head of #9 of acme/infra, want never: it is no head of c1", asked)
	}
	requireCheckMember(t, servedCheckMembers(t, rig.handler, rig.issue), "c1", "ci_repo", `"acme/widgets.git"`)
}
