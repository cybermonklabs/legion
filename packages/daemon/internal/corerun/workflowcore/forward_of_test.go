package workflowcore

import (
	"cmp"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheLoaderGivesTheForwardAnswerOnlyWhereItDecides(t *testing.T) {
	t.Parallel()
	const from, to = "h1", "h2"
	for _, tc := range []struct {
		name, body string
		readBase   string
		noBase     bool
		want       workflow.Forward
	}{
		{name: "base_merges_only true carries", body: `"forward_merge_only":false,"base_merges_only":true`,
			want: workflow.Forward{From: from, To: to, Carries: true}},
		{name: "base_merges_only false moves", body: `"forward_merge_only":false,"base_merges_only":false`,
			want: workflow.Forward{From: from, To: to}},
		{name: "forward_merge_only true carries without base_merges_only", body: `"forward_merge_only":true`,
			want: workflow.Forward{From: from, To: to, Carries: true}},
		{name: "an answer without base_merges_only decides nothing", body: `"forward_merge_only":false`},
		{name: "an answer read on another base than the pull request's says nothing", body: `"forward_merge_only":true`, readBase: "release"},
		{name: "a pull request and a read that name no base give no answer", body: `"forward_merge_only":true`, noBase: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var answer dispatch.ForwardMergeAnswer
			if err := json.Unmarshal([]byte(`{"read":true,"base":"b","from":"h1","to":"h2","conflict_merges":["h2"],`+tc.body+`}`), &answer); err != nil {
				t.Fatal(err)
			}
			readBase, base := cmp.Or(tc.readBase, "main"), "main"
			if tc.noBase {
				readBase, base = "", ""
			}
			read := &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: "r", Generation: 1, Task: "a", Repo: "o/r",
				Number: 7, BaseBranch: readBase, From: from, Head: to, Carry: true}, Answer: &answer}
			if got := forwardOf(read, base); got != tc.want {
				t.Fatalf("the loader's answer of %s read on base %q, pull request on %q = %+v, want %+v", tc.body, readBase, base, got, tc.want)
			}
		})
	}
}

// The review round reads the read its pull request holds: which pair it asks, whether a round or an
// attestation waits for it, whether it was asked for the review app's approval, and whether Dispatch
// answered. A read on another base than the pull request's names nothing.
func TestTheLoaderGivesTheForwardReadOnlyOnThePullRequestsBase(t *testing.T) {
	t.Parallel()
	undecided := &dispatch.ForwardMergeAnswer{Read: false, Reason: "timeout"}
	for _, tc := range []struct {
		name   string
		id     string
		base   string
		carry  bool
		answer *dispatch.ForwardMergeAnswer
		want   workflow.ForwardAsk
	}{
		{name: "the approval's read, unanswered", id: record.ApprovalReadPrefix + "r", base: "main", carry: true,
			want: workflow.ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true}},
		{name: "the approval's read, answered without deciding", id: record.ApprovalReadPrefix + "r", base: "main", carry: true, answer: undecided,
			want: workflow.ForwardAsk{From: "h1", To: "h2", Carry: true, Approval: true, Answered: true}},
		{name: "an attestation's read", id: "r", base: "main", carry: true,
			want: workflow.ForwardAsk{From: "h1", To: "h2", Carry: true}},
		{name: "a merging read", id: "r", base: "main", want: workflow.ForwardAsk{From: "h1", To: "h2"}},
		{name: "the approval's read on another base names nothing", id: record.ApprovalReadPrefix + "r", base: "release", carry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{ID: tc.id, Generation: 1, Task: "a", Repo: "o/r",
				Number: 7, BaseBranch: tc.base, From: "h1", Head: "h2", Carry: tc.carry}, Answer: tc.answer}
			if got := forwardAskOf(read, "main"); got != tc.want {
				t.Fatalf("the loader's read = %+v, want %+v", got, tc.want)
			}
		})
	}
	if got := forwardAskOf(nil, "main"); got != (workflow.ForwardAsk{}) {
		t.Fatalf("no read loads %+v, want nothing", got)
	}
}
