package dispatch

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A read of an issue serves the plan of its newest run, each task with whether it merges by itself
// and its branch, as its daemon wrote them. A Dispatch release that serves no plan leaves the member
// out, and an issue with no plan record serves null: neither names a planned merge. A plan whose
// writer recorded no merge or no branch of a task cannot say which merges are planned, and a task
// with no branch yet is a planned merge from no branch.
func TestTheIssueReadServesThePlannedMergesItsDaemonWrote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		planned []string
	}{
		{name: "a release that serves no plan", body: `{"key":"OTHER-1"}`},
		{name: "an issue with no plan record", body: `{"key":"OTHER-1","plan":null}`},
		{name: "a plan of two merging tasks and one that merges none", planned: []string{"legion/OTHER-1.a", ""},
			body: `{"key":"OTHER-1","plan":{"generation":2,"tasks":[` +
				`{"id":"a","needs":[],"merges":true,"branch":"legion/OTHER-1.a"},` +
				`{"id":"b","needs":["c"],"merges":true,"branch":""},` +
				`{"id":"c","needs":[],"merges":false,"branch":"legion/OTHER-1"}]}}`},
		{name: "a plan whose writer recorded no merge", body: `{"key":"OTHER-1","plan":{"generation":2,"tasks":[` +
			`{"id":"a","needs":[],"merges":null,"branch":"legion/OTHER-1"}]}}`},
		{name: "a plan whose writer recorded no branch", body: `{"key":"OTHER-1","plan":{"generation":2,"tasks":[` +
			`{"id":"a","needs":[],"merges":true}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var response issueResponse
			if err := json.Unmarshal([]byte(tc.body), &response); err != nil {
				t.Fatalf("decode %s: %v", tc.body, err)
			}
			if got := response.issue().Plan.Planned(); !reflect.DeepEqual(got, tc.planned) {
				t.Fatalf("the read of %s plans the merges %q, want %q", tc.body, got, tc.planned)
			}
		})
	}
}
