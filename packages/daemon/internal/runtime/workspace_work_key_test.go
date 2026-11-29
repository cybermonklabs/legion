package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestWorkspaceWorkWorkKey(t *testing.T) {
	t.Parallel()
	const (
		head1   = "1111111111111111111111111111111111111111"
		head2   = "2222222222222222222222222222222222222222"
		commitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		commitB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)

	twentyOther := make([]string, shimwire.MaxWorkspaceWorkCommits)
	for i := range twentyOther {
		twentyOther[i] = fmt.Sprintf("%040x", i+100)
	}
	nineteenOther := twentyOther[:shimwire.MaxWorkspaceWorkCommits-1]

	for _, tc := range []struct {
		name    string
		work    WorkspaceWork
		wantKey string
	}{
		{
			name:    "working_copy_change_only",
			work:    WorkspaceWork{Head: head1, Changed: true, Commits: []string{head1}, Count: 1},
			wantKey: "-",
		},
		{
			name:    "working_copy_change_and_one_other_commit",
			work:    WorkspaceWork{Head: head1, Changed: true, Commits: []string{head1, commitA}, Count: 2},
			wantKey: commitA,
		},
		{
			name:    "clean_working_copy_and_two_other_commits",
			work:    WorkspaceWork{Head: head2, Changed: false, Commits: []string{commitB, commitA}, Count: 2},
			wantKey: commitB + "," + commitA,
		},
		{
			name:    "synthetic_changed_with_no_listed_commits",
			work:    WorkspaceWork{Head: head1, Changed: true},
			wantKey: "-",
		},
		{
			name:    "more_than_cap_commits_with_head_in_list",
			work:    WorkspaceWork{Head: head1, Changed: true, Commits: append([]string{head1}, nineteenOther...), Count: 25},
			wantKey: strings.Join(nineteenOther, ","),
		},
		{
			name:    "more_than_cap_commits_with_changed_head_outside_list",
			work:    WorkspaceWork{Head: head1, Changed: true, Commits: twentyOther, Count: 25},
			wantKey: strings.Join(twentyOther, ","),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if gotKey := tc.work.WorkKey(); gotKey != tc.wantKey {
				t.Fatalf("WorkKey() = %q, want %q", gotKey, tc.wantKey)
			}
		})
	}

	// Moving Head with the same other commits produces the exact same key.
	k1 := (WorkspaceWork{Head: head1, Changed: true, Commits: []string{head1, commitA}, Count: 2}).WorkKey()
	k2 := (WorkspaceWork{Head: head2, Changed: true, Commits: []string{head2, commitA}, Count: 2}).WorkKey()
	if k1 != k2 {
		t.Fatalf("moving Head changed key: %q vs %q", k1, k2)
	}
}
