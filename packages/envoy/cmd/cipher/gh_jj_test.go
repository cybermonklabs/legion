// packages/envoy/cmd/cipher/gh_jj_test.go
//
// The jj step of agent-secrets gh, carried from knives gh (src/commands/gh.rs at knives
// 2e8b005a5705, tests/gh_command.rs): in a jj workspace, whose git HEAD jj leaves detached, a
// `gh pr` call that names no pull request names the bookmark on @, and gh's own git reads of the
// current branch answer that bookmark. Each row runs the built binary with a token of the caller's
// own, which asks no broker, against the fake gh of gh_test.go and a real jj.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// requireJJ skips t where no jj is on PATH, except on GitHub Actions, where the job that runs this
// package installs jj (.github/actions/install-jj) and the rows must run.
func requireJJ(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("jj"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("jj is not installed, and on GitHub Actions the jj rows must run: the job that runs this package installs it with ./.github/actions/install-jj")
		}
		t.Skip("jj is not on PATH")
	}
}

// runTool runs name with args in dir with env after this process's, failing t unless it exits 0,
// and answers its output.
func runTool(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %q in %s: %v: %s", name, args, dir, err, out)
	}
	return string(out)
}

// jjWorkspace is a colocated jj workspace: a base commit, and on it @, a described change holding
// a file of its own, with bookmark on it where bookmark is not "". jj leaves git's HEAD detached at
// the base. env is what jj runs with there: a config file of its own and a fixed user, which each
// row also gives the step, whose jj reads the workspace.
func jjWorkspace(t *testing.T, bookmark string) (dir string, env []string) {
	t.Helper()
	requireJJ(t)
	root := t.TempDir()
	config := filepath.Join(root, "jj-config.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env = []string{"JJ_CONFIG=" + config, "JJ_USER=Gh Test", "JJ_EMAIL=gh-test@example.test", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	dir = filepath.Join(root, "work")
	runTool(t, root, env, "jj", "git", "init", "--colocate", dir)
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTool(t, dir, env, "jj", "commit", "-m", "base")
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTool(t, dir, env, "jj", "describe", "-m", "the feature")
	if bookmark != "" {
		runTool(t, dir, env, "jj", "bookmark", "create", bookmark, "-r", "@")
	}
	return dir, env
}

// startGhIn starts `agent-secrets gh` with args in dir, in a world of its own (hostIsolation), with
// env after it.
func startGhIn(t *testing.T, binary, dir string, env []string, args ...string) *call {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), hostIsolation(t)...), env...)
	return startCall(t, cmd)
}

// jjStepEnv is the environment of a jj row: the fake gh's, the workspace's jj and git settings,
// and a GitHub token of the caller's own, under which the step asks no broker.
func jjStepEnv(gh *fakeGh, mode string, jjEnv []string) []string {
	return slices.Concat(ghStepEnv(gh, mode, ghTokenVar+"="+callersOwnToken), jjEnv)
}

// ghArgsSeenIn runs `agent-secrets gh -- words` in dir and answers the words the fake gh was run
// with, failing t unless the step exits 0 and gh ran once.
func ghArgsSeenIn(t *testing.T, binary, dir string, jjEnv []string, words ...string) []string {
	t.Helper()
	gh := newFakeGh(t)
	c := startGhIn(t, binary, dir, jjStepEnv(gh, "", jjEnv), ghStepArgs(gh, "/invented/gh-shim", nil, words...)...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("%q: exit %d, stderr %q; want 0", words, exit, c.stderr.String())
	}
	runs := gh.runs(t)
	if len(runs) != 1 {
		t.Fatalf("%q: gh ran %d times, want once", words, len(runs))
	}
	return runs[0].args
}

// TestPrCreateInJjGetsTheBookmarkAsHead: `gh pr create` with no --head, in a jj workspace whose @
// holds bookmark feat-x, gets `--head feat-x`, put before a `--` terminator, after which gh reads
// every word as a positional; one that names its own --head is left as it is.
func TestPrCreateInJjGetsTheBookmarkAsHead(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, "feat-x")
	for _, row := range []struct{ words, want []string }{
		{[]string{"pr", "create", "-t", "x"}, []string{"pr", "create", "-t", "x", "--head", "feat-x"}},
		{[]string{"pr", "create", "--title", "A", "--", "--head", "x"}, []string{"pr", "create", "--title", "A", "--head", "feat-x", "--", "--head", "x"}},
		{[]string{"pr", "create", "--head", "explicit"}, []string{"pr", "create", "--head", "explicit"}},
		{[]string{"pr", "create", "--head=explicit"}, []string{"pr", "create", "--head=explicit"}},
		{[]string{"pr", "create", "--title", "--", "--head", "x"}, []string{"pr", "create", "--title", "--", "--head", "x"}},
	} {
		if got := ghArgsSeenIn(t, binary, dir, jjEnv, row.words...); !slices.Equal(got, row.want) {
			t.Errorf("%q: gh ran with %q, want %q", row.words, got, row.want)
		}
	}
}

func TestIssueCreateInJjKeepsItsFlagValues(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	words := []string{"issue", "create", "--title", "pr", "--body", "create"}
	for _, row := range []struct{ name, bookmark string }{{"bookmarked", "feat-x"}, {"detached", ""}} {
		t.Run(row.name, func(t *testing.T) {
			dir, jjEnv := jjWorkspace(t, row.bookmark)
			if got := ghArgsSeenIn(t, binary, dir, jjEnv, words...); !slices.Equal(got, words) {
				t.Errorf("gh ran with %q, want %q", got, words)
			}
		})
	}
}

// TestPrViewInJjGetsTheBookmarkAsPositional: a `gh pr` subcommand that takes a pull request and is
// given none gets the bookmark as its first positional, right after the subcommand; one given a
// pull request, before or after a `--` terminator, is left as it is, and so is a call whose `pr
// view` comes only after a terminator.
func TestPrViewInJjGetsTheBookmarkAsPositional(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, "feat-x")
	for _, row := range []struct{ words, want []string }{
		{[]string{"pr", "view"}, []string{"pr", "view", "feat-x"}},
		{[]string{"pr", "view", "--json", "title"}, []string{"pr", "view", "feat-x", "--json", "title"}},
		{[]string{"pr", "-R", "acme/widget", "view"}, []string{"pr", "-R", "acme/widget", "view", "feat-x"}},
		{[]string{"pr", "-R", "view", "view"}, []string{"pr", "-R", "view", "view", "feat-x"}},
		{[]string{"pr", "checks"}, []string{"pr", "checks", "feat-x"}},
		{[]string{"pr", "merge", "--squash"}, []string{"pr", "merge", "feat-x", "--squash"}},
		{[]string{"pr", "view", "12"}, []string{"pr", "view", "12"}},
		{[]string{"pr", "view", "--repo", "acme/a", "12"}, []string{"pr", "view", "--repo", "acme/a", "12"}},
		{[]string{"pr", "view", "--", "12"}, []string{"pr", "view", "--", "12"}},
		{[]string{"pr", "list"}, []string{"pr", "list"}},
		{[]string{"search", "issues", "--", "pr", "view"}, []string{"search", "issues", "--", "pr", "view"}},
	} {
		if got := ghArgsSeenIn(t, binary, dir, jjEnv, row.words...); !slices.Equal(got, row.want) {
			t.Errorf("%q: gh ran with %q, want %q", row.words, got, row.want)
		}
	}
}

// TestPrViewInJjGetsABookmarkThatIsAheadOfItsRemote: @ is a bookmarked change amended since its
// push, which jj's own rendering marks `feat-x*`; gh gets the bookmark's name, without the mark.
func TestPrViewInJjGetsABookmarkThatIsAheadOfItsRemote(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, "feat-x")
	origin := filepath.Join(t.TempDir(), "origin.git")
	runTool(t, dir, jjEnv, "git", "init", "--quiet", "--bare", origin)
	runTool(t, dir, jjEnv, "jj", "git", "remote", "add", "origin", origin)
	runTool(t, dir, jjEnv, "jj", "git", "push", "--remote", "origin", "--bookmark", "feat-x")
	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature, amended\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if shown := toolStdout(t, dir, jjEnv, "jj", "log", "-r", "@", "--no-graph", "-T", "bookmarks"); shown != "feat-x*" {
		t.Fatalf("jj shows @'s bookmarks as %q, want feat-x*: the row needs a bookmark ahead of its remote", shown)
	}
	want := []string{"pr", "view", "feat-x", "--json", "title"}
	if got := ghArgsSeenIn(t, binary, dir, jjEnv, "pr", "view", "--json", "title"); !slices.Equal(got, want) {
		t.Errorf("gh ran with %q, want %q", got, want)
	}
}

// TestPrViewInJjGetsABookmarkWhoseNameJjQuotes: @'s bookmark is a name git takes and jj prints
// quoted, as a revset must spell it (`"feat/wip-"`); gh gets the name itself, without jj's quotes.
func TestPrViewInJjGetsABookmarkWhoseNameJjQuotes(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, `"feat/wip-"`)
	if shown := toolStdout(t, dir, jjEnv, "jj", "log", "-r", "@", "--no-graph", "-T", "local_bookmarks.map(|bookmark| bookmark.name())"); shown != `"feat/wip-"` {
		t.Fatalf("jj shows @'s bookmark as %q, want \"feat/wip-\" quoted: the row needs a name jj quotes", shown)
	}
	want := []string{"pr", "view", "feat/wip-", "--json", "title"}
	if got := ghArgsSeenIn(t, binary, dir, jjEnv, "pr", "view", "--json", "title"); !slices.Equal(got, want) {
		t.Errorf("gh ran with %q, want %q", got, want)
	}
}

// toolStdout runs name with args in dir with env after this process's, failing t unless it exits
// 0, and answers its stdout alone: jj writes its notes on stderr.
func toolStdout(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %q in %s: %v", name, args, dir, err)
	}
	return string(out)
}

// noBookmarkMessage is knives gh's refusal of a `gh pr` call that needs a bookmark where @ holds
// none, word for word.
const noBookmarkMessage = "Error: No jj bookmark at current change (@)\n\nCreate one with:\n  jj bookmark create <name>\n\nOr push and create in one step:\n  jj git push --named=<name>=@\n"

// TestNoBookmarkIsRefusedAsKnivesDid: in a jj workspace whose @ holds no bookmark, a `gh pr` call
// that needs one exits 1 with knives' message, and gh never runs.
func TestNoBookmarkIsRefusedAsKnivesDid(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, "")
	for _, words := range [][]string{{"pr", "create", "-t", "x"}, {"pr", "view"}} {
		gh := newFakeGh(t)
		c := startGhIn(t, binary, dir, jjStepEnv(gh, "", jjEnv), ghStepArgs(gh, "/invented/gh-shim", nil, words...)...)
		if exit := c.end(t); exit != 1 || c.stderr.String() != noBookmarkMessage {
			t.Errorf("%q: exit %d, stderr %q; want exit 1 and knives' message", words, exit, c.stderr.String())
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("%q: gh ran %d times, want never", words, len(runs))
		}
	}
}

// TestGitWrapperAnswersTheBookmark: the git gh starts for a `gh pr` call in a jj workspace answers
// gh's reads of the current branch, `symbolic-ref HEAD`, `rev-parse --abbrev-ref HEAD` and `branch
// --show-current`, with the bookmark, and runs every other git call as git does. The control: the
// same reads outside the step, where git's HEAD is detached, name no branch.
func TestGitWrapperAnswersTheBookmark(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, "feat-x")
	gh := newFakeGh(t)
	c := startGhIn(t, binary, dir, jjStepEnv(gh, "git-reads", jjEnv), ghStepArgs(gh, "/invented/gh-shim", nil, "pr", "view")...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", exit, c.stderr.String())
	}
	want := "symbolic-ref HEAD=refs/heads/feat-x\nsymbolic-ref --short HEAD=feat-x\nrev-parse --abbrev-ref HEAD=feat-x\nbranch --show-current=feat-x\nrev-parse --is-inside-work-tree=true\n"
	if got := gh.file("git-reads"); got != want {
		t.Errorf("gh's git reads gave\n%s\nwant\n%s", got, want)
	}
	cmd := exec.Command("git", "symbolic-ref", "--short", "HEAD")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), jjEnv...)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("git symbolic-ref --short HEAD outside the step printed %q and exited 0: the workspace's HEAD is not detached, so the rows above prove nothing", out)
	}
}

// TestOutsideJjArgumentsAreUnchanged: outside a jj workspace a `gh pr` call runs as it was given,
// with the caller's PATH and no bookmark for git.
func TestOutsideJjArgumentsAreUnchanged(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir := t.TempDir()
	for _, words := range [][]string{{"pr", "view"}, {"pr", "create", "-t", "x"}, {"pr", "list", "--json", "state"}} {
		gh := newFakeGh(t)
		c := startGhIn(t, binary, dir, jjStepEnv(gh, "", nil), ghStepArgs(gh, "/invented/gh-shim", nil, words...)...)
		if exit := c.end(t); exit != 0 {
			t.Fatalf("%q: exit %d, stderr %q; want 0", words, exit, c.stderr.String())
		}
		runs := gh.runs(t)
		if len(runs) != 1 || !slices.Equal(runs[0].args, words) {
			t.Fatalf("%q: gh ran %d times; want once, with the same words", words, len(runs))
		}
		if changes := envChanges(c.cmd.Env, runs[0].env); len(changes) != 0 {
			t.Errorf("%q: gh's environment differs from the caller's: %q", words, changes)
		}
		requireGhDepth(t, runs[0], "1")
	}
}

// terminalGit is a git under dir/terminal that records each `git remote` call as one line of
// dir/terminal-git.log and answers every other call with silent success.
func terminalGit(t *testing.T, dir string) (string, string) {
	t.Helper()
	terminal := filepath.Join(dir, "terminal")
	if err := os.Mkdir(terminal, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "terminal-git.log")
	script := "#!/bin/sh\nif [ \"$1\" = remote ]; then\n    printf 'terminal git\\n' >> '" + log + "'\nfi\n"
	if err := testexec.WriteFile(filepath.Join(terminal, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return terminal, log
}

// boundedPrView runs `agent-secrets gh -- pr view` in dir with realGh as the real gh and path as
// PATH, under a 10 s `timeout`: the wrappers these rows stack once exec'd each other forever.
func boundedPrView(t *testing.T, binary, dir, realGh, path string, env ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("timeout", "10", binary, "gh", "--real-gh", realGh, "--gh-path", "/invented/gh-shim", "--", "pr", "view")
	cmd.Dir = dir
	cmd.Env = append(append(append(os.Environ(), hostIsolation(t)...), ghTokenVar+"="+callersOwnToken, "PATH="+path), env...)
	c := startCall(t, cmd)
	return c.end(t), c.stderr.String()
}

// TestStackedGitWrappersReachTerminalGitOnce: a git wrapper an older gh shim left on gh's PATH,
// which skips its own directory and runs the next git it finds, finds the step's wrapper, which
// hands on to the git past its own directory: the terminal git runs once.
func TestStackedGitWrappersReachTerminalGitOnce(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, "feat-x")
	scripts := t.TempDir()
	terminal, log := terminalGit(t, scripts)
	foreign := filepath.Join(scripts, "foreign-wrapper")
	if err := os.Mkdir(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	realGh := filepath.Join(scripts, "gh")
	gh := "#!/bin/sh\nexport _JJ_WRAPPER_DIR=\"$FOREIGN_WRAPPER_DIR\"\nexport PATH=\"$FOREIGN_WRAPPER_DIR:$PATH\"\ngit remote -v\n"
	if err := testexec.WriteFile(realGh, []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	foreignGit := `#!/bin/bash
IFS=':' read -ra _path_dirs <<< "$PATH"
for _d in "${_path_dirs[@]}"; do
    [[ "$_d" == "$_JJ_WRAPPER_DIR" ]] && continue
    [[ -x "$_d/git" ]] && exec "$_d/git" "$@"
done
echo "error: git not found" >&2
exit 127
`
	if err := testexec.WriteFile(filepath.Join(foreign, "git"), []byte(foreignGit), 0o755); err != nil {
		t.Fatal(err)
	}
	exit, stderr := boundedPrView(t, binary, dir, realGh, terminal+":"+os.Getenv("PATH"), append(jjEnv, "FOREIGN_WRAPPER_DIR="+foreign)...)
	if got, _ := os.ReadFile(log); exit != 0 || strings.Count(string(got), "terminal git\n") != 1 {
		t.Errorf("exit %d (124 is the timeout), stderr %q, terminal git ran %d times; want exit 0 and one run", exit, stderr, strings.Count(string(got), "terminal git\n"))
	}
}

// TestAContentScanningGitShimBelowTheWrapperReachesTerminalGitOnce: below the step's wrapper on
// PATH, a git shim that finds "the real git" by scanning PATH from the top for the first git
// without its marker gets a PATH the wrapper is no longer on, so it lands on the terminal git,
// which runs once; a re-entered shim names the git it chose and exits 1 instead of looping.
func TestAContentScanningGitShimBelowTheWrapperReachesTerminalGitOnce(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	dir, jjEnv := jjWorkspace(t, "feat-x")
	scripts := t.TempDir()
	terminal, log := terminalGit(t, scripts)
	contentShim := filepath.Join(scripts, "content-shim")
	if err := os.Mkdir(contentShim, 0o755); err != nil {
		t.Fatal(err)
	}
	realGh := filepath.Join(scripts, "gh")
	if err := testexec.WriteFile(realGh, []byte("#!/bin/sh\ngit remote -v\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shimGit := `#!/bin/bash
# content-scanning-shim
if [[ -n "$CONTENT_SHIM_CHOSE" ]]; then
    echo "content-scanning shim re-entered after choosing $CONTENT_SHIM_CHOSE" >&2
    exit 1
fi
IFS=':' read -ra _path_dirs <<< "$PATH"
for _d in "${_path_dirs[@]}"; do
    [[ -x "$_d/git" ]] || continue
    _header=""
    IFS= read -r -n 512 -d '' _header < "$_d/git" || true
    [[ "$_header" == *content-scanning-shim* ]] && continue
    CONTENT_SHIM_CHOSE="$_d/git" exec "$_d/git" "$@"
done
echo "error: git not found" >&2
exit 127
`
	if err := testexec.WriteFile(filepath.Join(contentShim, "git"), []byte(shimGit), 0o755); err != nil {
		t.Fatal(err)
	}
	exit, stderr := boundedPrView(t, binary, dir, realGh, contentShim+":"+terminal+":"+os.Getenv("PATH"), jjEnv...)
	if got, _ := os.ReadFile(log); exit != 0 || strings.Count(string(got), "terminal git\n") != 1 {
		t.Errorf("exit %d (124 is the timeout), stderr %q, terminal git ran %d times; want exit 0 and one run", exit, stderr, strings.Count(string(got), "terminal git\n"))
	}
}
