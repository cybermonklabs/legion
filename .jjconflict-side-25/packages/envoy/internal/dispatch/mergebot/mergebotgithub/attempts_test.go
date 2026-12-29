package mergebotgithub_test

import (
	"fmt"
	"net/http"
	"testing"
)

func TestMergeGroupRunsIncludeEarlierFailedAttempts(t *testing.T) {
	t.Parallel()
	reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/repos/" + repo + "/actions/workflows/ci.yaml/runs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":21,"run_attempt":2,"head_sha":%q,"status":"completed","conclusion":"success","updated_at":"2026-12-07T09:30:00Z"}]}`, group)
			return true
		case "/repos/" + repo + "/actions/runs/21/attempts/1":
			_, _ = fmt.Fprintf(w, `{"id":21,"run_attempt":1,"head_sha":%q,"status":"completed","conclusion":"failure","updated_at":"2026-12-07T09:00:00Z"}`, group)
			return true
		}
		return false
	})
	runs, err := reads.MergeGroupRuns(t.Context(), repo, group)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("earlier failed attempt lost: %+v", runs)
	}
	found := false
	for _, r := range runs {
		if r.ID == 21 && r.Attempt == 1 && r.Completed && r.Conclusion == "failure" {
			found = true
		}
	}
	if !found {
		t.Fatalf("earlier failed attempt missing: %+v", runs)
	}
}
