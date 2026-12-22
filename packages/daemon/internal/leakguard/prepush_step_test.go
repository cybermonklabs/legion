package leakguard_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The push step's harness, which holds the step to its verdict of each pushed commit, to what it
// runs for a destination off the trusted list, and to how it ends when it cannot finish or is
// stopped:
// real `git push` and `jj git push` pushes through copies of a pod's git and jj wrappers
// (packages/daemon/docker/git and docker/jj) and of its pre-push hook (docker/githooks/pre-push),
// pointed at a legion built from the head, whose push step is the head's own scripts
// (docker/githooks/prepush-check and the prepush-work it runs), copied byte for byte, which run
// each pushed commit's own bazel/prepush.sh. The wrappers run the real git and jj
// (fixturegit.CompiledGit and CompiledJJ). It is in package leakguard_test rather than beside
// wrappers_test.go's helpers, because internal/runtime/sandbox imports this package and the
// pushes carry the runtime's git settings (sandbox.GitConfigPairs), as a pod's role environment
// does.
//
// Each pushing repository is a jj repository colocated with its git repository, as a pod's
// workspace is, and each destination that must not read as local is a bare repository behind a git
// daemon of the test's own on 127.0.0.1 (fixturegit.ServeGitDaemon), Q, so that the leak check
// does not clear its push as one that can only write to this machine. Every commit the harness
// pushes holds the stand-in files of testdata/prepush-standin (prepushStandInFiles), but a commit
// of a case that holds no bazel/prepush.sh: the stand-in bazel/prepush.sh, which does what the
// step's contract with that script lets it do (the header of prepush-check states that contract,
// and testdata/prepush-standin/prepush.sh's own header what the stand-in does), its list of checks
// (standin/checks), and the stand-in check check.sh, which records its run in a directory the push
// names (prepushStandInLog) and fails for a tree that holds FAIL. The stand-in reads nothing of
// the step's but its arguments and the environment the contract names, and nothing of the
// repository's own CI.
//
// Beside Q, the cases of the trusted list's reach and most cases of a step that cannot finish push
// to G, the listed repository of github.com (prepushGURL), which the GitHub stand-in serves
// (fixturegit.GitHubStandIn, and prepushGitHub for what a push to it carries), and the cases of
// unlisted destinations to hosts of their own (fixturegit.ServeGitHost, the git daemon, a path).
// The cases of an operator's route fetch from a cache of G that the route makes of G's URL
// (prepushRoute) and push to G. A case whose step must meet a program of the test's first on its
// PATH puts it there: a git through a kit whose hook's copy puts it first (gitKit), since git puts
// its exec path, which holds a git, first on a hook's PATH, and any other program through the
// push's own PATH (prepushPush.path).
//
// Every go command the harness runs, its builds of legion, runs in the checkout (testcheckout),
// since under Bazel the test's working directory is in its runfiles, which hold no Go module; the
// files it copies into a commit or a kit it reads from its working directory, which its data puts
// in the runfiles.
//
// The harness's parts are files of their own: the kits (prepush_kit_test.go), the rig, the push
// runner and the checks of what a push did (prepush_rig_test.go), the /proc census and the strace
// parser with the parser's own tests (prepush_census_test.go), and G's rig with the route
// (prepush_github_test.go); the push's tests are here.

// A push of a commit that holds FAIL, from a clean checkout, is refused before any ref reaches
// Q, and the refusal names the commit with FAIL and its failing check.
func TestPushStepRefusesAFailingCommit(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "a", fail)
		before := r.refs(t, r.q)
		res := r.push(t, repo, prepushPush{args: client.push("a")})
		r.refusedFail(t, res, before, fail)
		r.checkRuns(t, repo, res, fail)
	})
}

// A clean commit pushed from a checkout whose working tree holds an uncommitted FAIL, and an
// uncommitted bazel/prepush.sh of its own that refuses every commit, reaches Q: the step checks the
// pushed commit with the commit's own bazel/prepush.sh, in a worktree of its own, never the
// checkout or the checkout's file. The hook writes nothing to git's standard output, which `git
// push --porcelain` keeps for its own lines and which jj's push reads: jj's push reaching Q with
// status 0 is that, and git's porcelain output holds git's lines alone.
func TestPushStepChecksThePushedCommitNotTheCheckout(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "b", clean)
		if err := os.WriteFile(filepath.Join(repo, "FAIL"), []byte("uncommitted\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(repo, "bazel"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(repo, "bazel", "prepush.sh"), []byte("#!/bin/sh\n"+
			"echo \"the checkout's own uncommitted bazel/prepush.sh ran\" >&2\n"+
			"exit 1\n"))
		args := client.push("b")
		if client == gitClient {
			args = []string{"git", "push", "--porcelain", "origin", "b"}
		}
		res := r.push(t, repo, prepushPush{args: args})
		r.landed(t, res, r.q, "b", clean)
		saysLine(t, res, "prepush "+clean+": pass")
		r.checkRuns(t, repo, res, clean)
		if strings.Contains(res.out, "uncommitted bazel/prepush.sh ran") {
			t.Errorf("the step ran the checkout's own bazel/prepush.sh, not the pushed commit's")
		}
		if client == gitClient {
			for line := range strings.Lines(res.stdout) {
				if !prepushPorcelain.MatchString(strings.TrimSuffix(line, "\n")) {
					t.Errorf("git push --porcelain printed %q on standard output, which is no line of git's porcelain output", line)
				}
			}
			if !strings.Contains(res.stdout, "\trefs/heads/b:refs/heads/b\t") {
				t.Errorf("git push --porcelain printed no line of the pushed ref on standard output:\n%s", res.stdout)
			}
		}
	})
}

// prepushPorcelain is a line `git push --porcelain` prints on its standard output: the
// destination, one line a ref (a flag, the refspec and a summary, apart by tabs), and Done.
var prepushPorcelain = regexp.MustCompile("^(To .+|[ +\\-*!=]\t[^\t]+\t.*|Done)$")

// Two refs at two commits, the one that holds FAIL first and then second: the step
// runs the stand-in once for each commit, in the order of git's lines, and refuses the push before
// any ref reaches Q, naming the commit with FAIL. jj pushes its bookmarks in the order of their
// names, so each case names its refs in the order git is given them.
func TestPushStepRefusesEachFailingCommitOfAPush(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	for _, tc := range []struct {
		name      string
		failFirst bool
	}{
		{"the commit with FAIL first", true},
		{"the commit with FAIL second", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				r := newPrepushRig(t, kit)
				repo := r.repo(t, "repo", r.qURL, true)
				fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
				clean := r.commit(t, repo, r.tree(map[string]string{"clean": "x\n"}), "a clean commit", r.main[2])
				first, second := clean, fail
				if tc.failFirst {
					first, second = fail, clean
				}
				r.branch(t, repo, "p1", first)
				r.branch(t, repo, "p2", second)
				before := r.refs(t, r.q)
				res := r.push(t, repo, prepushPush{args: client.push("p1", "p2")})
				r.refusedFail(t, res, before, fail)
				saysLine(t, res, "prepush "+clean+": pass")
				r.checkRuns(t, repo, res, first, second)
			})
		})
	}
}

// Two refs at one clean commit run the stand-in once, and both reach Q.
func TestPushStepRunsACommitOnce(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "e1", clean)
		r.branch(t, repo, "e2", clean)
		res := r.push(t, repo, prepushPush{args: client.push("e1", "e2")})
		r.landed(t, res, r.q, "e1", clean, "e2", clean)
		r.checkRuns(t, repo, res, clean)
	})
}

// A deletion alone runs no stand-in and deletes its ref, and a deletion beside a clean ref
// runs the stand-in once, for the clean ref's commit, and both reach Q. The leak check's log holds
// each update line, the deletion's too, byte for byte as git wrote it: the update lines the push
// step's command read once reached the leak check whole.
func TestPushStepSkipsADeletion(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		landed := r.commit(t, repo, r.tree(map[string]string{"landed": "x\n"}), "a commit Q holds", r.main[2])
		clean := r.commit(t, repo, r.tree(map[string]string{"clean": "x\n"}), "a clean commit", r.main[2])
		r.branch(t, repo, "f-gone", landed)
		r.branch(t, repo, "g-gone", landed)
		r.land(t, repo, "f-gone", "g-gone")
		r.branch(t, repo, "g-new", clean)

		t.Run("a deletion alone", func(t *testing.T) {
			client.deleteBookmark(t, r, repo, "f-gone")
			res := r.push(t, repo, prepushPush{args: client.push(":f-gone")})
			r.landed(t, res, r.q, "f-gone", "")
			if len(res.runs) > 0 {
				t.Errorf("the stand-in ran %d times for a deletion alone, want none", len(res.runs))
			}
			if want := client.line("f-gone", prepushZero, landed); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		})
		t.Run("a deletion beside a clean ref", func(t *testing.T) {
			client.deleteBookmark(t, r, repo, "g-gone")
			res := r.push(t, repo, prepushPush{args: client.push(":g-gone", "g-new")})
			r.landed(t, res, r.q, "g-gone", "", "g-new", clean)
			r.checkRuns(t, repo, res, clean)
			if want := client.line("g-gone", prepushZero, landed) + client.line("g-new", clean, prepushZero); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		})
	})
}

// Two refs at two clean commits, the second of which adds a line that names the fixture rule
// file's invented host (leakguardtest.RulesHost), are refused by the leak check, which names the
// host, and no ref reaches Q. The leak check's log holds both update lines byte for byte as git
// wrote them, so the command handed the leak check every line it read, and the step starts no
// program: the recorder's programs, with their arguments, equal those of the same push with the
// step taken out of the hook, which is the same push with Q off the trusted list, so that the
// hook's command runs no step for it.
func TestPushStepRunsNothingWhenTheLeakCheckRefuses(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		first := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		second := r.commit(t, repo, r.tree(map[string]string{"notes.txt": "the box answers at " + leakguardtest.RulesHost + "\n"}), "a commit that names the host", first)
		r.branch(t, repo, "h1", first)
		r.branch(t, repo, "h2", second)
		before := r.refs(t, r.q)
		refused := func(t *testing.T, res prepushResult) {
			t.Helper()
			if res.code == 0 {
				t.Fatal("the push exited 0, want the leak check's refusal")
			}
			saysLine(t, res, "LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it")
			if !strings.Contains(res.out, leakguardtest.RulesHostClass+`: matched "`+leakguardtest.RulesHost+`"`) {
				t.Errorf("the refusal does not name the invented host %s by the rule's class", leakguardtest.RulesHost)
			}
			noStep(t, res)
			if after := r.refs(t, r.q); after != before {
				t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
			}
			if want := client.line("h1", first, prepushZero) + client.line("h2", second, prepushZero); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		}
		res := r.push(t, repo, prepushPush{args: client.push("h1", "h2"), record: true})
		refused(t, res)
		kit.setTrusted(t, false, r.qURL)
		without := r.push(t, repo, prepushPush{args: client.push("h1", "h2"), record: true})
		kit.setTrusted(t, true, r.qURL)
		refused(t, without)
		samePrograms(t, res.programs, without.programs)
	})
}

// A clean commit whose tree holds no bazel/prepush.sh reaches Q, and the step says why it was not
// checked: the commit has no interface of the check, so the run is incomplete, not a FAIL, and no
// check of it runs, though the commit holds FAIL and the rest of the fixture.
func TestPushStepLetsACommitWithNoPrepushScriptGoOn(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		bare := r.commit(t, repo, withoutInterface(r.tree(map[string]string{"FAIL": "x\n"})), "a commit with no bazel/prepush.sh", r.main[2])
		r.branch(t, repo, "i", bare)
		res := r.push(t, repo, prepushPush{args: client.push("i")})
		r.landed(t, res, r.q, "i", bare)
		saysLine(t, res, "prepush "+bare+": incomplete, the commit holds no bazel/prepush.sh")
		if strings.Contains(res.out, ": FAIL") || len(res.runs) > 0 || res.sentinel {
			t.Errorf("a commit with no bazel/prepush.sh ran the stand-in %d times or read as a FAIL", len(res.runs))
		}
	})
}

// A clean commit pushed from a repository with no remote-tracking ref of Q's default branch
// reaches Q, and the step says why it checked nothing.
func TestPushStepLetsAPushWithNoDefaultBranchRefGoOn(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, false)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "j", fail)
		res := r.push(t, repo, prepushPush{args: client.push("j")})
		r.landed(t, res, r.q, "j", fail)
		saysLine(t, res, "prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

// The step's reads of the default branch's remote-tracking ref are bounded: with a git first on the
// hook's PATH that sleeps 300 s in `git remote`, the reads end at the product's 5 s, the step says
// so, the script runs with an empty ref, as for a push with no such ref
// (TestPushStepLetsAPushWithNoDefaultBranchRefGoOn), and the push reaches Q within 30 s. The
// hook's copy puts that git first on PATH, since git puts its exec path first on a hook's PATH, and
// the leak check finds git on that PATH. The case's legion is a build of its own that links no
// deadline, so programbound.Of answers the product's bound and not the test binary's.
func TestPushStepBoundsItsRefReads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	slow := standInBin(t, filepath.Join(dir, "slow"), map[string]func(string) string{"git": func(real string) string {
		return "#!/bin/sh\n" +
			"# A git that hangs in `git remote` and runs the real git for every other command.\n" +
			"for arg; do\n  [ \"$arg\" = remote ] && exec sleep 300\ndone\n" +
			"exec " + shellprefix.Literal(real) + " \"$@\"\n"
	}})
	kit := buildKit(t, filepath.Join(dir, "kit"), kitBuild{prefix: "PATH=" + shellprefix.Literal(slow) + ":$PATH"})
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "bounded", fail)
		res := r.push(t, repo, prepushPush{args: client.push("bounded")})
		r.landed(t, res, r.q, "bounded", fail)
		saysLine(t, res,
			"prepush: the default branch's remote-tracking ref was not read within 5 s",
			"prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if res.took >= 30*time.Second {
			t.Errorf("the push took %s, want it to reach Q within 30 s", res.took)
		}
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

// A commit whose tree holds PREPFAIL and FAIL reaches Q: the stand-in bazel/prepush.sh reads
// PREPFAIL as a preparation that cannot finish, says why and exits 3, so the step's line says the
// run is incomplete, and no check runs and no FAIL is read, though the commit holds one.
func TestPushStepReadsAFailedPrepareAsIncomplete(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		commit := r.commit(t, repo, r.tree(map[string]string{"PREPFAIL": "x\n", "FAIL": "x\n"}), "a commit whose preparation fails", r.main[2])
		r.branch(t, repo, "k", commit)
		res := r.push(t, repo, prepushPush{args: client.push("k")})
		r.landed(t, res, r.q, "k", commit)
		saysLine(t, res, "prepush "+commit+": incomplete")
		saysLine(t, res, "prepush: INCOMPLETE: the preparation exited 7")
		if strings.Contains(res.out, ": FAIL") || len(res.runs) > 0 || res.sentinel {
			t.Errorf("a failed preparation ran the stand-in %d times or read as a FAIL", len(res.runs))
		}
	})
}

// A push by path of a commit that holds FAIL to the listed local bare repository, from a
// repository whose every remote is local, lands with no step: the leak check clears it as local
// first, and the recorder's programs, with their arguments, equal those of the same push with the
// step taken out (the destination off the list). And a clean commit whose stand-in run makes a
// repository whose every remote is local and pushes from it through the wrappers to that listed
// repository: the nested push lands and starts no second stand-in run, and the push to Q lands.
func TestPushStepRunsNothingForALocalPush(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		local := filepath.Join(r.root, "local.git")
		r.bare(t, local)
		kit.trust(t, local)

		t.Run("a push by path to the listed local repository", func(t *testing.T) {
			repo := r.repo(t, "local-only", local, false)
			// The repository has no remote but the local one, so it holds none of Q's commits, and
			// the commit is a root.
			fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL")
			r.branch(t, repo, "l", fail)
			args := []string{"git", "push", local, "l"}
			if client == jjClient {
				args = client.push("l")
			}
			res := r.push(t, repo, prepushPush{args: args, protocols: "file", record: true})
			r.landed(t, res, local, "l", fail)
			noStep(t, res)
			// The same push again, with the step taken out, from where the first one started: the
			// destination without the branch, and for jj its fetch of that, which deletes the
			// bookmark it tracked, and the bookmark made again as the case first made it.
			r.git(t, local, "update-ref", "-d", "refs/heads/l")
			if client == jjClient {
				r.jj(t, repo, "git", "fetch")
				r.branch(t, repo, "l", fail)
			}
			kit.setTrusted(t, false, local)
			without := r.push(t, repo, prepushPush{args: args, protocols: "file", record: true})
			kit.setTrusted(t, true, local)
			r.landed(t, without, local, "l", fail)
			noStep(t, without)
			samePrograms(t, res.programs, without.programs)
		})
		t.Run("a stand-in run that pushes to the listed local repository", func(t *testing.T) {
			repo := r.repo(t, "repo", r.qURL, true)
			clean := r.commit(t, repo, r.tree(map[string]string{"PUSHLOCAL": "x\n"}), "a commit whose stand-in pushes", r.main[2])
			r.branch(t, repo, "m", clean)
			res := r.push(t, repo, prepushPush{args: client.push("m"), protocols: "git:file", env: []string{
				prepushStandInWrappers + "=" + kit.bin, prepushStandInLocal + "=" + local, prepushStandInClient + "=" + string(client),
			}})
			r.landed(t, res, r.q, "m", clean)
			r.checkRuns(t, repo, res, clean)
			if len(res.runs) == 1 {
				if nested, err := os.ReadFile(filepath.Join(res.runs[0].dir, "nested.out")); err == nil {
					t.Logf("the stand-in's push to %s printed:\n%s", local, nested)
				}
			}
			if r.holds(t, local, "nested") == "" {
				t.Errorf("the stand-in's push left %s without its branch nested", local)
			}
		})
	})
}

// A clean push with all eight Git context variables and PREPUSH_EVIDENCE_DIR exported by the
// caller, six of the eight naming the checkout, GIT_ALTERNATE_OBJECT_DIRECTORIES naming an empty
// objects directory and GIT_CONFIG_PARAMETERS naming user.name, reaches Q, and no stand-in run saw
// any of them (checkRuns, and PREPUSH_EVIDENCE_DIR here), while each saw the runtime's
// GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n, GIT_CONFIG_VALUE_n and GIT_TERMINAL_PROMPT as the push set
// them. The recorder shows where the eight went: the environment the step started the commit's
// bazel/prepush.sh with, `bash <the commit's own directory>/prepush.sh <commit> <ref>`, holds none
// of them, where the hook's own holds each one the push carried to it.
func TestPushStepGivesTheChecksNoCallerGitContext(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "n", clean)
		objects := filepath.Join(r.root, "empty-objects")
		if err := os.Mkdir(objects, 0o700); err != nil {
			t.Fatal(err)
		}
		gitDir := filepath.Join(repo, ".git")
		exported := map[string]string{
			"GIT_DIR": gitDir, "GIT_WORK_TREE": repo, "GIT_INDEX_FILE": filepath.Join(gitDir, "index"),
			"GIT_OBJECT_DIRECTORY": filepath.Join(gitDir, "objects"), "GIT_ALTERNATE_OBJECT_DIRECTORIES": objects,
			"GIT_COMMON_DIR": gitDir, "GIT_PREFIX": repo, "GIT_CONFIG_PARAMETERS": "'user.name'='caller'",
		}
		var env []string
		for _, name := range prepushGitContext {
			value, ok := exported[name]
			if !ok {
				t.Fatalf("the case exports no %s", name)
			}
			env = append(env, name+"="+value)
		}
		env = append(env, "PREPUSH_EVIDENCE_DIR="+filepath.Join(r.root, "caller-evidence"))
		res := r.push(t, repo, prepushPush{args: client.push("n"), env: env, record: true})
		r.landed(t, res, r.q, "n", clean)
		r.checkRuns(t, repo, res, clean)
		if value, ok := res.runs[0].env["PREPUSH_EVIDENCE_DIR"]; ok {
			t.Errorf("the stand-in run saw PREPUSH_EVIDENCE_DIR=%q, which the step takes out of the environment it starts bazel/prepush.sh with", value)
		}
		var hook, consumer []prepushExec
		for _, program := range res.programs {
			switch {
			case program.argv[0] == filepath.Join(kit.hooks, "pre-push"):
				hook = append(hook, program)
			case filepath.Base(program.argv[0]) == "bash" && len(program.argv) > 2 && strings.HasSuffix(program.argv[2], "/scratch/"+clean+"/prepush.sh"):
				consumer = append(consumer, program)
			}
		}
		if len(hook) != 1 || len(consumer) != 1 {
			t.Fatalf("the recorder logged the hook %d times and the step's bazel/prepush.sh of %s %d times, want each once", len(hook), clean, len(consumer))
		}
		if argv := consumer[0].argv; len(argv) != 5 || argv[3] != clean || argv[4] == "" {
			t.Errorf("the step started bazel/prepush.sh as %q, want it given the pushed commit %s and the remote-tracking ref", argv, clean)
		}
		for _, name := range prepushGitContext {
			if value, ok := prepushLookup(consumer[0].env, name); ok {
				t.Errorf("the step started bazel/prepush.sh with %s=%q, one of the Git context variables it takes out", name, value)
			}
		}
		// The hook's environment holds the variables git hands it, so the case did carry them there:
		// git push sets GIT_PREFIX and GIT_CONFIG_PARAMETERS itself, and through jj, which sets
		// GIT_DIR, git gives the hook those of the caller's its own push read.
		for _, name := range []string{"GIT_DIR", "GIT_PREFIX", "GIT_CONFIG_PARAMETERS"} {
			if _, ok := prepushLookup(hook[0].env, name); !ok {
				t.Errorf("the hook ran with no %s, so this case carried no such variable to the step", name)
			}
		}
	})
}

// Each pushed commit's run reads the merge base of that commit and the ref the step hands its
// bazel/prepush.sh, the pushing repository's remote-tracking ref of Q's default branch, from the
// root of that repository's working tree, where the step runs the script; the stand-in hands that
// base to its check (PREPUSH_STANDIN_BASE), and the test computes it apart (checkRuns): two commits
// that fork from main's first and second commit, while main's tip is its third, so neither base
// is the tip and the two are not one.
func TestPushStepGivesEachCommitItsMergeBase(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		older := r.commit(t, repo, r.tree(map[string]string{"older": "x\n"}), "a commit off main's first commit", r.main[0])
		newer := r.commit(t, repo, r.tree(map[string]string{"newer": "x\n"}), "a commit off main's second commit", r.main[1])
		r.branch(t, repo, "base1", older)
		r.branch(t, repo, "base2", newer)
		res := r.push(t, repo, prepushPush{args: client.push("base1", "base2")})
		r.landed(t, res, r.q, "base1", older, "base2", newer)
		r.checkRuns(t, repo, res, older, newer)
		if got := []string{res.runs[0].env["PREPUSH_STANDIN_BASE"], res.runs[1].env["PREPUSH_STANDIN_BASE"]}; !slices.Equal(got, []string{r.main[0], r.main[1]}) {
			t.Errorf("the runs had the bases %q, want main's first and second commit %q, neither main's tip %s", got, r.main[:2], r.main[2])
		}
	})
}

// Each way of skipping the hook through the wrappers still refuses the push of a commit that holds
// FAIL, before any ref reaches Q, by the step naming FAIL or by the jj wrapper's setup error: git's
// own `-c core.hooksPath`, each spelling git reads as --no-verify, a GIT_CONFIG_COUNT entry that
// sets core.hooksPath, jj's --config naming the real git, and a jj configuration file whose
// [[--scope]] table names the real git for `git push`. So does a PREPUSH_DIR the caller exports
// naming a directory, through either client: the step's directory is the one it makes, and no
// PREPUSH_DIR it inherits chooses what it runs.
func TestPushStepCannotBeSkippedThroughTheWrappers(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "a", fail)
		hooksPath := []string{
			"GIT_CONFIG_COUNT=" + strconv.Itoa(len(r.pairs)+1),
			"GIT_CONFIG_KEY_" + strconv.Itoa(len(r.pairs)) + "=core.hooksPath",
			"GIT_CONFIG_VALUE_" + strconv.Itoa(len(r.pairs)) + "=/dev/null",
		}
		callerDir := filepath.Join(r.root, "caller-prepush-dir")
		if err := os.Mkdir(callerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		callerPrepushDir := []string{"PREPUSH_DIR=" + callerDir}
		type attempt struct {
			name string
			args []string
			env  []string
			// scope writes the [[--scope]] table into the repository's jj configuration first.
			scope bool
			// setup is whether the jj wrapper refuses it with its setup error, and not the step.
			setup bool
		}
		var attempts []attempt
		if client == gitClient {
			attempts = []attempt{
				{name: "git -c core.hooksPath=/dev/null", args: []string{"git", "-c", "core.hooksPath=/dev/null", "push", "origin", "a"}},
				{name: "--no-veri", args: []string{"git", "push", "--no-veri", "origin", "a"}},
				{name: "--no-verif", args: []string{"git", "push", "--no-verif", "origin", "a"}},
				{name: "--no-verify", args: []string{"git", "push", "--no-verify", "origin", "a"}},
				{name: "a GIT_CONFIG_COUNT entry that sets core.hooksPath", args: client.push("a"), env: hooksPath},
				{name: "a PREPUSH_DIR of the caller's naming a directory", args: client.push("a"), env: callerPrepushDir},
			}
		} else {
			attempts = []attempt{
				{name: "a GIT_CONFIG_COUNT entry that sets core.hooksPath", args: client.push("a"), env: hooksPath},
				{name: "jj --config git.executable-path naming the real git", args: []string{"jj", "--config", "git.executable-path=" + kit.git, "git", "push", "-b", "a"}, setup: true},
				{name: "a jj configuration file whose [[--scope]] names the real git for git push", args: client.push("a"), scope: true},
				{name: "a PREPUSH_DIR of the caller's naming a directory", args: client.push("a"), env: callerPrepushDir},
			}
		}
		for _, tc := range attempts {
			t.Run(tc.name, func(t *testing.T) {
				if tc.scope {
					path := r.jj(t, repo, "config", "path", "--repo")
					scoped := "\n[[--scope]]\n--when.commands = [\"git push\"]\ngit.executable-path = " + strconv.Quote(kit.git) + "\n"
					file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					_, err = file.WriteString(scoped)
					if closed := file.Close(); err == nil {
						err = closed
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				before := r.refs(t, r.q)
				res := r.push(t, repo, prepushPush{args: tc.args, env: tc.env})
				if tc.setup {
					if res.code == 0 || !strings.Contains(res.out, "LEAK CHECK SETUP ERROR") {
						t.Errorf("the push exited %d, want the jj wrapper's setup error", res.code)
					}
					if after := r.refs(t, r.q); after != before {
						t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
					}
					noStep(t, res)
					return
				}
				r.refusedFail(t, res, before, fail)
				r.checkRuns(t, repo, res, fail)
			})
		}
	})
}

// Three pushes of a commit that holds FAIL outside the wrappers land and run no stand-in, since
// the step runs only for a push the wrappers send through the hook: the real git by its path,
// which reads the runtime's core.hooksPath=/dev/null; a git alias of push, which the git wrapper
// reads as no push; and git send-pack, which runs no pre-push hook at all.
func TestPushesOutsideTheWrappersReachNoStep(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	repo := r.repo(t, "repo", r.qURL, true)
	fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
	r.branch(t, repo, "a", fail)
	r.git(t, repo, "config", "alias.p", "push")
	for _, tc := range []struct {
		name, ref string
		args      []string
	}{
		{"the real git by its path", "by-path", []string{kit.git, "push", "origin", "a:refs/heads/by-path"}},
		{"a git alias of push", "by-alias", []string{"git", "p", "origin", "a:refs/heads/by-alias"}},
		{"git send-pack", "by-send-pack", []string{"git", "send-pack", r.qURL, "refs/heads/a:refs/heads/by-send-pack"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := r.push(t, repo, prepushPush{args: tc.args})
			r.landed(t, res, r.q, tc.ref, fail)
			noStep(t, res)
		})
	}
}

// With Q and G on the trusted list, a clean commit and a commit that holds FAIL, pushed together to
// each destination the list does not hold, run no stand-in (no sentinel), print no line of the
// step, and land as the same push with the step taken out of the hook (steplessKit) lands: the same
// exit status, the same refs at the destination, and the same programs started, with their
// arguments, but the guard's visibility reads (withoutVisibilityReads). The destinations
// (untrustedDestinations): a local bare repository by path, from a repository whose remote origin
// is Q, so the leak check does not clear the push as local; G's name under another owner,
// https://github.com/other-owner/widgets.git, and G's name on a look-alike host,
// https://github.com.example.test/acme/widgets.git, each on a host of its own
// (fixturegit.ServeGitHost); a served repository the list does not hold, as the pushurl of a
// remote origin whose URL is G's, and as what a url.<base>.insteadOf makes of G's URL for a remote
// mirror whose URL is G's; and a served repository the list does not hold, after the role has
// named it in lists of its own in its config home, beside its gh configuration, in its git
// configuration and in its environment. jj pushes to a remote's name alone, so its push to the
// local bare repository is to a remote whose URL is that path.
func TestPushStepTrustsNoUnlistedDestination(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	stepless := steplessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		g := r.serveGitHub(t)
		for _, dest := range r.untrustedDestinations(t) {
			t.Run(dest.name, func(t *testing.T) {
				clean := r.commit(t, dest.repo, r.tree(map[string]string{dest.label: "x\n"}), "a clean commit", r.main[2])
				fail := r.commit(t, dest.repo, r.tree(map[string]string{dest.label: "x\n", "FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
				branches := map[string]string{dest.label + "-clean": clean, dest.label + "-fail": fail}
				for name, commit := range branches {
					r.branch(t, dest.repo, name, commit)
				}
				p := prepushPush{args: dest.push(client, dest.label+"-clean", dest.label+"-fail"), env: slices.Concat(dest.env, []string{prepushTrustPath + "=" + dest.trust}), path: []string{g.bin}, protocols: dest.protocols, record: true}
				untouched := func(t *testing.T, res prepushResult) {
					t.Helper()
					r.landed(t, res, dest.bare, dest.label+"-clean", clean, dest.label+"-fail", fail)
					noStep(t, res)
					if res.sentinel {
						t.Errorf("a stand-in check wrote its sentinel for a push to %s, which the list does not hold", dest.name)
					}
				}
				with := r.push(t, dest.repo, p)
				untouched(t, with)
				refs := r.refs(t, dest.bare)
				r.unpush(t, dest.repo, dest.bare, dest.tracking(client), branches)
				p.kit = stepless
				without := r.push(t, dest.repo, p)
				untouched(t, without)
				if after := r.refs(t, dest.bare); after != refs {
					t.Errorf("the destination's refs were\n%s\nafter the push, and\n%s\nafter it with the step taken out", refs, after)
				}
				samePrograms(t, withoutVisibilityReads(atKit(with.programs, kit.dir)), withoutVisibilityReads(atKit(without.programs, stepless.dir)))
			})
		}
	})
}

// G is trusted in each spelling the matcher reads as G's owner and name, compared without case, in
// git's scp form or as an ssh URL, through a remote whose URL is that spelling and, for git, to the
// spelling as the push's URL from a repository whose origin is G's own URL: the push reaches G,
// the stand-in runs once for the pushed commit, with the merge base of origin's remote-tracking ref
// of G's default branch (checkRuns), and the ssh program, which each spelling reaches, was handed
// git-receive-pack alone. jj pushes to a remote's name alone, so its pushes are the remote's.
func TestPushStepTrustsEachSpellingOfAListedRepository(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	spellings := []string{
		"git@github.com:acme/widgets.git",
		"ssh://git@GitHub.com/Acme/WIDGETS.git",
		"git@github.com:ACME/Widgets.git",
	}
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		g := r.serveGitHub(t)
		forms := []string{"remote"}
		if client == gitClient {
			forms = append(forms, "URL")
		}
		for i, spelling := range spellings {
			for _, form := range forms {
				t.Run(spelling+" as a "+form, func(t *testing.T) {
					name := fmt.Sprintf("spelling%d-%s", i+1, strings.ToLower(form))
					repo := r.gitHubRepo(t, g, name, true)
					commit := r.commit(t, repo, r.tree(map[string]string{name: "x\n"}), "a clean commit", r.main[2])
					r.branch(t, repo, name, commit)
					args := []string{"git", "push", spelling, name}
					if form == "remote" {
						r.jj(t, repo, "git", "remote", "set-url", "origin", spelling)
						args = client.push(name)
					}
					handed := len(g.sshCommands(t))
					res := r.push(t, repo, g.pushing(args))
					r.landed(t, res, g.path, name, commit)
					saysLine(t, res, "prepush "+commit+": pass")
					r.checkRuns(t, repo, res, commit)
					ran := g.sshCommands(t)[handed:]
					if len(ran) == 0 || slices.ContainsFunc(ran, func(command string) bool { return !strings.HasPrefix(command, "git-receive-pack ") }) {
						t.Errorf("the ssh program was handed %q for the push, want git-receive-pack alone", ran)
					}
				})
			}
		}
	})
}

// A push to G's URL from a repository with no remote of G reaches G, and the step says it checked
// nothing, since no remote-tracking ref of G's default branch is there; a commit that holds FAIL
// shows nothing ran. jj pushes to a remote's name alone, so its push is to a remote of G's URL that
// was never fetched, the other way a push meets no such ref: a remote with no HEAD ref.
func TestPushStepChecksNothingForAURLWithNoRemote(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		g := r.serveGitHub(t)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "no-remote", fail)
		args := []string{"git", "push", prepushGURL, "no-remote"}
		if client == jjClient {
			r.jj(t, repo, "git", "remote", "add", "g", prepushGURL)
			args = []string{"jj", "git", "push", "--remote", "g", "-b", "no-remote"}
		}
		res := r.push(t, repo, g.pushing(args))
		r.landed(t, res, g.path, "no-remote", fail)
		saysLine(t, res, "prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

func TestPushStepChecksARoutedRolesFetchAndPush(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		route := r.serveRoute(t, g, true)
		reached := len(g.standIn.Presented())
		res := r.push(t, repo, route.pushing(g, client.fetch()))
		if res.code != 0 {
			t.Fatalf("the fetch through the route exited %d, want 0", res.code)
		}
		if got := r.remoteRef(t, repo, "cached-only"); got != r.main[1] {
			t.Errorf("origin's cached-only is %q after the fetch, want the cache's %s", got, r.main[1])
		}
		if presented := route.cache.Presented(); len(presented) == 0 || slices.ContainsFunc(presented, func(password string) bool { return password != prepushGitHubToken }) {
			t.Errorf("the fetch presented %q to the cache, want the role's token on each request", presented)
		}
		if got := len(g.standIn.Presented()); got != reached {
			t.Errorf("the fetch presented %d credentials to G, want none", got-reached)
		}
		clean := r.commit(t, repo, r.tree(map[string]string{"routed": "x\n"}), "a clean commit", r.main[2])
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "routed", clean)
		r.branch(t, repo, "routed-fail", fail)
		cached, asked := r.refs(t, route.cached), len(route.cache.Presented())

		res = r.push(t, repo, route.pushing(g, client.push("routed")))
		r.landed(t, res, g.path, "routed", clean)
		saysLine(t, res, "prepush "+clean+": pass")
		r.checkWorktrees(t, repo, res, []string{clean})
		r.sawNoRoute(t, res)

		before := r.refs(t, g.path)
		res = r.push(t, repo, route.pushing(g, client.push("routed-fail")))
		r.refusedAt(t, res, g.path, before, fail)
		failedChecks(t, res, prepushCheckLabel)
		r.checkWorktrees(t, repo, res, []string{fail})
		r.sawNoRoute(t, res)

		g.standIn.TokensPresented(t, prepushGitHubToken)
		if after := r.refs(t, route.cached); after != cached {
			t.Errorf("the cache's refs moved from\n%s\nto\n%s\nfor pushes to G", cached, after)
		}
		if got := len(route.cache.Presented()); got != asked {
			t.Errorf("the pushes presented %d credentials to the cache, want none", got-asked)
		}
	})
}

func TestPushStepRouteWithoutItsHelperFailsAuthentication(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		route := r.serveRoute(t, g, false)
		reached := len(g.standIn.Presented())
		res := r.push(t, repo, route.pushing(g, client.fetch()))
		if res.code == 0 {
			t.Fatalf("the fetch through the route without its helper exited 0, want the cache to refuse it")
		}
		refusal := regexp.MustCompile(`(?m)^(git: )?fatal: could not read Username for '` + regexp.QuoteMeta(route.cache.Base) + `(/[^']*)?': terminal prompts disabled[ \t]*$`)
		if !refusal.MatchString(res.out) {
			t.Errorf("the fetch's output holds no line in which git found no credential for the cache %s", route.cache.Base)
		}
		if presented := route.cache.Presented(); len(presented) > 0 {
			t.Errorf("the fetch presented %q to the cache, want no credential", presented)
		}
		if got := r.remoteRef(t, repo, "cached-only"); got != "" {
			t.Errorf("origin's cached-only is %q after a refused fetch, want none", got)
		}
		if got := len(g.standIn.Presented()); got != reached {
			t.Errorf("the fetch presented %d credentials to G, want none", got-reached)
		}
	})
}

func TestPushStepChecksAnExplicitGitHubPushURLUnderARoute(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		route := r.serveRoute(t, g, true)
		r.git(t, repo, "config", "remote.origin.pushurl", prepushGURL)
		clean := r.commit(t, repo, r.tree(map[string]string{"pushurl": "x\n"}), "a clean commit", r.main[2])
		r.branch(t, repo, "pushurl", clean)
		cached := r.refs(t, route.cached)
		before, presented := r.refs(t, g.path), len(route.cache.Presented())
		withoutFilter := r.push(t, repo, route.pushing(g, client.push("pushurl"), workspace.PodGitIncludesEnv+"="))
		if withoutFilter.code == 0 || len(route.cache.Presented()) <= presented {
			t.Fatalf("with the push filter disabled, exit %d; want the cache to receive and refuse the push", withoutFilter.code)
		}
		if after := r.refs(t, g.path); after != before {
			t.Fatal("the push without the filter changed the upstream refs")
		}
		res := r.push(t, repo, route.pushing(g, client.push("pushurl")))
		r.landed(t, res, g.path, "pushurl", clean)
		saysLine(t, res, "prepush "+clean+": pass")
		r.checkWorktrees(t, repo, res, []string{clean})
		r.sawNoRoute(t, res)
		if want := client.line("pushurl", clean, prepushZero); res.lines != want {
			t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
		}
		if after := r.refs(t, route.cached); after != cached {
			t.Errorf("the cache's refs moved from\n%s\nto\n%s\nfor a push to G's push URL", cached, after)
		}
	})
}

func TestPushStepKeepsACloneLocalRewriteWhenTheRouteIsOff(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		route := r.serveRoute(t, g, true)
		elsewhere, url := r.daemon.Bare(r.setup, "elsewhere.git", "main")
		r.pinMaintenance(t, elsewhere)
		r.git(t, repo, "config", "url."+url+".insteadOf", prepushGURL)
		if err := os.WriteFile(route.file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		clean := r.commit(t, repo, r.tree(map[string]string{"elsewhere": "x\n"}), "a clean commit", r.main[2])
		r.branch(t, repo, "elsewhere", clean)
		before, reached := r.refs(t, g.path), len(g.standIn.Presented())

		reported := r.push(t, repo, route.pushing(g, []string{"git", "remote", "get-url", "--push", "origin"}))
		if got := strings.TrimSpace(reported.stdout); reported.code != 0 || got != url {
			t.Errorf("git remote get-url --push origin exited %d with %q, want the repository's own rewrite %s", reported.code, got, url)
		}

		p := route.pushing(g, client.push("elsewhere"))
		p.protocols = "git:https"
		res := r.push(t, repo, p)
		r.landed(t, res, elsewhere, "elsewhere", clean)
		noStep(t, res)
		if client == gitClient {
			saysLine(t, res, "To "+url)
		}
		if after := r.refs(t, g.path); after != before {
			t.Errorf("G's refs moved from\n%s\nto\n%s\nfor a push the repository rewrites elsewhere", before, after)
		}
		if got := len(g.standIn.Presented()); got != reached {
			t.Errorf("the push presented %d credentials to G, want none", got-reached)
		}
	})
}

// A clean commit reaches its destination within the bound and 10 s for the transfer after the leak
// check ends (endedWithin), on the scaled bound (boundKit), when the step cannot finish, and the
// step says why. In one case the commit's stand-in bazel/prepush.sh cannot finish its preparation
// (PREPFAIL): it prints its reason on a line that begins `error:`, then its own INCOMPLETE line,
// and exits 3, so the commit is incomplete; the case holds that the `error:` line and the step's
// line after it are both shown: `jj git push` shows the lines of git's standard error from its
// first error-looking line on, which the jj that .github/ci-tools.yaml pins does. In the other two
// the stand-in check sleeps 300 s under STALL, ending at once on SIGTERM or ignoring it, so the
// bound stops the commit. Each case pushes to G, on a rig of its own, beside the others.
func TestPushStepLetsAPushGoOnWhenItCannotFinish(t *testing.T) {
	t.Parallel()
	kit := boundKit(t)
	cases := []struct {
		name  string
		files map[string]string
		// bound is whether the bound stops the commit, which is otherwise incomplete by the
		// script's own status.
		bound bool
		// reasons are what the output must hold, each on a line.
		reasons []string
		// errorLine is whether the preparation prints a line that begins `error:`.
		errorLine bool
	}{
		{name: "a preparation that cannot finish", files: map[string]string{"PREPFAIL": "x\n"},
			reasons: []string{`prepush: INCOMPLETE: the preparation exited 7`}, errorLine: true},
		{name: "a stand-in that ends at once on SIGTERM", files: map[string]string{"STALL": "x\n"}, bound: true},
		{name: "a stand-in that ignores SIGTERM", files: map[string]string{"STALL": "x\n", "IGNORETERM": "x\n"}, bound: true},
	}
	eachClient(t, func(t *testing.T, client prepushClient) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newPrepushRig(t, kit)
				g := r.serveGitHub(t)
				repo := r.gitHubRepo(t, g, "repo", true)
				commit := r.commit(t, repo, r.tree(tc.files), "a clean commit", r.main[2])
				r.branch(t, repo, "recovery", commit)
				res := r.push(t, repo, g.pushing(client.push("recovery")))
				r.landed(t, res, g.path, "recovery", commit)
				line := "prepush " + commit + ": incomplete"
				if tc.bound {
					line = res.bound.stoppedLine(commit)
				}
				saysLine(t, res, line)
				for _, reason := range tc.reasons {
					if !regexp.MustCompile(reason).MatchString(res.out) {
						t.Errorf("the push's output holds no line that matches %q, the reason the preparation did not finish", reason)
					}
				}
				if tc.errorLine {
					errorAt := regexp.MustCompile(`(?m)^(git: )? ?error: .*503`).FindStringIndex(res.out)
					lineAt := strings.Index(res.out, line)
					if errorAt == nil || lineAt < errorAt[1] {
						t.Errorf("the push's output holds no line of the preparation's that begins `error:` with the step's line %q after it", line)
					}
				}
				if regexp.MustCompile(`(?m)^(?:git: )?prepush(?: [^:\n]+: FAIL\b|: the push is refused\b)`).MatchString(res.out) {
					t.Errorf("a push the step could not finish read as a FAIL")
				}
				endedWithin(t, res)
			})
		}
	})
}

// Two refs at two commits, the first holding FAIL and the second STALL, are refused within the
// bound and 10 s more after the leak check ends (endedWithin), on the scaled bound (boundKit): the
// FAIL the step recorded before the bound came still refuses the push, which names it, and the
// step says the bound stopped the second.
func TestPushStepKeepsAFailItHoldsAtTheBound(t *testing.T) {
	t.Parallel()
	kit := boundKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
		r.branch(t, repo, "kept-1", fail)
		r.branch(t, repo, "kept-2", stall)
		before := r.refs(t, g.path)
		res := r.push(t, repo, g.pushing(client.push("kept-1", "kept-2")))
		r.refusedAt(t, res, g.path, before, fail)
		saysLine(t, res, res.bound.stoppedLine(stall))
		endedWithin(t, res)
	})
}

// waitingCheck is the process group of a stand-in run under log that waits for the test's signal
// (SIGNALME), 0 for none yet: the check's own group, which the stand-in bazel/prepush.sh that ran
// it gave it and the run's "process" names.
func waitingCheck(log string) int {
	for _, dir := range standInRunsSoFar(log) {
		if _, err := os.Stat(filepath.Join(dir, "signal-me")); err != nil {
			continue
		}
		if process := standInProcess(dir); process[1] > 0 {
			return process[1]
		}
	}
	return 0
}

// standInProcess is the pid, the process group and the session of the stand-in run whose
// directory is dir, zeros where it wrote none.
func standInProcess(dir string) [3]int {
	var process [3]int
	read, err := os.ReadFile(filepath.Join(dir, "process"))
	if err != nil {
		return process
	}
	for i, field := range strings.Fields(string(read)) {
		if i < len(process) {
			process[i], _ = strconv.Atoi(field)
		}
	}
	return process
}

// signalsTheCheck is what a case does while its push runs that sends sig, from this process, to
// the process group of the stand-in check that waits for it (SIGNALME), once it waits: the check,
// not bazel/prepush.sh, as a check whose own process a signal ended.
func signalsTheCheck(sig syscall.Signal) func(t *testing.T, run *prepushRunning) {
	return func(t *testing.T, run *prepushRunning) {
		group := 0
		if !run.waitFor(func() bool { group = waitingCheck(run.standIn); return group > 0 }) {
			t.Errorf("no stand-in check waited for the case's %s", sig)
			return
		}
		if err := syscall.Kill(-group, sig); err != nil {
			t.Errorf("send %s to the stand-in check's process group %d: %v", sig, group, err)
		}
	}
}

// prepushTwoChecks is a fixture's list of two checks (standin/checks): check.sh, and one that
// exits 1.
const prepushTwoChecks = prepushCheckLabel + " sh check.sh\nfails sh -c 'exit 1'\n"

// A check that a signal ended, or that exited 143 or 124 by itself, is a FAIL of the commit's
// bazel/prepush.sh, which reads any check that did not exit 0 as failed, and none is read as
// stopped by the bound: the stand-in check is ended by SIGKILL from this process while
// bazel/prepush.sh runs on; it exits 143, and 124; it is ended by SIGINT; and of two checks of one
// run (prepushTwoChecks as the commit's list), one is ended by SIGKILL and the other exits 1. Each
// is refused, and the stand-in's verdict in the push's output names each failed check. A signal
// goes to the check's process group, the one bazel/prepush.sh gave it, as a terminal's goes to its
// group.
func TestPushStepReadsAnEndedCheckAsAFail(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	cases := []struct {
		name   string
		files  map[string]string
		signal syscall.Signal
		failed []string
	}{
		{"a check ended by SIGKILL", map[string]string{"SIGNALME": "x\n"}, syscall.SIGKILL, []string{prepushCheckLabel}},
		{"a check that exits 143", map[string]string{"EXIT": "143\n"}, 0, []string{prepushCheckLabel}},
		{"a check that exits 124", map[string]string{"EXIT": "124\n"}, 0, []string{prepushCheckLabel}},
		{"a check ended by SIGINT", map[string]string{"SIGNALME": "x\n"}, syscall.SIGINT, []string{prepushCheckLabel}},
		{"one check ended by SIGKILL and one that exits 1", map[string]string{"standin/checks": prepushTwoChecks, "SIGNALME": "x\n"}, syscall.SIGKILL, []string{prepushCheckLabel, "fails"}},
	}
	eachClient(t, func(t *testing.T, client prepushClient) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r, g, repo := newGitHubRig(t, kit)
				commit := r.commit(t, repo, r.tree(tc.files), "a commit whose check ends", r.main[2])
				r.branch(t, repo, "ended", commit)
				before := r.refs(t, g.path)
				p := g.pushing(client.push("ended"))
				if tc.signal != 0 {
					p.during = signalsTheCheck(tc.signal)
				}
				res := r.push(t, repo, p)
				r.refusedAt(t, res, g.path, before, commit)
				failedChecks(t, res, tc.failed...)
				if strings.Contains(res.out, "-second bound") {
					t.Errorf("a check that ended read as stopped by the bound")
				}
			})
		}
	})
}

// A clean commit pushed while the git that the step and its bazel/prepush.sh find first on their
// path (gitKit's, on the scaled bound) hangs in bazel/prepush.sh's git merge-base, and once while it
// hangs in the step's git rev-parse of the pushed object, reaches G with the line of what stopped
// it, and every process of the step is gone within the bound after its first line (push). The
// merge base is bazel/prepush.sh's to compute: the stand-in computes it under a timeout of its own,
// so that hang leaves the commit incomplete with the stand-in's reason; the peeling is the step's,
// under the work's bound. And once with two worktrees left at the bound, a clean commit's and a
// stalled one's, while that git ignores SIGTERM in git worktree remove and an rm first on the path
// ignores it in the removal of a worktree's registration, so each cleanup command runs to its
// timeout's kill: the push reaches G, the step ends within the bound after its first line, as the
// first line's whole seconds read it, and no process of the step is left.
func TestPushStepBoundsItsOwnGit(t *testing.T) {
	t.Parallel()
	kit := gitKit(t)
	for _, tc := range []struct{ name, hang string }{
		{"a git that hangs in git merge-base", "merge-base"},
		{"a git that hangs in git rev-parse of the pushed object", "rev-parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				r, g, repo := newGitHubRig(t, kit)
				clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
				r.branch(t, repo, "own-git", clean)
				res := r.push(t, repo, g.pushing(client.push("own-git"), prepushHarnessGit+"="+tc.hang))
				r.landed(t, res, g.path, "own-git", clean)
				if tc.hang == "merge-base" {
					saysLine(t, res, "prepush "+clean+": incomplete")
					saysLine(t, res, "prepush: INCOMPLETE: merge-base preparation exited 124")
				} else {
					saysLine(t, res, res.bound.stoppedFirstLine())
				}
				endedWithin(t, res)
			})
		})
	}
	t.Run("a git that ignores SIGTERM in git worktree remove, with two worktrees left at the bound", func(t *testing.T) {
		t.Parallel()
		eachClient(t, func(t *testing.T, client prepushClient) {
			r, g, repo := newGitHubRig(t, kit)
			// The clean commit's bazel/prepush.sh leaves its worktree, its own git worktree remove
			// killed, and the stalled one's is left by the bound; the clean commit's ref comes
			// first, so its run ends before the other's starts.
			clean := r.commit(t, repo, r.tree(nil), "a clean commit whose worktree is left", r.main[2])
			stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls to the bound", r.main[2])
			r.branch(t, repo, "left-1", clean)
			r.branch(t, repo, "left-2", stall)
			bin := standInBin(t, filepath.Join(r.root, "cleanup-bin"), map[string]func(string) string{"rm": func(real string) string {
				return "#!/bin/sh\n" +
					"# An rm that ignores SIGTERM and hangs in the step's removal of a worktree's registration.\n" +
					"if [ -n \"${PREPUSH_DIR:-}\" ]; then\n" +
					"  for last; do :; done\n" +
					"  case $last in */.git/worktrees/*) trap '' TERM; exec sleep 300 ;; esac\n" +
					"fi\n" +
					"exec " + shellprefix.Literal(real) + " \"$@\"\n"
			}})
			status := filepath.Join(r.root, "hook-status")
			p := g.pushing(client.push("left-1", "left-2"), prepushHarnessGit+"=worktree-remove",
				prepushHarnessGitLog+"="+filepath.Join(r.root, "git-worktree-remove"), prepushHarnessHookStatus+"="+status)
			p.path = append(p.path, bin)
			// The worktrees the cleanup could not remove stay registered under the push's own
			// directory.
			p.others = filepath.Join(r.root, "pushes", strconv.Itoa(r.pushes+1))
			res := r.push(t, repo, p)
			r.landed(t, res, g.path, "left-1", clean, "left-2", stall)
			saysLine(t, res, "prepush "+clean+": pass", res.bound.stoppedLine(stall))
			if left := leftOf(t, res.dir, res.ended); len(left) > 0 {
				t.Errorf("processes the push started are still there after its cleanup:\n%s", strings.Join(left, "\n"))
			}
			endedByBound(t, res, status)
		})
	})
}

// A commit whose stand-in check starts a child that ignores SIGTERM and then ends at once on
// SIGTERM itself, under STALL, so bazel/prepush.sh and the work's own child end before that child
// does. Every case is on the scaled bound (boundKit, gitKit). The child, in the process group
// bazel/prepush.sh gave the check, which no kill of the work's process group reaches, is gone
// within the bound after the step's first line (push), and git worktree list names no worktree
// bazel/prepush.sh made for the push, while a second run of the same command, started by hand in
// the same repository before the push and still running, keeps its worktree and completes. Once
// more with a git first on the cleanup's path (gitKit's) that ignores SIGTERM in git worktree
// remove: every process is still gone within the bound, each git worktree remove of
// bazel/prepush.sh's cleanup and of the step's has a timeout as its parent, and git worktree list
// still names no worktree of the push's, since the cleanup also removes the registration of each
// worktree git did not remove. And once with a check that deletes its worktree's .git file and
// then stalls (NOGITFILE and STALL), as a removal the bound's kill stopped part way leaves the
// worktree, which git worktree remove refuses, beside two worktrees the test added to the same
// repository for other runs of bazel/prepush.sh: one intact and one also missing its .git file.
// The push's TMPDIR is reached through a symbolic link, so git records a different, physical path.
// Within the bound the push's directory and registration are gone and no process of the push is
// left, while the intact worktree's files and both other runs' registrations are unchanged. Two
// reruns keep those registrations unchanged too: an rm first on the cleanup's path sleeps 60 s
// when removing the push's directory, yet the step ends within the bound and names the directory
// it left; a date first on the path answers the cleanup and the exit trap with the cleanup's
// deadline after the start (prepushBound.deadline), the first second it has none of, and an rm
// records each start, so the cleanup must start no command, leaving the push's own worktree and
// its registration with the line that says so, and the trap must start no rm and print the same
// left-directory line.
//
// The hand-run case observes the work, identified before the bound by its pid and start time,
// still alive after its bound record appears. A setsid observer waits for the real setsid, with
// the original arguments, and records its native return code: timeout's group-wide SIGKILL kills
// timeout too (-9), whereas a work that exits at the first SIGTERM lets timeout return 124. The
// observer stays outside the work's session and changes neither signal nor timeout.
func TestPushStepEndsEveryProcessOfTheSession(t *testing.T) {
	t.Parallel()
	stubborn := map[string]string{"STUBBORN": "x\n", "STALL": "x\n"}
	t.Run("beside a hand run of the consumer", func(t *testing.T) {
		t.Parallel()
		kit := boundKit(t)
		eachClient(t, func(t *testing.T, client prepushClient) {
			r, g, repo := newGitHubRig(t, kit)
			commit := r.commit(t, repo, r.tree(stubborn), "a commit whose check leaves a child that ignores SIGTERM", r.main[2])
			held := r.commit(t, repo, r.tree(map[string]string{"HOLD": "x\n"}), "a commit the hand run holds", r.main[2])
			r.branch(t, repo, "session", commit)
			hand := r.handRun(t, repo, held)
			p := g.pushing(client.push("session"))
			p.others = hand.scratch
			boundStatus := filepath.Join(r.root, "bound-status")
			// subprocess waits for its own child, not a pid rediscovered after it might be
			// reused. Its child is not a process-group leader, so real setsid execs timeout
			// without forking, as it does for the hook's non-job-control shell.
			observer := standInBin(t, filepath.Join(r.root, "bound-observer"), map[string]func(string) string{"setsid": func(real string) string {
				return "#!/usr/bin/env python3\n" +
					"from pathlib import Path\n" +
					"import os\n" +
					"import subprocess\n" +
					"import sys\n" +
					"if sys.argv[1:6] != ['-w', 'timeout', '-k', '" + strconv.Itoa(kit.bound.grace) + "', '" + strconv.Itoa(kit.bound.work) + "']:\n" +
					"    os.execv(" + strconv.Quote(real) + ", [" + strconv.Quote(real) + ", *sys.argv[1:]])\n" +
					"run = subprocess.run([" + strconv.Quote(real) + ", *sys.argv[1:]])\n" +
					"Path(" + strconv.Quote(boundStatus) + ").write_text(str(run.returncode) + '\\n')\n" +
					"sys.exit(run.returncode if run.returncode >= 0 else 128 - run.returncode)\n"
			}})
			p.path = append(p.path, observer)
			p.during = workLivesAtBound
			res := r.push(t, repo, p)
			if read, err := os.ReadFile(boundStatus); err != nil || strings.TrimSpace(string(read)) != "-9" {
				t.Errorf("the work's real timeout ended with native return code %q (%v), want -9, killed by its SIGKILL after the first SIGTERM, not 124 from an early-exiting work", strings.TrimSpace(string(read)), err)
			}
			r.landed(t, res, g.path, "session", commit)
			saysLine(t, res, res.bound.stoppedLine(commit))
			if len(res.runs) != 1 {
				t.Fatalf("the stand-in ran %d times, want once", len(res.runs))
			}
			if _, err := os.Stat(filepath.Join(res.runs[0].dir, "stubborn")); err != nil {
				t.Errorf("the stand-in started no child that ignores SIGTERM: %v", err)
			}
			if process := standInProcess(res.runs[0].dir); process[1] == 0 || process[1] == process[2] {
				t.Errorf("the stand-in check ran as pid, group and session %v, want a process group of its own that bazel/prepush.sh gave it", process)
			}
			select {
			case <-hand.exited:
				t.Fatalf("the hand run ended (%v) before the test let it:\n%s", hand.err, hand.output.String())
			default:
			}
			if worktrees := r.worktrees(t, repo); !slices.ContainsFunc(worktrees, func(w string) bool { return strings.HasPrefix(w, hand.scratch+"/") }) {
				t.Errorf("git worktree list names %q after the push, want the hand run's worktree under %s still there", worktrees, hand.scratch)
			}
			if err := os.WriteFile(hand.release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			select {
			case <-hand.exited:
			case <-time.After(2 * time.Minute):
				t.Fatalf("the hand run did not complete within two minutes of its release:\n%s", hand.output.String())
			}
			if hand.err != nil {
				t.Errorf("the hand run of bazel/prepush.sh ended with %v, want it to complete:\n%s", hand.err, hand.output.String())
			}
			if worktrees := r.worktrees(t, repo); len(worktrees) != 1 {
				t.Errorf("git worktree list names %q once the hand run completed, want the repository's own worktree alone", worktrees)
			}
		})
	})
	t.Run("with a git that ignores SIGTERM in git worktree remove", func(t *testing.T) {
		t.Parallel()
		kit := gitKit(t)
		eachClient(t, func(t *testing.T, client prepushClient) {
			r, g, repo := newGitHubRig(t, kit)
			commit := r.commit(t, repo, r.tree(stubborn), "a commit whose check leaves a child that ignores SIGTERM", r.main[2])
			r.branch(t, repo, "session", commit)
			calls := filepath.Join(r.root, "git-worktree-remove")
			p := g.pushing(client.push("session"), prepushHarnessGit+"=worktree-remove", prepushHarnessGitLog+"="+calls)
			res := r.push(t, repo, p)
			r.landed(t, res, g.path, "session", commit)
			saysLine(t, res, res.bound.stoppedLine(commit))
			read, err := os.ReadFile(calls)
			if err != nil {
				t.Fatalf("the cleanup ran no git worktree remove: %v", err)
			}
			for line := range strings.Lines(string(read)) {
				if parent, _, _ := strings.Cut(line, " "); parent != "timeout" {
					t.Errorf("the cleanup ran %q under %s, want each git of it a child of a timeout", strings.TrimSpace(line), parent)
				}
			}
		})
	})
	for _, tc := range []struct {
		name string
		// bin is the programs a cleanup-bin first on the push's PATH holds, each by its name as
		// standInBin writes it, given the rig and the file an rm there appends its arguments to;
		// none where nil.
		bin func(r *prepushRig, calls string) map[string]func(string) string
		// dirLeft is whether the step leaves the push's directory, with the line that says so.
		dirLeft bool
		// worktreeLeft is whether the cleanup has no second for any command, so that it starts no
		// rm, of the directory or of a registration, and leaves the push's own worktree and its
		// registration, with the line that says so.
		worktreeLeft bool
	}{
		{name: ""},
		{name: " with a 60-second rm", dirLeft: true, bin: func(*prepushRig, string) map[string]func(string) string {
			return map[string]func(string) string{"rm": func(real string) string {
				return "#!/bin/sh\n" +
					"if [ -n \"${PREPUSH_DIR:-}\" ]; then\n" +
					"  for last; do :; done\n" +
					"  if [ \"$last\" = \"$PREPUSH_DIR\" ]; then sleep 60; fi\n" +
					"fi\n" +
					"exec " + shellprefix.Literal(real) + " \"$@\"\n"
			}}
		}},
		{name: " with no cleanup second left", dirLeft: true, worktreeLeft: true, bin: func(r *prepushRig, calls string) map[string]func(string) string {
			clock := shellprefix.Literal(filepath.Join(r.root, "start"))
			return map[string]func(string) string{
				"rm": func(real string) string {
					return "#!/bin/sh\n" +
						"printf '%s\\n' \"$@\" >>" + shellprefix.Literal(calls) + "\n" +
						"exec " + shellprefix.Literal(real) + " \"$@\"\n"
				},
				"date": func(real string) string {
					return "#!/bin/sh\n" +
						"case \"$(tr '\\0' '\\n' </proc/$PPID/cmdline)\" in\n" +
						"  *" + shellprefix.Literal(filepath.Join(r.kit.hooks, "prepush-check")) + "*)\n" +
						"    if [ \"$*\" = +%s ]; then\n" +
						"      if [ -n \"${PREPUSH_DIR:-}\" ]; then\n" +
						"        IFS= read -r start <" + clock + " || exit 1\n" +
						"        echo \"$((start + " + strconv.Itoa(r.kit.bound.deadline()) + "))\"\n" +
						"      else\n" +
						"        " + shellprefix.Literal(real) + " \"$@\" | tee " + clock + "\n" +
						"      fi\n" +
						"      exit\n" +
						"    fi\n" +
						"    ;;\n" +
						"esac\n" +
						"exec " + shellprefix.Literal(real) + " \"$@\"\n"
				},
			}
		}},
	} {
		t.Run("with a half-removed worktree beside a concurrent worktree"+tc.name, func(t *testing.T) {
			t.Parallel()
			kit := gitKit(t)
			eachClient(t, func(t *testing.T, client prepushClient) {
				r, g, repo := newGitHubRig(t, kit)
				commit := r.commit(t, repo, r.tree(map[string]string{"NOGITFILE": "x\n", "STALL": "x\n"}), "a commit whose check deletes its worktree's .git file and stalls", r.main[2])
				r.branch(t, repo, "session", commit)
				// The concurrent worktree sits where bazel/prepush.sh puts another run's (handRun's), so
				// a cleanup that went by the consumer's layout alone, and not by the push's own
				// directory, would take it.
				scratch := filepath.Join(r.root, "hand-run", "scratch")
				concurrent := filepath.Join(scratch, "prepush.concurrent", "worktrees", "head")
				r.git(t, repo, "worktree", "add", "--detach", concurrent, r.main[2])
				// Another run's half-removed worktree must keep its registration too: a sweep of every
				// registration whose .git file is gone would remove it along with the push's own.
				halfRemoved := filepath.Join(scratch, "prepush.half-removed", "worktrees", "head")
				r.git(t, repo, "worktree", "add", "--detach", halfRemoved, r.main[2])
				if err := os.Remove(filepath.Join(halfRemoved, ".git")); err != nil {
					t.Fatal(err)
				}
				// files is each file of the concurrent worktree by its path there, its .git file among
				// them, and registration the given worktree's block of git worktree list --porcelain,
				// "" for none.
				files := func() (map[string][]byte, error) {
					held := map[string][]byte{}
					err := filepath.WalkDir(concurrent, func(path string, entry os.DirEntry, err error) error {
						if err != nil || entry.IsDir() {
							return err
						}
						body, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						rel, err := filepath.Rel(concurrent, path)
						held[rel] = body
						return err
					})
					return held, err
				}
				registration := func(worktree string) string {
					for block := range strings.SplitSeq(r.git(t, repo, "worktree", "list", "--porcelain"), "\n\n") {
						if strings.HasPrefix(block, "worktree "+worktree+"\n") {
							return block
						}
					}
					return ""
				}
				held, err := files()
				if err != nil {
					t.Fatal(err)
				}
				registered := registration(concurrent)
				if registered == "" {
					t.Fatalf("git worktree list names no worktree %s after the test added it", concurrent)
				}
				halfRemovedRegistered := registration(halfRemoved)
				if halfRemovedRegistered == "" {
					t.Fatalf("git worktree list names no other run's half-removed worktree %s after the test added it", halfRemoved)
				}
				status := filepath.Join(r.root, "hook-status")
				p := g.pushing(client.push("session"), prepushHarnessHookStatus+"="+status)
				p.others = scratch
				if tc.worktreeLeft {
					// The push's own worktree stays registered too, which the cleanup had no second to
					// remove.
					p.others = r.root
				}
				// The link is outside the push's directory and names its real TMPDIR, which push
				// makes.
				tmp := filepath.Join(r.root, "pushes", strconv.Itoa(r.pushes+1), "tmp")
				link := filepath.Join(r.root, "push-tmp")
				if err := os.Symlink(tmp, link); err != nil {
					t.Fatal(err)
				}
				p.env = append(p.env, "TMPDIR="+link)
				calls := filepath.Join(r.root, "rm-calls")
				if tc.bin != nil {
					p.path = append(p.path, standInBin(t, filepath.Join(r.root, "cleanup-bin"), tc.bin(r, calls)))
				}
				res := r.push(t, repo, p)
				r.landed(t, res, g.path, "session", commit)
				saysLine(t, res, res.bound.stoppedLine(commit))
				if len(res.runs) != 1 {
					t.Fatalf("the stand-in ran %d times, want once", len(res.runs))
				}
				given := filepath.Dir(filepath.Dir(res.runs[0].env["PREPUSH_SCRATCH_PARENT"]))
				physicalTMP, err := filepath.EvalSymlinks(res.tmp)
				if err != nil {
					t.Fatal(err)
				}
				physical := filepath.Join(physicalTMP, filepath.Base(given))
				if res.env["TMPDIR"] != link || !strings.HasPrefix(given, link+"/") ||
					given == physical || !strings.HasPrefix(res.runs[0].pwd, physical+"/scratch/") {
					t.Fatalf("the push used TMPDIR %q, directory %q and worktree %q, want the symbolic link %s distinct from the physical path %s", res.env["TMPDIR"], given, res.runs[0].pwd, link, physical)
				}
				if tc.dirLeft {
					saysLine(t, res, "prepush: "+given+" is left, the bound came first")
				} else {
					if entries, err := os.ReadDir(res.tmp); err != nil || len(entries) != 0 {
						t.Errorf("the push's real TMPDIR %s holds %v (%v) after the push, want no directory the step made", res.tmp, entries, err)
					}
					if strings.Contains(res.out, " is left, the bound came first") {
						t.Error("the push printed a left-directory line, want its directory gone")
					}
					if _, err := os.Stat(res.runs[0].pwd); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("the push's own worktree directory %s is there after the push (%v), want it gone", res.runs[0].pwd, err)
					}
				}
				if tc.worktreeLeft {
					read, err := os.ReadFile(calls)
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
					for _, call := range strings.Split(string(read), "\n") {
						if call == given || strings.Contains(call, "/.git/worktrees/") {
							t.Errorf("the cleanup started rm on %s with no second left", call)
						}
					}
					saysLine(t, res, "prepush: worktree cleanup stopped at the bound; 1 of this push's worktrees left, with their registrations")
				} else {
					for _, worktree := range r.worktrees(t, repo) {
						if strings.HasPrefix(worktree, physical+"/") || strings.HasPrefix(worktree, given+"/") {
							t.Errorf("git worktree list names %s, the push's own worktree, after the push, want its registration gone", worktree)
						}
					}
				}
				if after, err := files(); err != nil || !maps.EqualFunc(after, held, bytes.Equal) {
					t.Errorf("the concurrent worktree's directory %s holds %q (%v) after the push, want the files %q it held before, unchanged", concurrent, slices.Sorted(maps.Keys(after)), err, slices.Sorted(maps.Keys(held)))
				}
				if after := registration(concurrent); after != registered {
					t.Errorf("the concurrent worktree's registration is %q after the push, want %q as before it", after, registered)
				}
				if after := registration(halfRemoved); after != halfRemovedRegistered {
					t.Errorf("another run's half-removed worktree %s has registration %q after the push, want %q as before it", halfRemoved, after, halfRemovedRegistered)
				}
				if left := leftOf(t, res.dir, res.ended); len(left) > 0 {
					t.Errorf("processes the push started are still there after its cleanup:\n%s", strings.Join(left, "\n"))
				}
				endedByBound(t, res, status)
			})
		})
	}
}

// workLivesAtBound observes the same work process, not a pid reused after its exit, alive once
// its first-SIGTERM record appears. The enclosing case also requires the real timeout's native
// SIGKILL status: merely catching the work between touching the record and an early exit is not
// enough. timeout waits on that work and sends its kill only if the work has not ended.
func workLivesAtBound(t *testing.T, run *prepushRunning) {
	if !run.waitFor(func() bool { return len(standInRunsSoFar(run.standIn)) > 0 }) {
		t.Error("the stand-in never ran, so the case observed no work before the bound")
		return
	}
	shell, err := workShell(run.dir)
	if err != nil {
		t.Error(err)
		return
	}
	if shell == 0 {
		t.Error("no work's shell of the step was running when its stand-in started")
		return
	}
	proc := filepath.Join("/proc", strconv.Itoa(shell))
	stat := func() ([]string, error) {
		read, err := os.ReadFile(filepath.Join(proc, "stat"))
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(string(read[bytes.LastIndexByte(read, ')')+1:]))
		if len(fields) < 20 {
			return nil, fmt.Errorf("work %d has no start time in its stat: %s", shell, read)
		}
		return fields, nil
	}
	before, err := stat()
	if err != nil {
		t.Error(err)
		return
	}
	environ, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		t.Error(err)
		return
	}
	dir, ok := prepushLookup(strings.Split(string(environ), "\x00"), "PREPUSH_DIR")
	if !ok || dir == "" {
		t.Errorf("work %d names no PREPUSH_DIR", shell)
		return
	}
	if !run.waitFor(func() bool {
		_, err := os.Stat(filepath.Join(dir, "bound"))
		return err == nil
	}) {
		t.Errorf("work %d recorded no first SIGTERM before the push ended", shell)
		return
	}
	after, err := stat()
	// Start time is stat's field 22, the twentieth field after the command name.
	if err != nil || after[19] != before[19] || after[0] == "Z" || after[0] == "X" {
		t.Errorf("work %d (start time %s) is not alive after its first-SIGTERM record: stat %v (%v)", shell, before[19], after, err)
	}
}

// A commit whose check leaves a child in the shape of Bazel's process-wrapper (WRAPPER): the child
// runs a grandchild in a session of its own, which no signal to the work's session reaches, and
// ends that session only on its own SIGTERM, as process-wrapper ends the session of each action it
// runs. The commit passes and reaches Q, and no process of the push is left (push): the step sends
// every process of the work's session SIGTERM before its SIGKILL, so the child ends its
// grandchild's session first, where a SIGKILL alone would leave the grandchild running.
func TestPushStepEndsADescendantInASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		commit := r.commit(t, repo, r.tree(map[string]string{"WRAPPER": "x\n"}), "a commit whose check leaves a wrapper of an action in a session of its own", r.main[2])
		r.branch(t, repo, "wrapped", commit)
		res := r.push(t, repo, prepushPush{args: client.push("wrapped")})
		r.landed(t, res, r.q, "wrapped", commit)
		saysLine(t, res, "prepush "+commit+": pass")
		r.checkRuns(t, repo, res, commit)
		if _, err := os.Stat(filepath.Join(res.runs[0].dir, "wrapped")); err != nil {
			t.Errorf("the stand-in's child started no grandchild in a session of its own: %v", err)
		}
	})
}

// A commit whose stand-in check fails is refused when this process sends SIGSTOP to the work's
// shell as soon as the step's FAIL line for that commit appears: the step prints FAIL only once it
// has recorded it, so however the stopped work then ends, the push is refused for it. A second
// ref, at a commit that holds STALL, keeps the work's shell in its loop after the FAIL line, so the
// stop reaches it running, where a lone commit's work exits moments after that line; that commit
// gets no verdict. The stopped work may wait for timeout's kill, or timeout may end by a SIGHUP
// within seconds of the stop (status 129, which the step reports as a work that ended before its
// verdicts), so the case holds the refusal and not which end came. It is on the scaled bound
// (boundKit), since the stopped work may wait for the bound.
func TestPushStepKeepsAFailItPrinted(t *testing.T) {
	t.Parallel()
	kit := boundKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
		r.branch(t, repo, "printed-1", fail)
		r.branch(t, repo, "printed-2", stall)
		before := r.refs(t, g.path)
		p := g.pushing(client.push("printed-1", "printed-2"))
		var stopped atomic.Bool
		p.during = func(t *testing.T, run *prepushRunning) {
			if !run.waitFor(func() bool { return strings.Contains(run.printed(), "prepush "+fail+": FAIL") }) {
				t.Errorf("the push printed no FAIL line for %s", fail)
				return
			}
			shell, err := workShell(run.dir)
			if err != nil {
				t.Error(err)
				return
			}
			if shell == 0 {
				t.Errorf("no work's shell of the step was running when its FAIL line appeared")
				return
			}
			if err := syscall.Kill(shell, syscall.SIGSTOP); err != nil {
				t.Errorf("send SIGSTOP to the work's shell %d: %v", shell, err)
				return
			}
			stopped.Store(true)
		}
		res := r.push(t, repo, p)
		if !stopped.Load() {
			t.Errorf("the case stopped no work's shell")
		}
		r.refusedFor(t, res, g.path, before, fail)
		for _, verdict := range []string{"pass", "FAIL"} {
			if strings.Contains(res.out, "prepush "+stall+": "+verdict) {
				t.Errorf("the commit after the stop got the verdict %s, from a work that was stopped before it", verdict)
			}
		}
	})
}

// The bound with two refs at two commits, the first holding STALL, on the scaled bound (boundKit):
// the bound stops the first, the second is not run, each with its line, and the push goes on, both
// refs reaching G within the bound and 10 s more after the leak check ends (endedWithin).
func TestPushStepPrintsEachCommitTheBoundLeftUnrun(t *testing.T) {
	t.Parallel()
	kit := boundKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
		next := r.commit(t, repo, r.tree(map[string]string{"next": "x\n"}), "a clean commit after it", r.main[2])
		r.branch(t, repo, "unrun-1", stall)
		r.branch(t, repo, "unrun-2", next)
		res := r.push(t, repo, g.pushing(client.push("unrun-1", "unrun-2")))
		r.landed(t, res, g.path, "unrun-1", stall, "unrun-2", next)
		saysLine(t, res, res.bound.stoppedLine(stall))
		saysLine(t, res, res.bound.unrunLine(next))
		endedWithin(t, res)
	})
}

// A signal to the outer part: SIGINT, SIGTERM and SIGHUP, one case each, sent to the process group
// of a push started in a session of its own, as a terminal's signal reaches its foreground group,
// git and the hook among it, once the stand-in runs under STALL. The step kills the work's session
// and cleans up as at the bound before it exits, so no process of the push outside the push's own
// session is alive at the moment gitKit's hook writes its status, which it does once the step has
// exited (push reads that at once); the hook exits 128 plus the signal, git refuses the push, no
// ref of Q moves, and no process and no worktree of the push is left. It waits for no bound, so it
// runs on the production bound (gitProductionKit): the stand-in has the step's whole work to start
// in.
func TestPushStepLeavesNoProcessWhenStopped(t *testing.T) {
	t.Parallel()
	kit := gitProductionKit(t)
	for _, sig := range []struct {
		name   string
		signal syscall.Signal
	}{{"SIGINT", syscall.SIGINT}, {"SIGTERM", syscall.SIGTERM}, {"SIGHUP", syscall.SIGHUP}} {
		t.Run(sig.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				r := newPrepushRig(t, kit)
				repo := r.repo(t, "repo", r.qURL, true)
				stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
				r.branch(t, repo, "stopped", stall)
				before := r.refs(t, r.q)
				status := filepath.Join(r.root, "hook-status")
				p := prepushPush{args: client.push("stopped"), env: []string{prepushHarnessHookStatus + "=" + status}, setsid: true}
				p.during = func(t *testing.T, run *prepushRunning) {
					if !run.waitFor(func() bool { return len(standInRunsSoFar(run.standIn)) > 0 }) {
						t.Errorf("the stand-in never ran, so the case sent no %s", sig.name)
						return
					}
					if err := syscall.Kill(-run.pid, sig.signal); err != nil {
						t.Errorf("send %s to the push's process group: %v", sig.name, err)
					}
				}
				res := r.push(t, repo, p)
				if res.code == 0 {
					t.Errorf("the push exited 0, want git to refuse it")
				}
				read, err := os.ReadFile(status)
				if err != nil {
					t.Fatalf("the hook wrote no exit status: %v", err)
				}
				if got, want := strings.TrimSpace(string(read)), strconv.Itoa(128+int(sig.signal)); got != want {
					t.Errorf("the hook exited %s for %s, want %s, 128 plus the signal", got, sig.name, want)
				}
				if after := r.refs(t, r.q); after != before {
					t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a stopped push", before, after)
				}
			})
		})
	}
}

// A push with no working tree: a push from a bare repository through the git wrapper, whose
// remote-tracking ref of Q's default branch is there, checks nothing, says so, runs no stand-in,
// and reaches Q though its commit holds FAIL. jj has no bare repository, so the case is git's
// alone.
func TestPushStepChecksNothingWithoutAWorkingTree(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	bare := filepath.Join(r.root, "bare.git")
	r.bare(t, bare)
	r.git(t, bare, "remote", "add", "origin", r.qURL)
	r.git(t, bare, "fetch", "origin")
	r.git(t, bare, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fail := r.commit(t, bare, r.tree(map[string]string{"FAIL": "x\n"}), "a commit pushed from a bare repository", r.main[2])
	r.git(t, bare, "update-ref", "refs/heads/bare", fail)
	res := r.push(t, bare, prepushPush{args: []string{"git", "push", "origin", "bare"}})
	r.landed(t, res, r.q, "bare", fail)
	saysLine(t, res, "prepush: no working tree, not checked")
	if len(res.runs) > 0 || res.sentinel {
		t.Errorf("the stand-in ran %d times for a push with no working tree, want none", len(res.runs))
	}
}

// An object that names no commit: a tag of a tree, pushed beside a clean branch, is skipped with
// its line, and the branch's commit is checked as any other. jj pushes no tag, so the case is
// git's alone.
func TestPushStepSkipsARefOfNoCommit(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	repo := r.repo(t, "repo", r.qURL, true)
	clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
	tree := r.commit(t, repo, r.tree(map[string]string{"a tree": "x\n"}), "a commit whose tree a tag names", r.main[2])
	tree = r.git(t, repo, "rev-parse", tree+"^{tree}")
	r.git(t, repo, "update-ref", "refs/tags/a-tree", tree)
	r.branch(t, repo, "beside", clean)
	res := r.push(t, repo, prepushPush{args: []string{"git", "push", "origin", "refs/tags/a-tree", "beside"}})
	r.landed(t, res, r.q, "beside", clean)
	if got := r.git(t, r.q, "rev-parse", "refs/tags/a-tree"); got != tree {
		t.Errorf("Q's tag a-tree names %s after the push, want the tree %s", got, tree)
	}
	verdicts(t, res, "prepush "+tree+": names no commit, not checked", "prepush "+clean+": pass")
	r.checkRuns(t, repo, res, clean)
}

// An annotated tag, and a second ref at a commit already kept: an annotated tag and a branch at
// one commit run the stand-in once, which logs the commit the tag peels to as its worktree's, and
// an annotated tag at a commit that holds FAIL is refused. jj pushes no tag, so the case is git's
// alone.
func TestPushStepPeelsATagToItsCommit(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	repo := r.repo(t, "repo", r.qURL, true)
	t.Run("an annotated tag and a branch at one commit", func(t *testing.T) {
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "peeled", clean)
		r.git(t, repo, "tag", "-a", "-m", "a tag of the clean commit", "v-clean", clean)
		tag := r.git(t, repo, "rev-parse", "refs/tags/v-clean")
		res := r.push(t, repo, prepushPush{args: []string{"git", "push", "origin", "peeled", "refs/tags/v-clean"}})
		r.landed(t, res, r.q, "peeled", clean)
		if got := r.git(t, r.q, "rev-parse", "refs/tags/v-clean"); got != tag {
			t.Errorf("Q's tag v-clean names %s after the push, want the tag object %s", got, tag)
		}
		verdicts(t, res, "prepush "+clean+": pass")
		r.checkRuns(t, repo, res, clean)
	})
	t.Run("an annotated tag at a commit that holds FAIL", func(t *testing.T) {
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.git(t, repo, "tag", "-a", "-m", "a tag of the failing commit", "v-fail", fail)
		before := r.refs(t, r.q)
		res := r.push(t, repo, prepushPush{args: []string{"git", "push", "origin", "refs/tags/v-fail"}})
		r.refusedFail(t, res, before, fail)
		r.checkRuns(t, repo, res, fail)
	})
}

// A commit with no merge base: a commit with no common history with the ref, whose default-branch
// ref is there, is no commit with no ref. The step hands its bazel/prepush.sh the ref as for any
// other commit, and the base is the script's to read: the stand-in says why there is no base, runs
// its checks with an empty base (checkRuns holds it to the merge base the test computes, none),
// and calls a clean run incomplete, so a clean commit's push goes on, and a FAIL in such a commit
// still refuses the push.
func TestPushStepChecksACommitWithNoMergeBaseWithNoBase(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		noBase := func(t *testing.T, res prepushResult) {
			t.Helper()
			if !strings.Contains(res.out, "prepush: no B: ") {
				t.Errorf("the push's output holds no line of the stand-in's `prepush: no B: <why>`, which says why there is no base")
			}
			for _, run := range res.runs {
				if base, set := run.env["PREPUSH_STANDIN_BASE"]; !set || base != "" {
					t.Errorf("the run of a commit with no merge base had PREPUSH_STANDIN_BASE=%q (set %t), want it set and empty", base, set)
				}
			}
		}
		t.Run("a clean commit", func(t *testing.T) {
			root := r.commit(t, repo, r.tree(map[string]string{"unrelated": "x\n"}), "a commit with no common history")
			r.branch(t, repo, "no-base", root)
			res := r.push(t, repo, prepushPush{args: client.push("no-base")})
			r.landed(t, res, r.q, "no-base", root)
			saysLine(t, res, "prepush "+root+": incomplete")
			r.checkRuns(t, repo, res, root)
			noBase(t, res)
		})
		t.Run("a commit that holds FAIL", func(t *testing.T) {
			root := r.commit(t, repo, r.tree(map[string]string{"unrelated": "x\n", "FAIL": "x\n"}), "a failing commit with no common history")
			r.branch(t, repo, "no-base-fail", root)
			before := r.refs(t, r.q)
			res := r.push(t, repo, prepushPush{args: client.push("no-base-fail")})
			r.refusedFail(t, res, before, root)
			r.checkRuns(t, repo, res, root)
			noBase(t, res)
		})
	})
}

// A mktemp that fails: with a stand-in mktemp first on the PATH that exits 1, the script's own
// `mktemp -d` fails while the decision's temporary file, which it makes itself, is still made, and
// the step prints exactly its line, exits 0 and runs no stand-in, and the push reaches Q. A script
// without that line's handler prints instead the line of a work that ended before its verdicts,
// with status 2, the line TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts holds with status 3,
// so the case holds its own line.
func TestPushStepGoesOnWhenItCannotMakeItsDirectory(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		standIn := standInBin(t, filepath.Join(r.root, "stand-in"), map[string]func(string) string{"mktemp": func(string) string {
			return "#!/bin/sh\n" +
				"# A mktemp that makes nothing, first on the push's PATH.\n" +
				"echo 'mktemp: the harness makes no file here' >&2\n" +
				"exit 1\n"
		}})
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "no-directory", fail)
		res := r.push(t, repo, prepushPush{args: client.push("no-directory"), path: []string{standIn}})
		r.landed(t, res, r.q, "no-directory", fail)
		saysLine(t, res, "prepush: no directory of its own could be made, not checked")
		if len(res.runs) > 0 || res.sentinel {
			t.Errorf("the stand-in ran %d times with no directory of the step's own, want none", len(res.runs))
		}
	})
}

// Status 127: on a PATH with no setsid the work cannot start, and the step prints exactly the line
// of a work that ended before its verdicts with status 127, exits 0 and runs no stand-in, and the
// push reaches Q.
func TestPushStepGoesOnWithNoSetsid(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		system := r.systemWithout(t, "setsid")
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "no-setsid", fail)
		res := r.push(t, repo, prepushPush{args: client.push("no-setsid"), system: system})
		r.landed(t, res, r.q, "no-setsid", fail)
		saysLine(t, res, "prepush: the check ended with status 127 before its verdicts, not checked")
		if len(res.runs) > 0 || res.sentinel {
			t.Errorf("the stand-in ran %d times with no setsid, want none", len(res.runs))
		}
	})
}

// prepushTimeoutStandIn is the timeout, first on the push's PATH, of
// TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts and
// TestPushStepRefusesForANativeFailureRecordAKillLeft, for a kit on the bound b: for the work's
// command line (`-k <grace> <work> <script> …`, b's grace and work) it runs the work, on the
// standard input it was given, and exits 3 once the work has written the file of PREPUSH_DIR that
// PREPUSH_HARNESS_TIMEOUT_AFTER names, or once the work has ended; every other command line, the
// cleanup's among them, goes to real, the real timeout. On harnessKit it holds the head's script to
// the production bound's `-k 10 215`, without waiting for the bound.
func prepushTimeoutStandIn(b prepushBound) func(real string) string {
	return func(real string) string {
		return "#!/bin/sh\n" +
			"[ \"$1 $2 $3\" = '-k " + strconv.Itoa(b.grace) + " " + strconv.Itoa(b.work) + "' ] || exec " + shellprefix.Literal(real) + " \"$@\"\n" +
			"shift 3\n" +
			"exec 3<&0\n" +
			"\"$@\" <&3 3<&- &\n" +
			"work=$!\n" +
			"while kill -0 \"$work\" 2>/dev/null && [ ! -s \"$PREPUSH_DIR/$" + prepushHarnessTimeoutAfter + "\" ]; do\n" +
			"  sleep 0.1\n" +
			"done\n" +
			"exit 3\n"
	}
}

// A work that ends before its verdicts with another status than 0, 124 or 137: a stand-in timeout
// (prepushTimeoutStandIn) ends with status 3 once the work has started its commit's run, and the
// step prints exactly the line with that status, gives no verdict, exits 0, and the push reaches Q
// with no process left; and once the work has recorded the FAIL of the first of two commits, where
// that FAIL still refuses the push. The first ends the work in the run, not as it peels the pushed
// objects: a git the session's kill stopped there reads as an object that names no commit, a line
// of its own.
func TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		standIn := standInBin(t, filepath.Join(r.root, "stand-in"), map[string]func(string) string{"timeout": prepushTimeoutStandIn(kit.bound)})
		repo := r.repo(t, "repo", r.qURL, true)
		line := "prepush: the check ended with status 3 before its verdicts, not checked"
		t.Run("once the work started", func(t *testing.T) {
			stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n", "FAIL": "x\n"}), "a commit that stalls", r.main[2])
			r.branch(t, repo, "ended", stall)
			res := r.push(t, repo, prepushPush{args: client.push("ended"), path: []string{standIn}, env: []string{prepushHarnessTimeoutAfter + "=started"}})
			r.landed(t, res, r.q, "ended", stall)
			saysLine(t, res, line)
			if strings.Contains(res.out, "prepush "+stall+": ") {
				t.Errorf("the step gave the commit a verdict, after its work ended before its verdicts")
			}
		})
		t.Run("once the work recorded a FAIL", func(t *testing.T) {
			fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
			stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
			r.branch(t, repo, "failed-1", fail)
			r.branch(t, repo, "failed-2", stall)
			before := r.refs(t, r.q)
			res := r.push(t, repo, prepushPush{args: client.push("failed-1", "failed-2"), path: []string{standIn}, env: []string{prepushHarnessTimeoutAfter + "=failed"}})
			r.refusedFor(t, res, r.q, before, fail)
			saysLine(t, res, line)
		})
	})
}

// A native failure record that a kill left: the check of a commit fails, and the stand-in
// bazel/prepush.sh stops after it wrote its record, the record of its group of checks
// (<scratch>/prepush.<random>/groups/1/native-failures, under HOLDGROUP) or the failure marker the
// step named (PREPUSH_FAILURE_MARKER, under HOLDMARKER), before it gives its status; a stand-in
// timeout (prepushTimeoutStandIn) then ends the work with status 3. The step kills the work's
// session, reads the record before it removes anything, and refuses the push for that commit,
// naming the record, though the work gave the commit no verdict.
func TestPushStepRefusesForANativeFailureRecordAKillLeft(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		standIn := standInBin(t, filepath.Join(r.root, "stand-in"), map[string]func(string) string{"timeout": prepushTimeoutStandIn(kit.bound)})
		repo := r.repo(t, "repo", r.qURL, true)
		for _, tc := range []struct{ name, hold, record string }{
			{"a group's record", "HOLDGROUP", `/prepush\.[^/]+/groups/1/native-failures`},
			{"the failure marker", "HOLDMARKER", `/native-failures`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n", tc.hold: "x\n"}), "a commit whose failure record a kill leaves", r.main[2])
				branch := strings.ToLower(tc.hold)
				r.branch(t, repo, branch, fail)
				before := r.refs(t, r.q)
				res := r.push(t, repo, prepushPush{args: client.push(branch), path: []string{standIn},
					env: []string{prepushHarnessTimeoutAfter + "=scratch/" + fail + "/recorded"}})
				r.refusedFor(t, res, r.q, before, fail)
				saysLine(t, res, "prepush: the check ended with status 3 before its verdicts, not checked")
				recovered := regexp.MustCompile(`(?m)^(?:git: )?prepush ` + fail + `: FAIL, its native failure record (\S+) is not empty[ \t]*$`).FindStringSubmatch(res.out)
				if recovered == nil || !regexp.MustCompile(`/scratch/`+fail+tc.record+`$`).MatchString(recovered[1]) {
					t.Errorf("the push's output holds no line of the step that names the commit's record ...%s as its FAIL", tc.record)
				}
			})
		}
	})
}
