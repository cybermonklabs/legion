// results_no_github_test.go holds R3's whole claim of the results read on both of its routes: a
// read of an issue whose pull request heads are stored rows, which owe no read-through, sends
// GitHub no request at all, the check runs of a check CI proves included, and answers that check
// from Dispatch's copy of intake's CI record.
package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAResultsReadSendsGitHubNoRequest: R3. For each of GET /api/v1/issues/{key}/results and GET
// /api/v2/issues/{key}/checks, an issue of its own holds c1, a check CI proves, and one open pull
// request whose head is a stored row; the copy holds c1's run there passed. GitHub grants the App
// every repository and mints its token, and counts every request it is sent. The read answers c1
// pass from the copy, and GitHub counts no request during it.
func TestAResultsReadSendsGitHubNoRequest(t *testing.T) {
	t.Parallel()
	rig := newCIRecordRig(t, func(*testServerOptions) {})
	for index, route := range []string{"/api/v1/issues/{key}/results", "/api/v2/issues/{key}/checks"} {
		t.Run(route, func(t *testing.T) {
			issue := rig.issue(t, "A results read on "+route)
			head := []string{headCommit, newHeadCommit}[index]
			writeHead(t, rig.database, ciRecordRepo, 30+index, head, "open", issue)
			writeCIRecord(t, rig.database, ciRecordRepo, head, completedRun(int64(80+index), ciCheckRun, "success"))
			target := strings.Replace(route, "{key}", issue, 1)

			before := len(rig.github.requests())
			response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
			if sent := rig.github.requests()[before:]; len(sent) != 0 {
				t.Fatalf("GET %s sent GitHub %d requests %v, want none", target, len(sent), sent)
			}
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", target, response.Code, response.Body.String())
			}
			var c1 *model.CheckCI
			if index == 0 {
				c1 = checkOf(t, decodeBody[issueResults](t, response), "c1").CI
			} else {
				for _, item := range decodeBody[issueChecksV2](t, response).Items {
					if item.BlockID == "c1" {
						c1 = item.CI
					}
				}
			}
			if c1 == nil || c1.State != model.CIStatePass || c1.Commit != head {
				t.Fatalf("GET %s answers c1's ci %+v, want pass at %s from the copy", target, c1, head)
			}
		})
	}
}
