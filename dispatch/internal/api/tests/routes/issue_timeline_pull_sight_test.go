//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
)

func TestIssueTimelineLeavesOutPullRequestsThatAPrivateIssueHoldsOrNames(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue, private := tour.Issue(t), tour.Issue(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, tour.ProjectOf(t, private))
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	const repo, spelling = "example/timeline-sight", "Example/Timeline-Sight"
	record := func(repo string, number int, holder *string, title string, branch []string) {
		t.Helper()
		merged := start
		if err := delivery.UpsertPullRequest(t.Context(), tour.Database.Pool, delivery.DeliveryPullRequest{
			Repo: repo, Number: number, Title: title, URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
			Author: "alice", MergedAt: &merged, IssueKey: holder, UpdatedAt: start,
			Attribution: &delivery.AttributionInputs{TitleKeys: []string{}, CitedIssues: []string{}, BranchKeys: branch, CommitKeys: []string{}},
		}); err != nil {
			t.Fatalf("record pull request %s#%d: %v", repo, number, err)
		}
	}
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 880, Issue: private.Key, State: "merged"})
	record(repo, 881, &private.Key, "Delivered for the private issue", []string{})
	record(repo, 882, &issue.Key, "Delivered with "+private.Key, []string{})
	record(repo, 883, &issue.Key, "Delivered from a branch", []string{private.Key})
	record(repo, 884, &issue.Key, "Delivered in public", []string{})
	record(repo, 885, &issue.Key, "Delivered in public", []string{})
	record(spelling, 885, &private.Key, "Delivered for the private issue", []string{})
	record(repo, 886, &private.Key, "Delivered for the private issue", []string{})
	record(spelling, 886, &issue.Key, "Delivered in public", []string{})
	for i := range 7 {
		timelineRun(t, tour, issue, "work", fmt.Sprintf("public-run-%d", i), start.Add(time.Duration(i)*time.Minute),
			map[string]any{"repo": repo, "pull_request": 880 + i})
	}

	read := func(reader string) string {
		return apitest.WantStatus(t, "read the timeline as "+reader, tour.Serve(timelineRequest(t, issue.Key, reader)), http.StatusOK).Body.String()
	}
	owner, outsider := read("alice"), read("bob")
	for i, tie := range []string{"a stored head of the private issue", "the private issue's delivery record",
		"a title that names the private issue", "a branch that names the private issue", "a public delivery record",
		"the private issue's record under the capitalized spelling", "the private issue's record under the lower-case spelling"} {
		number := fmt.Sprintf(`"number":%d`, 880+i)
		if !strings.Contains(owner, number) {
			t.Errorf("control: alice must see pull request %d (%s)", 880+i, tie)
		}
		if got, want := strings.Contains(outsider, number), i == 4; got != want {
			t.Errorf("bob sees pull request %d (%s): %t, want %t", 880+i, tie, got, want)
		}
	}
}
