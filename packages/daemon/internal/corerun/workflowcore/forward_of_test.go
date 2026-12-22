package workflowcore

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The loader gives the core Dispatch's answer of whether only merges of main lead from one head to
// another only where the answer decides it. A Dispatch response with no base_merges_only field
// (one built before the field) and a forward_merge_only of false decides nothing: read as a
// commit that is no merge of main, it would send a task whose pass carries back to its
// implementation step. The loader gives no answer for it, and the task waits. The cases decode the
// response body the daemon receives; they say nothing of what a conflict worker sends Dispatch.
func TestTheLoaderGivesTheForwardAnswerOnlyWhereItDecides(t *testing.T) {
	t.Parallel()
	const from, to = "h1", "h2"
	for _, tc := range []struct {
		name, body string
		want       workflow.Forward
	}{
		{name: "base_merges_only true carries", body: `"forward_merge_only":false,"base_merges_only":true`,
			want: workflow.Forward{From: from, To: to, Carries: true}},
		{name: "base_merges_only false moves", body: `"forward_merge_only":false,"base_merges_only":false`,
			want: workflow.Forward{From: from, To: to}},
		{name: "forward_merge_only true carries without base_merges_only", body: `"forward_merge_only":true`,
			want: workflow.Forward{From: from, To: to, Carries: true}},
		{name: "an answer without base_merges_only decides nothing", body: `"forward_merge_only":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var answer dispatch.ForwardMergeAnswer
			if err := json.Unmarshal([]byte(`{"read":true,"base":"b","from":"h1","to":"h2","conflict_merges":["h2"],`+tc.body+`}`), &answer); err != nil {
				t.Fatal(err)
			}
			read := &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "r", Generation: 1, Task: "a", Repo: "o/r",
				Number: 7, BaseBranch: "main", From: from, Head: to, Carry: true}, Answer: &answer}
			if got := forwardOf(read); got != tc.want {
				t.Fatalf("the loader's answer of %s = %+v, want %+v", tc.body, got, tc.want)
			}
		})
	}
}
