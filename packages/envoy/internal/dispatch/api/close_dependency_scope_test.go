package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func scopedResultDiscoveryRig(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo, closeTools)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An unscoped check needs the head a scoped check's result discovers").Key
	closeCheckDocument(t, handler, issue,
		ciCheckBlock("k1", ciCheckOrdinary+` ci_repo="`+closeCheckRepo+`"`)+"\n"+ciCheckBlock("k2", ciCheckOrdinary))
	merged := closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", merged)
	closeCheckResult(t, handler, issue, "k2", "pass", merged)
	closeCheckResult(t, handler, issue, "k1", "fail", headCommit)
	seedExec(t, database, "k1's older result is at a commit of the other repository", `
		update check_results set commit_repo = $1 where commit_sha = $2
	`, closeTools, headCommit)
	linkPullRequests(t, handler, issue, "https://github.com/"+closeTools+"/pull/91")
	fake.answers(func(repo, sha string) string {
		if repo == closeTools && sha == headCommit {
			return openPullAt(91, issue)(repo, sha)
		}
		return "[]"
	})
	forgetCommitPullReads(t, served)
	closeUnstoredPredicate(t, database, closeTools, headCommit, issue)
	return handler, database, issue
}

func TestAnUnscopedCheckTakesTheHeadAScopedChecksResultDiscovers(t *testing.T) {
	t.Parallel()
	t.Run("results", func(t *testing.T) {
		t.Parallel()
		handler, _, issue := scopedResultDiscoveryRig(t)
		read := readResults(t, handler, issue)
		if k1 := checkOf(t, read, "k1").PassStands; k1.Answer != model.PassStandsYes {
			t.Errorf("the scoped k1 stands %+v, want yes at its own repository's merge", k1)
		}
		k2 := checkOf(t, read, "k2").PassStands
		discovered := false
		for _, subject := range k2.Subjects {
			discovered = discovered || subject.Basis.Commit == headCommit
		}
		if k2.Answer != model.PassStandsNo || !discovered {
			t.Fatalf("the unscoped k2 stands %+v, want no with the discovered %s head %s as a subject", k2, closeTools, headCommit)
		}
	})
	t.Run("patch", func(t *testing.T) {
		t.Parallel()
		handler, database, issue := scopedResultDiscoveryRig(t)
		closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k2 (no")
		closeCheckStatus(t, database, issue, "triage", false)
	})
}
