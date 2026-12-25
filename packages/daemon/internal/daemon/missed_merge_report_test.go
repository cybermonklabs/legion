package daemon

import (
	"net/http"
)

func postMergeReport(r *doneByChecksRig, merger *stepClaimant, number int, mergeCommit string) (int, string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": merger.grant(), "summary": "merged the pull request", "verdict": "", "commit": stepRecordsHead,
		"mergedPullRequest": map[string]any{"repo": liveRepo, "number": number, "mergeCommit": mergeCommit},
	}, false)
	return status, string(body)
}
