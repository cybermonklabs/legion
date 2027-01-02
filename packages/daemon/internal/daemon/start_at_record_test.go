package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAContinuationsStartGivesItsWorkerTheMergedBaseAndHead(t *testing.T) {
	t.Parallel()
	const key, base = "LEGION-208", "release"
	merged, named := strings.Repeat("41", 20), strings.Repeat("42", 20)
	token, err := claim.NewToken("legion", key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	branch := record.StartAt{Bookmark: claim.IssueBranch(key), Base: base}
	withHead := branch
	withHead.MergedHead = named
	onChange := record.Issue{Key: key, Generation: 2, NextChange: 2, NextChangeStart: record.Merge{Number: 41, Base: base, Head: merged}}
	headless := onChange
	headless.NextChangeStart.Head = ""
	leftChange := onChange
	leftChange.NextChange = 0
	for _, tc := range []struct {
		name  string
		at    *record.StartAt
		issue record.Issue
		want  supervise.StartAt
	}{
		{name: "a start that names no head takes the merged head of the issue's record", at: &branch, issue: onChange,
			want: supervise.StartAt{Bookmark: branch.Bookmark, Base: branch.Base, MergedHead: merged}},
		{name: "a start that names its head keeps it", at: &withHead, issue: onChange,
			want: supervise.StartAt{Bookmark: branch.Bookmark, Base: branch.Base, MergedHead: named}},
		{name: "a start whose record names no head gives no working-copy start", at: &branch, issue: headless},
		{name: "an issue off its next change gives no head", at: &branch, issue: leftChange},
		{name: "a start that names no branch gives no working-copy start", issue: onChange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleImplementer, Generation: 2, Phase: phase.Implementing,
				Task: "Carry the change on.", Entry: 3, StartAt: startAtOnRecord(tc.at, tc.issue)}
			given := taskOfStartRow(11, token, payload)
			if given.StartAt != tc.want {
				t.Fatalf("the task of the start names the working-copy start %+v, want %+v", given.StartAt, tc.want)
			}
			delivery := supervise.Delivery{Phase: given.Phase, Role: given.Role, StartAt: given.StartAt}
			if got := delivery.HasBranchStart(claim.RoleImplementer); got != tc.want.Set() {
				t.Fatalf("the delivery of the start gives its implementer the working-copy command: %t, want %t", got, tc.want.Set())
			}
		})
	}
}
