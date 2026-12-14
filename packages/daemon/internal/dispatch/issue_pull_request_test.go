package dispatch

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A read of an issue names its pull request, null where none is attributed to it. A Dispatch
// release that serves no pull request leaves the member out, which is no answer at all: the issue
// may have one, so the read says it does not know rather than that there is none.
func TestTheIssueReadTellsAnIssueWithNoPullRequestFromAReadThatNamesNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		body  string
		known bool
		want  *IssuePullRequest
	}{
		{name: "a release that serves no pull request", body: `{"key":"OTHER-1"}`},
		{name: "an issue with none", body: `{"key":"OTHER-1","pull_request":null}`, known: true},
		{name: "an issue with one", known: true,
			body: `{"key":"OTHER-1","pull_request":{"repo":"other/repo","number":7,"state":"merged","url":"https://github.com/other/repo/pull/7"}}`,
			want: &IssuePullRequest{Repo: "other/repo", Number: 7, State: "merged", URL: "https://github.com/other/repo/pull/7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var response issueResponse
			if err := json.Unmarshal([]byte(tc.body), &response); err != nil {
				t.Fatalf("decode %s: %v", tc.body, err)
			}
			got := response.issue()
			if got.PullRequestKnown != tc.known || !reflect.DeepEqual(got.PullRequest, tc.want) {
				t.Fatalf("the read of %s names the pull request %+v (known %t), want %+v (known %t)",
					tc.body, got.PullRequest, got.PullRequestKnown, tc.want, tc.known)
			}
		})
	}
}
