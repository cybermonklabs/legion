package cievents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/lanerepair"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func runJSON(id, suite, app int64, sha, status, conclusion string, at time.Time) string {
	completed, ended := "null", "null"
	if status == "completed" {
		completed, ended = fmt.Sprintf("%q", githubTime(at)), fmt.Sprintf("%q", conclusion)
	}
	return fmt.Sprintf(`{"id":%d,"name":"job %d","head_sha":%q,"status":%q,"conclusion":%s,"started_at":%q,"completed_at":%s,`+
		`"html_url":"https://github.com/%s/runs/%d","app":{"id":%d,"slug":"app"},"check_suite":{"id":%d}}`,
		id, id, sha, status, ended, githubTime(at), completed, testRepo, id, app, suite)
}

// A listing fails where one of its pages failed. It changed the record where it names a run that the
// record lacks, holds with another state, or does not place in the listed attempt.
func TestAListingsResultComparesItsRunsWithTheRecord(t *testing.T) {
	t.Parallel()
	ended := mins(5)
	held := map[int64]listedRun{1: {status: "completed", conclusion: "success", completedAt: &ended, placed: true},
		2: {status: "completed", conclusion: "success", completedAt: &ended}}
	run := func(id int64, conclusion string) lanerepair.Answer {
		return lanerepair.Answer{Kind: contracts.GithubCheckRun, ID: id, Status: http.StatusOK,
			Body: json.RawMessage(runJSON(id, 1, otherApp, headSHA(1), "completed", conclusion, ended))}
	}
	for _, row := range []struct {
		name    string
		answers []lanerepair.Answer
		want    string
	}{
		{"every run is held", []lanerepair.Answer{run(1, "success")}, contracts.ListingNothingNew},
		{"no run is listed", []lanerepair.Answer{{Kind: contracts.GithubCheckSuite, ID: 1, Status: http.StatusOK}}, contracts.ListingNothingNew},
		{"another conclusion", []lanerepair.Answer{run(1, "failure")}, contracts.ListingChanged},
		{"a run with no attempt", []lanerepair.Answer{run(1, "success"), run(2, "success")}, contracts.ListingChanged},
		{"a run that is not held", []lanerepair.Answer{run(3, "success")}, contracts.ListingChanged},
		{"a page failed", []lanerepair.Answer{run(3, "success"), {Kind: contracts.GithubCheckSuite, ID: 1, Status: http.StatusBadGateway}}, contracts.ListingFailed},
	} {
		if got := listingResult(row.answers, held); got != row.want {
			t.Errorf("%s: the listing's result is %q, want %q", row.name, got, row.want)
		}
	}
}
