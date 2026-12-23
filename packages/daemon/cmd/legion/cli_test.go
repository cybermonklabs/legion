package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// legionFixtureDir holds the CLI fixture and its wait bounds. TestMain owns it.
var legionFixtureDir string

func fixturePath(variable string) (string, error) {
	path := os.Getenv(variable)
	if path == "" {
		return "", fmt.Errorf("%s is unset: run //packages/daemon/cmd/legion:legion_test with Bazel or set it to the absolute path of the built fixture", variable)
	}
	root := ""
	if !filepath.IsAbs(path) {
		root = os.Getenv("TEST_SRCDIR")
		if root == "" {
			return "", fmt.Errorf("%s is a relative runfile but TEST_SRCDIR is unset", variable)
		}
	}
	binary, err := testbuild.Runfile(root, path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", variable, err)
	}
	return binary, nil
}

func fixtureExecutable(t testing.TB, variable string) string {
	t.Helper()
	binary, err := fixturePath(variable)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

var legionFixture = sync.OnceValues(func() (string, error) {
	binary, err := fixturePath("LEGION_TEST_FIXTURE_CLI")
	if err != nil {
		return "", err
	}
	path := filepath.Join(legionFixtureDir, "legion")
	deadline, span, named, err := namedTestBound()
	if err != nil {
		return "", err
	}
	var bounds string
	if named {
		bounds = deadline.Format(time.RFC3339Nano) + "\n" + span.String()
	}
	if err := os.WriteFile(path+".deadline", []byte(bounds), 0o600); err != nil {
		return "", err
	}
	if err := copyFixtureExecutable(binary, path); err != nil {
		return "", err
	}
	return path, nil
})

// Copy into the private directory so os.Executable and any re-exec of the
// command name the same executable and its adjacent wait bounds file.
func copyFixtureExecutable(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	return programfile.Write(to, os.O_EXCL, 0o700, src)
}

func buildLegion(t *testing.T) string {
	t.Helper()
	path, err := legionFixture()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// legionCommands lists the visible commands clitest exercises, including groups.
var legionCommands = [][]string{
	{"version"},
	{"config"}, {"config", "check"}, {"config", "reference"},
	{"start"}, {"stop"}, {"state"}, {"rank-readers"}, {"legions"}, {"status"},
	{"issue"}, {"issue", "status"}, {"issue", "confirm-pod-release"}, {"issue", "pod-release-records"},
	{"restart"},
	{"claims"}, {"claims", "spawn"}, {"claims", "deliver"}, {"claims", "suspend"}, {"claims", "resume"},
	{"claims", "stop"}, {"claims", "retry"}, {"claims", "compact"}, {"claims", "forget-session"},
	{"claims", "release-names"}, {"claims", "close"}, {"claims", "list"},
	{"project"}, {"project", "pause"}, {"project", "release"}, {"project", "resume"}, {"project", "set-p0-bound"}, {"project", "clear-p0-bound"},
	{"sessions"}, {"sessions", "import"},
	{"probe-boot"},
	{"controller"}, {"controller", "start"},
	{"intake"}, {"intake", "replay"}, {"intake", "discard"},
	{"review-read"}, {"review-read", "file"}, {"review-read", "diff"}, {"review-read", "ls"},
	{"merge-history-report"}, {"reopened-report"},
	{"tree-waits"},
	{"working-copy"},
}

// legionHidden lists commands for programs rather than people. The test checks that their
// groups' help and completion omit them.
var legionHidden = [][]string{
	{"worker-shim"}, {"worker-shim", "host"},
	{"launcher"}, {"launcher", "pack-refs"}, {"launcher", "role-init"}, {"launcher", "volume-trim-delete"}, {"launcher", "watchman"}, {"launcher", "workspace-read"},
	{"claude-bridge"}, {"model-token"}, {"probe-image"},
	{"workspace-init"},
	{"workspace-init", "provision"}, {"workspace-init", "cache"},
	{"git-credential"}, {"git"}, {"jj"}, {"gh"},
	{"leak-check"}, {"leak-check", "credentials"}, {"leak-check", "pre-push"}, {"leak-check", "text"},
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
	env := []string{"LEGION_DAEMON_URL=" + recorder.URL()}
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
				run := exec.CommandContext(testwait.Context(t), legion, args...)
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

func TestLegionRejectsLegacyGhCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		path       func(*testing.T) string
	}{
		{"host control", "LEGION_GH_PATH is unset", buildLegion},
		{"worker", `unknown command "gh" for "legion"`, func(t *testing.T) string {
			return fixtureExecutable(t, "LEGION_TEST_FIXTURE_WORKER_CLI")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(testwait.Context(t), tc.path(t), "gh", "api", "rate_limit")
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"HOME=" + cmd.Dir}
			code, stdout, stderr := runLegionCommand(t, cmd, "")
			if code != 2 || stdout != "" || !strings.Contains(stderr, tc.want) {
				t.Fatalf("legion gh api rate_limit: exit %d, stdout %q, stderr %q; want exit 2 with %q on stderr", code, stdout, stderr, tc.want)
			}
		})
	}
}

func TestWorkerGitCredentialReadsForkOnlyThroughSessionGh(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, binary := range []struct{ name, path string }{
		{"pod", fixtureExecutable(t, "LEGION_TEST_FIXTURE_WORKER_CLI")},
		{"tmux", self},
	} {
		t.Run(binary.name, func(t *testing.T) {
			t.Parallel()
			testWorkerForkCredential(t, binary.path, self)
		})
	}
}

func testWorkerForkCredential(t *testing.T, binary, self string) {
	t.Helper()
	root, acme := gitCredentialBundle(t)
	const slug = "outside-author/sample-project"
	const ghArgs = "api --hostname github.com repos/" + slug + " --include"
	const credential = "username=x-access-token\npassword=ghs_acme_write\n"
	const sessionToken = "github-session-test-sentinel"
	for _, tc := range []struct {
		name, repo, stdout, wantError string
		socketStatus                  int
		wantRead                      bool
	}{
		{name: "fork", repo: slug + ".git", stdout: credential, socketStatus: http.StatusOK, wantRead: true},
		{name: "socket down", repo: slug + ".git", wantError: "dial unix", wantRead: true},
		{name: "repository refused", repo: slug + ".git", wantError: "with the status 404", socketStatus: http.StatusNotFound, wantRead: true},
		{name: "served owner", repo: "acme/widgets.git", stdout: credential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, sessionDir := t.TempDir(), t.TempDir()
			socket := testtmp.Socket(t, "gh")
			if tc.socketStatus != 0 {
				ln, err := net.Listen("unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.Host != "api.github.com" || r.URL.RequestURI() != "/repos/"+slug ||
						r.Header.Get("Authorization") != "token "+sessionToken {
						t.Error("unexpected repository request or credential on the session socket")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.socketStatus)
					if tc.socketStatus == http.StatusOK {
						fmt.Fprintln(w, ghRelayForkBody)
					} else {
						fmt.Fprintln(w, `{"message":"Not Found"}`)
					}
				})}
				t.Cleanup(func() {
					_ = server.Close()
					_ = ln.Close()
				})
				go func() { _ = server.Serve(ln) }()
			}
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(sessionDir, "config.yml"), fmt.Sprintf("version: '1'\nhttp_unix_socket: %q\n", socket))
			write(filepath.Join(sessionDir, "hosts.yml"), ghconfig.Hosts(sessionToken))
			capture, requests := filepath.Join(dir, "capture"), filepath.Join(dir, "requests")
			write(capture, "GET / HTTP/1.1\r\nHost: api.github.com\r\n\r\n")
			write(requests, `[{"uri":"/repos/`+slug+`"}]`)
			ghCalls, curlCalls := filepath.Join(dir, "gh-calls"), filepath.Join(dir, "curl-calls")
			gh := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellWord(ghCalls) + "\n" +
				"[ \"$*\" = " + shellWord(ghArgs) + " ] && " +
				"[ -z \"$GH_TOKEN$GITHUB_TOKEN$GH_ENTERPRISE_TOKEN$GITHUB_ENTERPRISE_TOKEN\" ] || exit 125\n" +
				"exec " + shellWord(self) + " --test-gh-relay-standin \"$@\"\n"
			if err := execfile.Write(filepath.Join(dir, "gh"), []byte(gh), 0o700); err != nil {
				t.Fatal(err)
			}
			// The worker CLI fixture's ./curl succeeds on the old direct path, even if the
			// socket is down, so a fallback cannot look the same as a refusal.
			curl := "#!/bin/sh\nprintf 'called\\n' >> " + shellWord(curlCalls) + "\n" +
				"IFS= read -r header && [ \"$header\" = 'Authorization: Bearer ghs_acme_write' ] || exit 1\n" +
				"printf '%s\\r\\n' 'HTTP/2 200 OK' ''; printf '%s\\n' " + shellWord(ghRelayForkBody) + "\n"
			if err := execfile.Write(filepath.Join(dir, "curl"), []byte(curl), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(testwait.Context(t), binary, "git-credential", "get")
			cmd.Dir = dir
			cmd.Env = []string{
				"HOME=" + dir, "PATH=" + dir, "LEGION_ROLE=implementer",
				"LEGION_GH_OWNERS_DIR=" + root, "LEGION_GIT_CREDENTIAL_CONFIG_DIR=" + acme,
				"GH_CONFIG_DIR=" + sessionDir, "GH_TOKEN=!", "GITHUB_TOKEN=!",
				"GH_ENTERPRISE_TOKEN=!", "GITHUB_ENTERPRISE_TOKEN=!",
				"GH_STANDIN_RELAY_CAPTURE=" + capture, "GH_STANDIN_RELAY_REQUESTS=" + requests,
				"GH_STANDIN_RELAY_SEEN=" + filepath.Join(dir, "gh-seen"),
			}
			if binary == self {
				cmd.Env = append(cmd.Env, testMainEnv+"=1", testCurlEnv+"="+filepath.Join(dir, "curl"))
			}
			code, stdout, stderr := runLegionCommand(t, cmd, forkRequest(tc.repo))
			if tc.stdout == "" {
				answersNothingForTheFork(t, code, stdout, stderr, root, slug, tc.wantError)
			} else if code != 0 || stdout != tc.stdout || stderr != "" {
				t.Errorf("git-credential = exit %d, stdout %q, stderr %q; want exit 0, stdout %q and no diagnostic", code, stdout, stderr, tc.stdout)
			}
			wantCalls := ""
			if tc.wantRead {
				wantCalls = ghArgs + "\n"
			}
			if got := readRecord(t, ghCalls); got != wantCalls {
				t.Errorf("stock gh ran %q, want %q", got, wantCalls)
			}
			if got := readRecord(t, curlCalls); got != "" {
				t.Errorf("worker ran direct curl: %q", got)
			}
		})
	}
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
		// The standalone controller's wrapper runs `legion gh`, which runs
		// the real gh (LEGION_GH_PATH), here a stand-in that prints its arguments.
		//
		// The guard's reads of acme/widgets stay on this machine. When the guard's REST read
		// through the stand-in gh fails on its connection, or its bound stops it, the guard reads
		// through curl, and then with ls-remote. The CLI fixture has no curl, and a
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
		cmd := exec.CommandContext(testwait.Context(t), legion, append([]string{"gh"}, args...)...)
		cmd.WaitDelay = commandWaitDelay
		cmd.Dir = t.TempDir()
		cmd.Env = []string{
			"PATH=" + wrappers + ":" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"LEGION_GH_PATH=" + stub, "GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root,
			"PUBLIC_LEAK_CHECK=" + leakguardtest.Write(t, t.TempDir(), ghCheckPasses), "XDG_STATE_HOME=" + state,
		}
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
				t.Fatalf("the CLI fixture's guard asked `gh auth git-credential get` for a token (%q), which it asks for only to read through curl: the fixture has no curl", strings.TrimSpace(line))
			}
		}
	})
}

// No guard in these tests reaches the network on its own, in the test binary run as `legion`
// (TestMain) or in the standalone CLI fixture. Its read through curl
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
		{"the built legion", buildLegion, nil},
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

// stderrOf is what a run that failed printed on stderr, as exec.Cmd.Output keeps it.
func stderrOf(err error) string {
	if exit, ok := err.(*exec.ExitError); ok {
		return string(exit.Stderr)
	}
	return ""
}
