package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const mergedDate = "2001-01-01T00:00:01+0000"

var mergedCommitTime = []string{"GIT_AUTHOR_DATE=" + mergedDate, "GIT_COMMITTER_DATE=" + mergedDate}

var mergedReads = []struct {
	name string
	read func(run func(args ...string) (string, error), jj, dir, tempDir string, mergedHeads []string, global ...string) (string, bool, []string, error)
}{
	{"ReadWork", ReadWork},
	{"ReadAllWork", ReadAllWork},
}

const unheldHead = "0123456789abcdef0123456789abcdef01234567"

type mergedFixture struct {
	t     *testing.T
	run   *recordingRunner
	issue Workspace
}

func newMergedFixture(t *testing.T, run *recordingRunner, branchHead string) *mergedFixture {
	t.Helper()
	issue, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	runSetup(t, issue.Clone, "jj", "config", "set", "--repo", "remotes.origin.fetch-tags", "~*", "-R", issue.Clone)
	if branchHead != "" {
		if parent := commitOf(t, issue.Dir, "@-"); parent != branchHead {
			t.Fatalf("the provisioned working copy's parent is %s, want the branch's head %s", parent, branchHead)
		}
	}
	return &mergedFixture{t: t, run: run, issue: issue}
}

func pushPullRequest(t *testing.T, run *recordingRunner, branch, file string) string {
	t.Helper()
	return pushRemoteCommit(t, run.remote, branch, file, "pushed from another clone", mergedCommitTime...)
}

func (f *mergedFixture) squashMerge(branch, file string) {
	f.t.Helper()
	pushRemoteCommit(f.t, f.run.remote, "main", file, "squash merge of "+branch, mergedCommitTime...)
	runSetup(f.t, filepath.Dir(f.run.remote), "git", "--git-dir="+f.run.remote, "update-ref", "-d", "refs/heads/"+branch)
}

func (f *mergedFixture) fetch() {
	f.t.Helper()
	fromOrigin(f.t, f.run, f.issue.Dir, "jj", "git", "fetch")
}

func (f *mergedFixture) readIn(read func(run func(args ...string) (string, error), jj, dir, tempDir string, mergedHeads []string, global ...string) (string, bool, []string, error), mergedHeads ...string) (bool, []string) {
	f.t.Helper()
	_, changed, work, err := read(func(args ...string) (string, error) {
		return RunCommand(context.Background(), procgroup.NoReaper, testTimeout, time.Now(), setupEnvironment(), f.issue.Dir, nil, args)
	}, "jj", f.issue.Dir, f.t.TempDir(), mergedHeads)
	if err != nil {
		f.t.Fatalf("the read given the merged heads %q: %v", mergedHeads, err)
	}
	return changed, work
}

func sameCommits(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

func TestPublishedNonemptyWorkingCopyIsNotUnpushedWork(t *testing.T) {
	t.Parallel()
	runner := newLocalRunner(t)
	published := pushPullRequest(t, runner, "legion/DEMO-1", "published.txt")
	f := newMergedFixture(t, runner, "")
	f.fetch()
	runSetup(t, f.issue.Dir, "jj", "--ignore-immutable", "edit", "-R", f.issue.Dir, published)
	runSetup(t, f.issue.Dir, "jj", "config", "set", "--repo", "revset-aliases.'immutable_heads()'", "root()", "-R", f.issue.Dir)
	if got := commitOf(t, f.issue.Dir, "@"); got != published {
		t.Fatalf("working copy = %s, want the nonempty pushed commit %s", got, published)
	}
	for _, read := range mergedReads {
		if changed, work := f.readIn(read.read); changed || len(work) != 0 {
			t.Errorf("%s: a published working copy is changed=%v work=%v, want no work", read.name, changed, work)
		}
	}
	if err := os.WriteFile(filepath.Join(f.issue.Dir, "published.txt"), []byte("a new unpushed edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, read := range mergedReads {
		if changed, work := f.readIn(read.read); !changed || len(work) == 0 {
			t.Errorf("%s: locally edited working copy is changed=%v work=%v, want unpushed work", read.name, changed, work)
		}
	}
}

// The ordinary read cannot call a pod clean when it cannot learn which tags the clone fetched from
// origin. The failure reaches the caller instead of becoming an empty list.
func TestAnOriginTagReadFailureFailsTheWorkspaceRead(t *testing.T) {
	t.Parallel()
	runner := newLocalRunner(t)
	f := newMergedFixture(t, runner, "")
	runSetup(t, f.issue.Dir, "jj", "describe", "-m", "local work", "-R", f.issue.Dir)
	if _, work := f.readIn(ReadWork); len(work) != 1 {
		t.Fatalf("the control read lists %v, want the one local commit", work)
	}
	unavailable := errors.New("the origin tag query failed")
	run := func(args ...string) (string, error) {
		if slices.Contains(args, `remote_tags(remote=exact:"origin")`) {
			return "", unavailable
		}
		return RunCommand(context.Background(), procgroup.NoReaper, testTimeout, time.Now(), setupEnvironment(), f.issue.Dir, nil, args)
	}
	if _, _, _, err := ReadWork(run, "jj", f.issue.Dir, t.TempDir(), nil); !errors.Is(err, unavailable) {
		t.Fatalf("the ordinary read after the tag query fails = %v, want %v", err, unavailable)
	}
}

func TestAReadGivenThePullRequestsMergedHeadCountsNoWorkOnIt(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	merged := pushPullRequest(t, run, Bookmark("WIDGETS-42"), "feature.txt")
	f := newMergedFixture(t, run, merged)
	f.squashMerge(Bookmark("WIDGETS-42"), "feature.txt")
	f.fetch()
	for _, read := range mergedReads {
		for _, tc := range []struct {
			name        string
			mergedHeads []string
			want        []string
		}{
			{"no merged head", nil, []string{merged}},
			{"the merged head", []string{merged}, nil},
			{"a head the clone does not hold", []string{unheldHead}, []string{merged}},
			{"a head the clone does not hold and the merged head", []string{unheldHead, merged}, nil},
		} {
			changed, work := f.readIn(read.read, tc.mergedHeads...)
			if changed || !sameCommits(work, tc.want) {
				t.Errorf("%s given %s says changed %v and lists %v, want no change and %v", read.name, tc.name, changed, work, tc.want)
			}
		}
	}
}

func TestAWorkingCopyThatIsTheMergedHeadHoldsNoChange(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	merged := pushPullRequest(t, run, Bookmark("WIDGETS-42"), "feature.txt")
	f := newMergedFixture(t, run, merged)
	f.squashMerge(Bookmark("WIDGETS-42"), "feature.txt")
	f.fetch()
	runSetup(t, f.issue.Dir, "jj", "edit", merged, "-R", f.issue.Dir)
	if at := commitOf(t, f.issue.Dir, "@"); at != merged {
		t.Fatalf("the working copy is %s after jj edit, want the merged head %s", at, merged)
	}
	for _, read := range mergedReads {
		if changed, work := f.readIn(read.read); !changed || !sameCommits(work, []string{merged}) {
			t.Errorf("%s given no head says changed %v and lists %v, want the changed working copy %s counted", read.name, changed, work, merged)
		}
		if changed, work := f.readIn(read.read, merged); changed || len(work) != 0 {
			t.Errorf("%s given the merged head says changed %v and lists %v, want no change and no work", read.name, changed, work)
		}
	}
}

func TestAReadGivenTheMergedHeadStillCountsTheWorkOverIt(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	merged := pushPullRequest(t, run, Bookmark("WIDGETS-42"), "feature.txt")
	f := newMergedFixture(t, run, merged)
	f.squashMerge(Bookmark("WIDGETS-42"), "feature.txt")
	f.fetch()
	writeFiles(t, f.issue.Dir, map[string]string{"next.txt": "the next change\n"})
	for _, read := range mergedReads {
		changed, work := f.readIn(read.read, merged)
		edited := commitOf(t, f.issue.Dir, "@")
		if !changed || !sameCommits(work, []string{edited}) {
			t.Errorf("%s given the merged head says changed %v and lists %v, want the changed working copy %s counted", read.name, changed, work, edited)
		}
	}
	runSetup(t, f.issue.Dir, "jj", "commit", "-m", "the next change", "-R", f.issue.Dir)
	over := commitOf(t, f.issue.Dir, "@-")
	for _, read := range mergedReads {
		if changed, work := f.readIn(read.read, merged); changed || !sameCommits(work, []string{over}) {
			t.Errorf("%s given the merged head says changed %v and lists %v, want no change and the commit %s over the head", read.name, changed, work, over)
		}
	}
}

func TestTheAllHeadReadLeavesOutAMergedHeadOnlyGitHolds(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	merged := pushPullRequest(t, run, Bookmark("WIDGETS-42"), "feature.txt")
	f := newMergedFixture(t, run, merged)
	f.squashMerge(Bookmark("WIDGETS-42"), "feature.txt")
	f.fetch()
	runSetup(t, f.issue.Dir, "jj", "new", "main", "-R", f.issue.Dir)
	runSetup(t, f.issue.Clone, "git", "update-ref", "refs/archive/merged", merged)
	runSetup(t, f.issue.Dir, "jj", "abandon", merged, "-R", f.issue.Dir)
	if visible := OutputLines(runSetup(t, f.issue.Dir, "jj", "log", "-r", "all()", "--no-graph", "-T", `commit_id ++ "\n"`, "--ignore-working-copy", "-R", f.issue.Dir)); slices.Contains(visible, merged) {
		t.Fatalf("jj still shows the merged head %s among %v, want it held by Git's ref alone", merged, visible)
	}
	if changed, work := f.readIn(ReadAllWork); changed || !sameCommits(work, []string{merged}) {
		t.Errorf("ReadAllWork given no head says changed %v and lists %v, want the Git-only head %s counted", changed, work, merged)
	}
	if changed, work := f.readIn(ReadAllWork, merged); changed || len(work) != 0 {
		t.Errorf("ReadAllWork given the merged head says changed %v and lists %v, want no change and no work", changed, work)
	}
}

func TestARefNamedWithAMergedHeadsIDLeavesOutNoWork(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	merged := pushPullRequest(t, run, Bookmark("WIDGETS-42"), "feature.txt")
	f := newMergedFixture(t, run, merged)
	f.squashMerge(Bookmark("WIDGETS-42"), "feature.txt")
	f.fetch()
	writeFiles(t, f.issue.Dir, map[string]string{"next.txt": "the next change\n"})
	runSetup(t, f.issue.Dir, "jj", "commit", "-m", "the next change", "-R", f.issue.Dir)
	over := commitOf(t, f.issue.Dir, "@-")
	gitOnly := strings.TrimSpace(runSetup(t, f.issue.Clone, "git", "commit-tree", merged+"^{tree}", "-p", merged, "-m", "work only Git holds"))
	runSetup(t, f.issue.Dir, "jj", "bookmark", "create", "next", "-r", over, "-R", f.issue.Dir)
	runSetup(t, f.issue.Dir, "jj", "bookmark", "create", merged, "-r", over, "-R", f.issue.Dir)
	runSetup(t, f.issue.Clone, "git", "update-ref", "refs/archive/next", gitOnly)
	runSetup(t, f.issue.Clone, "git", "update-ref", "refs/"+merged, gitOnly)
	if named := commitOf(t, f.issue.Dir, merged); named != over {
		t.Fatalf("jj takes %s, bare, as %s, want the bookmark named with it, at %s", merged, named, over)
	}
	for _, read := range mergedReads {
		want := []string{over}
		if read.name == "ReadAllWork" {
			want = append(want, gitOnly)
		}
		if changed, work := f.readIn(read.read, merged); changed || !sameCommits(work, want) {
			t.Errorf("%s given the merged head says changed %v and lists %v, want no change and %v", read.name, changed, work, want)
		}
	}

	writeFiles(t, f.issue.Dir, map[string]string{"after.txt": "a change over the next one\n"})
	runSetup(t, f.issue.Dir, "jj", "bookmark", "set", merged, "-r", "@", "-R", f.issue.Dir)
	edited := commitOf(t, f.issue.Dir, "@")
	if named := commitOf(t, f.issue.Dir, merged); named != edited {
		t.Fatalf("jj takes %s, bare, as %s, want the bookmark named with it, at the working copy %s", merged, named, edited)
	}
	for _, read := range mergedReads {
		want := []string{edited, over}
		if read.name == "ReadAllWork" {
			want = append(want, gitOnly)
		}
		if changed, work := f.readIn(read.read, merged); !changed || !sameCommits(work, want) {
			t.Errorf("%s given the merged head says changed %v and lists %v, want the changed working copy and %v", read.name, changed, work, want)
		}
	}
}

func TestAReadGivenEachTasksMergedHeadCountsOnlyTheUnmergedTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newLocalRunner(t)
	f := newMergedFixture(t, run, "")
	heads := map[string]string{}
	for _, task := range []string{"a", "b", "c"} {
		branch := Bookmark("WIDGETS-42") + "." + task
		heads[task] = pushPullRequest(t, run, branch, task+".txt")
		provisioned, err := ProvisionTask(ctx, ctx, run, f.issue.Dir, branch, func(line string) { t.Logf("provisioning logged: %s", line) })
		if err != nil {
			t.Fatalf("ProvisionTask(%s): %v", branch, err)
		}
		if task == "c" {
			writeFiles(t, provisioned.Dir, map[string]string{"unmerged.txt": "task c's unmerged work\n"})
			runSetup(t, provisioned.Dir, "jj", "commit", "-m", "task c's unmerged work", "-R", provisioned.Dir)
			heads["unmerged"] = commitOf(t, provisioned.Dir, "@-")
		}
	}
	for _, task := range []string{"a", "b"} {
		f.squashMerge(Bookmark("WIDGETS-42")+"."+task, task+".txt")
	}
	f.fetch()
	for _, read := range mergedReads {
		for _, tc := range []struct {
			name        string
			mergedHeads []string
			want        []string
		}{
			{"no merged head", nil, []string{heads["a"], heads["b"], heads["unmerged"]}},
			{"H1 and H2", []string{heads["a"], heads["b"]}, []string{heads["unmerged"]}},
			{"H1 alone", []string{heads["a"]}, []string{heads["b"], heads["unmerged"]}},
		} {
			if changed, work := f.readIn(read.read, tc.mergedHeads...); changed || !sameCommits(work, tc.want) {
				t.Errorf("%s given %s says changed %v and lists %v, want no change and %v", read.name, tc.name, changed, work, tc.want)
			}
		}
	}
}

func TestAReadRefusesAMergedHeadThatIsNoCommitIDBeforeAnyCommand(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	for _, read := range mergedReads {
		for _, bad := range []string{"", "main", "all()", head[:39], head + "a", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.ToUpper(head), head[:38] + ")|", head[:20] + " " + head[:19]} {
			ran := 0
			_, _, _, err := read.read(func(...string) (string, error) {
				ran++
				return "", nil
			}, "jj", "/legion/workspaces/acme/widgets/widgets-42", "", []string{head, bad})
			if err == nil || !strings.Contains(err.Error(), `"`+bad+`" is not a commit id`) || ran != 0 {
				t.Errorf("%s given the merged head %q: %v after %d commands, want it refused by name before any", read.name, bad, err, ran)
			}
		}
	}
}

func TestAReadTakesASHA256MergedHeadAsACommitID(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("5d", 32)
	for _, read := range mergedReads {
		ran := 0
		_, _, _, err := read.read(func(...string) (string, error) {
			ran++
			return "", nil
		}, "jj", "/legion/workspaces/acme/widgets/widgets-42", "", []string{head})
		if err != nil && strings.Contains(err.Error(), "is not a commit id") || ran == 0 {
			t.Errorf("%s given the SHA-256 merged head %q: %v after %d commands, want it read as a commit id", read.name, head, err, ran)
		}
	}
}
