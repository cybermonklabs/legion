package workflowcore

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
