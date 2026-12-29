package api

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// GitHub can list one check run under two names, as when the run is renamed between two pages of
// the listing. A read keeps the run under the name a check asks for: the failure GitHub lists as
// go-test on the second page, after the same run under another name on the first, fails c1.
func TestACheckRunListedUnderTwoNamesIsReadUnderTheNameACheckAsks(t *testing.T) {
	t.Parallel()
	handler, database, github := resultsGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "RESRN", "acme/widgets", "A check run renamed between two pages")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, "acme/widgets", 7, headCommit, "merged", issue.Key)
	listed := []map[string]any{completedRun(30, ciCheckRun+" (renamed)", "success")}
	for index := range 99 {
		listed = append(listed, completedRun(int64(1000+index), fmt.Sprintf("other-%d", index), "success"))
	}
	github.set(headCommit, append(listed, completedRun(30, ciCheckRun, "failure"))...)

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	if check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:30" {
		t.Fatalf("c1's ci = %+v, want a fail from run 30, which the second page lists as %s", check.CI, ciCheckRun)
	}
	if check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("c1 stands %+v, want no", check.PassStands)
	}
}
