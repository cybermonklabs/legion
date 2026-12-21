package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// builtLegionEnv names, to a Bazel run of these tests, the `legion` the target builds for them
// (//packages/daemon/cmd/legion:legion_linked), which legionBuild answers.
const builtLegionEnv = "LEGION_TEST_BUILD_LEGION"

// legionBuildDir is where legionBuild puts the binary: a directory TestMain makes and removes.
var legionBuildDir string

// legionBuildPrepared is legionBuild's go build where startLegionBuild prepared it before the
// first test ran, else nil.
var legionBuildPrepared *exec.Cmd

// legionBuild answers this package's `legion` once for the whole test binary: the binary a caller
// runs, with no test code linked in, which is what clitest and the invocation table drive. Every
// test that runs it only runs it, so one build serves them all. It links legionLinkFlags' values
// alone. Under Bazel it is the build the target names in builtLegionEnv (testbin.Built), whose bytes
// must hold each of those values (linkedValues), so the test runs no go build: its own compiled
// legion's closure from the test's empty Go build cache, 600 to 750 s of a loaded leg. Under go
// test this binary builds it, and a run of the whole package prepares and starts that build before
// its first test (startLegionBuild).
var legionBuild = sync.OnceValues(func() (string, error) {
	if built, named, err := testbin.Built(builtLegionEnv); err != nil {
		return "", err
	} else if named {
		return built, holdsLinkedValues(built)
	}
	binary := filepath.Join(legionBuildDir, "legion")
	build := legionBuildPrepared
	if build == nil {
		dir, err := testcheckout.Find()
		if err != nil {
			return "", err
		}
		if build, err = legionBuildCommand(dir, binary, legionLinkFlags()); err != nil {
			return "", err
		}
	}
	if err := runLegionBuild(build); err != nil {
		return "", err
	}
	return binary, nil
})

// linkedValues are the values legionLinkFlags links, each of which the `legion` Bazel builds for
// these tests must hold in its bytes: its x_defs write them again, since Bazel cannot read a Go
// constant, and a value that drifted from its constant here would give that binary the pod's curl,
// GitHub as the origin of its guards' reads with no credential, role state, push list or step, or
// the product's bounds, again.
var linkedValues = []string{leakguardtest.NoCurl, leakguardtest.NoGitHub, noRoleState, tlsTimeoutStamps, noPrepushList, noPrepushCheck, testDeadlineEnv}

// holdsLinkedValues refuses a `legion` at path whose bytes lack one of linkedValues, naming it.
func holdsLinkedValues(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, value := range linkedValues {
		if !bytes.Contains(data, []byte(value)) {
			return fmt.Errorf("the legion %s names (%s) does not hold %s, a value legionLinkFlags links: write it in that target's x_defs", builtLegionEnv, path, value)
		}
	}
	return nil
}

// startLegionBuild starts legionBuild beside the tests of a run of the whole package and answers
// the wait for it, which the run makes before TestMain removes legionBuildDir. Such a run runs the
// serial tests first, one at a time (cmdTestParallelism), and the parallel tests after them, so a
// build started by the first parallel test that runs the binary would hold the -parallel slot of
// each test that waits for it; started here, it runs while the serial tests do. It reads the
// checkout's directory, the go and nice on PATH, the environment and the link flags here, before
// the first test, since a serial test changes the working directory, PATH or the environment of
// the whole process (legionBuildCommand). A run that names its tests (-test.run) or lists them
// builds when a test first asks, so a run of one test that runs no `legion` builds nothing. A
// build that cannot be prepared here is not started: the first test that asks for it meets the
// same failure. A Bazel run, which names the `legion` it built (builtLegionEnv), starts none.
func startLegionBuild() (wait func()) {
	if os.Getenv(builtLegionEnv) != "" {
		return func() {}
	}
	for _, name := range []string{"test.run", "test.list"} {
		if f := flag.Lookup(name); !flag.Parsed() || f == nil || f.Value.String() != "" {
			return func() {}
		}
	}
	dir, err := testcheckout.Find()
	if err != nil {
		return func() {}
	}
	build, err := legionBuildCommand(dir, filepath.Join(legionBuildDir, "legion"), legionLinkFlags())
	if err != nil {
		return func() {}
	}
	legionBuildPrepared = build
	go legionBuild()
	return func() { legionBuild() }
}

// legionBuildProcs is the GOMAXPROCS of legionBuild's go build and the compiler and linker it
// runs: a build started beside the serial tests (startLegionBuild) leaves the other CPUs of CI's
// four to a serial test held to a wall-clock bound, which runs alone so that no test beside it uses
// up its time.
const legionBuildProcs = "2"

// legionBuildCommand is a go build of this package's `legion` at binary, linking ldflags, run in
// dir, the checkout's directory of this package (testcheckout), under legionBuildProcs and at
// nice 19, with this process's environment as it is now and the go and nice PATH names now: so a
// build run beside a serial test held to a wall-clock bound (startLegionBuild) takes a CPU only
// where that test leaves one, and a change the test makes to PATH or the environment does not
// reach it.
func legionBuildCommand(dir, binary, ldflags string) (*exec.Cmd, error) {
	nice, err := exec.LookPath("nice")
	if err != nil {
		return nil, fmt.Errorf("legion's test build runs at nice 19: %w", err)
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		return nil, err
	}
	build := exec.Command(nice, "-n", "19", goTool, "build", "-ldflags", ldflags, "-o", binary, ".")
	build.Dir, build.Env = dir, append(os.Environ(), "GOMAXPROCS="+legionBuildProcs)
	return build, nil
}

// runLegionBuild runs build and answers its failure with what go build printed.
func runLegionBuild(build *exec.Cmd) error {
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %v\n%s", err, out)
	}
	return nil
}

// goBuildLegion builds this package's `legion` at binary, linking ldflags, with go build run in
// dir (legionBuildCommand), and answers the build's failure with what go build printed.
func goBuildLegion(dir, binary, ldflags string) error {
	build, err := legionBuildCommand(dir, binary, ldflags)
	if err != nil {
		return err
	}
	return runLegionBuild(build)
}

// legionLinkFlags returns the flags for legionBuild's binary using
// leakguardtest.LegionLinkFlags with these tests' paths.
// It links leakguardtest.NoCurl as its guards' curl and leakguardtest.NoGitHub as the origin of their
// reads with no credential (leakguardtest.NoNetworkLinked), as TestMain gives this binary's own.
// The built binary reads no LEGION_CMD_TEST_CURL. Without the link, wherever its guards' REST read
// through a stand-in gh fails on its connection or is stopped by its bound, they would run the
// system's /usr/bin/curl with a token of the test's bundle, and then ask github.com with
// ls-remote (TestNoGuardOfTheseTestsReachesTheNetwork). It links the
// same curl path as its record's curl and tlsTimeoutStamps as its record's stamps directory, so no
// record of a TLS handshake timeout it makes probes a host or keeps a stamp of the machine's, as
// TestMain gives this binary's own (testTLSStampsEnv). It links noRoleState as its role state
// volume (ghRoleStateBase), so neither its guards' kept answers nor its copies of gh's help reach
// the pod's real /var/run/legion/state, as TestMain gives a run of this binary that names none
// (testRoleStateEnv). It links noPrepushList as its trusted list (prepushRepositoriesFile) and
// noPrepushCheck as its push step (prepushCheckPath), as TestMain gives a run of this binary as
// `legion` that names none (testPrepushListEnv, testPrepushCheckEnv), so no built binary reads the
// pod's real /var/run/legion/gh/prepush-repositories.txt or runs the image's
// /opt/legion/githooks/prepush-check.
// It also links testDeadlineEnv as the variable it reads its deadline from (programbound's
// linkedDeadlineEnv), so each wait the built binary bounds on a program it starts takes what is
// left of this test binary's deadline wherever its run hands that on (withTheDeadline), as this
// binary's own runs as `legion` do; a run that hands none on, as under -timeout 0, keeps the
// product's bounds. //packages/daemon/cmd/legion:legion_linked's x_defs link the same values.
func legionLinkFlags() string {
	return leakguardtest.LegionLinkFlags(noRoleState, tlsTimeoutStamps, noPrepushList, noPrepushCheck, "") +
		" -X github.com/sjawhar/legion/daemon/internal/programbound.linkedDeadlineEnv=" + testDeadlineEnv
}

// buildLegion is legionBuild's binary, or the test's failure when it could not be built.
func buildLegion(t *testing.T) string {
	t.Helper()
	binary, err := legionBuild()
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

// legionCommands is every command a person runs, by its words, its groups included: the commands
// of newRoot that do not set Hidden, which TestConformanceCaseIsTheTree holds it to.
var legionCommands = [][]string{
	{"version"},
	{"config"}, {"config", "check"}, {"config", "reference"},
	{"start"}, {"stop"}, {"state"}, {"rank-readers"}, {"legions"}, {"status"},
	{"issue"}, {"issue", "status"}, {"issue", "confirm-pod-release"}, {"issue", "pod-release-records"},
	{"restart"},
	{"claims"}, {"claims", "spawn"}, {"claims", "deliver"}, {"claims", "suspend"}, {"claims", "resume"},
	{"claims", "stop"}, {"claims", "retry"}, {"claims", "compact"}, {"claims", "forget-session"},
	{"claims", "release-names"}, {"claims", "close"}, {"claims", "list"},
	{"project"}, {"project", "pause"}, {"project", "resume"}, {"project", "set-p0-bound"}, {"project", "clear-p0-bound"},
	{"sessions"}, {"sessions", "import"},
	{"probe-boot"},
	{"controller"}, {"controller", "start"},
	{"intake"}, {"intake", "replay"}, {"intake", "discard"},
	{"review-read"}, {"review-read", "file"}, {"review-read", "diff"}, {"review-read", "ls"},
	{"merge-history-report"}, {"reopened-report"},
	{"tree-waits"},
}

// legionHidden is every command only a program runs — a pod's, a pane's, git's or an image
// build's: the commands of newRoot that set Hidden, which TestConformanceCaseIsTheTree holds it
// to. Each sets Hidden, so neither help nor completion offers it, its group's included.
var legionHidden = [][]string{
	{"worker-shim"}, {"worker-shim", "host"},
	{"launcher"}, {"launcher", "pack-refs"}, {"launcher", "role-init"}, {"launcher", "volume-trim-delete"}, {"launcher", "watchman"}, {"launcher", "workspace-read"},
	{"claude-bridge"}, {"model-token"}, {"probe-image"},
	{"workspace-init"},
	{"workspace-init", "provision"}, {"workspace-init", "cache"},
	{"git-credential"}, {"git"}, {"jj"}, {"gh"},
	{"leak-check"}, {"leak-check", "credentials"}, {"leak-check", "pre-push"}, {"leak-check", "text"},
}

// The conformance case's two lists are newRoot's commands, split by Hidden, cobra's own help and
// completion left to clitest: a command added to the tree and to neither list fails here, so no
// command passes clitest by being left out of its case.
func TestConformanceCaseIsTheTree(t *testing.T) {
	t.Parallel()
	var visible, hidden [][]string
	var walk func(cmd *cobra.Command, words []string)
	walk = func(cmd *cobra.Command, words []string) {
		for _, child := range cmd.Commands() {
			if len(words) == 0 && (child.Name() == "help" || child.Name() == "completion") {
				continue
			}
			path := append(slices.Clone(words), child.Name())
			if child.Hidden {
				hidden = append(hidden, path)
			} else {
				visible = append(visible, path)
			}
			walk(child, path)
		}
	}
	walk(newRoot(io.Discard, io.Discard, processWorkspace()), nil)
	for _, list := range []struct {
		name         string
		tree, listed [][]string
	}{{"legionCommands", visible, legionCommands}, {"legionHidden", hidden, legionHidden}} {
		tree, inCase := commandSet(list.tree), commandSet(list.listed)
		for command := range tree {
			if !inCase[command] {
				t.Errorf("legion %s is in the tree and not in %s, so clitest never runs it", command, list.name)
			}
		}
		for command := range inCase {
			if !tree[command] {
				t.Errorf("%s holds legion %s, which the tree does not have as such", list.name, command)
			}
		}
	}
}

// commandSet is commands, each by its words joined with spaces.
func commandSet(commands [][]string) map[string]bool {
	set := make(map[string]bool, len(commands))
	for _, words := range commands {
		set[strings.Join(words, " ")] = true
	}
	return set
}

// The built `legion` keeps the rules every command line on cobra keeps (clitest's package
// documentation): help on every command, a usage error that exits 2 and asks the daemon nothing,
// flags read after a positional, and completion scripts each shell reads. Every address legion
// calls points at the recorder, so a typo that reached the daemon would be counted. A command
// only a program runs is offered nowhere: neither its group's help nor its group's completion
// lists it, which clitest reads for visible groups alone.
func TestLegionConformance(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	recorder := clitest.NewRecorder(t)
	env := withTheDeadline([]string{"LEGION_DAEMON_URL=" + recorder.URL()})
	clitest.Conformance(t, legion, clitest.Case{
		Commands: legionCommands,
		Hidden:   legionHidden,
		Env:      env,
		Server:   recorder,
	})
	t.Run("hidden", func(t *testing.T) {
		// Each group holding a hidden command, with the names of those commands.
		var groups [][]string
		names := map[string][]string{}
		for _, command := range legionHidden {
			if len(command) < 2 {
				continue
			}
			group, key := command[:len(command)-1], strings.Join(command[:len(command)-1], " ")
			if _, seen := names[key]; !seen {
				groups = append(groups, group)
			}
			names[key] = append(names[key], command[len(command)-1])
		}
		for _, group := range groups {
			hidden := names[strings.Join(group, " ")]
			for _, args := range [][]string{slices.Concat(group, []string{"--help"}), slices.Concat([]string{"__complete"}, group, []string{""})} {
				run := exec.Command(legion, args...)
				run.Dir, run.Env = t.TempDir(), append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
				out, err := run.Output()
				if err != nil {
					t.Errorf("legion %s: %v", strings.Join(args, " "), err)
					continue
				}
				for line := range strings.Lines(string(out)) {
					if fields := strings.Fields(line); len(fields) > 0 && slices.Contains(hidden, fields[0]) {
						t.Errorf("legion %s lists %q, a command only a program runs:\n%s", strings.Join(args, " "), fields[0], out)
					}
				}
			}
		}
		if requests := recorder.Requests(); len(requests) > 0 {
			t.Errorf("help and completion asked the daemon %q", requests)
		}
	})
}

// cobra's own two commands refuse a word they do not know as every other group does, exit 2:
// left as cobra makes them, `legion completion xyz` prints completion's help and exits 0 (the
// command is not runnable), and `legion help nope` prints the root's help and exits 0 (a root
// with an Args of its own resolves any word to itself). A word after a shell is a usage error
// too, where cobra's NoArgs would exit 1. The forms they serve still exit 0.
func TestCobraBuiltinsRefuseAWordTheyDoNotKnow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args   []string
		code   int
		stderr string
	}{
		{[]string{"completion", "xyz"}, 2, `legion completion: unknown command "xyz" for "legion completion"`},
		{[]string{"completion"}, 2, "Usage:\n  legion completion"},
		{[]string{"completion", "bash", "extra"}, 2, `legion completion bash: unexpected argument "extra"`},
		{[]string{"completion", "zsh", "extra"}, 2, `legion completion zsh: unexpected argument "extra"`},
		{[]string{"completion", "fish", "extra"}, 2, `legion completion fish: unexpected argument "extra"`},
		{[]string{"completion", "powershell", "extra"}, 2, `legion completion powershell: unexpected argument "extra"`},
		{[]string{"help", "nope"}, 2, `legion help: unknown help topic "nope"`},
		{[]string{"help", "claims", "frob"}, 2, `legion help: unknown help topic "claims frob"`},
		{[]string{"help"}, 0, ""},
		{[]string{"help", "claims", "spawn"}, 0, ""},
		{[]string{"help", "launcher", "role-init"}, 0, ""},
		{[]string{"completion", "bash"}, 0, ""},
	} {
		code, stdout, stderr := legionRun(t, tc.args...)
		if code != tc.code || !strings.Contains(stderr, tc.stderr) || (code == 0 && (stdout == "" || stderr != "")) {
			t.Errorf("legion %s = %d, stdout %.80q, stderr %q; want %d and stderr holding %q", strings.Join(tc.args, " "), code, stdout, stderr, tc.code, tc.stderr)
		}
	}
}

// A pass-through command hands every word after its name to the program it wraps, unread: a flag
// of git's or gh's is git's or gh's, and cobra parsing it would refuse it or take it away. Each
// case runs the built legion as its runtime's wrapper runs it and reads what the stand-in for the
// real program received.
func TestPassThroughCommandsParseNoFlags(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	t.Run("git", func(t *testing.T) {
		// A tmux pane's git (trailerWrapperDir's shape, around the built binary) runs the next git
		// on PATH, here a script that records its arguments and then runs a real git.
		git := fixturegit.CompiledGit(t)
		bin := trailerWrapperDir(t, legion)
		host := t.TempDir()
		log := filepath.Join(host, "calls")
		writeTrailerScript(t, filepath.Join(host, "git"), trailerLogging(log)+"exec "+shellprefix.Literal(git)+" \"$@\"\n")
		repo := trailerRepo(t, git)
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Fatal(err)
		}
		env := trailerEnv(t, bin+":"+host+":"+trailerPath(git))
		if code, _, stderr := trailerRun(t, repo, env, "", sh, "-c", "git commit --allow-empty -m x"); code != 0 {
			t.Fatalf("git commit -m x through the pane's git = %d: %s", code, stderr)
		}
		if calls := trailerCalls(t, log); len(calls) != 1 || !slices.Equal(calls[0], []string{"commit", "--allow-empty", "-m", "x"}) {
			t.Fatalf("the host's git received %q, want one run with [commit --allow-empty -m x]", calls)
		}
	})
	t.Run("gh", func(t *testing.T) {
		// A pod's gh (packages/daemon/docker/gh's shape) runs `legion gh`, which runs the real gh
		// (LEGION_GH_PATH), here a stand-in that prints its arguments.
		//
		// The guard's reads of acme/widgets stay on this machine. When the guard's REST read
		// through the stand-in gh fails on its connection, or its bound stops it, the guard reads
		// through curl, and then with ls-remote. The built legion has no curl (legionBuild), and a
		// stand-in git answers the ls-remote. A guard that reads through curl first asks `gh auth
		// git-credential get` for the token, and `legion gh` writes each such request to its call
		// log. So the row reads that the log holds none.
		root, defaultDir := gitCredentialBundle(t)
		help, err := filepath.Abs(ghHelpDir)
		if err != nil {
			t.Fatal(err)
		}
		stub := filepath.Join(t.TempDir(), "gh")
		if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf '%s\\n' \"$*\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		wrappers, state := t.TempDir(), t.TempDir()
		if err := execfile.Write(filepath.Join(wrappers, "gh"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(legion)+" gh \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		lsRemote := "#!/bin/sh\nfor a; do if [ \"$a\" = ls-remote ]; then printf '%s\\tHEAD\\n' " + strings.Repeat("1", 40) + "; exit 0; fi; done\n" +
			"exec " + shellprefix.Literal(fixturegit.CompiledGit(t)) + " \"$@\"\n"
		if err := execfile.Write(filepath.Join(wrappers, "git"), []byte(lsRemote), 0o700); err != nil {
			t.Fatal(err)
		}
		args := []string{"pr", "view", "1", "--json", "state", "-R", "acme/widgets"}
		cmd := exec.Command(legion, append([]string{"gh"}, args...)...)
		cmd.Dir = t.TempDir()
		cmd.Env = withTheDeadline([]string{
			"PATH=" + wrappers + ":" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"LEGION_GH_PATH=" + stub, "GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root,
			"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), ghCheckPasses), "XDG_STATE_HOME=" + state,
		})
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("legion gh %q: %v, stderr %s", args, err, stderrOf(err))
		}
		if got, want := string(out), strings.Join(args, " ")+"\n"; got != want {
			t.Fatalf("the real gh received %q, want %q", got, want)
		}
		log := readRecord(t, filepath.Join(state, "legion-gh", "calls.log"))
		if !strings.Contains(log, ` repository="acme/widgets" `) {
			t.Fatalf("legion gh's call log holds no line of the call, so it cannot show a token request either: %q", log)
		}
		for line := range strings.Lines(log) {
			if strings.Contains(line, ` path="auth git-credential" `) {
				t.Fatalf("the built legion's guard asked `gh auth git-credential get` for a token (%q), which it asks for only to read through curl: the built legion has no curl (legionBuild)", strings.TrimSpace(line))
			}
		}
	})
}

// No guard in these tests reaches the network on its own, in the test binary run as `legion`
// (TestMain) or in the `legion` these tests build (legionBuild). Its read through curl
// finds no curl (leakguardtest.NoCurl) and starts none. Its read with no credential, `git
// ls-remote <origin>/<owner>/<name>.git HEAD`, runs the first git on PATH. Where no test stands in
// for that git, it is the real one, and the origin is leakguardtest.NoGitHub, which the real git
// refuses with no network. So a row that stands in for neither gets a refusal that names them, and
// the network decides nothing.
//
// Each case runs one of the three commands whose guard makes these reads, through a git on PATH
// that records each call, refuses one that names github.com, and runs the compiled git for the
// rest:
//   - `legion gh`'s answer to the shared check's own visibility read (answerVisibilityRead);
//   - a guarded `legion gh pr create` (runGh);
//   - `legion leak-check pre-push` of a push that deletes a ref (runLeakCheckPrePush).
//
// Under the fixture rule file, each reads the visibility of one of two repositories:
//   - a repository of an owner the bundle holds no directory for, which the guard reads with
//     ls-remote alone; `legion gh` refuses a call that names one before its guard runs, so no
//     guarded call reads it;
//   - a repository the bundle serves, whose REST read the stand-in gh fails on its TLS handshake,
//     so the guard reads through curl and then with ls-remote, whatever its bound.
//
// Normally the stand-in gh answers every read, so only these cases show that the guard of each of
// the three commands is handed the origin, and that each link of the built `legion` still names a
// variable the linker sets: a rename would make the linker drop the -X without a word.
func TestNoGuardOfTheseTestsReachesTheNetwork(t *testing.T) {
	t.Parallel()
	gitProgram := fixturegit.CompiledGit(t)
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	const unserved, served = "other-owner/invented-repo", "acme/widgets"
	tlsTimeout := ghStandInHelp(help) + "case \" $* \" in\n" + ghVisibilityReadArgv + ")\n" +
		"  echo 'Get \"https://api.github.com/repos/" + served + "\": net/http: TLS handshake timeout' >&2\n  exit 1;;\nesac\nexit 0\n"
	// repository is a repository whose visibility a command's guard reads: its case's name, its
	// slug, the whole stand-in gh (stub: ghStandInPrefix's, which answers every visibility read,
	// unless the case fails those reads) and what the refusal names beside ls-remote's (says).
	type repository struct {
		name, slug, stub string
		says             []string
	}
	unservedOwner := repository{name: "an unserved owner's repository", slug: unserved, stub: ghStandInPrefix(help)}
	tlsFailure := repository{name: "gh fails its TLS handshake", slug: served, stub: tlsTimeout, says: []string{"there is no curl at " + leakguardtest.NoCurl}}
	for _, legion := range []struct {
		name string
		// path is the program the gh wrapper runs as `legion gh`, and env what it runs with
		// beside each case's own.
		path func(t *testing.T) string
		env  []string
	}{
		{"the test binary as legion", func(t *testing.T) string { return legionCopy(t) }, append([]string{testMainEnv + "=1"}, legionCopyEnviron()...)},
		{"the built legion", buildLegion, withTheDeadline(nil)},
	} {
		for _, command := range []struct {
			name string
			// args is the command after `legion` for a repository's slug, env what it runs with
			// beside the rest, stdin what it reads, and code the status it refuses with.
			args  func(slug string) []string
			env   func(slug string) []string
			stdin string
			code  int
			// repositories are the repositories the command's guard reads, a case each.
			repositories []repository
		}{
			{
				name: "the shared check's visibility read", code: 1, repositories: []repository{unservedOwner, tlsFailure},
				args: func(slug string) []string { return append([]string{"gh"}, leakguard.VisibilityReadArgs(slug)...) },
				env:  func(slug string) []string { return []string{leakguard.VisibilityReadVar + "=" + slug} },
			},
			{
				name: "a guarded gh call", code: 2, repositories: []repository{tlsFailure},
				args: func(slug string) []string {
					return []string{"gh", "pr", "create", "-R", slug, "--title", "a title the rules pass"}
				},
				env: func(string) []string { return nil },
			},
			{
				name: "a pre-push", stdin: refusedRefDeletion, code: leakguard.StatusSetupFailure, repositories: []repository{unservedOwner, tlsFailure},
				args: func(slug string) []string {
					return []string{"leak-check", "pre-push", "origin", "https://github.com/" + slug + ".git"}
				},
				env: func(string) []string { return nil },
			},
		} {
			for _, tc := range command.repositories {
				t.Run(legion.name+": "+command.name+": "+tc.name, func(t *testing.T) {
					program := legion.path(t)
					stub := filepath.Join(t.TempDir(), "gh")
					if err := execfile.Write(stub, []byte(tc.stub), 0o700); err != nil {
						t.Fatal(err)
					}
					wrappers, calls := t.TempDir(), filepath.Join(t.TempDir(), "git-calls")
					if err := execfile.Write(filepath.Join(wrappers, "gh"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(program)+" gh \"$@\"\n"), 0o700); err != nil {
						t.Fatal(err)
					}
					git := "#!/bin/sh\nprintf '%s\\n' \"$*\" >>" + shellprefix.Literal(calls) + "\n" +
						"case \" $* \" in *github.com*) echo 'the recording git asks no github.com' >&2; exit 128;; esac\n" +
						"exec " + shellprefix.Literal(gitProgram) + " \"$@\"\n"
					if err := execfile.Write(filepath.Join(wrappers, "git"), []byte(git), 0o700); err != nil {
						t.Fatal(err)
					}
					args := command.args(tc.slug)
					cmd := exec.Command(program, args...)
					cmd.Dir = t.TempDir()
					cmd.Env = slices.Concat([]string{
						"PATH=" + wrappers + ":" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
						"LEGION_GH_PATH=" + stub, "GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root, "XDG_STATE_HOME=" + t.TempDir(),
						"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
						leakguard.RulesFileVar + "=" + leakguardtest.WriteRules(t, t.TempDir()),
					}, command.env(tc.slug), legion.env)
					code, out, stderr := runLegionCommand(t, cmd, command.stdin)
					if code != command.code || len(out) != 0 {
						t.Errorf("legion %q, reading the visibility of %s = exit %d, stdout %q, stderr %q; want exit %d and nothing on stdout", args, tc.slug, code, out, stderr, command.code)
					}
					for _, want := range append([]string{"git ls-remote of " + tc.slug + " exited 128"}, tc.says...) {
						if !strings.Contains(stderr, want) {
							t.Errorf("legion %q printed %q on stderr, which does not name %q", args, stderr, want)
						}
					}
					asked := readRecord(t, calls)
					if !strings.Contains(asked, " ls-remote "+leakguardtest.NoGitHub+"/"+tc.slug+".git HEAD") {
						t.Errorf("the guard's git calls were %q; want its ls-remote of %s/%s.git", asked, leakguardtest.NoGitHub, tc.slug)
					}
					if strings.Contains(asked, "github.com") {
						t.Errorf("the guard's git calls were %q, which ask github.com", asked)
					}
				})
			}
		}
	}
}

// The legion these tests build reads this test binary's deadline from the variable it is linked to
// read (legionBuild, programbound.linkedDeadlineEnv), which each run here hands it
// (withTheDeadline), so each bound it sets on a program it starts is what is left of that
// deadline, as it is in this binary's own runs as `legion`. The linker takes an -X of a name no
// package holds without a word, and a rename would give the built binary the product bounds back
// and every row that runs it a race with them again. So this row runs the built `legion gh` under
// a git whose configuration read answers past the product's 30 s for it (ghroute.GitReadBound): it
// passes only where the built binary took the deadline, and a built binary with the product bound
// refuses the call, the read killed at 30 s.
func TestTheBuiltLegionTakesItsBoundsFromTheTestBinarysDeadline(t *testing.T) {
	t.Parallel()
	if _, ok := os.LookupEnv(testDeadlineEnv); !ok {
		t.Skip("this test binary runs with -timeout 0, so the built legion links no deadline")
	}
	legion := buildLegion(t)
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf '%s\\n' \"$*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	wrappers := t.TempDir()
	if err := execfile.Write(filepath.Join(wrappers, "gh"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(legion)+" gh \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	slowGit := "#!/bin/sh\nfor a; do if [ \"$a\" = --show-origin ]; then sleep " + strconv.Itoa(int(ghroute.GitReadBound/time.Second)+1) + "; break; fi; done\nexec " + shellprefix.Literal(fixturegit.CompiledGit(t)) + " \"$@\"\n"
	if err := execfile.Write(filepath.Join(wrappers, "git"), []byte(slowGit), 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"pr", "view", "1", "--json", "state", "-R", "acme/widgets"}
	cmd := exec.Command(legion, append([]string{"gh"}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = withTheDeadline([]string{
		"PATH=" + wrappers + ":" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"LEGION_GH_PATH=" + stub, "GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root,
		"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
	})
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the built legion gh %q under a git whose configuration read answers past %s: %v, stderr %s; want it to wait, its bound the linked deadline", args, ghroute.GitReadBound, err, stderrOf(err))
	}
	if got, want := string(out), strings.Join(args, " ")+"\n"; got != want {
		t.Fatalf("the real gh received %q, want %q", got, want)
	}
}

// stderrOf is what a run that failed printed on stderr, as exec.Cmd.Output keeps it.
func stderrOf(err error) string {
	if exit, ok := err.(*exec.ExitError); ok {
		return string(exit.Stderr)
	}
	return ""
}
