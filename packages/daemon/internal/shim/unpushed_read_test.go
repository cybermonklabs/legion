package shim_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// A fetch can leave a commit visible after origin deletes its branch. Each row starts with such
// a head and a newer main on origin, so the read must distinguish them from local work.
func TestTheUnpushedReadCountsOnlyWorkNotOnTheRemote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		add     func(f *workFixture) string // Returns the expected commit ID if known before the read.
		commits int
		changed bool
	}{
		{name: "only_remote_work", add: func(*workFixture) string { return "" }},
		{name: "one_local_commit", commits: 1, add: func(f *workFixture) string {
			f.write("local.txt")
			f.jj(f.ws, "commit", "-R", f.ws, "-m", "work the remote does not hold")
			return f.commit("@-")
		}},
		// A change in the working copy makes the working-copy commit hold work, so the read lists
		// that commit and counts it, beside Changed (as TestWorkspaceWorkReadsTheIssuePodLayout's
		// fixture 4 reads it).
		{name: "one_working_copy_change", commits: 1, changed: true, add: func(f *workFixture) string {
			f.write("change.txt")
			return ""
		}},
		// The clone made this side head, unlike the visible head a fetch left behind.
		{name: "side_head", commits: 1, add: func(f *workFixture) string {
			head := f.sideHead()
			f.requireVisibleHead(head, "the side head jj new left")
			if got := f.jjRead(head + " & ::(remote_bookmarks() | tags())"); got != "" {
				f.t.Fatalf("a remote branch or tag holds the side head %s: it must be work no remote holds", head)
			}
			return head
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newWorkFixture(t)
			deleted := f.mergedBranchTheRemoteDeleted()
			f.mainMovedOnTheRemote()
			wantCommit := tc.add(f)

			got := f.read()
			if !got.OK {
				t.Fatalf("the shim refused the read: %s", got.Error)
			}
			if got.Count != tc.commits || got.Changed != tc.changed {
				t.Fatalf("the read found %d commit(s) and changed=%t (%v), want %d and %t: work on the remote, %s among it, is not unpushed",
					got.Count, got.Changed, got.Commits, tc.commits, tc.changed, deleted)
			}
			if wantCommit != "" && (len(got.Commits) != 1 || got.Commits[0] != wantCommit) {
				t.Fatalf("the read listed %v, want exactly the local commit %s", got.Commits, wantCommit)
			}
			for _, commit := range got.Commits {
				if commit == deleted {
					t.Fatalf("the read counted %s, the head of a branch the remote deleted after its merge", deleted)
				}
			}
		})
	}
}

// mergedBranchTheRemoteDeleted is another issue's branch as the pod's clone meets it: a second
// clone pushes it with a file of its own, the pod's clone fetches it, and the remote deletes it,
// as GitHub deletes a pull request's branch after its merge. The pod's clone fetches again and
// keeps the branch's commit as a visible head with no bookmark. It answers that commit.
func (f *workFixture) mergedBranchTheRemoteDeleted() string {
	f.t.Helper()
	other := filepath.Join(f.root, "other-issue")
	f.git(f.root, "clone", "--quiet", f.remote, other)
	f.git(other, "checkout", "--quiet", "-b", "legion/OTHER-1")
	f.writeIn(other, strings.Repeat("merged-", 4)+".txt")
	f.git(other, "add", "-A")
	f.git(other, "commit", "--quiet", "-m", "another issue's merged work")
	head := f.git(other, "rev-parse", "HEAD")
	f.git(other, "push", "--quiet", "origin", "legion/OTHER-1")
	f.jj(f.clone, "git", "fetch", "-R", f.clone)
	f.git(other, "push", "--quiet", "origin", "--delete", "legion/OTHER-1")
	f.jj(f.clone, "git", "fetch", "-R", f.clone)
	f.requireVisibleHead(head, "the head of the branch the remote deleted")
	return head
}

// mainMovedOnTheRemote moves the remote's main past the issue's branch and has the pod's clone
// fetch it: main's newer commits are on the remote, under main@origin, and are no work of the
// issue's.
func (f *workFixture) mainMovedOnTheRemote() {
	f.t.Helper()
	main := filepath.Join(f.root, "main-mover")
	f.git(f.root, "clone", "--quiet", f.remote, main)
	f.writeIn(main, "newer-on-main.txt")
	f.git(main, "add", "-A")
	f.git(main, "commit", "--quiet", "-m", "main's newer commit")
	f.git(main, "push", "--quiet", "origin", "main")
	f.jj(f.clone, "git", "fetch", "-R", f.clone)
}
