package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

var objectFormats = []string{"sha1", "sha256"}

type formatOrigin struct {
	t      *testing.T
	format string
	remote string
	work   string
	head   string
}

func newFormatOrigin(t *testing.T, format string) *formatOrigin {
	t.Helper()
	root := t.TempDir()
	setup := fixturegit.Runner{TB: t, Env: setupEnvironment()}
	o := &formatOrigin{t: t, format: format, remote: filepath.Join(root, "remote.git"), work: filepath.Join(root, "work")}
	setup.Run(root, "git", "init", "--quiet", "--bare", "--object-format="+format, "--initial-branch=main", o.remote)
	setup.Run(root, "git", "init", "--quiet", "--object-format="+format, "--initial-branch=main", o.work)
	setup.Run(o.work, "git", "remote", "add", "origin", o.remote)
	o.head = o.commit("README.md", "the origin's first file\n")
	return o
}

func (o *formatOrigin) commit(file, content string) string {
	o.t.Helper()
	setup := fixturegit.Runner{TB: o.t, Env: setupEnvironment()}
	if err := os.WriteFile(filepath.Join(o.work, file), []byte(content), 0o644); err != nil {
		o.t.Fatal(err)
	}
	setup.Run(o.work, "git", "add", "--", file)
	setup.Run(o.work, "git", "commit", "--quiet", "-m", "add "+file)
	setup.Run(o.work, "git", "push", "--quiet", "origin", "main")
	return setup.Run(o.work, "git", "rev-parse", "HEAD")
}

func (o *formatOrigin) runner() *recordingRunner {
	o.t.Helper()
	return &recordingRunner{t: o.t, remote: o.remote, timeout: testTimeout, tools: testTools(o.t)}
}

func (o *formatOrigin) requireCloneOf(clone string) {
	o.t.Helper()
	if format := runSetup(o.t, clone, "git", "rev-parse", "--show-object-format"); strings.TrimSpace(format) != o.format {
		o.t.Errorf("the clone's object format is %q, want its origin's %s", strings.TrimSpace(format), o.format)
	}
	if head := strings.TrimSpace(runSetup(o.t, clone, "git", "rev-parse", "refs/remotes/origin/main")); head != o.head {
		o.t.Errorf("the clone's origin/main is %s, want the origin's head %s", head, o.head)
	}
	if head := commitOf(o.t, clone, "main@origin"); head != o.head {
		o.t.Errorf("jj names main@origin %s, want the origin's head %s", head, o.head)
	}
}

func reviewRun(t *testing.T) (Runner, string) {
	t.Helper()
	git := fixturegit.CompiledGit(t)
	return NewRunnerIn(procgroup.NoReaper, setupEnvironment(), CommandTimeout, map[string]string{"git": git}), git
}

func TestAnIssuePodCloneTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), origin.runner(), req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

func sha1DefaultCloneJJ(t *testing.T, jj, git string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "jj")
	git = shellprefix.Literal(git)
	script := "#!/bin/sh\n" +
		"case \" $* \" in\n" +
		"*\" --object-hash \"*) ;;\n" +
		"*\" git clone \"*)\n" +
		"\tfor arg; do remote=$destination; destination=$arg; done\n" +
		"\tsha1=$(mktemp -d) || exit 1\n" +
		"\t" + git + " init --quiet --bare --object-format=sha1 \"$sha1\" && " + git + " --git-dir=\"$sha1\" fetch --quiet \"$remote\"\n" +
		"\tfetched=$?\n" +
		"\trm -rf \"$sha1\"\n" +
		"\t[ $fetched -eq 0 ] || { echo 'jj 0.44 to 0.47 clone as SHA-1 without --object-hash' >&2; exit 1; }\n" +
		"\t;;\n" +
		"esac\n" +
		"exec " + shellprefix.Literal(jj) + " \"$@\"\n"
	if err := execfile.Write(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestATmuxCloneTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	t.Logf("jj --version: %s", runSetup(t, t.TempDir(), "jj", "--version"))
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			run.tools["jj"] = sha1DefaultCloneJJ(t, run.tools["jj"], run.tools["git"])
			working, err := Provision(context.Background(), run, provisionRequest(t))
			if err != nil {
				t.Fatalf("the tmux provision from a %s origin: %v", format, err)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

func TestATmuxCloneReachesAnOriginThroughTheUsersGitSettings(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha256")
	run := origin.runner()
	run.tools["jj"] = sha1DefaultCloneJJ(t, run.tools["jj"], run.tools["git"])
	run.remote = filepath.Join(t.TempDir(), "unreachable.git")
	settings := filepath.Join(t.TempDir(), "gitconfig")
	rewrite := "[url \"file://" + origin.remote + "\"]\n\tinsteadOf = https://github.com/acme/widgets\n\tinsteadOf = " + run.remote + "\n"
	if err := os.WriteFile(settings, []byte(rewrite), 0o600); err != nil {
		t.Fatal(err)
	}
	run.env = []string{"GIT_CONFIG_GLOBAL=" + settings}
	working, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("the tmux provision from an origin that only the user's Git settings reach: %v", err)
	}
	origin.requireCloneOf(working.Clone)
}

func TestATmuxCloneOfASHA1OriginNeedsNoFormatRead(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha1")
	run := origin.runner()
	run.failLsRemote = true
	working, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("the tmux provision from a SHA-1 origin whose listing fails: %v", err)
	}
	origin.requireCloneOf(working.Clone)
	for _, call := range run.Calls() {
		if slices.Contains(call.Argv, "ls-remote") {
			t.Errorf("the provision ran %q, want no listing for a SHA-1 origin", call.Argv)
		}
	}
}

func TestATmuxClonesSecondCloneStartsInAnEmptyDirectory(t *testing.T) {
	t.Parallel()
	origin := newFormatOrigin(t, "sha256")
	run := origin.runner()
	run.killClone = true
	run.beforeLsRemote = func() { run.killClone = false }
	working, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("the tmux provision after a first clone that was killed and left a file: %v", err)
	}
	origin.requireCloneOf(working.Clone)
}

func TestATmuxCloneThatFailsTwiceNamesBothClones(t *testing.T) {
	t.Parallel()
	run := newFormatOrigin(t, "sha256").runner()
	run.killClone = true
	_, err := Provision(context.Background(), run, provisionRequest(t))
	for _, clone := range []string{"jj git clone https://github.com/acme/widgets ", "jj git clone --object-hash sha256 https://github.com/acme/widgets "} {
		if err == nil || !strings.Contains(err.Error(), clone) {
			t.Errorf("the tmux provision whose two clones fail = %v, want an error that names %q", err, clone)
		}
	}
}

func TestTheCacheTakesItsOriginsFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			fetch := fetchRequest(t)
			if err := Fetch(context.Background(), run, fetch); err != nil {
				t.Fatalf("the cache's first fill from a %s origin: %v", format, err)
			}
			cache := filepath.Join(fetch.Root, "acme", "widgets.git")
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "--show-object-format")); got != format {
				t.Errorf("the cache's object format is %q, want its origin's %s", got, format)
			}
			if got := strings.TrimSpace(runSetup(t, cache, "git", "--git-dir="+cache, "rev-parse", "refs/heads/main")); got != origin.head {
				t.Errorf("the cache's main is %s, want the origin's head %s", got, origin.head)
			}
			served := &fakeCache{body: cacheTar(t, cache)}
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), served.serve(t), testCacheToken, newTestClock(), 0, procgroup.NoReaper, req.Log)
			working, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from the %s cache: %v", format, err)
			}
			if served.tarAsked != 1 {
				t.Errorf("the cache's tar was asked for %d times, want the clone filled from it once", served.tarAsked)
			}
			origin.requireCloneOf(working.Clone)
		})
	}
}

func TestTheReviewStoreReadsACloneOfEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			working, err := Provision(context.Background(), origin.runner(), provisionRequest(t))
			if err != nil {
				t.Fatalf("the provision from a %s origin: %v", format, err)
			}
			base := origin.head
			head := origin.commit("notes.txt", "reviewed\n")
			if _, err := (fixturegit.Runner{TB: t, Env: setupEnvironment()}).Try(working.Clone, "git", "cat-file", "-e", head); err == nil {
				t.Fatalf("the shared clone holds %s already, so the preparation would fetch nothing", head)
			}
			run, git := reviewRun(t)
			if err := PrepareReviewSnapshots(context.Background(), run, working.Dir, base, head, OriginWithToken(origin.remote, staticToken(testInstallationToken), t.TempDir())); err != nil {
				t.Fatalf("the preparation of %s at %s: %v", base, head, err)
			}
			runSetup(t, working.Clone, "git", "cat-file", "-e", head)
			if data, err := ReadReviewFile(context.Background(), procgroup.NoReaper, git, working.Dir, head, "notes.txt"); err != nil || string(data) != "reviewed\n" {
				t.Errorf("the head's notes.txt reads %q (%v), want the head's file", data, err)
			}
		})
	}
}

// A task's working copy provisions on a clone of either format, and its bookmark's rows, local and
// origin's, parse at the branch's head.
func TestATaskWorkspaceParsesItsBookmarksInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			req := provisionRequest(t)
			issue, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("the provision from a %s origin: %v", format, err)
			}
			const branch = "legion/WIDGETS-42.d"
			head := pushRemoteBranch(t, origin.remote, branch, "d.txt")
			working, err := ProvisionTask(context.Background(), context.Background(), run, issue.Dir, branch, req.Log)
			if err != nil {
				t.Fatalf("ProvisionTask(%s): %v", branch, err)
			}
			if parent := commitOf(t, working.Dir, "@-"); parent != head {
				t.Errorf("the working copy of %s starts at %s, want origin's head of the branch %s", branch, parent, head)
			}
			rows, err := readBookmark(context.Background(), run, working, branch)
			if err != nil {
				t.Fatalf("the rows of %s: %v", branch, err)
			}
			if !rows.local.present || !slices.Equal(rows.local.added, []string{head}) || !rows.origin.present || !slices.Equal(rows.origin.added, []string{head}) {
				t.Errorf("the rows of %s are %+v, want local and origin's at %s", branch, rows, head)
			}
		})
	}
}

// A review read of a clone of either format reads the launch head: a file, the paths of its tree,
// and the diff from the previous head, an ancestor the read verifies, or from the merge base.
func TestAReviewReadReadsTheLaunchHeadInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			base := origin.head
			head := origin.commit("notes.txt", "reviewed\n")
			working, err := Provision(context.Background(), origin.runner(), provisionRequest(t))
			if err != nil {
				t.Fatalf("the provision from a %s origin: %v", format, err)
			}
			_, git := reviewRun(t)
			ctx := context.Background()
			if data, err := ReadReviewFile(ctx, procgroup.NoReaper, git, working.Dir, head, "notes.txt"); err != nil || string(data) != "reviewed\n" {
				t.Errorf("the head's notes.txt reads %q (%v), want the head's file", data, err)
			}
			if paths, err := ReadReviewPaths(ctx, procgroup.NoReaper, git, working.Dir, head); err != nil || string(paths) != "README.md\nnotes.txt\n" {
				t.Errorf("the head's paths read %q (%v), want README.md and notes.txt", paths, err)
			}
			incremental, err := ReadReviewPullDiff(ctx, procgroup.NoReaper, git, working.Dir, base, head, base)
			if err != nil || incremental.Full != "" || incremental.From != base || !strings.Contains(string(incremental.Patch), "+reviewed") {
				t.Errorf("the diff from the previous head is %q, from %s, full %q (%v); want the incremental diff from %s adding notes.txt", incremental.Patch, incremental.From, incremental.Full, err, base)
			}
			full, err := ReadReviewPullDiff(ctx, procgroup.NoReaper, git, working.Dir, base, head, "")
			if err != nil || full.Full == "" || full.From != base || !strings.Contains(string(full.Patch), "+reviewed") {
				t.Errorf("the diff with no previous head is %q, from %s, full %q (%v); want the full diff from the merge base %s", full.Patch, full.From, full.Full, err, base)
			}
		})
	}
}

// The workspace read of a clone of either format takes the final head of a merged pull request:
// given it, a working copy on that head after a squash merge holds no work, and given none, the
// head is the work.
func TestAWorkspaceReadTakesTheMergedHeadsInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			merged := pushRemoteBranch(t, origin.remote, Bookmark("WIDGETS-42"), "feature.txt")
			f := newMergedFixture(t, run, merged)
			f.squashMerge(Bookmark("WIDGETS-42"), "feature.txt")
			f.fetch()
			if err := CheckMergedHeads([]string{merged}); err != nil {
				t.Errorf("CheckMergedHeads of the %s head %s: %v", format, merged, err)
			}
			for _, read := range mergedReads {
				if changed, work := f.readIn(read.read, merged); changed || len(work) != 0 {
					t.Errorf("%s given the merged head says changed %v and lists %v, want no change and no work", read.name, changed, work)
				}
				if changed, work := f.readIn(read.read); changed || !sameCommits(work, []string{merged}) {
					t.Errorf("%s given no merged head says changed %v and lists %v, want no change and %s", read.name, changed, work, merged)
				}
			}
		})
	}
}

// A workspace of the tmux runtime's clone or an issue pod's, in either format, whose working copy
// has no real parent commit, its @- the root commit whose id is all zeros in the clone's format,
// restores its lost git worktree entry with jj's own unborn ref and an empty index.
func TestProvisionRestoresAWorkspaceWithNoRealParentCommitInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		for _, path := range []string{"tmux", "issue pod"} {
			t.Run(format+" "+path, func(t *testing.T) {
				t.Parallel()
				origin := newFormatOrigin(t, format)
				req := provisionRequest(t)
				if path == "issue pod" {
					req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
				}
				working, err := Provision(context.Background(), origin.runner(), req)
				if err != nil {
					t.Fatalf("the %s provision from a %s origin: %v", path, format, err)
				}
				other := filepath.Join(t.TempDir(), "other")
				runSetup(t, working.Clone, "jj", "workspace", "add", "--name", "other", "-r", "root()", other, "-R", working.Clone)
				admin := gitWorktreeAdmin(t, other)
				if err := os.RemoveAll(admin); err != nil {
					t.Fatal(err)
				}
				var logged []string
				err = restoreGitWorktree(context.Background(), NewRunner(procgroup.NoReaper, testTimeout, testTools(t)), Workspace{Dir: other, Clone: working.Clone}, func(line string) {
					logged = append(logged, line)
				})
				if err != nil {
					t.Fatalf("restore a workspace with no real parent commit: %v", err)
				}
				if head, err := os.ReadFile(filepath.Join(admin, "HEAD")); err != nil || strings.TrimSpace(string(head)) != rootHeadRef {
					t.Errorf("HEAD = %q (%v), want %q", head, err, rootHeadRef)
				}
				if got := strings.TrimSpace(runSetup(t, other, "git", "status", "--porcelain")); got != "" {
					t.Errorf("git status in the restored workspace = %q, want empty", got)
				}
				if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "fresh, with no real commit yet") }) {
					t.Errorf("provisioning logged no fresh restoration: %q", logged)
				}
			})
		}
	}
}
