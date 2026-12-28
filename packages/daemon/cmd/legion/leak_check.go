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

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

const (
	leakCheckPrePushUsage     = "usage: legion leak-check pre-push <remote> <url>  (git's pre-push hook runs it, never a person: git's update lines on standard input, the repository as the working directory)"
	leakCheckTextUsage        = "usage: legion leak-check text <kind>  (the text on standard input, <kind> what a refusal calls the write)"
	leakCheckCredentialsUsage = "usage: legion leak-check credentials <kind>  (the text on standard input, <kind> what a refusal calls the write; gitleaks' default rule set, its global true/false/null regex and curl-auth-user's placeholder, variable and placeholder-pair regexes anchored, and a rule for Dispatch's agent token, with the allowlists of a Dispatch document token, a personal token's id (\"token_id\":\"<uuid>\") and an SSH key's fingerprint (key SHA256:<43 base64>); a refusal ends with the line `rules: <id>,<id>`; a short or low-entropy password, or one that holds a common word such as admin, is not refused, since gitleaks' generic-api-key skips it by its length and entropy bounds and its stopwords)"
)

var leakCheckStdin io.Reader = os.Stdin

var prepushCheckPath = "/opt/legion/githooks/prepush-check"

func newLeakCheckCommand(stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{
		Use:    "leak-check",
		Short:  "run the leak guard over a write the shell is about to make: git's pre-push hook runs its pre-push form, the rule file's port test runs its text form, and the rebuild tool's stage runs its credentials form (never a person)",
		Hidden: true,
	},
		leakCheckCommand("pre-push <remote> <url>", 2, leakCheckPrePushUsage, "check a push before git makes it, and clear with no check one that can only write to a path on this machine", runLeakCheckPrePush, stderr),
		leakCheckCommand("text <kind>", 1, leakCheckTextUsage, "check a text about to be published", runLeakCheckText, stderr),
		leakCheckCommand("credentials <kind>", 1, leakCheckCredentialsUsage, "check a text for credentials and private keys alone, by gitleaks' default rules and a rule for Dispatch's agent token", runLeakCheckCredentials, stderr),
	)
}

func leakCheckCommand(use string, words int, usage, short string, do func(ctx context.Context, args []string, stderr io.Writer) int, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:    use,
		Short:  short,
		Hidden: true,
		RunE: clicmd.Runs(func(ctx context.Context, args []string) int {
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

type clearedPush struct {
	guard *leakguard.Guard
	req   leakguard.PushRequest
	lines []byte
}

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
	env := clicmd.EnvironmentOf(environ)
	call := newGhCall(env, stderr)
	call.kind, call.command = ghKindPrePush, "leak-check pre-push"
	call.repository = leakguard.RepoFromURL(url)
	if readEnv := clicmd.EnvironmentOf(ghGuardReadEnviron(environ)); ghroute.CallerToken(readEnv) == "" {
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
	guard := leakguard.New(leakguardOptions(leakguard.Options{
		OnCurl: call.curlRead(ghKindPrePush), RoleState: ghRoleStateBase,
		GhRead: ghGuardRead(env, call.relays, call.guardRepository), Env: environ,
		OnVisibility: call.guardAnswered, OnTLSTimeout: guardTLS.told, Stderr: stderr,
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

type prepushStep struct {
	lines            []byte
	remote, url, ref string
}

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

const prepushStepStopBound = 240 * time.Second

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

func prepushStepCancel(ctx context.Context) syscall.Signal {
	if status, ok := signalled(ctx); ok {
		return syscall.Signal(status - 128)
	}
	return syscall.SIGTERM
}

func runLeakCheckText(ctx context.Context, args []string, stderr io.Writer) int {
	kind := args[0]
	text, err := io.ReadAll(leakCheckStdin)
	if err != nil {
		return leakCheckReport(ctx, stderr, kind, &leakguard.SetupFailure{What: kind, Why: "the text could not be read", Err: err})
	}
	guard := leakguard.New(leakguardOptions(leakguard.Options{}))
	return leakCheckReport(ctx, stderr, kind, guard.Text(ctx, leakguard.TextRequest{Text: string(text)}))
}

func runLeakCheckCredentials(ctx context.Context, args []string, stderr io.Writer) int {
	kind := args[0]
	text, err := io.ReadAll(leakCheckStdin)
	if err != nil {
		return leakCheckReport(ctx, stderr, kind, &leakguard.SetupFailure{What: kind, Why: "the text could not be read", Err: err})
	}
	return leakCheckReport(ctx, stderr, kind, leakguard.CheckCredentials(ctx, kind, string(text)))
}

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
