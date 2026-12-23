//go:build !legion_worker

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// keepGhFiles gives gh the checked bytes through unlinked files rather than paths
// another command can replace after the scan.
func keepGhFiles(args []string, operands []ghroute.FileArgument, contents map[string]string) (_ []string, _ []*os.File, err error) {
	held := make([]*os.File, 0, len(contents))
	defer func() {
		if err != nil {
			closeGhFiles(held)
		}
	}()
	paths := make(map[string]string, len(contents))
	out := slices.Clone(args)
	for _, operand := range operands {
		prefix, ok := strings.CutSuffix(out[operand.Index], operand.Path)
		text, scanned := contents[operand.Path]
		if !ok || !scanned {
			return nil, nil, errors.New("a file argument has no checked contents")
		}
		path, alreadyHeld := paths[operand.Path]
		if !alreadyHeld {
			file, err := unlinkedTemp("legion-gh-body-*")
			if err != nil {
				return nil, nil, err
			}
			path = fmt.Sprintf("/dev/fd/%d", 3+len(held))
			held = append(held, file)
			if _, err := file.WriteString(text); err != nil {
				return nil, nil, err
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return nil, nil, err
			}
			paths[operand.Path] = path
		}
		out[operand.Index] = prefix + path
	}
	return out, held, nil
}

func closeGhFiles(files []*os.File) {
	for _, file := range files {
		file.Close()
	}
}

// runGhChild runs the real gh as a child of this process and is the status to exit with: gh's
// own exit status, and 128+<signal> for a gh a signal killed, which is the status a shell reads
// such an end as.
//
// gh is a child rather than this process exec'd into, as it was before the guard: the guard may
// have read this process's standard input to check it, and exec cannot put those bytes back,
// while a child can be handed them (buffered, nil where the guard read none and gh gets this
// process's own standard input whole). Standard output is this process's own descriptor, and so
// is standard error where it is a terminal, so gh's reading of its terminal — its colour, its
// spinner, its prompts — is what an exec'd gh would have read.
//
// This child is given no process group of its own (no procgroup.Configure), unlike every other
// child of this module. gh is an interactive program — its pager and its editor read the
// terminal and change its mode — and a process group that is not the terminal's foreground
// group is stopped by SIGTTIN or SIGTTOU the moment it does either, which is a `gh pr view`
// that hangs in a pane with no way out. Sharing this process's group is what an exec'd gh had:
// a terminal's own SIGINT reaches gh with the rest of the group, so there is nothing to
// forward, and a `legion gh` run outside a terminal is in its parent's group exactly as the
// exec was.
//
// What the terminal does not send is forwarded instead: a SIGTERM or a SIGHUP sent to this
// process's own pid (forwardTo). An exec'd gh ended on either, and without this a SIGTERM would
// reach this process alone — main's signal.NotifyContext catches it and the child's context has
// the cancellation taken off — leaving gh running with nobody waiting for it, and a SIGHUP,
// which nothing here would catch, would kill this process where it stood and leave gh running.
// Each goes to child.Process, the pid and not the group: the group is the terminal's to signal,
// and a process-group signal from here would hit this process again and every sibling of it.
// SIGHUP is armed only where this process was not started with that signal ignored, because
// arming it would undo a `nohup gh …` (the comment on the signal.Notify below).
//
// The forwarding is armed before the child is started, so that a signal arriving in the moment
// between the fork and the wait is held in the channel rather than lost: until this process
// holds a pid there is nothing to forward to, and the two names would otherwise be the
// swallowed SIGTERM and the fatal SIGHUP again, in a window a loaded machine makes wide. A
// signal that came before that arming is in no channel at all, and is read from this context's
// cause instead (endedBySignal): it ends the command with 128+<signal> and gh is never
// started, where before it was swallowed whole and gh ran on as if nothing had been sent.
//
// Its context is this process's with the cancellation taken off (context.WithoutCancel): the
// cancellation is not wanted — a signal that ends this process's context reaches gh as the
// signal it was, forwarded here or from the terminal, and gh ends on it and answers with its
// own status, where the cancellation would kill gh outright, mid-clone, and answer with a
// status nobody sent.
//
// The relay observes requests without changing either output descriptor. The reporter starts
// with gh, and the child retains the same terminal and signal behavior as an exec'd gh.
func runGhChild(ctx context.Context, gh string, args, env []string, buffered []byte, checkedFiles []*os.File, stderr io.Writer, call *ghCallRecord) int {
	child := exec.CommandContext(context.WithoutCancel(ctx), gh, args...)
	child.Env = env
	child.ExtraFiles = checkedFiles
	child.Stdin = os.Stdin
	if buffered != nil {
		child.Stdin = bytes.NewReader(buffered)
	}
	// The forwarding is armed here, before the fork, and a signal that arrives before there is
	// a pid to send it to waits in this channel (forwardTo).
	//
	// SIGHUP is armed only where this process was not started with it ignored. signal.Notify
	// installs a handler for every name it is given — the signal "will no longer be ignored",
	// as os/signal's own doc puts it — and execve resets a caught signal to its default action
	// in the child, so under `nohup gh …`, which execs through the wrapper into this command
	// with SIGHUP ignored, arming it would hand gh a SIGHUP that kills it: the one thing nohup
	// was asked to prevent. Left unarmed, the ignoring is gh's as it is this process's, both
	// inherited across the exec, and there is nothing to forward because nothing reaches
	// either. SIGTERM is armed either way: main's own signal.NotifyContext (main.go) has
	// caught it since before this ran, whatever this process was started with.
	//
	// signal.Ignored answers for SIGHUP because the runtime records it: initsig leaves SIGHUP
	// and SIGINT alone where they were inherited as SIG_IGN and marks them ignored
	// (runtime's sigInitIgnored). agent-secrets asks the same question of the job-control
	// signals with a raw sigaction, for which that bookkeeping holds no answer
	// (packages/envoy/cmd/cipher/secret_signal_linux.go's promptSignalIgnored).
	forwarded := []os.Signal{syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		forwarded = append(forwarded, syscall.SIGHUP)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, forwarded...)
	defer signal.Stop(signals)
	// A signal that came before the arming above left nothing in that channel: main's
	// signal.NotifyContext took it, cancelled this context with a cause naming it and raised it
	// no further, and the child's context drops the cancellation. gh is not started for it.
	if cause := context.Cause(ctx); cause != nil {
		if status, ok := endedBySignal(cause); ok {
			return status
		}
		// A cancellation this command cannot name a signal for is no death a shell reads as a
		// status: it is gh not started, and that is what it answers with.
		ghroute.PrintRefusal(stderr, ghRunError(gh, cause))
		return 1
	}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	call.startReporting()
	if err := child.Start(); err != nil {
		ghroute.PrintRefusal(stderr, ghRunError(gh, err))
		return 1
	}
	defer forwardTo(child.Process, signals)()
	err := child.Wait()
	status, err := ghRunStatus(gh, err)
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
	}
	return status
}

// ghRunStatus is the status of a run of the real gh at gh that err, exec's answer to Wait, ended:
// gh's own exit status, and with it nil; or, where err is no exit of gh's, 1 and the refusal naming
// gh (ghRunError), which the caller prints. exec answers ErrWaitDelay only for a gh that exited 0
// while something it started still held one of its streams WaitDelay later: gh's own status is 0.
func ghRunStatus(gh string, err error) (int, error) {
	var exited *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return 0, nil
	case errors.As(err, &exited):
		return procgroup.ExitStatus(exited.ProcessState), nil
	}
	return 1, ghRunError(gh, err)
}

// ghRunError is the refusal of a run of the real gh at gh that err ended before gh answered: its
// start refused, its wait failed, or a cancellation that is no signal before it started.
func ghRunError(gh string, err error) error {
	return fmt.Errorf("run %s: %w", gh, err)
}

// forwardTo sends each signal it reads from signals on to process, until the returned stop is
// called. Its caller arms that channel (signal.Notify) before it starts the child and calls
// this once there is a pid: a signal that arrived in between is in the channel and goes on as
// soon as this runs, so neither name is lost in the moment between the fork and the wait.
//
// The signal goes to the one pid, never to the group: gh shares this process's group, and a
// signal sent to the group would come back to this process and reach every sibling in it. The
// two names are what an exec'd gh ended on and what this process is itself ended by — a pane's
// server sends SIGHUP to everything in it when the pane goes, and a stop sends SIGTERM. Where
// the sender reached gh as well, the forwarded copy is a second signal, which costs nothing: gh
// died on the first, and the second finds a pid that is gone, as a closing pane's SIGHUP does.
// SIGINT is left out for a reason of its own rather than that one: the terminal is its sender
// here, and it sends it to the whole foreground group every time, so there is no SIGINT this
// forwarding would be gh's only way of hearing.
//
// It is for a process its caller waits for: stop ends the forwarding once that wait is over,
// and a signal that arrives between the child's exit and stop is sent to a pid that is gone,
// which Signal answers with an error this drops. The caller's channel is buffered, so the
// runtime's own delivery never blocks on this.
func forwardTo(process *os.Process, signals <-chan os.Signal) (stop func()) {
	done := make(chan struct{})
	forwarded := make(chan struct{})
	go func() {
		defer close(forwarded)
		for {
			select {
			case sig := <-signals:
				_ = process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	return func() {
		close(done)
		<-forwarded
	}
}

// ghChildEnviron is the environment `legion gh` runs gh with, and the git this command runs to
// route a call (ghroute.ReadGitRemotes), built in one place so the two never read a different
// repository: this package's test hook (ghChildTestEnviron), then the names of environ that gh is
// allowed (ghChildKeeps), then ghChildForced and set, then the git configuration gh's git gets
// (ghChildGitConfig), each later one winning, as exec takes the last value of a name. The hook
// comes first so that a test of the allowlist reads it: a caller's name the allowlist wrongly kept
// would win over the hook's own. It is an allowlist and never the caller's whole environment less
// some names: a trust store the caller names (SSL_CERT_FILE, SSL_CERT_DIR, CURL_CA_BUNDLE,
// GIT_SSL_CAINFO) would let a proxy read gh's token (the airlock's bundle in SSL_CERT_FILE and
// GIT_SSL_CAINFO, for a directory whose token is the airlock's placeholder, is the one exception:
// ghChildKeeps), an editor, browser or pager program runs with the call's token directory, a
// GIT_DIR or GIT_WORK_TREE would point gh's git at another repository than the one this command
// routed by, and a name a later gh learns to read reaches it from nobody until it is named here.
func ghChildEnviron(environ []string, set map[string]string) []string {
	forced := maps.Clone(ghChildForced)
	maps.Copy(forced, set)
	out := make([]string, 0, len(forced)+len(ghChildTestEnviron)+32)
	out = append(out, ghChildTestEnviron...)
	keeps := ghChildKeeps(environ, forced["GH_CONFIG_DIR"])
	for _, pair := range environ {
		if name, value, _ := strings.Cut(pair, "="); forced[name] == "" && keeps(name, value) {
			out = append(out, pair)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(forced)) {
		out = append(out, name+"="+forced[name])
	}
	return append(out, ghChildGitConfig(environ)...)
}

// ghChildForced are the names every gh `legion gh` runs gets, whatever its caller's environment
// holds, beside the GH_CONFIG_DIR, GH_PATH and GH_PAGER runGh sets per call:
//
//   - GH_NO_UPDATE_NOTIFIER and GH_PROMPT_DISABLED, so gh asks no question and checks for no
//     update, which a TTY would otherwise reach;
//   - GH_EDITOR, ghNoEditor, so an editor gh starts fails before it writes anything;
//   - GH_TELEMETRY=0, which gh reads ahead of DO_NOT_TRACK and its config and takes as off
//     (cli/cli v2.104.0 internal/telemetry/telemetry.go:90,104-129);
//   - GIT_CONFIG_GLOBAL=/dev/null and GIT_CONFIG_NOSYSTEM=1, so the git gh runs reads neither the
//     caller's ~/.gitconfig nor $XDG_CONFIG_HOME/git/config nor a file GIT_CONFIG_GLOBAL names nor
//     the system's, nor any file one of them includes: each could name an http.proxy and an
//     http.sslCAInfo, and the token gh's credential helper answers would go to that proxy. What
//     git still reads is the repository's own configuration, which runGh judges before gh runs
//     (ghRepoGitConfigRefusal), and the command line ghChildGitConfig and withGitHubUseHTTPPath
//     give it.
var ghChildForced = map[string]string{
	"GH_NO_UPDATE_NOTIFIER": "1",
	"GH_PROMPT_DISABLED":    "1",
	"GH_EDITOR":             ghNoEditor,
	"GH_TELEMETRY":          "0",
	"GIT_CONFIG_GLOBAL":     "/dev/null",
	"GIT_CONFIG_NOSYSTEM":   "1",
}

// ghChildTestEnviron is what this package's tests hand gh on top of its environment, set by their
// TestMain alone (testGhChildEnviron): the test stand-ins' own variables and the capture proxy and
// the CA it signs with, through which a real gh's every request is read (gh_capture_test.go). The
// legion binary holds no code that sets it, so no caller of it can.
var ghChildTestEnviron []string

// ghChildKeeps is which entries of environ gh keeps, each read as its name and its value, where gh
// runs with the gh directory dir, "" for none: what a program carrying the GitHub token gh will
// send keeps (leakguard.TokenChildKeeps for leakguard.TokenOf(environ) and, where that is the
// directory's and a proxy variable names the airlock (leakguard.NamesAirlock), dir's own token
// (ghconfig.DirToken): PATH, HOME, TMPDIR, TERM, TZ, LANG, the LC_ names and the proxy variables, less
// the secrets broker's airlock proxy and ALL_PROXY where gh sends its directory's token inside an
// `agent-secrets` command, unless that token is the airlock's placeholder, which keeps them and
// the airlock's bundle, SSL_CERT_FILE and GIT_SSL_CAINFO), and these names, each with what reads it
// (cli/cli v2.104.0 and v2.98.0, go-gh v2.17.0 and v2.13.0; the measure is every os.Getenv and
// os.LookupEnv of their non-test code):
//
//   - XDG_CONFIG_HOME, XDG_DATA_HOME, XDG_STATE_HOME and XDG_CACHE_HOME, where gh keeps its state
//     and cache (go-gh pkg/config/config.go:276-327);
//   - GH_REPO, which gh takes a command's own repository from (cli/cli v2.104.0
//     pkg/cmdutil/repo_override.go:77, pkg/cmd/pr/create/create.go:289, pkg/cmd/api/api.go:604)
//     and ghroute.TargetOf routes by, so gh must read the one this command was routed for;
//   - GH_TOKEN and GITHUB_TOKEN, which ghroute.TargetOf refuses for every call but the guard's own
//     visibility read, which runs with the caller's token (ghVisibilityRead), as the shared check's
//     fork-parent lookup does (answerParentLookup); that read drops both first where
//     leakguard.VisibilityTokenOf answers DirectoryToken (ghGuardReadEnviron), and keeps both
//     otherwise;
//   - NO_COLOR, CLICOLOR, CLICOLOR_FORCE, COLORTERM, GLAMOUR_STYLE, GH_MDWIDTH and
//     GH_SPINNER_DISABLED, how gh prints (go-gh pkg/term/env.go:162-173, cli
//     pkg/markdown/markdown.go:20, internal/ghcmd/cmd.go:390);
//   - GIT_TERMINAL_PROMPT, GIT_AUTHOR_NAME, GIT_AUTHOR_EMAIL, GIT_COMMITTER_NAME and
//     GIT_COMMITTER_EMAIL, for the git gh runs: no prompt, and the identity a pane's commits carry
//     (runtime's identity environment). Its configuration is ghChildGitConfig's, not the caller's;
//   - LEGION_GH_PATH and LEGION_GH_OWNERS_DIR, which `legion gh auth git-credential`, git's
//     credential helper through GH_PATH, reads, beside the GH_CONFIG_DIR runGh sets, whose token
//     that helper reads a fork with (forkUpstreamDir); PUBLIC_LEAK_CHECK,
//     LEGION_LEAK_CHECKER_MANIFEST_SHA256, LEGION_LEAK_CHECKER_BYTECODE_SHA256,
//     LEGION_PRIVATE_NAME_RULES_FILE and WRAPPED_GIT_AT, which the pre-push hook of a push gh's git
//     makes (`gh repo create --source=. --push`) reads, the first through leakguard.Resolve, the
//     second as the manifest digest its guard holds that check to, the third as the bytecode pair
//     its guard holds the check to and runs (leakguard.BytecodeCheckerVar), and the fourth as the
//     rule file its guard runs. The private-names pre-push hook reads PRIVATE_NAMES_GITLEAKS_CONFIG.
//     LEGION_ROLE and LEGION_ISSUE label the call logs.
//
// Everything else stays out: the trust stores (but SSL_CERT_FILE and GIT_SSL_CAINFO for the
// airlock's placeholder, above), GIT_SSL_NO_VERIFY, SSLKEYLOGFILE, GIT_DIR, GIT_WORK_TREE,
// GIT_COMMON_DIR, GIT_CONFIG_PARAMETERS, GIT_CEILING_DIRECTORIES, GIT_DISCOVERY_ACROSS_FILESYSTEM,
// GH_EDITOR, EDITOR, VISUAL, GIT_EDITOR, GH_BROWSER, BROWSER, PAGER, GH_HOST, GH_ENTERPRISE_TOKEN,
// GITHUB_ENTERPRISE_TOKEN, GH_TELEMETRY_ENDPOINT_URL, GH_TELEMETRY, DO_NOT_TRACK, GH_DEBUG,
// GH_FORCE_TTY, CLAUDE_CONFIG_DIR and DOCKER_CONFIG, which only `gh skills` and `gh attestation
// verify oci://` read and no Legion caller runs through `legion gh`, and LEGION_GH_STEP_FILE and
// LEGION_GH_DEADLINE, which a caller hands this command for itself (runGh), among them. A caller's
// GH_DEBUG never reaches gh: the relay observes requests without changing gh's output.
//
// dir is the directory gh is handed (ghChildEnviron's GH_CONFIG_DIR), never the caller's
// GH_CONFIG_DIR, so the token read is the one gh sends. It is read only where TokenChildKeeps reads
// a token at all, a directory's token under a proxy variable that names the airlock; anywhere else
// TokenChildKeeps is handed no token, which is no placeholder, and keeps what it would keep with
// the token. A dir whose hosts.yml cannot be read, or names no token, gives gh no token to send,
// and keeps what a token that is no placeholder keeps.
func ghChildKeeps(environ []string, dir string) func(name, value string) bool {
	source, token := leakguard.TokenOf(environ), ""
	if source == leakguard.DirectoryToken && dir != "" && leakguard.NamesAirlock(environ) {
		token, _ = ghconfig.DirToken(dir)
	}
	tokenChild := leakguard.TokenChildKeeps(environ, source, token)
	return func(name, value string) bool { return tokenChild(name, value) || ghChildNames[name] }
}

// ghNoEditor is the editor gh is handed (GH_EDITOR, which outranks gh's config `editor`, VISUAL,
// EDITOR and gh's own default, nano; cli/cli v2.104.0 pkg/cmdutil/legacy.go:12,
// pkg/surveyext/editor.go:19-28): a program that exits 1, so an editor gh starts fails and gh
// sends nothing it wrote. gh 2.104.0 starts one with GH_PROMPT_DISABLED set beyond the routes
// refused by name (--editor, `gh gist edit`): `gh discussion create` given an empty -b opens its
// MarkdownEditor whatever prompts allow (pkg/cmd/discussion/create/create.go:75-76,152-153), and
// `gh preview prompter` opens it by design. It sits in a root-owned directory, which no pane can
// write; where it is absent, as on macOS, gh fails to start it, which sends nothing either.
const ghNoEditor = "/bin/false"

// ghChildNames are the whole names ghChildKeeps keeps beside leakguard.TokenChildKeeps' own.
var ghChildNames = map[string]bool{
	"XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_STATE_HOME": true, "XDG_CACHE_HOME": true,
	"GH_REPO": true, "GH_TOKEN": true, "GITHUB_TOKEN": true,
	"NO_COLOR": true, "CLICOLOR": true, "CLICOLOR_FORCE": true, "COLORTERM": true, "GLAMOUR_STYLE": true,
	"GH_MDWIDTH": true, "GH_SPINNER_DISABLED": true,
	"GIT_TERMINAL_PROMPT": true,
	"GIT_AUTHOR_NAME":     true, "GIT_AUTHOR_EMAIL": true, "GIT_COMMITTER_NAME": true, "GIT_COMMITTER_EMAIL": true,
	"LEGION_GH_PATH": true, "LEGION_GH_OWNERS_DIR": true,
	leakguard.CheckVar: true, leakguard.CheckerVar: true, leakguard.BytecodeCheckerVar: true, leakguard.RulesFileVar: true, wrappedGitAt: true,
	leakguard.PrivateNamesConfigVar: true,
	"LEGION_ROLE":                   true, "LEGION_ISSUE": true,
	"DISPATCH_HOST": true, "DISPATCH_SESSION_ID": true, "ENVOY_SESSION_ID": true,
	"CLAUDE_CODE_SESSION_ID": true, "CLAUDE_CODE_CHILD_SESSION": true,
}

// ghForcedGitConfig is what the git gh runs gets on its command line after the caller's pairs it
// keeps (ghChildGitConfig), which git reads after every file, so each of these wins over the same
// key a repository's own configuration sets:
//
//   - http.sslVerify on, which a repository's generic `http.sslVerify=false` then loses to
//     (measured with git 2.43: through a man-in-the-middle proxy whose CA nothing trusts, the
//     request failed verification and carried nothing). An empty http.sslCAInfo or http.sslCAPath
//     is no part of it: git 2.43 then fails every HTTPS request with "Problem with the SSL CA
//     cert", github.com's own included, so gh's clone and `pr checkout` would break. A URL-scoped
//     http.<url>.sslVerify, sslCAInfo or proxy in the repository's own configuration wins over
//     any entry here, so runGh refuses a repository that sets one (ghRepoGitConfigRefusal).
//   - submodule.recurse, fetch.recurseSubmodules and push.recurseSubmodules off, so the fetch,
//     pull, checkout, merge, reset and push gh runs never recurse into a submodule, whose own
//     configuration (.git/modules/<name>/config) no check of this command reads. git's default
//     fetch.recurseSubmodules is on-demand: measured with git 2.43, a plain `git fetch origin`,
//     and `git pull --ff-only`, whose fetched commit moved a populated submodule's gitlink,
//     fetched that submodule too, and a URL-scoped http.sslVerify=false in the submodule's own
//     configuration handed a man-in-the-middle proxy the credential helper's token. With these
//     three on the command line no fetch recursed, whatever the repository set: submodule.recurse
//     and fetch.recurseSubmodules true in its own configuration, submodule.<name>
//     .fetchRecurseSubmodules true there, or in the .gitmodules of HEAD or of the fetched commit.
//     An explicit recursion, which no configuration turns off, is refused by name: `gh pr
//     checkout --recurse-submodules` and a clone's git flags (ghroute.TargetOf).
var ghForcedGitConfig = [][2]string{
	{"http.sslVerify", "true"},
	{"submodule.recurse", "false"},
	{"fetch.recurseSubmodules", "false"},
	{"push.recurseSubmodules", "no"},
}

// ghChildGitConfig is the GIT_CONFIG_COUNT block the git gh runs reads, as it reads `-c`: of the
// caller's GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pairs, only those that are one of the pairs the
// runtime itself sets (sandbox.GitConfigPairs: github.com's credential helper reset and set to
// `legion git-credential`, useHttpPath, core.fsmonitor, core.hooksPath and the four pack settings
// of workspace.PackWindowConfig), key and value alike, in the caller's order, then
// ghForcedGitConfig. Automatic maintenance stays disabled by the shared clone's persisted
// configuration. Any other pair the caller names (an http.proxy, an http.sslCAInfo, an
// http.sslVerify, a url.<base>.insteadOf, an include.path, another credential helper, a
// core.sshCommand or core.gitProxy) is dropped, whatever its case or URL scope. A count that is no
// count, and a pair with a half missing, are dropped too; withGitHubUseHTTPPath then adds its own
// entry after these.
func ghChildGitConfig(environ []string) []string {
	env := map[string]string{}
	for _, pair := range environ {
		if name, value, ok := strings.Cut(pair, "="); ok {
			env[name] = value
		}
	}
	var pairs [][2]string
	if count, err := strconv.Atoi(env["GIT_CONFIG_COUNT"]); err == nil {
		allowed := sandbox.GitConfigPairs()
		// A count past the variables the environment holds names pairs that are not there.
		for i := range min(count, len(environ)) {
			key, hasKey := env["GIT_CONFIG_KEY_"+strconv.Itoa(i)]
			value, hasValue := env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)]
			if !hasKey || !hasValue {
				continue
			}
			normalized := gitConfigKey(key)
			if slices.ContainsFunc(allowed, func(pair [2]string) bool {
				return pair[1] == value && gitConfigKey(pair[0]) == normalized
			}) {
				pairs = append(pairs, [2]string{key, value})
			}
		}
	}
	pairs = append(pairs, ghForcedGitConfig...)
	out := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(len(pairs))}
	for i, pair := range pairs {
		out = append(out, "GIT_CONFIG_KEY_"+strconv.Itoa(i)+"="+pair[0], "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"="+pair[1])
	}
	return out
}

// gitConfigKey is a git configuration key as git compares one: its section and its variable name
// lowercased, and the subsection between them, a URL in `credential.<url>.helper`, as written.
func gitConfigKey(key string) string {
	first, last := strings.Index(key, "."), strings.LastIndex(key, ".")
	if first < 0 || first == last {
		return strings.ToLower(key)
	}
	return strings.ToLower(key[:first]) + key[first:last] + strings.ToLower(key[last:])
}

// withGitHubUseHTTPPath adds credential.https://github.com.useHttpPath=true to env's GIT_CONFIG_COUNT
// entries, which git reads as it reads `-c`, so the git gh runs tells its credential helper the
// repository's path, whose owner `legion git-credential` answers for. A GIT_CONFIG_COUNT that is no
// count is refused, named by its place.
func withGitHubUseHTTPPath(env []string) ([]string, error) {
	count := 0
	for _, pair := range env {
		if value, ok := strings.CutPrefix(pair, "GIT_CONFIG_COUNT="); ok {
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("GIT_CONFIG_COUNT holds %s, which is no count, so git's configuration cannot be extended; unset it", ghroute.Shown(value, "a value that is not printed"))
			}
			count = n
		}
	}
	key, value := fmt.Sprintf("GIT_CONFIG_KEY_%d", count), fmt.Sprintf("GIT_CONFIG_VALUE_%d", count)
	out := make([]string, 0, len(env)+3)
	for _, pair := range env {
		if name, _, _ := strings.Cut(pair, "="); name != "GIT_CONFIG_COUNT" && name != key && name != value {
			out = append(out, pair)
		}
	}
	return append(out, key+"=credential.https://github.com.useHttpPath", value+"=true", fmt.Sprintf("GIT_CONFIG_COUNT=%d", count+1)), nil
}
