package workspace

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The fork point's fetch from a git cache (gitCacheHeads) brings the default branch's commits and
// no tree but the empty tree, the root of the rig's first commit, which holds nothing, and no blob,
// from a git cache that serves with the cache's own upload-pack settings
// (fixturegit.ServeGitCache), which allow tree:0 and no other tree filter. It answers the head of
// the default branch as the one head of itself. The control is the same fetch with blob:none, which
// the cache serves too: it brings the trees the count is to find.
func TestTheForkPointFetchFromAGitCacheIsTreeless(t *testing.T) {
	t.Parallel()
	r := newVirtualRigOnGitCache(t)
	r.history.write(map[string]*string{"dir/sub/moved.txt": new("main moved on\n")}, "main moved on")
	r.history.push("main")
	head := r.history.git("rev-parse", "HEAD")
	clock := newTestClock()
	f := &virtualFetch{
		request:       FetchRequest{Repo: r.request.Repo, Clock: clock},
		deadline:      clock.Now().Add(FetchRequest{}.bound()),
		defaultBranch: r.request.DefaultBranch,
		gitCache:      GitCache{URL: r.gitCache.URL + "/acme/widgets", CAFile: r.gitCache.CAFile},
		token:         staticToken(testInstallationToken),
		history:       filepath.Join(t.TempDir(), "default-history.git"),
	}
	ctx, run := testwait.Context(t), newLocalRunner(t)
	heads, err := f.gitCacheHeads(ctx, run, []string{head})
	if err != nil || !slices.Equal(heads, []string{head}) {
		t.Fatalf("gitCacheHeads(%s) = %v, %v; want the head alone", head, heads, err)
	}
	if kinds := objectKinds(t, f.history); kinds["commit"] < 2 || kinds["tree"] != 0 || kinds["blob"] != 0 {
		t.Errorf("the history holds %v, want two commits or more, no tree but the empty tree, and no blob", kinds)
	}
	r.gitCache.Admitted(t, "/acme/widgets/")

	control := filepath.Join(t.TempDir(), "blobless.git")
	if _, err := RunChecked(ctx, run, []string{"git", "init", "--bare", "--quiet", control}, isolatedGitConfig, filepath.Dir(control)); err != nil {
		t.Fatal(err)
	}
	ref := "refs/heads/" + f.defaultBranch
	if err := fetchFromGitCache(ctx, run, f.gitCache, f.token, control, CommandTimeout, []string{"--filter=blob:none"}, "+"+ref+":"+ref); err != nil {
		t.Fatalf("the control's blob:none fetch: %v", err)
	}
	if kinds := objectKinds(t, control); kinds["tree"] == 0 {
		t.Errorf("the control, a blob:none fetch, holds %v: the tree count cannot fire", kinds)
	}
}

// emptyTree is the id of the tree that holds nothing.
const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// objectKinds counts the objects of the repository at gitDir by kind, the empty tree aside, with
// no lazy fetch.
func objectKinds(t *testing.T, gitDir string) map[string]int {
	t.Helper()
	cmd := exec.Command("git", "--git-dir="+gitDir, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype) %(objectname)")
	cmd.Env = append(slices.Clone(isolatedGitConfig), "GIT_NO_LAZY_FETCH=1")
	listed, err := cmd.Output()
	if err != nil {
		t.Fatalf("list %s's objects: %v", gitDir, err)
	}
	kinds := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(string(listed)), "\n") {
		if kind, name, _ := strings.Cut(line, " "); kind != "tree" || name != emptyTree {
			kinds[kind]++
		}
	}
	return kinds
}
