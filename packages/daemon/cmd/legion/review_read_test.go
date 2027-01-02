package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const reviewReadName = "review.txt"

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

func TestReviewReadUsesBothDivergentTipsWithoutTheirCommonAncestor(t *testing.T) {
	t.Parallel()
	f := newReviewReadFixture(t)
	f.runner.Run(f.ws.Clone, f.git, "checkout", "--quiet", "-b", "divergent", f.base)
	if err := os.WriteFile(filepath.Join(f.ws.Clone, reviewReadName), []byte("recorded base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.runner.Run(f.ws.Clone, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com",
		"commit", "-qam", "Advance the base branch")
	base := f.runner.Run(f.ws.Clone, f.git, "rev-parse", "HEAD")
	ancestor := f.base
	if err := os.Remove(filepath.Join(f.ws.Clone, ".git", "objects", ancestor[:2], ancestor[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := f.runner.Try(f.ws.Clone, f.git, "cat-file", "-e", ancestor); err == nil {
		t.Fatalf("the common ancestor %s remains readable", ancestor)
	}
	f.runner = f.runner.With(workspace.ReviewBaseEnv + "=" + base)
	if got := f.read("file", "--base", reviewReadName); got != "recorded base\n" {
		t.Errorf("file at the recorded base %s = %q", base, got)
	}
	if got := f.read("file", reviewReadName); got != "submitted\n" {
		t.Errorf("file at the recorded head %s = %q", f.head, got)
	}
}

func TestReviewReadDiffUsesItsRecordedBasisWithoutInterveningHistory(t *testing.T) {
	t.Parallel()
	f := newReviewReadFixture(t)
	commitFile := func(parent, message, content string) string {
		t.Helper()
		f.runner.Run(f.ws.Clone, f.git, "switch", "--quiet", "--detach", parent)
		if err := os.WriteFile(filepath.Join(f.ws.Clone, reviewReadName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		f.runner.Run(f.ws.Clone, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qam", message)
		return f.runner.Run(f.ws.Clone, f.git, "rev-parse", "HEAD")
	}
	target := commitFile(f.base, "Advance target", "target\n")
	head := commitFile(f.head, "Finish review", "finished\n")
	basis := f.runner.Run(f.ws.Clone, f.git, "merge-base", target, head)
	if basis != f.base || target == basis || head == basis {
		t.Fatalf("fixture must have three distinct endpoints: target=%s head=%s basis=%s", target, head, basis)
	}
	want := f.runner.Out(f.ws.Clone, f.git, "diff", "--full-index", "--no-renames", basis, head)
	if !strings.Contains(want, "\n-original\n+finished\n") {
		t.Fatalf("control: full comparison omits the change from the verified basis:\n%s", want)
	}
	if err := os.Remove(filepath.Join(f.ws.Clone, ".git", "objects", f.head[:2], f.head[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := f.runner.Try(f.ws.Clone, f.git, "merge-base", target, head); err == nil {
		t.Fatal("control: an ordinary ancestry walk still works with the intervening commit missing")
	}

	f.runner = f.runner.With("LEGION_REVIEW_HEAD="+head, "LEGION_REVIEW_BASE="+target,
		"LEGION_REVIEW_COMPARISON="+fmt.Sprintf(`{"repository":"example/review","repository_id":47,"pull_request":9,"base":%q,"head":%q,"merge_base":%q,"state":"proved"}`, target, head, basis),
		"https_proxy=http://127.0.0.1:1", "no_proxy=")
	if got := f.read("file", "--base", reviewReadName); got != "target\n" {
		t.Fatalf("reviewer base file = %q, want the recorded target snapshot", got)
	}
	if got := f.read("file", reviewReadName); got != "finished\n" {
		t.Fatalf("reviewer file = %q, want the recorded head snapshot", got)
	}
	if got := f.read("diff"); got != want {
		t.Fatalf("review diff = %q, want Git's comparison with the recorded basis: %q", got, want)
	}
}

func TestReviewReadRefusesUnprovedRecordedComparisons(t *testing.T) {
	t.Parallel()
	f := newReviewReadFixture(t)
	previous := f.head
	if err := os.WriteFile(filepath.Join(f.ws.Clone, reviewReadName), []byte("revised\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.runner.Run(f.ws.Clone, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qam", "Revise submitted file")
	f.head = f.runner.Run(f.ws.Clone, f.git, "rev-parse", "HEAD")
	f.runner = f.runner.With("LEGION_REVIEW_HEAD=" + f.head)
	want := f.runner.Out(f.ws.Clone, f.git, "diff", "--full-index", "--no-renames", f.base, f.head)
	incremental := f.runner.Out(f.ws.Clone, f.git, "diff", "--full-index", "--no-renames", previous, f.head)
	if want == incremental || !strings.Contains(incremental, "\n-submitted\n+revised\n") {
		t.Fatalf("control: Git's incremental patch does not differ from the full patch: %q", incremental)
	}
	if got := f.read("diff"); got != want {
		t.Fatalf("legacy comparison without a record = %q, want %q", got, want)
	}
	f.runner.Run(f.ws.Clone, f.git, "checkout", "--quiet", "--detach", f.base)
	if err := os.WriteFile(filepath.Join(f.ws.Clone, reviewReadName), []byte("abandoned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.runner.Run(f.ws.Clone, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qam", "Abandoned revision")
	abandoned := f.runner.Run(f.ws.Clone, f.git, "rev-parse", "HEAD")
	if _, err := f.runner.Try(f.ws.Clone, f.git, "merge-base", "--is-ancestor", abandoned, f.head); err == nil {
		t.Fatal("control: the abandoned revision is an ancestor of the new head")
	}
	pair := fmt.Sprintf(`"base":%q,"head":%q,"merge_base":%q`, f.base, f.head, f.base)
	record := func(repo, fields string) string {
		return fmt.Sprintf(`LEGION_REVIEW_COMPARISON={"repository":%q,"repository_id":47,"pull_request":9,%s}`, repo, fields)
	}
	read := func(env, previous string) (string, string, error) {
		t.Helper()
		argv := []string{"review-read", "diff"}
		if previous != "" {
			argv = append(argv, previous)
		}
		cmd := exec.CommandContext(t.Context(), f.legion, argv...)
		cmd.Dir, cmd.Env = f.ws.Dir, f.runner.With(env).Env
		var stderr strings.Builder
		cmd.Stderr = &stderr
		patch, err := cmd.Output()
		return string(patch), stderr.String(), err
	}
	for _, tc := range []struct {
		name, env, previous, diagnostic string
	}{
		{name: "different repository", env: record("someone/else", pair+`,"state":"proved"`), diagnostic: "different review checkout"},
		{name: "unavailable", env: record("example/review", pair+`,"state":"unavailable"`), diagnostic: "did not prove a merge base"},
		{name: "ambiguous", env: record("example/review", pair+`,"state":"ambiguous"`), diagnostic: "more than one merge base"},
		{name: "unknown previous", env: record("example/review", pair+`,"state":"proved"`), previous: previous, diagnostic: "did not prove the requested previous head"},
		{name: "different previous", env: record("example/review", pair+fmt.Sprintf(`,"state":"proved","previous_receipt":"original-report","previous":%q,"previous_is_ancestor":true`, previous)),
			previous: f.base, diagnostic: "did not prove the requested previous head"},
		{name: "malformed", env: "LEGION_REVIEW_COMPARISON={", diagnostic: "invalid recorded review comparison"},
	} {
		patch, stderr, err := read(tc.env, tc.previous)
		if err == nil || patch != "" || !strings.Contains(stderr, tc.diagnostic) || strings.Contains(stderr, "merge-base took ") {
			t.Errorf("%s: diff returned patch %q, diagnostic %q and %v, want %q without the legacy walk", tc.name, patch, stderr, err, tc.diagnostic)
		}
	}
	for _, tc := range []struct {
		ancestor                  bool
		revision, decision, patch string
	}{
		{ancestor: true, revision: previous, decision: "incremental diff from the previous head", patch: incremental},
		{revision: abandoned, decision: "the recorded previous head is not an ancestor", patch: want},
	} {
		evidence := record("example/review", pair+fmt.Sprintf(`,"state":"proved","previous_receipt":"original-report","previous":%q,"previous_is_ancestor":%t`, tc.revision, tc.ancestor))
		patch, stderr, err := read(evidence, tc.revision)
		if err != nil || !strings.Contains(stderr, tc.decision) || patch != tc.patch || strings.Contains(stderr, "merge-base took ") {
			t.Errorf("previous ancestry=%t: diff returned patch %q, diagnostic %q and %v, want %q and Git's patch without the legacy walk", tc.ancestor, patch, stderr, err, tc.decision)
		}
	}
}
