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
// argv: the walk of every ref, `git --git-dir=<dir>/.git rev-list --count --missing=print --all`
// (all); the ref listing, `git --git-dir=<dir>/.git for-each-ref --format=%(refname)` (refs, nil
// where the row must list no ref); and each listed ref's own walk, `git --git-dir=<dir>/.git
// rev-list --count --missing=print <ref> --` (walks), whose `--` keeps a file of the working copy
// named as the ref from making it ambiguous. Each read must run as a git that fetches nothing the
// clone lacks (GIT_NO_LAZY_FETCH=1, reviewInspectEnv), with a bound and an absolute directory,
// which execRunner refuses a command without. Any other command fails the test and answers an
// error.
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
	walk := slices.Concat(read, []string{"rev-list", "--count", "--missing=print"})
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

// capturedReads is a capture's answers to walkRefs' three reads, each what git printed to it:
// <capture>-rev-list-all.stdout to the walk of every ref, <capture>-for-each-ref.stdout to the ref
// listing, and to the walk of each ref that listing lists the file named by the ref with each /
// written as _.
func capturedReads(t *testing.T, capture string) (all, refs gitAnswer, walks map[string]gitAnswer) {
	t.Helper()
	all = gitAnswer{result: Result{Stdout: missingAncestorsCapture(t, capture+"-rev-list-all.stdout")}}
	refs = gitAnswer{result: Result{Stdout: missingAncestorsCapture(t, capture+"-for-each-ref.stdout")}}
	walks = map[string]gitAnswer{}
	for line := range strings.Lines(refs.result.Stdout) {
		ref := strings.TrimSuffix(line, "\n")
		walks[ref] = gitAnswer{result: Result{Stdout: missingAncestorsCapture(t, capture+"-rev-list-"+strings.ReplaceAll(ref, "/", "_")+".stdout")}}
	}
	return all, refs, walks
}

// walkRefs reads which commits the review clone lacks, and which refs reach each, from git's own
// output, and the count of the commits the clone holds. Each walk, `rev-list --count
// --missing=print`, prints a `?` line for each commit it reached that the clone lacks and one
// count. Where the walk of every ref prints no `?` line, nothing is missing and no ref is listed.
// Where it prints one or more, each ref that `for-each-ref` lists is walked alone, and walkRefs
// answers each missing commit, in order of id, with every listed ref whose own walk prints it, in
// order of name, or with no ref where no listed ref's walk prints it: a broken ref, which
// for-each-ref skips with a warning and `--all` still walks, prints
// `?0000000000000000000000000000000000000000`. A walk that prints no count or two, a line that is
// neither a count nor `?` and a full lower-case commit id, and a read that exits non-zero, that
// its bound ended or that answered no status, fail the detection with an error naming what could
// not be read, and never read as nothing missing. The rows of git's real shapes take its output
// from testdata/missing-ancestors, captured on a planted review clone that lacks an ancestor of a
// ref it holds.
func TestMissingAncestorsReadsGitsMissingLines(t *testing.T) {
	t.Parallel()
	const (
		ancestor = "8aafdba7b210623cff1217a79c0214baaaeadf0e" // b1, the ancestor the planted clone lacks
		tip      = "d6d410336a51d308e42c43dbd97943b270cc709b" // the second capture's refs/heads/zz
		broken   = "0000000000000000000000000000000000000000" // the third capture's broken refs/heads/zz
		branch   = "refs/heads/legion/X-1"
		stale    = "refs/remotes/origin/legion/X-1.behavior"
		// held is the count every capture's walk of every ref prints: base, first, b2 and b3.
		held = 4
	)
	everyRef := []string{branch, "refs/remotes/legion/head-under-review", "refs/remotes/origin/HEAD", "refs/remotes/origin/legion/X-1", stale}

	firstAll, firstRefs, firstWalks := capturedReads(t, "1")
	secondAll, secondRefs, secondWalks := capturedReads(t, "2")
	thirdAll, thirdRefs, thirdWalks := capturedReads(t, "3")
	thirdRefs.result.Stderr = missingAncestorsCapture(t, "3-for-each-ref.stderr")
	printed := func(stdout string) gitAnswer { return gitAnswer{result: Result{Stdout: stdout}} }
	// countLine is the first capture's walk of every ref without its `?` line: its count alone.
	var countLine string
	for line := range strings.Lines(firstAll.result.Stdout) {
		if !strings.HasPrefix(line, "?") {
			countLine += line
		}
	}
	// firstWith is the first capture's walk of every ref with line printed after it.
	firstWith := func(line string) gitAnswer { return printed(firstAll.result.Stdout + line + "\n") }
	// firstWalksWith is the first capture's ref walks with ref's answered by answer.
	firstWalksWith := func(ref string, answer gitAnswer) map[string]gitAnswer {
		walks := maps.Clone(firstWalks)
		walks[ref] = answer
		return walks
	}
	// Each ref's own walk, in the row of every ref, prints what the first capture's walk of the
	// stale ref printed: the missing ancestor's `?` line and that walk's count.
	everyWalk := map[string]gitAnswer{}
	for _, ref := range everyRef {
		everyWalk[ref] = firstWalks[stale]
	}

	type row struct {
		name  string
		all   gitAnswer
		refs  *gitAnswer
		walks map[string]gitAnswer
		held  int
		want  []missingCommit
		// failure, where set, is the text walkRefs' error must hold: the read it could not read,
		// or the line.
		failure string
	}
	rows := []row{
		{name: "prints only a count of 0: none missing, for-each-ref not run", all: printed("0\n")},
		{name: "prints nothing (no count line): the detection fails", failure: "rev-list --count --missing=print --all"},
		{name: "a count alone: none missing, and no ref listed", all: printed(countLine), held: held},
		{
			name:  "one ? line under one ref: that commit, with that ref",
			all:   firstAll,
			refs:  &firstRefs,
			walks: firstWalks,
			held:  held,
			want:  []missingCommit{{Commit: ancestor, Refs: []string{stale}}},
		},
		{
			name:  "two ? lines under two refs: each commit, with its ref",
			all:   secondAll,
			refs:  &secondRefs,
			walks: secondWalks,
			held:  held,
			want:  []missingCommit{{Commit: ancestor, Refs: []string{stale}}, {Commit: tip, Refs: []string{"refs/heads/zz"}}},
		},
		{
			name:  "a ? line under every ref: that commit, with every ref",
			all:   firstAll,
			refs:  &firstRefs,
			walks: everyWalk,
			held:  held,
			want:  []missingCommit{{Commit: ancestor, Refs: everyRef}},
		},
		{
			name:  "a ? line no listed ref's walk prints: that commit, with no ref",
			all:   thirdAll,
			refs:  &thirdRefs,
			walks: thirdWalks,
			held:  held,
			want:  []missingCommit{{Commit: broken}, {Commit: ancestor, Refs: []string{stale}}},
		},
		{
			name: "a ? line and no ref listed: that commit, with no ref",
			all:  firstAll,
			refs: &gitAnswer{},
			held: held,
			want: []missingCommit{{Commit: ancestor}},
		},
	}

	// A walk that prints anything but `?` lines and one count fails the detection: a line that is
	// neither a count nor `?` and a full lower-case commit id, a second count, or a count that is
	// not a non-negative decimal. Each row keeps the first capture's ref listing and walks, so the
	// detection may read them before or after it reads the walk.
	for _, malformed := range []struct {
		name  string
		all   gitAnswer
		walks map[string]gitAnswer
		// failure is the text walkRefs' error must hold: the line, or the read that printed a
		// second count.
		failure string
	}{
		{name: "a ? line of three hex digits", all: firstWith("?abc"), failure: "abc"},
		{
			name:    "an upper-case ? line",
			all:     printed(countLine + "?" + strings.ToUpper(ancestor) + "\n"),
			failure: strings.ToUpper(ancestor),
		},
		{name: "a ? line of 39 hex digits", all: firstWith("?" + ancestor[:39]), failure: ancestor[:39]},
		{
			name:    "a ? line with a trailing space",
			all:     printed("?" + ancestor + " \n" + countLine),
			failure: ancestor,
		},
		{
			name:    "an upper-case ? line in a ref's own walk",
			all:     firstAll,
			walks:   firstWalksWith(stale, printed(strings.Replace(firstWalks[stale].result.Stdout, ancestor, strings.ToUpper(ancestor), 1))),
			failure: strings.ToUpper(ancestor),
		},
		{name: "two count lines", all: printed(firstAll.result.Stdout + countLine), failure: "rev-list --count --missing=print --all"},
		{name: "a count that is not a non-negative decimal", all: printed("?" + ancestor + "\n-1\n"), failure: "-1"},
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
			failure: malformed.failure,
		})
	}

	// A read that exits non-zero, that its bound ended or that answered no status fails the
	// detection, whichever of the three reads it is. Each failed read prints what a read that
	// succeeded would, so a detection that reads its output past the failure answers a plausible
	// result rather than an error: the walk of every ref prints a count alone (none missing), the
	// listing lists the first capture's refs, and the walk of a ref that reaches no missing commit
	// prints the count its capture printed.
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
				all:     failed.answer(countLine),
				failure: "rev-list --count --missing=print --all",
			},
			row{
				name:    "the ref listing " + failed.name + ": the detection fails",
				all:     firstAll,
				refs:    &listing,
				walks:   firstWalks,
				failure: "for-each-ref --format=%(refname)",
			},
			row{
				name:    "a ref's own walk " + failed.name + ": the detection fails",
				all:     firstAll,
				refs:    &firstRefs,
				walks:   firstWalksWith(branch, failed.answer(firstWalks[branch].result.Stdout)),
				failure: "rev-list --count --missing=print " + branch + " --",
			},
		)
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			count, got, err := walkRefs(t.Context(), scriptedGit{t: t, dir: dir, all: tc.all, refs: tc.refs, walks: tc.walks}, dir)
			if tc.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failure) {
					t.Errorf("walkRefs = %d, %+v, %v; want an error naming %q", count, got, err, tc.failure)
				}
				return
			}
			sameMissing := slices.EqualFunc(got, tc.want, func(got, want missingCommit) bool {
				return got.Commit == want.Commit && slices.Equal(got.Refs, want.Refs)
			})
			if err != nil || count != tc.held || !sameMissing {
				t.Errorf("walkRefs = %d, %+v, %v; want %d, %+v", count, got, err, tc.held, tc.want)
			}
		})
	}
}
