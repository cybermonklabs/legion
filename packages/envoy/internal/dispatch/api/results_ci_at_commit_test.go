// results_ci_at_commit_test.go holds GET /api/v1/issues/{key}/results?at=<commit> for a check CI
// proves: its `ci` answers about the commit the reader named and about no other commit. The issue
// holds two open pull requests whose heads differ, and the run the check names is on one of them.
// A head of a SHA-256 repository, 64 hex digits, reads as a 40-digit one does, on /api/v2 too.
package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ciAtCommitNoHead is a commit that heads no pull request of the issue.
const ciAtCommitNoHead = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"

// TestAReadAtACommitAnswersACheckCIProvesAtThatCommitAlone: H1 heads #70 and carries a run of
// go-checks that passed, and H2 heads #71, the open pull request of the highest number, and
// carries none. A read that names no commit, and a read at H2, answer H2's read, as before. A read
// at H1 answers H1's read, which the derivation made at that head. A read at a commit that heads
// no pull request holds no result there, names that commit and each head the check is derived
// at, and asks GitHub nothing about that commit.
func TestAReadAtACommitAnswersACheckCIProvesAtThatCommitAlone(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := issueInRepository(t, handler, "RESCIAT", "acme/widgets", "A check CI proves read at a commit")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", issue.Key)
	github.set("acme/widgets", ciEachHeadH1, completedRun(81, "go-checks", "success"))
	github.deliver(t, "acme/widgets", 70, ciEachHeadH1)
	github.set("acme/widgets", ciEachHeadH2, completedRun(82, "lint", "success"))
	github.deliver(t, "acme/widgets", 71, ciEachHeadH2)

	atNewest := checkOf(t, readResults(t, handler, issue.Key), "c1").CI
	want := &model.CheckCI{
		Run: "go-checks", State: model.CIStateNoResult, Case: ciCaseAbsent,
		Detail: fmt.Sprintf("No CI run named go-checks is on %s, the head of acme/widgets#71.", ciEachHeadH2),
		Line:   "- Check c1 (before_merge): CI run go-checks has no result (absent)",
		Commit: ciEachHeadH2, Repo: "acme/widgets",
	}
	if !reflect.DeepEqual(atNewest, want) {
		t.Fatalf("the read that names no commit answers ci %+v, want the read at H2 %+v", atNewest, want)
	}
	if atH2 := checkOf(t, readResultsAt(t, handler, issue.Key, ciEachHeadH2), "c1").CI; !reflect.DeepEqual(atH2, want) {
		t.Fatalf("the read at H2 answers ci %+v, want the read at H2 %+v", atH2, want)
	}

	atH1 := checkOf(t, readResultsAt(t, handler, issue.Key, ciEachHeadH1), "c1")
	want = &model.CheckCI{
		Run: "go-checks", State: model.CIStatePass, Case: "success",
		Detail: fmt.Sprintf("CI run go-checks concluded success at %s, the head of acme/widgets#70.", ciEachHeadH1),
		Line:   fmt.Sprintf("- Check c1 (before_merge): pass at %s, from CI run go-checks. The server builds at the head.", ciEachHeadH1),
		Commit: ciEachHeadH1, Repo: "acme/widgets", Result: ciResultIDPrefix + "81",
	}
	if !reflect.DeepEqual(atH1.CI, want) {
		t.Errorf("the read at H1 answers ci %+v, want the read at H1 %+v", atH1.CI, want)
	}
	if atH1.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("the read at H1 answers pass_stands %+v, want yes from the pass derived at H1", atH1.PassStands)
	}

	asked := github.requests("acme/widgets", ciAtCommitNoHead)
	atNoHead := checkOf(t, readResultsAt(t, handler, issue.Key, ciAtCommitNoHead), "c1")
	want = &model.CheckCI{
		Run: "go-checks", State: model.CIStateNoResult, Case: "not_derived_at",
		Detail: fmt.Sprintf("Dispatch holds no result of this check at %s, since it derives the check only at %s, the head of acme/widgets#71 and at %s, the head of acme/widgets#70.",
			ciAtCommitNoHead, ciEachHeadH2, ciEachHeadH1),
		Line:   "- Check c1 (before_merge): CI run go-checks has no result (not_derived_at)",
		Commit: ciAtCommitNoHead,
	}
	if !reflect.DeepEqual(atNoHead.CI, want) {
		t.Errorf("the read at a commit no pull request heads answers ci %+v, want %+v", atNoHead.CI, want)
	}
	if atNoHead.PassStands.Answer == model.PassStandsYes {
		t.Fatalf("the read at a commit no pull request heads answers pass_stands %+v, want no pass standing", atNoHead.PassStands)
	}
	if again := github.requests("acme/widgets", ciAtCommitNoHead); again != asked {
		t.Fatalf("the read at %s asked GitHub for its check runs %d times, want none", ciAtCommitNoHead, again-asked)
	}
}

// TestAReadAtASHA256HeadAnswersItsCheckCIProves: #70 is open at sha256Head, a pull request's head
// in a SHA-256 repository, and carries a run of go-checks that passed. The read that names no
// commit, the /api/v1 read at that head and the /api/v2 read at it each derive the pass at that
// head, and a pass stands there. A value of 63 or 65 hex digits, or the head in upper case, is 400
// INVALID_QUERY on both.
func TestAReadAtASHA256HeadAnswersItsCheckCIProves(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := issueInRepository(t, handler, "RESCI256", "acme/widgets", "A check CI proves at a SHA-256 head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, sha256Head, "open", issue.Key)
	github.set("acme/widgets", sha256Head, completedRun(81, "go-checks", "success"))
	github.deliver(t, "acme/widgets", 70, sha256Head)

	want := &model.CheckCI{
		Run: "go-checks", State: model.CIStatePass, Case: "success",
		Detail: fmt.Sprintf("CI run go-checks concluded success at %s, the head of acme/widgets#70.", sha256Head),
		Line:   fmt.Sprintf("- Check c1 (before_merge): pass at %s, from CI run go-checks. The server builds at the head.", sha256Head),
		Commit: sha256Head, Repo: "acme/widgets", Result: ciResultIDPrefix + "81",
	}
	for _, read := range []struct {
		what  string
		check displaymodel.CheckBlock
	}{
		{"the read that names no commit", checkOf(t, readResults(t, handler, issue.Key), "c1")},
		{"the /api/v1 read at the head", checkOf(t, readResultsAt(t, handler, issue.Key, sha256Head), "c1")},
		{"the /api/v2 read at the head", checkOf(t, readChecksV2At(t, handler, issue.Key, sha256Head), "c1")},
	} {
		if !reflect.DeepEqual(read.check.CI, want) {
			t.Errorf("%s answers ci %+v, want %+v", read.what, read.check.CI, want)
		}
		if read.check.PassStands.Answer != model.PassStandsYes {
			t.Errorf("%s answers pass_stands %+v, want yes", read.what, read.check.PassStands)
		}
	}
	for _, at := range []string{sha256Head[:63], sha256Head + "0", strings.ToUpper(sha256Head)} {
		for _, path := range []string{"/api/v1/issues/" + issue.Key + "/results?at=" + at, "/api/v2/issues/" + issue.Key + "/checks?at=" + at} {
			refused := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", path, refused.Code, refused.Body.String())
			}
		}
	}
}

// readChecksV2At is readChecksV2 with ?at=<commit>.
func readChecksV2At(t *testing.T, handler http.Handler, issue, at string) issueResults {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/checks?at="+at, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/checks?at=%s: status=%d body=%s", issue, at, response.Code, response.Body.String())
	}
	return issueResults{Issue: issue, Checks: decodeBody[page[displaymodel.CheckBlock]](t, response).Items}
}
