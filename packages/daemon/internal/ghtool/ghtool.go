// Package ghtool runs the GitHub CLI for a stopped agent's answer. Open writes an
// installation-wide read bundle, with one directory per owner and configured rename routing.
// Writes use a separate credential for the claim's repository only. Close removes both.
// A call runs only when it is one of the tool's commands (the allow list, checked before any
// process starts), parsed using the pane's repository routing rules (internal/ghroute), and cleared
// by the same public leak guard as a pane's `legion gh` (internal/leakguard), with
// the agent's Legion footer on every comment or review it posts, under a scrubbed environment, a
// time bound and an output bound, and recorded before it runs and finished after
// (answer_tool_calls). A review runs only while its pull request's head matches the head the
// agent's recorded round read. Stopped approvals go through the daemon's recorded review route.
// Their restart lookup reads committed submissions, not GitHub footers.
package ghtool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Agent is the stopped agent a call runs as: its issue, role, session and phase (the footer names
// the session and phase), the repository its issue targets, whose owner its role's App writes to,
// and the configured id of that App (config.GitHubApps), which the log line names beside its role.
// Head is the head its recorded round read: the commit its role's phases row records it completed
// against (record.PhaseRow.HandoffCommit), "" when the row records none. A review's footer names
// it, and a review runs only while it is the pull request's current head (Run). PullRequest is the
// number of the issue's pull request the daemon's record holds, 0 for none, which the tool's
// usage names beside the repository (Usage).
type Agent struct {
	Issue       string
	Role        claim.Role
	Session     string
	Phase       string
	Repository  ghrepo.Repository
	AppID       string
	Head        string
	PullRequest int
}

// Usage is how the agent calls the tool: on its issue's repository and pull request.
func (a Agent) Usage() Usage { return Usage{Repository: a.Repository, PullRequest: a.PullRequest} }

// CallRecorder is where every call of the loop's tools is recorded (answer_tool_calls): started
// before it runs and finished after. *store.Store is the daemon's.
type CallRecorder interface {
	StartAnswerToolCall(ctx context.Context, call store.AnswerToolCall) error
	FinishAnswerToolCall(ctx context.Context, question string, seq int, result string, exit *int, at time.Time) error
}

// Recorder is where every gh call is recorded (CallRecorder), and read back for a restart's
// Lookup. *store.Store is the daemon's.
type Recorder interface {
	CallRecorder
	AnswerToolCall(ctx context.Context, question string, seq int) (store.AnswerToolCall, bool, error)
}

// Host is what every answer's calls run with. GH is the real gh boot found on the daemon's own
// host; Git the host's git, whose directory joins gh's on the call's PATH ("" for none); Legion
// this binary, absolute, which the wrapper GH_PATH names runs as `legion gh`. StateDir is the
// daemon's state directory, under whose answers/ each answer's directory lives. Credential is the
// function the installation-wide read bundle comes from, appauth.GitHubReadCredential over the
// daemon's App tokens. It routes the same owners and renames as a pane's bundle. WriteCredential
// mints only for the claim's repository, never for the repository named by the call. A missing
// WriteCredential disables writes without disabling reads. Both use the App the agent's role acts
// as on its issue (appauth.RoleApps.Of), implement for an implementer or a merger, review for
// every other role of Legion's, a role of the deployment's as its github_app names and a role of
// the issue's plan as the App of its type, and refuses a role that acts as no App before anything
// is minted. The App each call's record and log line name is the one the bundle's default
// directory was minted as (ghconfig.Rendered.App, Answer.app), so the App a call names is the App
// whose token it runs with. Calls records each call, Log takes its line, Now is the clock.
//
// The last four are the leak guard's, which every call passes before gh is handed anything
// (Answer.leakGuard). LeakCheck is the shared public leak check the guard runs, required and
// asked at each call (LeakChecker), which hands the guard the check's path and its installed
// bytecode pair, if any: a Kubernetes daemon's copy, installed at its pin (LeakCheck, which refuses
// the call until an install lands), or a tmux daemon's machine check, resolved in Environ at each
// call (MachineLeakCheck, which refuses the call with the setup failure naming the missing check
// where the machine carries none). The daemon picks one per runtime.
// LeakCheckManifestSHA256 is the deployment's manifest digest (leakguard.Setting.ManifestSHA256,
// config's leak_check), which the guard is told as leakguard.CheckerVar (Answer.guardEnv) and
// holds the check LeakCheck answers to, as a pane's or a pod's guard holds its role's; "" is a
// deployment that names no check, whose guard is told none.
// PrivateNameRules is the deployment's private-name rule file, its bytes verbatim as boot read and
// compiled them (the launch secret leakguard.RulesSecret every launch carries, internal/daemon's
// launchSecrets), and "" for a deployment that names none. Each answer writes it into a file of
// its own (Open) and names that file to the guard as leakguard.RulesFileVar (Answer.guardEnv), as
// a role's runtime writes the launch secret into a file of the launch's own behind that pointer:
// so a write the loop makes for a stopped agent is refused by the rules a running agent's write is
// refused by, and a deployment that names no file runs none in the loop, as in a role, where the
// guard runs the shared check alone and reads no visibility.
// Environ is the daemon's own environment (os.Environ() form), of which the guard's own children —
// the check, and the gh read of a repository's visibility — start from the names guardKeeps
// allows; nil is this process's own, read at each call. It is the daemon's and not the call's: a
// call's environment carries two directories on its PATH and nothing else, which is no
// environment a shell script can run in, and resolves no check at all (Answer.guardEnv).
type Host struct {
	GH                      string
	Git                     string
	Legion                  string
	StateDir                string
	Credential              appauth.RoleCredential
	WriteCredential         func(context.Context, appauth.AppRole, ghrepo.Repository) (appauth.Lease, error)
	Calls                   Recorder
	Log                     *slog.Logger
	Now                     func() time.Time
	LeakCheck               LeakChecker
	LeakCheckManifestSHA256 string
	PrivateNameRules        string
	Environ                 []string

	// SubmitApproval is the daemon's recorded submission route for a stopped answer's pr review --approve.
	SubmitApproval func(context.Context, Agent, string, int, string) (int64, error)
	// LookupApproval reads committed provenance only. It must never submit or apply a review.
	LookupApproval func(context.Context, Agent, string, int, string, time.Time) (int64, error)
}

// Answer is one answer's gh environment, Open's: the agent, the question, the agent's credential
// bundle and its default directory, the empty directories a call runs in, the directory the leak
// guard copies the check into, the answer's copy of the deployment's private-name rule file, the
// wrapper GH_PATH names, the agent's usage as a refusal ends with it, rendered once, and the gh
// help its calls have read. Close removes it.
type Answer struct {
	host  Host
	agent Agent
	// app is the GitHub App the bundle's default directory was minted as (ghconfig.Rendered.App of
	// the Dirs entry Default names, which host.Credential set), which each call's record and log
	// line name.
	app      appauth.AppRole
	question string
	// dir is <state_dir>/answers/<question>/gh, everything below it the answer's own.
	dir    string
	owners string
	// defaultDir is the gh directory of the bundle's default owner, the issue's own repository's,
	// under owners (ghconfig.Dir): the one a call naming no repository runs with, and every help
	// read's (Answer.route). writeDir holds only the claim's write credential.
	defaultDir, writeDir                  string
	home, config, cache, data, state, cwd string
	// copies is dir's leak-check-copies, where the guard of each call makes its private copy of
	// the check under the deployment's digest (Answer.leakGuard, leakguard.Options.PrivateCopyBase).
	copies string
	// rules is dir's private-name-rules.toml, the deployment's rule file as boot read it
	// (Host.PrivateNameRules), which the guard of each call runs (Answer.guardEnv); "" where the
	// deployment names none.
	rules   string
	wrapper string
	usage   string
	// helps is gh's help of each command path a call has read (Answer.help), keyed by the path,
	// guarded by helpsMu: the calls of one model turn run at once.
	helpsMu sync.Mutex
	helps   map[string]string
}

// Open builds question's gh environment for agent once, before its first call: a fresh 0700
// directory <state_dir>/answers/<question>/gh (MakeAnswerDir: whatever an earlier run of the same
// question left there removed first) holding the agent's read bundle (host.Credential for its issue,
// its role and that issue's repository, written with ghconfig.WriteBundle), the empty HOME, XDG
// and working directories every call runs with, the 0700
// directory the leak guard copies the check into, the deployment's private-name rule file, 0600,
// where it names one (host.PrivateNameRules), and the GH_PATH wrapper. A step that fails removes
// what the earlier ones made (RemoveAnswerDir). It logs the App and owners the bundle holds, never
// a token.
func Open(ctx context.Context, host Host, agent Agent, question string) (*Answer, error) {
	switch {
	case !filepath.IsAbs(host.GH):
		return nil, fmt.Errorf("the gh tool's gh %q is not an absolute path", host.GH)
	case host.Git != "" && !filepath.IsAbs(host.Git):
		return nil, fmt.Errorf("the gh tool's git %q is not an absolute path", host.Git)
	case !filepath.IsAbs(host.Legion):
		return nil, fmt.Errorf("the gh tool's legion %q is not an absolute path", host.Legion)
	case host.StateDir == "" || host.Credential == nil || host.Calls == nil || host.Log == nil || host.Now == nil:
		return nil, errors.New("the gh tool's host lacks its state directory, credential, recorder, log or clock")
	case host.LeakCheck == nil:
		return nil, errors.New("the gh tool's host names no shared public leak check for its guard to run before every call")
	case agent.Repository.IsZero():
		return nil, fmt.Errorf("the gh tool for %s's %s: the issue's repository is unknown", agent.Issue, agent.Role)
	}
	dir, err := MakeAnswerDir(host.StateDir, question, "gh", "home", "work", filepath.Join("xdg", "config"), filepath.Join("xdg", "cache"),
		filepath.Join("xdg", "data"), filepath.Join("xdg", "state"), "leak-check-copies", "bin")
	if err != nil {
		return nil, err
	}
	a := &Answer{host: host, agent: agent, question: question, dir: dir, usage: agent.Usage().String(), helps: map[string]string{}}
	a.owners = filepath.Join(a.dir, "owners")
	a.writeDir = filepath.Join(a.dir, "write")
	a.home, a.cwd = filepath.Join(a.dir, "home"), filepath.Join(a.dir, "work")
	a.config, a.cache = filepath.Join(a.dir, "xdg", "config"), filepath.Join(a.dir, "xdg", "cache")
	a.data, a.state = filepath.Join(a.dir, "xdg", "data"), filepath.Join(a.dir, "xdg", "state")
	a.wrapper, a.copies = filepath.Join(a.dir, "bin", "gh"), filepath.Join(a.dir, "leak-check-copies")
	opened := false
	defer func() {
		if !opened {
			_ = RemoveAnswerDir(a.dir)
		}
	}()
	bundle, err := host.Credential(ctx, agent.Issue, agent.Role, agent.Repository)
	if err != nil {
		return nil, fmt.Errorf("the gh tool for %s: the %s's github credential: %w", question, agent.Role, err)
	}
	// The answer's gh runs as the daemon's own user, never a pane user, so its files keep the
	// owner-only modes (the zero paneuser.Modes).
	if _, err := ghconfig.WriteBundle(a.owners, bundle, paneuser.Modes{}); err != nil {
		return nil, fmt.Errorf("the gh tool for %s: write the %s's github credential: %w", question, agent.Role, err)
	}
	written := bundle.Dirs[bundle.Default]
	a.app = appauth.AppRole(written.App)
	a.defaultDir = ghconfig.Dir(a.owners, bundle.Default)
	// git asks the helper gh names after GH_PATH, `<GH_PATH> auth git-credential`, for a token:
	// `legion gh auth git-credential` answers it from the directory of the owner in git's path, as
	// in a pane, and reads the bundle and the real gh from the two variables a pane's environment
	// holds, which the call's own environment does not.
	script := "#!/bin/sh\nLEGION_GH_PATH=" + shellprefix.Literal(host.GH) + "\nLEGION_GH_OWNERS_DIR=" + shellprefix.Literal(a.owners) +
		"\nexport LEGION_GH_PATH LEGION_GH_OWNERS_DIR\nexec " + shellprefix.Literal(host.Legion) + " gh \"$@\"\n"
	if err := programfile.Write(a.wrapper, os.O_TRUNC, 0o700, strings.NewReader(script)); err != nil {
		return nil, fmt.Errorf("the gh tool for %s: write its gh wrapper: %w", question, err)
	}
	if host.PrivateNameRules != "" {
		a.rules = filepath.Join(a.dir, "private-name-rules.toml")
		if err := os.WriteFile(a.rules, []byte(host.PrivateNameRules), 0o600); err != nil {
			return nil, fmt.Errorf("the gh tool for %s: write the deployment's private-name rule file: %w", question, err)
		}
	}
	host.Log.Info("answers: github credential written", "question", question, "issue", agent.Issue, "role", agent.Role,
		"app", written.App, "appID", agent.AppID, "expiresAt", written.ExpiresAt, "dirs", bundle.DirNames())
	opened = true
	return a, nil
}

// Close removes the answer's directory, its credential bundle with it, and the question's
// directory above it once nothing else is left in it (RemoveAnswerDir).
func (a *Answer) Close() error {
	if err := RemoveAnswerDir(a.dir); err != nil {
		return fmt.Errorf("the gh tool for %s: remove %s: %w", a.question, a.dir, err)
	}
	return nil
}

// MakeAnswerDir makes the directory a tool of the answer loop runs question's calls in, tool its
// name, and answers it: a fresh 0700 <stateDir>/answers/<question>/<tool>, question path-escaped,
// whatever an earlier run of the same question left there removed first, holding each of subdirs,
// paths below it, made 0700 too. A question no directory can be named for is refused, and a
// directory that could not be made whole is removed again (RemoveAnswerDir), so a failed setup
// leaves nothing. The gh tool's is gh (Open), the dispatch tool's dispatch (internal/dispatchtool),
// and each tool's Close removes its own with RemoveAnswerDir.
func MakeAnswerDir(stateDir, question, tool string, subdirs ...string) (string, error) {
	name := url.PathEscape(question)
	if question == "" || name == "." || name == ".." {
		return "", fmt.Errorf("the %s tool: %q is no question id a directory can be named for", tool, question)
	}
	dir := filepath.Join(stateDir, "answers", name, tool)
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("the %s tool for %s: clear %s: %w", tool, question, dir, err)
	}
	if err := makeDirs(dir, subdirs); err != nil {
		_ = RemoveAnswerDir(dir)
		return "", fmt.Errorf("the %s tool for %s: %w", tool, question, err)
	}
	return dir, nil
}

// makeDirs makes each of subdirs below dir, and dir with them, and holds dir at 0700.
func makeDirs(dir string, subdirs []string) error {
	for _, sub := range subdirs {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0o700)
}

// RemoveAnswerDir removes dir, a tool's directory MakeAnswerDir made, with everything below it,
// and then the question's directory above it where nothing is left in it: the answer's last tool
// to close removes it, so an answered question leaves no directory under answers/.
func RemoveAnswerDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Remove(filepath.Dir(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	return nil
}

// Call is one gh call the model makes in an answer: the answer it runs in (which names the agent
// and the question), its seq among the answer's calls of every tool, from 1, which its record is
// kept under, its number among the answer's gh calls alone, from 1, an earlier run's counted,
// which the gh_calls bound is read against, so the answer's calls of another tool spend none of
// it, its arguments as the model gave them (a JSON array of strings, gh's arguments without `gh`;
// no shell reads them) and the answer's bounds.
type Call struct {
	Answer *Answer
	Seq    int
	N      int
	Args   string
	Bounds config.AnswerBounds
}

// Result is what the model reads of a call: gh's output, stdout and stderr interleaved and cut to
// the bound with a note saying how much was cut, with the agent's usage after it where the call
// failed for naming no repository, or the refusal: one its checks made cut as gh's output is
// (RecordRefusal), and one for a call whose start could not be recorded whole; gh's exit status,
// -1 when gh never ran or was stopped by a signal; and whether gh ran.
type Result struct {
	Output string
	Exit   int
	Ran    bool
}

// noRepository is git's own words, which gh passes on, for a call that named no repository: gh
// reads one from the working directory's git remotes, and the answer's working directory is
// empty, so `gh issue list --limit 1` fails with `failed to run git: fatal: not a git repository
// (or any of the parent directories): .git`. The model, told only that, makes the same call
// again; told the usage after it, it names the repository.
const noRepository = "not a git repository"

// Run runs call. It is refused, with gh never started, when its arguments are no JSON array of
// strings, its number among the answer's gh calls is past the answer's gh_calls bound, its command
// is none of the tool's (the allow list, whose refusal says how the tool is called: Usage), it
// submits a review the agent's recorded round cannot decide (reviewOf: the record names no head,
// the review names no pull request by repository and number, or names another commit_id), or it
// posts a comment or review in a form the agent's footer cannot be added to; it is refused with gh
// never started too when the host's check answers none (Host.LeakCheck: a Kubernetes daemon's not
// installed yet, a machine that carries none), with that setup failure, logged and recorded as the
// guard's own refusals are; a review is refused after reading its pull request's head, with the
// review itself never run, when that head is not the one the agent's recorded round read
// (Answer.headRefusal); a call is refused after reading gh's help, with the command itself never
// run, when the gh directory it needs cannot be read for certain, or the bundle holds none for it
// and the call writes (a read naming only such owners runs with the bundle's default directory, as
// ghroute.TargetOf routes it), or gh's help names its command otherwise than its words do, and when
// the leak guard refuses it or could not be made to run (Answer.leakGuard), which is checked last
// of all, once the call's repository and the files it would send are known and before anything
// is recorded or started. Every other call runs with the footer added to what it posts (a
// review's naming the head its round read), the gh directory it was routed to, the scrubbed
// environment, the working directory the answer's empty one, the gh_seconds bound and the
// gh_output_chars bound. It is routed by its arguments as the model gave them (Answer.route),
// since the footer adds a body and names no repository; the call with the footer is what the
// leak guard reads and what gh runs. A call that ran and failed for naming no repository
// (noRepository) has the agent's usage after gh's output. Every call is recorded with what the
// model reads of it: an allowed one before gh starts and finished after it ends, a refused one
// with its refusal; one whose start cannot be recorded does not run. Each logs one `answers: gh`
// line, and a call the guard refused one line of its own before it.
func Run(ctx context.Context, call Call) Result {
	a := call.Answer
	started := a.host.Now()
	argv, err := DecodeArgs(call.Args, "gh")
	if err != nil {
		return a.refuse(ctx, call, []string{call.Args}, started, err.Error())
	}
	switch {
	case call.Seq < 1 || call.N < 1:
		return a.refuse(ctx, call, argv, started, fmt.Sprintf("call %d is no call of the answer: calls are numbered from 1", call.Seq))
	case call.Bounds.GHCall <= 0 || call.Bounds.GHOutputChars <= 0:
		return a.refuse(ctx, call, argv, started, "the gh tool has no time or output bound (answers.bounds), so it runs nothing")
	case call.N > call.Bounds.GHCalls:
		return a.refuse(ctx, call, argv, started, fmt.Sprintf("this answer has made its %d gh calls (answers.bounds.gh_calls); answer with what the calls so far found", call.Bounds.GHCalls))
	}
	words := commandWords(argv)
	if why := refusal(argv, words, a.usage); why != "" {
		return a.refuse(ctx, call, argv, started, why)
	}
	var stoppedApproval bool
	if a.host.SubmitApproval != nil {
		_, stoppedApproval, err = stoppedApprovalArgs(argv, words)
		if err != nil {
			return a.refuse(ctx, call, argv, started, err.Error())
		}
	}
	pr, review, why := reviewOf(argv, words, a.agent.Head)
	if why != "" {
		return a.refuse(ctx, call, argv, started, why)
	}
	head := ""
	if review {
		head = a.agent.Head
	}
	var foot string
	if stoppedApproval {
		// The exact GitHub body participates in durable submission recovery.
		foot = footer(Agent{Session: a.agent.Session}, "", 0, head)
	} else {
		foot = footer(a.agent, a.question, call.Seq, head)
	}
	run, why := withFooter(argv, words, foot)
	if why != "" {
		return a.refuse(ctx, call, argv, started, why)
	}
	check, bytecodeEnv, err := a.host.LeakCheck.Check()
	if err != nil {
		return a.guardRefusal(ctx, call, run, started, "", err)
	}
	ctx, cancel := context.WithTimeout(ctx, call.Bounds.GHCall)
	defer cancel()
	if review {
		if why := a.headRefusal(ctx, pr, readLimit(call.Bounds)); why != "" {
			return a.refuse(ctx, call, run, started, why)
		}
	}
	_, _, writing := writeCommand(run)
	target, owner, dir, err := a.routeCall(ctx, argv, writing)
	if err != nil {
		return a.refuse(ctx, call, run, started, err.Error())
	}
	if why := canonicalRefusal(words, target.Command, a.usage); why != "" {
		return a.refuse(ctx, call, run, started, why)
	}
	if err := a.leakGuard(ctx, check, bytecodeEnv, run, target, dir); err != nil {
		return a.guardRefusal(ctx, call, run, started, targetRepo(target), err)
	}
	var approvalNumber int
	var approvalBody string
	if stoppedApproval {
		parsed, err := parseArgs(run, reviewSpec, "pr review")
		if err != nil {
			return a.refuse(ctx, call, run, started, err.Error())
		}
		number, err := strconv.Atoi(pr.number)
		if err != nil || number <= 0 || number != a.agent.PullRequest ||
			len(parsed.positionals) != 3 || !strings.EqualFold(pr.repo, targetRepo(target)) {
			return a.refuse(ctx, call, run, started, "the approval must name exactly the pull request of the stopped agent's issue")
		}
		if a.app != appauth.Review {
			return a.refuse(ctx, call, run, started, "only a stopped reviewer acting as the review App can submit a recorded approval")
		}
		bodies := parsed.given("body")
		// withFooter added a body if the call named none.
		approvalNumber, approvalBody = number, bodies[len(bodies)-1].value
	}
	if approvalNumber == 0 && writing && !target.PrintsOnly {
		if a.host.WriteCredential == nil {
			return a.refuse(ctx, call, run, started, "no repository-scoped GitHub write credential is configured")
		}
		lease, err := a.host.WriteCredential(ctx, a.app, a.agent.Repository)
		if err != nil {
			return a.refuse(ctx, call, run, started, fmt.Sprintf("get the claim's repository-scoped GitHub write credential: %v", err))
		}
		if lease.Token == "" {
			return a.refuse(ctx, call, run, started, "the claim's repository-scoped GitHub write credential is empty")
		}
		dir = a.writeDir
		if _, err := ghconfig.Write(dir, ghconfig.Render(lease.Token, string(a.app), lease.ExpiresAt), paneuser.Modes{}); err != nil {
			return a.refuse(ctx, call, run, started, fmt.Sprintf("write the claim's repository-scoped GitHub credential: %v", err))
		}
	}
	if err := a.host.Calls.StartAnswerToolCall(ctx, a.record(call.Seq, run, owner, started)); err != nil {
		result := Result{Output: fmt.Sprintf("%sthe call could not be recorded, so it did not run: %v", store.RefusedPrefix, err), Exit: -1}
		a.log(call.Seq, run, owner, result)
		return result
	}
	var result Result
	if approvalNumber != 0 {
		id, err := a.host.SubmitApproval(ctx, a.agent, pr.repo, approvalNumber, approvalBody)
		out := NewCappedOutput(call.Bounds.GHOutputChars)
		result.Ran = true
		if err != nil {
			result.Exit = 1
			_, _ = fmt.Fprintf(out, "could not submit the approval: %v\n", err)
		} else {
			_, _ = fmt.Fprintf(out, "Submitted approval as review %d.\n", id)
		}
		result.Output = out.String()
	} else {
		result = a.runGH(ctx, run, dir, call.Bounds)
	}
	if result.Ran && result.Exit != 0 && strings.Contains(result.Output, noRepository) {
		result.Output += "\n" + a.usage
	}
	var exit *int
	if result.Ran {
		exit = &result.Exit
	}
	// The call ran: its record is finished whatever the answer's own deadline did meanwhile.
	if err := a.host.Calls.FinishAnswerToolCall(context.WithoutCancel(ctx), a.question, call.Seq, result.Output, exit, a.host.Now()); err != nil {
		a.host.Log.Error("answers: gh call not finished in its record", "question", a.question, "seq", call.Seq, "error", err)
	}
	a.log(call.Seq, run, owner, result)
	return result
}

// headRefusal is the reason a review on pr is refused once the pull request's head is read, ""
// for none: its current head, read from GitHub by the daemon's own read (Answer.read: routed, the
// scrubbed environment, the answer's empty working directory, gh's answer at most limit
// characters, one `answers: gh head read` line), is not Agent.Head, the head the agent's recorded
// round read, or could not be read. A push can leave the reviewer owing a review of the new code.
func (a *Answer) headRefusal(ctx context.Context, pr pullRequest, limit int) string {
	out, err := a.read(ctx, headReadLine, []string{"api", "repos/" + pr.repo + "/pulls/" + pr.number, "--jq", ".head.sha"}, limit)
	current := strings.TrimSpace(string(out))
	switch {
	case err != nil:
		return fmt.Sprintf("the gh tool reads the head of the pull request a review is on before it submits the review, and the head of %s#%s could not be read: %v", pr.repo, pr.number, err)
	case current == "":
		return fmt.Sprintf("the gh tool reads the head of the pull request a review is on before it submits the review, and gh answered no head for %s#%s", pr.repo, pr.number)
	case current != a.agent.Head:
		return fmt.Sprintf("%s#%s stands at %s now, and the head your recorded round read is %s: you have not read the new head, "+
			"so no review is submitted from here. "+
			"The round waits for the reviewer itself to read and review %s; answer with that.", pr.repo, pr.number, current, a.agent.Head, current)
	}
	return ""
}

// DecodeArgs reads the arguments the model gives the tool name, a JSON array of strings, name's
// arguments without name; anything else is refused.
func DecodeArgs(raw, name string) ([]string, error) {
	var argv []string
	if err := json.Unmarshal([]byte(raw), &argv); err != nil || argv == nil {
		return nil, fmt.Errorf("%sthe %s tool takes %s's arguments as a JSON array of strings, without `%s` (%q is none)", store.RefusedPrefix, name, name, name, raw)
	}
	return argv, nil
}

// refuse records and logs call, refused with argv before gh ran it, and answers its refusal, cut
// at the call's gh_output_chars (RecordRefusal).
func (a *Answer) refuse(ctx context.Context, call Call, argv []string, started time.Time, why string) Result {
	result := Result{Output: RecordRefusal(ctx, a.host.Calls, a.host.Log, a.host.Now, a.record(call.Seq, argv, "", started), why, call.Bounds.GHOutputChars), Exit: -1}
	a.log(call.Seq, argv, "", result)
	return result
}

// RecordRefusal records call, which its tool refused before its program started or its request
// was made, as the loop's every tool records a refusal: started, then finished at now with no exit
// and why, store.RefusedPrefix put before it where it lacks it, whatever ctx's end did meanwhile.
// The refusal is cut at limit, the tool's gh_output_chars, as a call's output is (CappedOutput):
// its first limit characters, then the note of how many were cut, in the record, in the answer
// and so in the tool's line. The cut keeps store.RefusedPrefix whole, by which the record reads
// as a refusal (store.AnswerToolCall.RefusedBeforeRun), however small limit is; a limit of 0 or
// less is no bound, under which no tool runs a call, and cuts nothing, so the refusal saying so is
// read whole. A record that fails is logged on log, naming the call's tool, and the refusal
// stands. It answers the refusal as recorded.
func RecordRefusal(ctx context.Context, calls CallRecorder, log *slog.Logger, now func() time.Time, call store.AnswerToolCall, why string, limit int) string {
	if !strings.HasPrefix(why, store.RefusedPrefix) {
		why = store.RefusedPrefix + why
	}
	if limit > 0 {
		why = Cut(why, max(limit, utf8.RuneCountInString(store.RefusedPrefix)))
	}
	ctx = context.WithoutCancel(ctx)
	switch err := calls.StartAnswerToolCall(ctx, call); {
	case err != nil:
		log.Error("answers: refused "+call.Tool+" call not recorded", "question", call.Question, "seq", call.Seq, "error", err)
	default:
		if err := calls.FinishAnswerToolCall(ctx, call.Question, call.Seq, why, nil, now()); err != nil {
			log.Error("answers: refused "+call.Tool+" call not finished in its record", "question", call.Question, "seq", call.Seq, "error", err)
		}
	}
	return why
}

// guardRefusal refuses a call over err, the leak guard's refusal, setup failure or not-found
// answer, logging the one line of its own a guard's refusal gets before the call's: the issue,
// the role, the repository the call was routed to ("" for one refused before routing) and the
// reason.
func (a *Answer) guardRefusal(ctx context.Context, call Call, run []string, started time.Time, repository string, err error) Result {
	a.host.Log.Warn("answers: gh call refused by the leak guard", "question", a.question, "seq", call.Seq,
		"issue", a.agent.Issue, "role", a.agent.Role, "repository", repository, "why", err.Error())
	return a.refuse(ctx, call, run, started, err.Error())
}

// record is the row a call starts with, the gh tool's.
func (a *Answer) record(seq int, argv []string, owner string, started time.Time) store.AnswerToolCall {
	return store.AnswerToolCall{Question: a.question, Seq: seq, Tool: store.ToolGH, Args: argv, App: string(a.app), Owner: owner, StartedAt: started}
}

// log is the call's one line: the question and seq, the App (its role and configured id) and the
// owner whose gh directory it ran with ("" for a call refused before routing), its arguments as
// run, its exit (-1 when gh never ran), whether it ran, and whether it ran a write (write): true
// for a call gh ran that writes as Writes and CallWrites read one (writeCommand), whatever its
// exit, so a reader of the line need not judge the arguments itself, and reads exit beside it for
// a write gh or GitHub then refused; and for a refused call its refusal.
func (a *Answer) log(seq int, argv []string, owner string, result Result) {
	writing := false
	if result.Ran {
		_, _, writing = writeCommand(argv)
	}
	attrs := []any{"question", a.question, "seq", seq, "issue", a.agent.Issue, "role", a.agent.Role,
		"app", string(a.app), "appID", a.agent.AppID, "owner", owner, "args", argv, "exit", result.Exit, "ran", result.Ran,
		"write", writing}
	if !result.Ran {
		attrs = append(attrs, "refused", result.Output)
	}
	a.host.Log.Info("answers: gh", attrs...)
}
