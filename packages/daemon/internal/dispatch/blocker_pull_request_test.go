package dispatch

import (
	"encoding/json"
	"testing"
)

func TestIssuePullRequestDistinguishesOldServerFromNoPR(t *testing.T) {
	for _, tc := range []struct { body string; known bool; number int }{
		{`{"key":"OTHER-1"}`, false, 0},
		{`{"key":"OTHER-1","pull_request":null}`, true, 0},
		{`{"key":"OTHER-1","pull_request":{"repo":"other/repo","number":7,"state":"merged","url":"https://github.com/other/repo/pull/7"}}`, true, 7},
	} {
		var response issueResponse
		if err := json.Unmarshal([]byte(tc.body), &response); err != nil { t.Fatal(err) }
		got := response.issue()
		if got.PullRequestKnown != tc.known { t.Fatalf("known = %t for %s", got.PullRequestKnown, tc.body) }
		if tc.number == 0 && got.PullRequest != nil || tc.number != 0 && (got.PullRequest == nil || got.PullRequest.Number != tc.number) { t.Fatalf("pull request = %+v for %s", got.PullRequest, tc.body) }
	}
}
