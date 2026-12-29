package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestTheOutputOfACIRunNamesPullRequestsByNumberAndByAddress(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, test := range []struct {
		name, output string
		want         []delivery.PullRequestKey
	}{
		{name: "a job's summary", output: "### Tests\n| Suite | Passed | Failed |\n| --- | ---: | ---: |\n| api | 214 | 0 |"},
		{name: "a coverage report", output: "[Report](https://app.codecov.io/gh/acme/widgets/pull/12?src=pr) for commit 4f1c2aa: 84.12% (+0.03%)",
			want: []delivery.PullRequestKey{{Repo: repo, Number: 12}}},
		{name: "a conflict notice", output: "Conflicts with Acme/Tools#7 in go.mod.", want: []delivery.PullRequestKey{{Repo: "acme/tools", Number: 7}}},
		{name: "the last line of many", output: "Queue\n\n- lint\n- unit\n\nWaits for #7", want: []delivery.PullRequestKey{{Repo: repo, Number: 7}}},
		{name: "addresses", output: "https://github.com/acme/tools/pull/8/files, https://api.github.com/repos/acme/tools/pulls/9 and https://github.com/acme/tools/issues/10.",
			want: []delivery.PullRequestKey{{Repo: "acme/tools", Number: 8}, {Repo: "acme/tools", Number: 9}, {Repo: "acme/tools", Number: 10}}},
		{name: "several beside each other", output: "(#7,#8) **#9**", want: []delivery.PullRequestKey{{Repo: repo, Number: 7}, {Repo: repo, Number: 8}, {Repo: repo, Number: 9}}},
		{name: "GitHub's short form and a queue's branch", output: "GH-7 left gh-readonly-queue/main/pr-8-4f1c2aa",
			want: []delivery.PullRequestKey{{Repo: repo, Number: 7}, {Repo: repo, Number: 8}}},
		{name: "a colour, a long number, a heading, an escaped quote and a commit",
			output: "Colour #ff7700 or #7f3a00, issue #1234567890123\n# 7\nit&#39;s at acme/widgets/commit/7"},
	} {
		if got := pullRequestsNamedIn(test.output, repo); !slices.Equal(got, test.want) {
			t.Errorf("%s names %v, want %v", test.name, got, test.want)
		}
	}
}

func TestAResultOfSeveralCIRunsKeepsTheirNamesWithoutTheirOutput(t *testing.T) {
	t.Parallel()
	run := func(id int64, name, title string) *ciRun {
		return &ciRun{id: id, name: name, status: ciRunCompleted, conclusion: "success", completedAt: time.Unix(id, 0), htmlURL: ciRunURL(id), title: title}
	}
	result, _ := ciMappedResult(displaymodel.CheckBlock{}, delivery.NewestHead{}, []*ciRun{run(1, "unit", "Waits for #7"), run(2, "race", "")}, "pass")
	if want := "CI run unit\nconclusion: success\nWaits for #7\n" + ciRunURL(1) + "\n\nCI run race\nconclusion: success\n" + ciRunURL(2); result.Observed != want {
		t.Errorf("the result observes %q, want %q", result.Observed, want)
	}
	if want := "CI run unit\nconclusion: success\n" + ciRunURL(1) + "\n\nCI run race\nconclusion: success\n" + ciRunURL(2); result.ObservedWithoutOutput != want {
		t.Errorf("without output the result observes %q, want %q", result.ObservedWithoutOutput, want)
	}
}

// TestACIResultTellsNothingOfAHiddenPullRequest reads the CI results at the head of #7101, which everybody may read,
// after the hidden #7105 has landed in front of it.
func TestACIResultTellsNothingOfAHiddenPullRequest(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	record := newCIRecordRig(t)
	record.attach(f.database.Pool)
	head := fmt.Sprintf("%040d", 7101)
	outputs := []struct {
		name, title, summary string
		withheld             bool
	}{
		{name: "a job's summary", title: "214 passed", summary: "### Tests\n| Suite | Passed | Failed |\n| --- | ---: | ---: |\n| api | 214 | 0 |"},
		{name: "a report on the reader's own pull request", title: "84.12% (+0.03%)", summary: "[Report](https://app.codecov.io/gh/acme/widgets/pull/7101?src=pr) for this head."},
		{name: "the number of the reader's own pull request", title: "Built #7101"},
		{name: "a report beside the hidden one", title: "84.12% (+0.03%)", summary: "Compared with [the change before](https://app.codecov.io/gh/acme/widgets/pull/7105?src=pr).", withheld: true},
		{name: "a conflict notice", title: "Conflicts", summary: "This branch conflicts with acme/widgets#7105 in go.mod.", withheld: true},
		{name: "a number in the last line", title: "Queue", summary: "- lint\n- unit\n\nWaits for #7105", withheld: true},
		{name: "a number in the title alone", title: "Waits for #7105", withheld: true},
		{name: "a pull request whose words nobody has read", title: "Waits for #7104", withheld: true},
		{name: "a pull request that Dispatch has never stored", title: "Waits for #9999", withheld: true},
		{name: "the key of a hidden issue in a branch", title: "Built", summary: "Merged legion/" + f.hidden + " first.", withheld: true},
		{name: "a key of no project", title: "Rule SEC-12", summary: "No finding of SEC-12 in this change."},
		{name: "what only looks like a number", title: "Colour #ff7700", summary: "issue #1234567890123\n# 7\nit&#39;s fine"},
		{name: "a title without a number", title: "Compared with the change before", summary: "Hidden work"},
	}
	blocks, runs := make([]string, len(outputs)), make([]map[string]any, len(outputs))
	for index, output := range outputs {
		job := fmt.Sprintf("job-%d", index)
		blocks[index] = ciCheckBlock(job, `negative_control="`+ciCheckNegativeControl+`" ci_check="`+job+`"`)
		runs[index] = completedRun(int64(17201+index), job, "success")
		runs[index]["output"] = map[string]any{"title": output.title, "summary": output.summary}
	}
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", strings.Join(blocks, "\n"))
	deliverCIRuns(t, record, itemConsumerRepo, head, runs)
	seedExec(t, f.database, "land the pull request in front", `update pull_request_heads
		set state = 'merged', merged_at = $1, merge_commit_sha = $2 where repo = $3 and number = 7105`, f.at, strings.Repeat("a", 40), itemConsumerRepo)

	read := func(t *testing.T, path, login string) (string, map[string]string) {
		t.Helper()
		request, response := newDispatchRequest(t, http.MethodGet, path, nil, login), httptest.NewRecorder()
		request.Header.Set(displayTreesHeader, "1")
		f.handler.ServeHTTP(response, request)
		requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
		observed := map[string]string{}
		for _, check := range decodeBody[struct{ Checks []displaymodel.CheckBlock }](t, response).Checks {
			for _, result := range check.Results {
				observed[check.BlockID] = result.Observed
			}
		}
		return response.Body.String(), observed
	}
	wantOutputs := func(t *testing.T, login string, withholds bool) {
		for _, route := range ciReadsRoutes {
			for _, query := range []string{"", "?at=" + head} {
				path := route.path(f.visible) + query
				body, observed := read(t, path, login)
				for index, output := range outputs {
					parts := []string{"conclusion: success", output.title, output.summary, ciRunURL(int64(17201 + index))}
					if withholds && output.withheld {
						parts = []string{parts[0], parts[3]}
					}
					want := strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), "\n")
					if got := observed[fmt.Sprintf("job-%d", index)]; got != want {
						t.Errorf("GET %s as %s: %s observes %q, want %q", path, login, output.name, got, want)
					}
				}
				for _, secret := range []string{"#7104", "#7105", "pull/7105", "#9999", f.hidden} {
					if withholds && strings.Contains(body, secret) {
						t.Errorf("GET %s as %s names %s: %s", path, login, secret, body)
					}
				}
			}
		}
	}
	t.Run("everything is public", func(t *testing.T) { wantOutputs(t, accessFull, false) })
	f.makePrivate(t, "ITEMHIDE")
	f.settleClaims(t)
	t.Run("a member of the hidden project", func(t *testing.T) { wantOutputs(t, accessOwner, false) })
	t.Run("a full member outside it", func(t *testing.T) { wantOutputs(t, accessFull, true) })
	t.Run("a limited member", func(t *testing.T) { wantOutputs(t, accessRestricted, true) })
}
