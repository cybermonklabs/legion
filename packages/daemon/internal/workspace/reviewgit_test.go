package workspace

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// reviewerGit is a reviewer's git on one runtime: the program the reviewer runs as git, and the
// environment that runtime gives the reviewer for it.
type reviewerGit struct {
	name, path string
	env        []string
}

// reviewerGits are the reviewer's git on each runtime over git, the test's own real git. On tmux
// it is the shim InstallReviewGit writes, under the PATH and Git environment its Env gives the
// pane. In a pod it is a copy of the image's git wrapper (podGitWrapper) for LEGION_ROLE=reviewer,
// under the Git environment the Sandbox runtime gives the reviewer (ReviewGitEnv of
// ReviewGitConfig).
func reviewerGits(t *testing.T, git string) []reviewerGit {
	t.Helper()
	shim, err := InstallReviewGit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var pane []string
	for name, value := range shim.Env(filepath.Dir(git), nil) {
		pane = append(pane, name+"="+value)
	}
	return []reviewerGit{
		{"tmux", filepath.Join(shim.Bin, "git"), pane},
		{"sandbox", podGitWrapper(t, git), append(ReviewGitEnv(ReviewGitConfig()), "LEGION_ROLE=reviewer")},
	}
}

// podGitWrapper is a copy of the image's git wrapper, packages/daemon/docker/git, whose real git
// is git, the test's own, in place of the image's /usr/bin/git, as internal/leakguard's
// wrapperCopy repoints it. The wrapper is a shell script, so a test runs it rather than reading
// it. A wrapper that no longer names /usr/bin/git fails the test rather than leaving a copy that
// runs the machine's git.
func podGitWrapper(t *testing.T, git string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "docker", "git"))
	if err != nil {
		t.Fatal(err)
	}
	const realGit = "real=/usr/bin/git\n"
	script := string(body)
	if !strings.Contains(script, realGit) {
		t.Fatalf("docker/git holds no %q to repoint", realGit)
	}
	script = strings.Replace(script, realGit, "real='"+git+"'\n", 1)
	path := filepath.Join(t.TempDir(), "git")
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// The reviewer's git prints an ordinary diff as ordinary git does on both runtimes, and refuses a
// diff that asks for an external driver or a text conversion, a range-diff, and a format-patch's
// range-diff, printing no diff.
func TestReviewerGitAllowsOrdinaryDiffsButRefusesUnsupportedDiffModes(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("topic", map[string]string{"notes.txt": "one\ntwo\n"})
	args := []string{"diff", "--no-renames", base, head}
	want := f.fixture.Out(f.ws.Clone, append([]string{f.git}, args...)...)
	if !strings.Contains(want, "\n+two") {
		t.Fatalf("ordinary diff lacks the fixture change: %s", want)
	}
	for _, wrapper := range reviewerGits(t, f.git) {
		t.Run(wrapper.name, func(t *testing.T) {
			t.Parallel()
			fixture := f.fixture.With(wrapper.env...)
			fixture.Ctx = t.Context()
			run := func(args ...string) (string, error) {
				return fixture.Try(f.ws.Clone, append([]string{wrapper.path}, args...)...)
			}
			if got, err := run(args...); err != nil || got != want {
				t.Fatalf("reviewer Git returned %v and %q; want ordinary diff %q", err, got, want)
			}
			for _, args := range [][]string{
				{"diff", "--ext-diff", base, head},
				{"diff", "--textconv", base, head},
				{"range-diff", base + ".." + head, base + ".." + head},
				{"format-patch", "--range-diff=" + base + ".." + head, base + ".." + head},
			} {
				got, err := run(args...)
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(got, "legion: a reviewer's git runs no") || strings.Contains(got, "+two") {
					t.Fatalf("reviewer Git %v returned %v and %q; want refusal without a diff", args, err, got)
				}
			}
		})
	}
}

// The reviewer's git keeps core.fsmonitor off and core.hooksPath at /dev/null on both runtimes,
// over a `-c` of the caller's own in front of the subcommand, which ordinary git reads back as the
// caller set it.
func TestReviewerGitKeepsItsSettingsAcrossRuntimes(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	dir := t.TempDir()
	run := fixturegit.Isolated(t, dir)
	for _, wrapper := range reviewerGits(t, git) {
		t.Run(wrapper.name, func(t *testing.T) {
			t.Parallel()
			for _, item := range []struct{ key, caller, reviewer string }{
				{"core.fsmonitor", "true", "false"},
				{"core.hooksPath", "unused-hooks", "/dev/null"},
			} {
				args := []string{"-c", item.key + "=" + item.caller, "config", "--get", item.key}
				if out, err := run.Try(dir, append([]string{git}, args...)...); err != nil || strings.TrimSpace(out) != item.caller {
					t.Fatalf("ordinary Git %s = %q, %v; want %q", item.key, out, err, item.caller)
				}
				if out, err := run.With(wrapper.env...).Try(dir, append([]string{wrapper.path}, args...)...); err != nil || strings.TrimSpace(out) != item.reviewer {
					t.Fatalf("reviewer Git %s = %q, %v; want %q", item.key, out, err, item.reviewer)
				}
			}
		})
	}
}

// plantedPrograms are the programs the repository's configuration plants for git to run, each
// named by the marker file it leaves when it runs: a diff driver's external command, the same
// driver's text conversion, an fsmonitor command and a hook. Each only touches its marker.
var plantedPrograms = []string{"diff", "fsmonitor", "hook", "textconv"}

// plantReviewPrograms writes into the configuration of the shared clone at clone, as any role of
// the issue can, the diff driver `planted`, whose command and text conversion the head's
// .gitattributes gives every .txt file, an fsmonitor command and a hooks directory whose
// reference-transaction hook runs at every ref update. Each touches its marker under markers. It
// answers the hooks directory.
func plantReviewPrograms(t *testing.T, run fixturegit.Runner, git, clone, markers string) string {
	t.Helper()
	touch := func(name string) string { return "touch '" + filepath.Join(markers, name) + "'" }
	hooks := t.TempDir()
	if err := execfile.Write(filepath.Join(hooks, "reference-transaction"), []byte("#!/bin/sh\n"+touch("hook")+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, setting := range [][2]string{
		{"diff.planted.command", touch("diff") + "; true"},
		{"diff.planted.textconv", touch("textconv") + "; cat"},
		{"core.fsmonitor", touch("fsmonitor") + "; false"},
		{"core.hooksPath", hooks},
	} {
		run.Run(clone, git, "config", setting[0], setting[1])
	}
	return hooks
}

// markersLeft is every planted program's marker under markers, which it then clears for the
// next reading.
func markersLeft(t *testing.T, markers string) []string {
	t.Helper()
	entries, err := os.ReadDir(markers)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, entry := range entries {
		left = append(left, entry.Name())
		if err := os.Remove(filepath.Join(markers, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	return left
}

// probeValue is a configuration value a command passes with `-c` in front of its subcommand, and
// reads back, so the reviewer's git's rebuilding of those words is exercised: it holds spaces and
// single quotes, which their quoting for eval must carry through unchanged.
const probeValue = "it's a 'quoted' value"

// whatchangedRefusal is what a git that deprecates whatchanged answers a run of it that does not
// name --i-still-use-this (git 2.56.1 does; git 2.47.3 has no such option and runs it).
const whatchangedRefusal = "refusing to run without --i-still-use-this"

// whatchangedWords is `whatchanged -p -1` as git runs it in dir: with --i-still-use-this where
// git refuses it without, and as it is where git runs it. git reads that option wherever it
// stands, so the reviewer's --no-ext-diff and --no-textconv in front of it take nothing away. It
// answers too whether this git refuses the bare words.
func whatchangedWords(t *testing.T, run fixturegit.Runner, dir, git string) ([]string, bool) {
	t.Helper()
	bare := []string{"whatchanged", "-p", "-1"}
	output, err := run.Try(dir, append([]string{git}, bare...)...)
	switch {
	case err == nil:
		return bare, false
	case strings.Contains(output, whatchangedRefusal):
		return []string{"whatchanged", "--i-still-use-this", "-p", "-1"}, true
	}
	t.Fatalf("git whatchanged -p -1 in %s: %v\n%s", dir, err, output)
	return nil, false
}

// The reviewer's git runs no program the repository's configuration names on either runtime. The
// shared clone's own configuration plants a diff driver's command and its text conversion, which
// the head's .gitattributes gives notes.txt, an fsmonitor command and a hook; each only touches a
// marker. First every command runs under ordinary git, which runs its planted program, so each
// row can see a plant run: a diff, a log, a show, a whatchanged, a blame, an annotate, a reflog's
// patch with and without its word show, a status, and a ref update that names the planted hooks
// in a `-c` of its own in front of the subcommand. The same commands then run through the
// reviewer's git on each runtime: each one reads the change and runs nothing planted. A
// configuration read with global options in front of its subcommand reads its quoted value back
// whole, and a reflog's exists takes no diff flag and runs. A log or a show that names
// --textconv or --ext-diff itself, and a grep, a cat-file and a diff-tree that name --textconv,
// each of which runs a planted program under ordinary git, are refused and run none.
func TestReviewerGitRunsNoProgramTheRepositoryConfigures(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("topic", map[string]string{"notes.txt": "one\ntwo\n", ".gitattributes": "*.txt diff=planted\n"})
	whatchanged, deprecated := whatchangedWords(t, f.fixture, f.ws.Clone, f.git)
	markers := t.TempDir()
	hooks := plantReviewPrograms(t, f.fixture, f.git, f.ws.Clone, markers)

	reads := []struct {
		args            []string
		prints, planted string
	}{
		{[]string{"diff", base, head}, "\n+two", "diff"},
		{[]string{"log", "-p", "-1"}, "\n+two", "textconv"},
		{[]string{"show", head}, "\n+two", "textconv"},
		{whatchanged, "\n+two", "textconv"},
		{[]string{"blame", "notes.txt"}, ") two", "textconv"},
		{[]string{"annotate", "notes.txt"}, ")two", "textconv"},
		{[]string{"reflog", "-p", "-1"}, "\n+two", "textconv"},
		{[]string{"reflog", "show", "-p", "-1"}, "\n+two", "textconv"},
		{[]string{"status"}, "", "fsmonitor"},
		{[]string{"-c", "core.hooksPath=" + hooks, "branch", "--force", "review-probe", head}, "", "hook"},
	}
	refused := []struct {
		args          []string
		says, planted string
	}{
		{[]string{"log", "-p", "-1", "--textconv"}, "refusing log --textconv", "textconv"},
		{[]string{"show", "--ext-diff", head}, "refusing show --ext-diff", "diff"},
		{[]string{"grep", "--textconv", "-e", "two", head}, "refusing grep --textconv", "textconv"},
		{[]string{"cat-file", "--textconv", head + ":notes.txt"}, "refusing cat-file --textconv", "textconv"},
		{[]string{"diff-tree", "-p", "--textconv", head}, "refusing diff-tree --textconv", "textconv"},
	}
	var ran []string
	for _, command := range reads {
		if output, err := f.fixture.Try(f.ws.Clone, append([]string{f.git}, command.args...)...); err != nil {
			t.Fatalf("ordinary git %q: %v\n%s", command.args, err, output)
		}
		left := markersLeft(t, markers)
		if !slices.Contains(left, command.planted) {
			t.Fatalf("ordinary git %q ran the planted %v, want %s among them, so the row could not see it run", command.args, left, command.planted)
		}
		ran = append(ran, left...)
	}
	for _, command := range refused {
		if output, err := f.fixture.Try(f.ws.Clone, append([]string{f.git}, command.args...)...); err != nil {
			t.Fatalf("ordinary git %q: %v\n%s", command.args, err, output)
		}
		if left := markersLeft(t, markers); !slices.Contains(left, command.planted) {
			t.Fatalf("ordinary git %q ran the planted %v, want %s among them, so the row could not see it run", command.args, left, command.planted)
		}
	}
	for _, program := range plantedPrograms {
		if !slices.Contains(ran, program) {
			t.Fatalf("ordinary git ran the planted %v, want every one of %v", ran, plantedPrograms)
		}
	}

	// Serial: the two runtimes read one clone and one directory of markers.
	for _, reviewer := range reviewerGits(t, f.git) {
		t.Run(reviewer.name, func(t *testing.T) {
			run := f.fixture.With(reviewer.env...)
			git := func(args ...string) (string, error) {
				return run.Try(f.ws.Clone, append([]string{reviewer.path}, args...)...)
			}
			for _, command := range reads {
				output, err := git(command.args...)
				if err != nil {
					t.Fatalf("the reviewer's git %q: %v\n%s", command.args, err, output)
				}
				if !strings.Contains(output, command.prints) {
					t.Errorf("the reviewer's git %q printed no %q, so it read nothing:\n%s", command.args, command.prints, output)
				}
				if left := markersLeft(t, markers); len(left) > 0 {
					t.Errorf("the reviewer's git %q ran the planted %v", command.args, left)
				}
			}
			if output, err := git("-C", ".", "-c", "legion.probe="+probeValue, "--no-pager", "config", "legion.probe"); err != nil || strings.TrimSpace(output) != probeValue {
				t.Errorf("the reviewer's git read the -c in front of its subcommand as %q, %v; want %q", output, err, probeValue)
			}
			if output, err := git("reflog", "exists", "HEAD"); err != nil {
				t.Errorf("the reviewer's git reflog exists HEAD: %v\n%s", err, output)
			}
			for _, command := range refused {
				output, err := git(command.args...)
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(output, command.says) {
					t.Errorf("the reviewer's git %q = %v, want it refused with %q:\n%s", command.args, err, command.says, output)
				}
				if left := markersLeft(t, markers); len(left) > 0 {
					t.Errorf("the refused %q ran the planted %v", command.args, left)
				}
			}
			// On a git that runs whatchanged only with --i-still-use-this, the reviewer's git adds
			// no option of its own, so git's own refusal of the bare words stands.
			if deprecated {
				if output, err := git("whatchanged", "-p", "-1"); err == nil || !strings.Contains(output, whatchangedRefusal) {
					t.Errorf("the reviewer's git whatchanged -p -1 on a git that deprecates it = %v, want git's own refusal:\n%s", err, output)
				}
				if left := markersLeft(t, markers); len(left) > 0 {
					t.Errorf("a reviewer's git whatchanged that git refused ran the planted %v", left)
				}
			}
		})
	}
}
