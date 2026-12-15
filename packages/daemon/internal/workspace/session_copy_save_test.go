package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// testAgent is the agent session whose working copies the package's tests make.
const testAgent claim.Agent = "implementer"

// A backlog save pushes the unsaved work of every agent session's working copy, each a workspace of
// the shared clone beside the issue's own: an implementer's copy of the issue's branch and a joined
// tester's and reviewer's copies of one task's branch, each holding an edit no jj command has seen
// yet. Each lands under the saved ref named for its copy, holding its own edit.
func TestSaveWorkPushesEverySessionsWorkingCopy(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	located, err := Location(filepath.Join(f.root, "pod-a"), ghrepo.MustParse("acme/widgets"), savedIssue)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := savedPod{f: f, clone: located.Clone, ws: located.Dir}
	f.run.Run(f.root, "git", "clone", "--quiet", "--no-local", f.remote, p.clone)
	f.run.Run(p.clone, append([]string{f.jj}, fixturegit.JJInit(p.clone, true)[1:]...)...)
	f.run.Run(p.clone, f.jj, "config", "set", "-R", p.clone, "--repo", "git.abandon-unreachable-commits", "false")
	f.run.Run(p.clone, f.jj, "bookmark", "track", "-R", p.clone, "main@origin", "legion/"+savedIssue+"@origin", savedTask+"@origin")
	f.run.Run(p.clone, f.jj, "workspace", "add", "-R", p.clone, "--name", filepath.Base(p.ws), "-r", "legion/"+savedIssue, p.ws)
	sessions := map[string]string{
		"widgets-42.agent.implementer": "legion/" + savedIssue,
		"widgets-42.b.agent.tester":    savedTask,
		"widgets-42.b.agent.reviewer":  savedTask,
	}
	for name, branch := range sessions {
		dir := filepath.Join(filepath.Dir(p.ws), name)
		f.run.Run(p.clone, f.jj, "workspace", "add", "-R", p.clone, "--name", name, "-r", branch, dir)
		writeFileIn(t, dir, name+".txt")
	}

	saved, err := p.save()
	if err != nil {
		t.Fatalf("SaveWork: %v", err)
	}
	got := map[string]string{}
	for _, copy := range saved {
		got[strings.TrimPrefix(copy.Ref, SavedRef(savedIssue, ""))] = copy.Commit
	}
	for name := range sessions {
		dir := filepath.Join(filepath.Dir(p.ws), name)
		head := strings.TrimSpace(p.read(dir, "@"))
		if got[name] != head {
			t.Fatalf("SaveWork saved %+v; want the session copy %s saved at its working-copy commit %s", saved, name, head)
		}
		f.run.Run(f.root, "git", "--git-dir="+f.remote, "cat-file", "-e", head+":"+name+".txt")
	}
	if len(saved) != len(sessions) {
		t.Fatalf("SaveWork saved %+v; want the %d session copies alone, the issue's own holding nothing", saved, len(sessions))
	}
}
