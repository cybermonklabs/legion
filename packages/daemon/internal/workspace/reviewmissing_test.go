package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// gitAnswer is what one scripted git read answers: its result, and the error of a run that
// answered no status of its own.
type gitAnswer struct {
	result Result
	err    error
}

// scriptedGit is a Runner that answers walkRefs' three reads of the review clone at dir by their
// argv: the walk of every ref, `git --git-dir=<dir>/.git rev-list --missing=print --all` (all);
// the ref listing, `git --git-dir=<dir>/.git for-each-ref --format=%(refname)` (refs, nil where
// the row must list no ref); and each listed ref's own walk, `git --git-dir=<dir>/.git rev-list
// --missing=print <ref> --` (walks), whose `--` keeps a file of the working copy named as the ref
// from making it ambiguous. Each read must run as a git that fetches nothing the clone lacks
// (GIT_NO_LAZY_FETCH=1, reviewInspectEnv), with a bound and an absolute directory, which
// execRunner refuses a command without. Any other command fails the test and answers an error.
type scriptedGit struct {
	t     *testing.T
	dir   string
	all   gitAnswer
	refs  *gitAnswer
	walks map[string]gitAnswer
}

func (g scriptedGit) Timeout() time.Duration { return time.Minute }

func (g scriptedGit) Run(_ context.Context, command Command) (Result, error) {
	argv := strings.Join(command.Argv, " ")
	if !slices.Contains(command.Env, "GIT_NO_LAZY_FETCH=1") {
		g.t.Errorf("%s ran without GIT_NO_LAZY_FETCH=1 (reviewInspectEnv), so its git fetches what the clone lacks: env %q", argv, command.Env)
	}
	if command.Timeout <= 0 || !filepath.IsAbs(command.Dir) {
		g.t.Errorf("%s ran with bound %v in directory %q, which the runner refuses", argv, command.Timeout, command.Dir)
	}
	read := []string{"git", "--git-dir=" + filepath.Join(g.dir, ".git")}
	walk := slices.Concat(read, []string{"rev-list", "--missing=print"})
	switch {
	case slices.Equal(command.Argv, append(slices.Clone(walk), "--all")):
		return g.all.result, g.all.err
	case slices.Equal(command.Argv, slices.Concat(read, []string{"for-each-ref", "--format=%(refname)"})):
		if g.refs != nil {
			return g.refs.result, g.refs.err
		}
		g.t.Errorf("walkRefs listed the refs (%s), though its walk of every ref named no missing commit", argv)
	case len(command.Argv) == len(walk)+2 && slices.Equal(command.Argv[:len(walk)], walk) && command.Argv[len(walk)+1] == "--":
		if answer, listed := g.walks[command.Argv[len(walk)]]; listed {
			return answer.result, answer.err
		}
		g.t.Errorf("walkRefs walked %s, which for-each-ref did not list", command.Argv[len(walk)])
	default:
		g.t.Errorf("walkRefs ran %s, which is none of its three reads of %s", argv, g.dir)
	}
	return Result{}, fmt.Errorf("unscripted command: %s", argv)
}

// missingAncestorsCapture is one file of git's own output in testdata/missing-ancestors, whose
// README gives the command that printed it and the planted review clone it read.
func missingAncestorsCapture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "missing-ancestors", name))
	if err != nil {
		t.Fatalf("read the capture of git's output: %v", err)
	}
	return string(data)
}

// capturedRefWalks reads a capture's loop over the review clone's refs, a line for each ref
// for-each-ref listed: the ref, a colon, and the `?` lines of that ref's own walk joined by
// spaces. It answers for-each-ref's listing as those refs, in its order, and each ref's walk as
// printing those `?` lines, the only lines of it the capture kept.
func capturedRefWalks(t *testing.T, name string) (gitAnswer, map[string]gitAnswer) {
	t.Helper()
	var refs strings.Builder
	walks := map[string]gitAnswer{}
	for line := range strings.Lines(missingAncestorsCapture(t, name)) {
		ref, missing, ok := strings.Cut(strings.TrimSuffix(line, "\n"), ":")
		if !ok {
			t.Fatalf("%s: line %q names no ref", name, line)
		}
		refs.WriteString(ref + "\n")
		var walk strings.Builder
		for _, id := range strings.Fields(missing) {
			walk.WriteString(id + "\n")
		}
		walks[ref] = gitAnswer{result: Result{Stdout: walk.String()}}
	}
	return gitAnswer{result: Result{Stdout: refs.String()}}, walks
}

// walkRefs reads which commits the review clone lacks, and which refs reach each, from git's own
// output. Where `rev-list --missing=print --all` prints no `?` line, nothing is missing and no ref
// is listed. Where it prints one or more, each ref that `for-each-ref` lists is walked alone, and
// walkRefs answers each missing commit, in order of id, with every listed ref
// whose own walk prints it, in order of name, or with no ref where no listed ref's walk prints it:
// a broken ref, which for-each-ref skips with a warning and `--all` still walks, prints
// `?0000000000000000000000000000000000000000`. A line that is not a full lower-case commit id,
// alone or after `?`, and a read that exits non-zero, that its bound ended or that answered no
// status, fail the detection with an error naming what could not be read, and never read as
// nothing missing. The rows of git's real shapes take its output from testdata/missing-ancestors,
// captured on a planted review clone that lacks an ancestor of a ref it holds.
func TestMissingAncestorsReadsGitsMissingLines(t *testing.T) {
	t.Parallel()
	const (
		ancestor = "fc299b74f5a8c9d9d5cd58c005d7315e00d71014" // the ancestor the planted clone lacks
		tip      = "60aa998bee17b8fd9715bc6e67a8fcc43b64acd5" // the second capture's refs/heads/zz
		broken   = "0000000000000000000000000000000000000000" // the third capture's broken refs/heads/zz
		held     = "e52e76fcc79e0ce57721c71e986a3ac808081d85" // a commit the planted clone holds
		branch   = "refs/heads/legion/X-1"
		stale    = "refs/remotes/origin/legion/X-1.behavior"
	)
	everyRef := []string{branch, "refs/remotes/origin/HEAD", "refs/remotes/origin/legion/X-1", stale}

	first := gitAnswer{result: Result{Stdout: missingAncestorsCapture(t, "1-rev-list-missing-all.stdout")}}
	firstRefs, firstWalks := capturedRefWalks(t, "1-refs-walks.stdout")
	secondRefs, secondWalks := capturedRefWalks(t, "2-refs-walks.stdout")
	var commitLines strings.Builder
	for line := range strings.Lines(first.result.Stdout) {
		if !strings.HasPrefix(line, "?") {
			commitLines.WriteString(line)
		}
	}
	// firstWith is the first capture's walk of every ref with line printed after it.
	firstWith := func(line string) gitAnswer {
		return gitAnswer{result: Result{Stdout: first.result.Stdout + line + "\n"}}
	}
	// firstWalksWith is the first capture's ref walks with ref's answered by answer.
	firstWalksWith := func(ref string, answer gitAnswer) map[string]gitAnswer {
		walks := maps.Clone(firstWalks)
		walks[ref] = answer
		return walks
	}
	// Each ref's own walk, in the row of every ref, prints a commit the clone holds and then the
	// missing ancestor, as git prints a walk that reaches a missing commit.
	everyWalk := map[string]gitAnswer{}
	for _, ref := range everyRef {
		everyWalk[ref] = gitAnswer{result: Result{Stdout: held + "\n?" + ancestor + "\n"}}
	}

	type row struct {
		name  string
		all   gitAnswer
		refs  *gitAnswer
		walks map[string]gitAnswer
		want  []missingCommit
		// failure, where set, is the text walkRefs' error must hold: the read it could not read,
		// or the line.
		failure string
	}
	rows := []row{
		{name: "git exits 0 and prints nothing: none missing, and no ref listed"},
		{
			name: "commit lines only: none missing, and no ref listed",
			all:  gitAnswer{result: Result{Stdout: commitLines.String()}},
		},
		{
			name:  "one ? line under one ref: that commit, with that ref",
			all:   first,
			refs:  &firstRefs,
			walks: firstWalks,
			want:  []missingCommit{{Commit: ancestor, Refs: []string{stale}}},
		},
		{
			name:  "two ? lines under two refs: each commit, with its ref",
			all:   gitAnswer{result: Result{Stdout: missingAncestorsCapture(t, "2-rev-list-missing-all.stdout")}},
			refs:  &secondRefs,
			walks: secondWalks,
			want:  []missingCommit{{Commit: tip, Refs: []string{"refs/heads/zz"}}, {Commit: ancestor, Refs: []string{stale}}},
		},
		{
			name:  "a ? line under every ref: that commit, with every ref",
			all:   first,
			refs:  &firstRefs,
			walks: everyWalk,
			want:  []missingCommit{{Commit: ancestor, Refs: everyRef}},
		},
		{
			name: "a ? line no listed ref's walk prints: that commit, with no ref",
			all:  gitAnswer{result: Result{Stdout: missingAncestorsCapture(t, "3-rev-list-missing-all.stdout")}},
			refs: &gitAnswer{result: Result{
				Stdout: firstRefs.result.Stdout,
				Stderr: missingAncestorsCapture(t, "3-for-each-ref.stderr"),
			}},
			walks: firstWalks,
			want:  []missingCommit{{Commit: broken}, {Commit: ancestor, Refs: []string{stale}}},
		},
		{
			name: "a ? line and no ref listed: that commit, with no ref",
			all:  first,
			refs: &gitAnswer{},
			want: []missingCommit{{Commit: ancestor}},
		},
	}

	// A line that is not a full lower-case commit id, alone or after `?`, fails the detection.
	// Each row keeps the first capture's ref listing and walks, so the detection may read them
	// before or after it reads the line.
	for _, malformed := range []struct {
		name  string
		all   gitAnswer
		walks map[string]gitAnswer
		line  string
	}{
		{name: "a ? line of three hex digits", all: firstWith("?abc"), line: "abc"},
		{
			name: "an upper-case commit line",
			all:  gitAnswer{result: Result{Stdout: commitLines.String() + strings.ToUpper(held) + "\n"}},
			line: strings.ToUpper(held),
		},
		{name: "a ? line of 39 hex digits", all: firstWith("?" + ancestor[:39]), line: ancestor[:39]},
		{
			name: "a ? line with a trailing space",
			all:  gitAnswer{result: Result{Stdout: commitLines.String() + "?" + ancestor + " \n"}},
			line: ancestor,
		},
		{
			name:  "an upper-case ? line in a ref's own walk",
			all:   first,
			walks: firstWalksWith(stale, gitAnswer{result: Result{Stdout: "?" + strings.ToUpper(ancestor) + "\n"}}),
			line:  strings.ToUpper(ancestor),
		},
	} {
		walks := malformed.walks
		if walks == nil {
			walks = firstWalks
		}
		rows = append(rows, row{
			name:    malformed.name + ": the detection fails",
			all:     malformed.all,
			refs:    &firstRefs,
			walks:   walks,
			failure: malformed.line,
		})
	}

	// A read that exits non-zero, that its bound ended or that answered no status fails the
	// detection, whichever of the three reads it is. Each failed read prints what a read that
	// succeeded would, so a detection that reads its output past the failure answers a plausible
	// result rather than an error: the walk of every ref prints commit lines alone (none missing),
	// the listing lists the first capture's refs, and the walk of a ref that reaches no missing
	// commit prints nothing.
	for _, failed := range []struct {
		name   string
		answer func(stdout string) gitAnswer
	}{
		{"exits 1", func(stdout string) gitAnswer {
			return gitAnswer{result: Result{Stdout: stdout, Stderr: "planted failure", ExitCode: 1}}
		}},
		{"answers no status", func(stdout string) gitAnswer {
			return gitAnswer{result: Result{Stdout: stdout, ExitCode: -1}, err: errors.New("planted run failure")}
		}},
		{"outlives its bound", func(stdout string) gitAnswer {
			return gitAnswer{result: Result{Stdout: stdout, ExitCode: -1, TimedOut: true}}
		}},
	} {
		listing := failed.answer(firstRefs.result.Stdout)
		rows = append(rows,
			row{
				name:    "the walk of every ref " + failed.name + ": the detection fails",
				all:     failed.answer(commitLines.String()),
				failure: "rev-list --missing=print --all",
			},
			row{
				name:    "the ref listing " + failed.name + ": the detection fails",
				all:     first,
				refs:    &listing,
				walks:   firstWalks,
				failure: "for-each-ref --format=%(refname)",
			},
			row{
				name:    "a ref's own walk " + failed.name + ": the detection fails",
				all:     first,
				refs:    &firstRefs,
				walks:   firstWalksWith(branch, failed.answer("")),
				failure: "rev-list --missing=print " + branch + " --",
			},
		)
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			_, got, err := walkRefs(t.Context(), scriptedGit{t: t, dir: dir, all: tc.all, refs: tc.refs, walks: tc.walks}, dir)
			if tc.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failure) {
					t.Errorf("walkRefs = %+v, %v; want an error naming %q", got, err, tc.failure)
				}
				return
			}
			sameMissing := slices.EqualFunc(got, tc.want, func(got, want missingCommit) bool {
				return got.Commit == want.Commit && slices.Equal(got.Refs, want.Refs)
			})
			if err != nil || !sameMissing {
				t.Errorf("walkRefs = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
