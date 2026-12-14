package dispatch

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A read of an issue names every pull request Dispatch attributes to it, [] where none is. A
// Dispatch release that serves none leaves the member out, which is no answer at all: the issue
// may have some, so the read says it does not know rather than that there are none.
func TestTheIssueReadTellsAnIssueWithNoPullRequestFromAReadThatNamesNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		body  string
		known bool
		want  []IssuePullRequest
	}{
		{name: "a release that serves no pull requests", body: `{"key":"OTHER-1"}`},
		{name: "a release that serves the one pull request alone", body: `{"key":"OTHER-1","pull_request":{"repo":"other/repo","number":7,"state":"open","url":"https://github.com/other/repo/pull/7"}}`},
		{name: "an issue with none", body: `{"key":"OTHER-1","pull_requests":[]}`, known: true, want: []IssuePullRequest{}},
		{name: "an issue with two", known: true,
			body: `{"key":"OTHER-1","pull_requests":[{"repo":"other/repo","number":8,"state":"open","url":"https://github.com/other/repo/pull/8"},` +
				`{"repo":"other/repo","number":7,"state":"merged","url":"https://github.com/other/repo/pull/7"}]}`,
			want: []IssuePullRequest{{Repo: "other/repo", Number: 8, State: "open", URL: "https://github.com/other/repo/pull/8"},
				{Repo: "other/repo", Number: 7, State: "merged", URL: "https://github.com/other/repo/pull/7"}}},
		{name: "a null, which no release serves", body: `{"key":"OTHER-1","pull_requests":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var response issueResponse
			if err := json.Unmarshal([]byte(tc.body), &response); err != nil {
				t.Fatalf("decode %s: %v", tc.body, err)
			}
			got := response.issue()
			if got.PullRequestsKnown != tc.known || !reflect.DeepEqual(got.PullRequests, tc.want) {
				t.Fatalf("the read of %s names the pull requests %+v (known %t), want %+v (known %t)",
					tc.body, got.PullRequests, got.PullRequestsKnown, tc.want, tc.known)
			}
		})
	}
}
