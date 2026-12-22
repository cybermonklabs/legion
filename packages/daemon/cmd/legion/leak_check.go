package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const (
	leakCheckPrePushUsage     = "usage: legion leak-check pre-push <remote> <url>  (git's pre-push hook runs it, never a person: git's update lines on standard input, the repository as the working directory)"
	leakCheckTextUsage        = "usage: legion leak-check text <kind>  (the text on standard input, <kind> what a refusal calls the write)"
	leakCheckCredentialsUsage = "usage: legion leak-check credentials <kind>  (the text on standard input, <kind> what a refusal calls the write; gitleaks' default rule set, its global true/false/null regex and curl-auth-user's placeholder, variable and placeholder-pair regexes anchored, and a rule for Dispatch's agent token, with the allowlists of a Dispatch document token, a personal token's id (\"token_id\":\"<uuid>\") and an SSH key's fingerprint (key SHA256:<43 base64>); a refusal ends with the line `rules: <id>,<id>`; a short or low-entropy password, or one that holds a common word such as admin, is not refused, since gitleaks' generic-api-key skips it by its length and entropy bounds and its stopwords)"
)

// leakCheckStdin is where the command reads the write it checks — git's update lines for a
// pre-push, the text itself for a text or a credentials scan: the process's own standard input,
// which a test replaces.
var leakCheckStdin io.Reader = os.Stdin

// prepushCheckPath is the push step the hook's command runs for a push the leak check cleared
// to a destination the trusted list holds (runLeakCheckPrePush): the worker image's root-owned
// script beside the pre-push hook (packages/daemon/docker/githooks/prepush-check). A build moves
// it only at link time, with `-ldflags "-X main.prepushCheckPath=<path>"`, as a test does; no
// environment variable, git setting or file the role can write names it.
var prepushCheckPath = "/opt/legion/githooks/prepush-check"

// newLeakCheckCommand is `legion leak-check`, the image's shell door to
// packages/daemon/internal/leakguard: the guard the daemon runs in process is the one a pod's git
// hook and a pod's own scripts run here, so one set of rules answers for every write the guard
// reads. Two of its commands are the two shapes a write reaches the guard in from a shell: a push,
// which git's pre-push hook runs, and a piece of text, which anything about to publish one runs.
// The pre-push form clears with no check a push that can only write to a path on this machine,
// and the guard reads no such push; for a push the guard cleared to a destination the
// deployment's trusted list holds, it then runs the push step (runLeakCheckPrePush).
// The third, credentials, is no write to a public place: it scans a text that may stay inside
// the company but must hold no secret with gitleaks' default rule set and a rule for Dispatch's
// agent token, with the allowlists of a Dispatch document token, a personal token's id and an
// SSH key's fingerprint (runLeakCheckCredentials).
func newLeakCheckCommand(stderr io.Writer) *cobra.Command {
	return group(&cobra.Command{
		Use:    "leak-check",
		Short:  "run the leak guard over a write the shell is about to make: git's pre-push hook runs its pre-push form, the rule file's port test runs its text form, and the rebuild tool's stage runs its credentials form (never a person)",
		Hidden: true,
	},
		leakCheckCommand("pre-push <remote> <url>", 2, leakCheckPrePushUsage, "check a push before git makes it, and clear with no check one that can only write to a path on this machine", runLeakCheckPrePush, stderr),
		leakCheckCommand("text <kind>", 1, leakCheckTextUsage, "check a text about to be published", runLeakCheckText, stderr),
		leakCheckCommand("credentials <kind>", 1, leakCheckCredentialsUsage, "check a text for credentials and private keys alone, by gitleaks' default rules and a rule for Dispatch's agent token", runLeakCheckCredentials, stderr),
	)
}

// leakCheckCommand is one shape of `legion leak-check`: it takes words words, and any other count
// is a usage error, the guard's StatusSetupFailure, with usage on stderr.
//
// The guard starts each of its children, the shared check among them, in a process group of its
// own (leakguard's Guard.run), which none of the terminal's signals reach: git runs its pre-push
// hook, and so this command, in the terminal's foreground group with git. So the guard runs under
// a context that ends on a SIGINT or a SIGTERM (main's signal.NotifyContext, which cobra hands
// every command) and on a SIGHUP, which this command catches while the shape runs and reports
// (hangupCancels), and the end of that context stops the child's group. Without the SIGHUP, a
// pane that closes during a push would kill this command where it stood and leave the shared check
// running, reparented and waited for by nobody. A signal that ended the context before the guard's
// answer is reported ends the command with 128+<signal> rather than with the setup failure its
// stopped check reads as (leakCheckReport), which refuses the push either way.
func leakCheckCommand(use string, words int, usage, short string, do func(ctx context.Context, args []string, stderr io.Writer) int, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:    use,
		Short:  short,
		Hidden: true,
		RunE: runs(func(ctx context.Context, args []string) int {
			if len(args) != words {
				fmt.Fprintln(stderr, usage)
				return leakguard.StatusSetupFailure
			}
			guarded, stop := hangupCancels(ctx)
			defer stop()
			return do(guarded, args, stderr)
		}),
	}
}

// runLeakCheckPrePush checks a push before git sends it: the leak check (leakCheckPrePush), then,
// for a push it cleared that is not local, the trusted destination's optional push step
// (prepushStepOf), and then one final source reread (leakguard's Guard.RecheckPushRefs). The leak
// check's call has ended before the step's decision, so its record is the guard's alone and its
// GitHub relays are closed before the step runs the pushed commit's own code. A signal ends the
// command with 128 plus the signal and starts no git after it: one before the step keeps exec from
// starting it, and one during the step is answered once the step ends (prepushStep.run).
func runLeakCheckPrePush(ctx context.Context, args []string, stderr io.Writer) int {
	status, push := leakCheckPrePush(ctx, args, stderr)
	if push == nil {
		return status
	}
	req := push.req
	if step := prepushStepOf(ctx, push.guard, req.Dir, req.Remote, req.URL, push.lines, stderr); step != nil {
		if status := step.run(ctx, stderr); status != leakguard.StatusClean {
			return status
		}
	}
	return leakCheckReport(ctx, stderr, "", push.guard.RecheckPushRefs(ctx, req))
}

// clearedPush is a push the leak check cleared that is not local: the guard that checked it, the
// push as the guard read it, and git's update lines as the hook read them, which the push step and
// the source reread take (runLeakCheckPrePush).
type clearedPush struct {
	guard *leakguard.Guard
	req   leakguard.PushRequest
	lines []byte
}

// leakCheckPrePush is the leak check of the push git hands the hook, and the push it cleared: nil
// where nothing more runs, for a push it refused or could not check, a signal, and a push that can
// only write to a path on this machine (leakguard's Guard.StaysLocal). It clears such a push
// before the guard runs: no shared check is found or run, no commit is read and nothing is
// printed, since it copies bytes already on this machine's disk and a later push of them to a
// host through the pod's git wrapper meets this hook again. Every other push gets the guard
// (leakguard's Guard.Push) over the update lines read once from standard input. A stall of the TLS
// handshake the guard's own gh read met (guardTLSTimeout) is recorded after the guard's answer is
// reported, as `legion gh` records one once its call is over (recordGuardTLSTimeout). The call's
// record ends as this returns (ghCallRecord.end): its final line carries the guard's status and
// the guard's seconds, and the call's relays close. In a pane or a pod, which names LEGION_GH_PATH
// and puts the wrapper that runs `legion gh` first on PATH, the guard reads the destination's
// visibility with the real gh itself, as `legion gh` routes that read (ghGuardRead), and starts no
// `legion gh` for it; elsewhere it runs `gh` from PATH.
func leakCheckPrePush(ctx context.Context, args []string, stderr io.Writer) (status int, push *clearedPush) {
	remote, url := args[0], args[1]
	what := leakguard.PushName(remote)
	setupFailure := func(why string, err error) (int, *clearedPush) {
		return leakCheckReport(ctx, stderr, "", &leakguard.SetupFailure{What: what, Why: why, Err: err}), nil
	}
	lines, err := io.ReadAll(leakCheckStdin)
	if err != nil {
		return setupFailure("git's update lines could not be read", err)
	}
	updates, err := leakguard.ParseUpdates(bytes.NewReader(lines))
	if err != nil {
		return setupFailure("git's update lines could not be read", err)
	}
	dir, err := os.Getwd()
	if err != nil {
		return setupFailure("the repository the hook runs in could not be read", err)
	}
	var guardTLS guardTLSTimeout
	environ := ghRoutedEnviron(os.Environ())
	env := environmentOf(environ)
	call := newGhCall(env, stderr)
	call.kind, call.command = ghKindPrePush, "leak-check pre-push"
	call.repository = leakguard.RepoFromURL(url)
	// The owner and the app slug are both read from the environment the guard's visibility read
	// runs with (ghGuardReadEnviron): where the read drops the caller's token variables, the line
	// names the app GIT_AUTHOR_NAME names and the owner ghCallOwner gives for the directory the
	// pushed repository routes to, else GH_CONFIG_DIR, as with no caller's token.
	if readEnv := environmentOf(ghGuardReadEnviron(environ)); ghroute.CallerToken(readEnv) == "" {
		dir := env["GH_CONFIG_DIR"]
		owner, name, _ := strings.Cut(call.repository, "/")
		if call.repository != "" {
			if routed, err := ghroute.DirFor(env["LEGION_GH_OWNERS_DIR"], owner, name); err == nil {
				dir = routed
			}
		}
		call.owner = ghCallOwner(readEnv, dir, owner)
		call.appSlug = ghAppSlug(readEnv)
	}
	defer func() { call.end(status) }()
	var credentialHelper string
	if env["LEGION_GIT_CREDENTIAL_CONFIG_DIR"] != "" {
		var err error
		credentialHelper, err = os.Executable()
		if err != nil {
			return setupFailure("the Git credential helper could not be located", err)
		}
	}
	guard := leakguard.New(leakguardOptions(leakguard.Options{
		OnCurl: call.curlRead(ghKindPrePush), RoleState: ghRoleStateBase,
		GhRead: ghGuardRead(env, call.relays, call.guardRepository), Env: environ,
		GitCredentialHelper: credentialHelper,
		OnVisibility:        call.guardAnswered, OnTLSTimeout: guardTLS.told, Stderr: stderr,
	}))
	if guard.StaysLocal(ctx, dir, url) {
		return leakguard.StatusClean, nil
	}
	req := leakguard.PushRequest{Dir: dir, Remote: remote, URL: url, Updates: updates}
	status = leakCheckReport(ctx, stderr, "", guard.Push(ctx, req))
	if signal, ok := recordGuardTLSTimeout(ctx, guardTLS, stderr); ok {
		return signal, nil
	}
	if status != leakguard.StatusClean {
		return status, nil
	}
	return status, &clearedPush{guard: guard, req: req, lines: lines}
}

// prepushStep is one run of the push step, prepushCheckPath: git's update lines as the hook read
// them, and its three arguments, the remote's name and the URL git handed the hook and the
// remote-tracking ref of the destination's default branch, "" for none.
type prepushStep struct {
	lines            []byte
	remote, url, ref string
}

// prepushStepOf is the push step of a push the leak check cleared, which is not local, or nil for
// none. It reads the deployment's trusted list at prepushRepositoriesFile alone
// (ghconfig.ReadPrepushRepositories), and a destination whose URL the list does not hold
// (prepushTrusted) gets none, with nothing printed and nothing more read; a list that cannot be
// read trusts no repository, with one line that says so. For a listed destination it reads the ref
// (leakguard's Guard.DefaultBranchRef), through the guard's own git, for a push to a URL from the
// first remote whose URL names the repository that URL names (prepushSameRepository). A `git
// remote` that fails, or a read the bound stops, prints one line and leaves the ref empty, so the
// step runs and says that it checked nothing; a remote whose `git remote get-url` fails is passed
// over, with nothing printed.
func prepushStepOf(ctx context.Context, guard *leakguard.Guard, dir, remote, url string, lines []byte, stderr io.Writer) *prepushStep {
	list, err := ghconfig.ReadPrepushRepositories(prepushRepositoriesFile)
	if err != nil {
		fmt.Fprintln(stderr, "prepush: the trusted list could not be read, so no repository is trusted: "+err.Error())
		return nil
	}
	if !prepushTrusted(list, url) {
		return nil
	}
	ref, err := guard.DefaultBranchRef(ctx, dir, remote, func(remoteURL string) bool { return prepushSameRepository(url, remoteURL) })
	if err != nil {
		fmt.Fprintln(stderr, "prepush: "+err.Error())
	}
	return &prepushStep{lines: lines, remote: remote, url: url, ref: ref}
}

// prepushStepStopBound is how long a push step a signal reached may take to end before it is
// killed: the step's own bound (bound= in packages/daemon/docker/githooks/prepush-check, which
// TestThePushStepsStopBoundIsTheStepsOwnBound holds this to), by which every process of the step
// has ended, its cleanup after a signal included, so the kill reaches only a step that broke that
// bound.
const prepushStepStopBound = 240 * time.Second

// run runs the push step as a child in the hook's own process group, on the hook's own standard
// output and error descriptors, and answers its status: a nonzero one is the hook's, and the
// source reread follows a step that exits 0. The end of ctx sends the step the signal that ended
// it (prepushStepCancel), and a step that has not ended prepushStepStopBound later is killed. So a
// signal sent to the hook's process alone reaches the step once. A terminal's signal goes to its
// whole foreground group, the step among it, so the step gets that one twice, from the terminal
// and from the hook; the shipped step's stop ignores the repeat, since its first act sets INT,
// TERM and HUP to be ignored. A step that cannot start prints the incomplete-check line and
// answers 0, which allows the final reread. A signal that ended ctx is answered as 128 plus that
// signal where it kept the step from starting, since exec starts nothing under an ended ctx, and
// where the step exited 0 after it, so no reread runs after a signal.
func (s *prepushStep) run(ctx context.Context, stderr io.Writer) int {
	cmd, err := s.start(ctx)
	if err != nil {
		if signal, ok := signalled(ctx); ok {
			return signal
		}
		fmt.Fprintf(stderr, "prepush: the push step could not start (%v), not checked\n", err)
		return leakguard.StatusClean
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); errors.As(err, &exit) {
		return procgroup.ExitStatus(exit.ProcessState)
	}
	if signal, ok := signalled(ctx); ok {
		return signal
	}
	return leakguard.StatusClean
}

// start starts the push step under ctx, with git's update lines on its standard input from a
// temporary file that is unlinked before the step starts, so nothing is left of it once the step
// ends, or answers why the step could not start.
func (s *prepushStep) start(ctx context.Context) (*exec.Cmd, error) {
	keepFailure := func(err error) error {
		return fmt.Errorf("keep git's update lines for it: %w", err)
	}
	file, err := unlinkedTemp("legion-prepush-lines-")
	if err != nil {
		return nil, keepFailure(err)
	}
	defer file.Close()
	if _, err := file.Write(s.lines); err != nil {
		return nil, keepFailure(err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, keepFailure(err)
	}
	cmd := exec.CommandContext(ctx, prepushCheckPath, s.remote, s.url, s.ref)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = file, os.Stdout, os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(prepushStepCancel(ctx)) }
	cmd.WaitDelay = prepushStepStopBound
	if err := cmd.Start(); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return nil, fmt.Errorf("run %s: %w", prepushCheckPath, err)
	}
	return cmd, nil
}

// prepushStepCancel is the signal the push step gets when ctx ends: the SIGINT, SIGTERM or SIGHUP
// that ended it (signalled), and SIGTERM for an end no signal made.
func prepushStepCancel(ctx context.Context) syscall.Signal {
	if status, ok := signalled(ctx); ok {
		return syscall.Signal(status - 128)
	}
	return syscall.SIGTERM
}

// runLeakCheckText is the text half: the whole of standard input is the text, its first line the
// title and the rest the body, and kind is what a refusal calls it ("the pull request body").
// It names no destination repository, which the guard reads as public and so scans, the
// fail-closed answer: a caller that runs this knows it is about to publish the text. Its one
// caller today is .github/scripts/check-private-names-port.test.sh, which drives this door and
// the frozen check-private-names.sh over one fixture set and compares their verdicts.
func runLeakCheckText(ctx context.Context, args []string, stderr io.Writer) int {
	kind := args[0]
	text, err := io.ReadAll(leakCheckStdin)
	if err != nil {
		return leakCheckReport(ctx, stderr, kind, &leakguard.SetupFailure{What: kind, Why: "the text could not be read", Err: err})
	}
	guard := leakguard.New(leakguardOptions(leakguard.Options{}))
	return leakCheckReport(ctx, stderr, kind, guard.Text(ctx, leakguard.TextRequest{Text: string(text)}))
}

// runLeakCheckCredentials is the credentials half: the whole of standard input is the text, and
// kind is what a refusal calls it ("rebuilt case"). It runs gitleaks' own default rule set, seven
// of its allowlist regexes anchored, and a rule for Dispatch's agent token, `dsp_` and 43 URL-safe
// base64 characters, with the allowlists of a Dispatch document token, a personal token's id in a
// Dispatch act (`"token_id":"<uuid>"`) and an SSH key's fingerprint after the word key
// (`key SHA256:<43 base64>`), and nothing else (leakguard.CheckCredentials): no shared
// check, no private-name rule file, no visibility read, so a customer's name, a private name or
// private code passes it, and a credential or a private key does not. Its caller is the rebuild
// tool's stage (packages/pi-legion/scripts/skill-scenarios/rebuild.ts), for a planning case that
// opts in: the case goes to a build bucket that other builds of the company read and that must
// hold no secret, not to a public place. A refusal names the line and the id of each rule that
// matched, to 40 lines, then the line `rules: <id>,<id>` with the id of every rule that matched,
// and never the text, so the stage keeps every id in its record however many findings there are
// (leakCheckReport prints it); its statuses are the text form's.
func runLeakCheckCredentials(ctx context.Context, args []string, stderr io.Writer) int {
	kind := args[0]
	text, err := io.ReadAll(leakCheckStdin)
	if err != nil {
		return leakCheckReport(ctx, stderr, kind, &leakguard.SetupFailure{What: kind, Why: "the text could not be read", Err: err})
	}
	return leakCheckReport(ctx, stderr, kind, leakguard.CheckCredentials(ctx, kind, string(text)))
}

// leakCheckReport prints one answer of the guard and is the status to exit with. A cleared write
// prints nothing here, and so does one cleared with no rule file named: the guard then ran the
// shared check alone, where one runs, and the daemon's boot has said once that the deployment
// names no rule file.
// Separately, a push can print one `legion leak-check:` line if the guard could not read a fork
// parent, one if it could not remove a scratch repository, and one if, in a partial clone, it
// could not fetch together the blobs the clone lacks that the push is read from. No such line
// refuses the push.
//
// A refusal prints the guard's own report. One by the private-name rules — the deployment's rule
// file, which LEGION_PRIVATE_NAME_RULES_FILE names — shows, for each finding, the record, the
// rule's description, the text that matched and the line it stands on: the agent about to make
// the write wrote that text, so there is nothing in it to hide from the agent the refusal is shown
// to. One by the credential rules (the credentials form) shows, for each finding, the line and
// the rule's id alone, and last the ids of every rule that matched, since its caller keeps the
// report where the text must not go. A setup
// failure prints the guard's own line, which says it is one, so a person reading a log
// tells a broken pod from a write that names something private; and a not-found prints the
// guard's line for a destination GitHub answers 404 for, which is neither.
//
// The statuses are the shared public leak check's own vocabulary, which is what a pre-push hook
// needs, and they are the guard's exported constants rather than a second copy of the three
// numbers: 0 for a write it cleared, 3 for one it refused, and 2 for a check that could not be
// made to run and for a destination GitHub answers 404 for. A usage error above is 2 as well — a
// call nobody could read is a call nobody has checked — and so is an error of none of the guard's
// three kinds, which fails closed.
//
// what renames the write where the caller has a better word for it than the guard's own — the
// text shape's kind — and leaves the guard's wording alone when it is empty, which is what the
// push shape wants: the guard already calls it "the push to origin".
//
// A signal that ended ctx — main's SIGINT or SIGTERM, or the SIGHUP leakCheckCommand catches — is
// the status whatever the guard answered, 128+<signal> (endedBySignal), and nothing is printed:
// the guard's answer is then the setup failure of a check the signal stopped, which says nothing
// about the write and is not reported as if it did. The push is refused either way.
func leakCheckReport(ctx context.Context, stderr io.Writer, what string, err error) int {
	if status, ok := signalled(ctx); ok {
		return status
	}
	if err == nil {
		return leakguard.StatusClean
	}
	var refusal *leakguard.Refusal
	if errors.As(err, &refusal) {
		refusal.What = cmp.Or(what, refusal.What)
		fmt.Fprintln(stderr, refusal.Error())
		return leakguard.StatusRefused
	}
	var setup *leakguard.SetupFailure
	if errors.As(err, &setup) {
		setup.What = cmp.Or(what, setup.What)
		fmt.Fprintln(stderr, setup.Error())
		return leakguard.StatusSetupFailure
	}
	var notFound *leakguard.NotFound
	if errors.As(err, &notFound) {
		notFound.What = cmp.Or(what, notFound.What)
		fmt.Fprintln(stderr, notFound.Error())
		return leakguard.StatusSetupFailure
	}
	fmt.Fprintln(stderr, (&leakguard.SetupFailure{
		What: cmp.Or(what, "the write"),
		Why:  "the guard answered with none of a refusal, a setup failure and a not-found answer",
		Err:  err,
	}).Error())
	return leakguard.StatusSetupFailure
}
