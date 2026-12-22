package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewReadName is the file a review read fixture's base and head both hold, each with its own
// bytes, and the implementer's checkout holds with a third.
const reviewReadName = "review.txt"

// reviewReadFixture is an issue workspace whose shared clone holds a base and a head commit, with
// the implementer's checkout at the head and an edit and an untracked file made after it, and the
// built legion run with a reviewer's launch variables for that head over that base.
type reviewReadFixture struct {
	runner     fixturegit.Runner
	git        string
	ws         workspace.Workspace
	legion     string
	base, head string
}

func newReviewReadFixture(t *testing.T) reviewReadFixture {
	t.Helper()
	root := t.TempDir()
	ws, err := workspace.Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	runner := fixturegit.Isolated(t, root)
	init := fixturegit.InitWorkTree("", "main")
	init[0] = git
	runner.Run(ws.Clone, init...)
	write := func(dir string, files map[string]string) {
		t.Helper()
		for name, content := range files {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	commit := func(message string, files map[string]string) string {
		t.Helper()
		write(ws.Clone, files)
		runner.Run(ws.Clone, git, "add", "-A")
		runner.Run(ws.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", message)
		return runner.Run(ws.Clone, git, "rev-parse", "HEAD")
	}
	base := commit("Original file", map[string]string{reviewReadName: "original\n"})
	head := commit("Submit file", map[string]string{reviewReadName: "submitted\n", "docs/AGENTS.md": "added\n"})
	runner.Run(ws.Clone, git, "worktree", "add", "--detach", ws.Dir, head)
	write(ws.Dir, map[string]string{reviewReadName: "unsubmitted\n", "docs/untracked.md": "untracked\n"})
	return reviewReadFixture{
		runner: runner.With("LEGION_WORKSPACE="+ws.Dir, "LEGION_REVIEW_HEAD="+head, "LEGION_REVIEW_BASE="+base, "LEGION_REVIEW_GIT="+git),
		git:    git, ws: ws, legion: buildLegion(t), base: base, head: head,
	}
}

// read is the stdout of `legion review-read args…` under the launch variables, failing the test
// when it fails.
func (f reviewReadFixture) read(args ...string) string {
	return f.runner.Out(f.ws.Dir, append([]string{f.legion, "review-read"}, args...)...)
}

func TestReviewReadFileUsesTheLaunchHead(t *testing.T) {
	t.Parallel()
	f := newReviewReadFixture(t)
	if got := f.read("file", reviewReadName); got != "submitted\n" {
		t.Fatalf("review read = %q, want the recorded bytes", got)
	}
	got := f.read("diff")
	if !strings.Contains(got, "\n-original\n+submitted\n") || strings.Contains(got, "unsubmitted") {
		t.Fatalf("verified review diff has the wrong changes:\n%s", got)
	}
}

// `file --base` and `ls --base` read the base tip the launch names, `ls` the recorded head, each
// through the verified reader: never the head's copy of a file, nor the implementer's checkout.
func TestReviewReadBaseReadsTheLaunchBaseTip(t *testing.T) {
	t.Parallel()
	f := newReviewReadFixture(t)
	if got := f.read("file", "--base", reviewReadName); got != "original\n" {
		t.Fatalf("review read of the base's %s = %q, want the base's bytes, not the head's", reviewReadName, got)
	}
	const headOnly = "docs/AGENTS.md"
	if got := f.read("file", headOnly); got != "added\n" {
		t.Fatalf("control: review read of the head's %s = %q, want its bytes", headOnly, got)
	}
	if out, err := f.runner.Try(f.ws.Dir, f.legion, "review-read", "file", "--base", headOnly); err == nil || !strings.Contains(out, "the base tip "+f.base) || !strings.Contains(out, "file does not exist") {
		t.Fatalf("review read of %s, which only the head holds, at the base = %v:\n%s\nwant a refusal naming the base tip and the missing file", headOnly, err, out)
	}

	var headListing string
	for _, tc := range []struct {
		name   string
		args   []string
		commit string
	}{{"head", nil, f.head}, {"base", []string{"--base"}, f.base}} {
		want := f.runner.Out(f.ws.Clone, f.git, "ls-tree", "-r", "--name-only", tc.commit)
		got := f.read(append([]string{"ls"}, tc.args...)...)
		if got != want {
			t.Errorf("review listing of the %s = %q, want Git's listing of %s %q", tc.name, got, tc.commit, want)
		}
		if tc.commit == f.head {
			headListing = got
		}
	}
	if headListing != "docs/AGENTS.md\n"+reviewReadName+"\n" {
		t.Errorf("review listing of the head = %q, want its two files and nothing of the checkout's untracked docs/untracked.md", headListing)
	}

	// A base read rejects an unset or malformed base ID and names its variable. A head read needs
	// no base.
	unset := fixturegit.Runner{TB: t, Env: slices.DeleteFunc(slices.Clone(f.runner.Env), func(pair string) bool {
		return strings.HasPrefix(pair, workspace.ReviewBaseEnv+"=")
	})}
	for _, tc := range []struct {
		name   string
		runner fixturegit.Runner
	}{{"unset", unset}, {"a branch", f.runner.With(workspace.ReviewBaseEnv + "=main")}} {
		for _, args := range [][]string{{"file", "--base", reviewReadName}, {"ls", "--base"}} {
			out, err := tc.runner.Try(f.ws.Dir, append([]string{f.legion, "review-read"}, args...)...)
			if err == nil || !strings.Contains(out, workspace.ReviewBaseEnv) {
				t.Errorf("review-read %s with %s %s = %v:\n%s\nwant an error naming %s", strings.Join(args, " "), workspace.ReviewBaseEnv, tc.name, err, out, workspace.ReviewBaseEnv)
			}
		}
		if got := tc.runner.Out(f.ws.Dir, f.legion, "review-read", "file", reviewReadName); got != "submitted\n" {
			t.Errorf("review read of the head with %s %s = %q, want the recorded bytes", workspace.ReviewBaseEnv, tc.name, got)
		}
	}
}

// A reviewer's launch at a SHA-256 repository names its recorded head and its base tip in 64
// digits, and a review read takes each as it takes a SHA-1 launch's 40. A value one digit short of
// a format or one past it names no commit, and the read refuses it, naming its variable.
func TestAReviewReadTakesALaunchOfEitherFormat(t *testing.T) {
	t.Parallel()
	git, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sha1, sha256 := strings.Repeat("a", 40), strings.Repeat("b", 64)
	launch := func(head, base string) workspaceProcess {
		return workspaceProcess{environ: []string{reviewWorkspaceEnv + "=" + t.TempDir(), workspace.ReviewHeadEnv + "=" + head,
			workspace.ReviewBaseEnv + "=" + base, workspace.ReviewGitExecEnv + "=" + git}}
	}
	for _, tc := range []struct{ name, head, base, refused string }{
		{name: "a SHA-1 launch", head: sha1, base: sha1},
		{name: "a SHA-256 launch", head: sha256, base: sha256},
		{name: "a head of 63 digits", head: sha256[:63], base: sha256, refused: workspace.ReviewHeadEnv},
		{name: "a head of 65 digits", head: sha256 + "b", base: sha256, refused: workspace.ReviewHeadEnv},
		{name: "a base of 63 digits", head: sha256, base: sha256[:63], refused: workspace.ReviewBaseEnv},
		{name: "a base of 65 digits", head: sha256, base: sha256 + "b", refused: workspace.ReviewBaseEnv},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readReviewLaunch(launch(tc.head, tc.base), true)
			switch {
			case tc.refused == "" && (err != nil || got.head != tc.head || got.base != tc.base):
				t.Fatalf("readReviewLaunch = %+v, %v; want head %s and base %s", got, err, tc.head, tc.base)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Fatalf("readReviewLaunch = %+v, %v; want a refusal naming %s", got, err, tc.refused)
			}
		})
	}
}
