package daemon

import "testing"

func TestAGraphQLStateReadsAsTheRESTStateAndWhetherItMerged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state  string
		rest   string
		merged bool
	}{
		{state: "OPEN", rest: "open", merged: false},
		{state: "MERGED", rest: "closed", merged: true},
		{state: "CLOSED", rest: "closed", merged: false},
	} {
		got := graphQLPull{Number: 86, State: tc.state}.githubPullRequest("")
		if got.State != tc.rest || got.Merged != tc.merged {
			t.Errorf("GraphQL state %s reads as REST state %q, merged %t; want %q, merged %t", tc.state, got.State, got.Merged, tc.rest, tc.merged)
		}
	}
}
