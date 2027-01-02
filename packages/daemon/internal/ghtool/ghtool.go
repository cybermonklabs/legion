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
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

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

func (a Agent) Usage() Usage { return Usage{Repository: a.Repository, PullRequest: a.PullRequest} }

type CallRecorder interface {
	StartAnswerToolCall(ctx context.Context, call answercall.Call) error
	FinishAnswerToolCall(ctx context.Context, question string, seq int, result string, exit *int, at time.Time) error
}

type Recorder interface {
	CallRecorder
	AnswerToolCall(ctx context.Context, question string, seq int) (answercall.Call, bool, error)
}

type Host struct {
	GH                      string
	Git                     string
	Legion                  string
	StateDir                string
	Credential              appauth.RoleCredential
	Calls                   Recorder
	Log                     *slog.Logger
	Now                     func() time.Time
	LeakCheck               LeakChecker
	LeakCheckManifestSHA256 string
	PrivateNameRules        string
	Environ                 []string
}

type Answer struct {
	host                                  Host
	agent                                 Agent
	app                                   appauth.AppRole
	question                              string
	dir                                   string
	owners                                string
	defaultDir                            string
	home, config, cache, data, state, cwd string
	copies                                string
	rules                                 string
	wrapper                               string
	usage                                 string
	helpsMu                               sync.Mutex
	helps                                 map[string]string
	scoped                                CredentialSource
	readOnly                              bool
}

func Open(ctx context.Context, host Host, agent Agent, question string) (*Answer, error) {
	return open(ctx, host, agent, question, nil, false)
}

// CredentialSource uses the registered session's read grant and mints writes only for the
// repository passed to Write. It must refuse if its issuer cannot enforce that scope.
type CredentialSource interface {
	Read(context.Context, Agent) (ghconfig.Bundle, error)
	Write(context.Context, Agent, ghrepo.Repository) (ghconfig.Rendered, error)
}

// OpenScoped uses a separate read credential for probing, verification and reconciliation.
func OpenScoped(ctx context.Context, host Host, agent Agent, question string, source CredentialSource, readOnly bool) (*Answer, error) {
	if source == nil || question == "" || agent.Session == "" || host.Credential != nil {
		return nil, errors.New("the scoped gh tool needs a registered session, an answer id and a scoped credential source")
	}
	host.Credential = func(ctx context.Context, _ string, _ claim.Role, _ ghrepo.Repository) (ghconfig.Bundle, error) {
		return source.Read(ctx, agent)
	}
	return open(ctx, host, agent, question, source, readOnly)
}

func open(ctx context.Context, host Host, agent Agent, question string, source CredentialSource, readOnly bool) (*Answer, error) {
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
	subdirs := []string{"home", "work", filepath.Join("xdg", "config"), filepath.Join("xdg", "cache"),
		filepath.Join("xdg", "data"), filepath.Join("xdg", "state"), "leak-check-copies", "bin"}
	dir, err := answerDir(host.StateDir, question, source != nil, subdirs)
	if err != nil {
		return nil, err
	}
	a := &Answer{host: host, agent: agent, question: question, dir: dir, scoped: source, readOnly: readOnly,
		usage: agent.Usage().String(), helps: map[string]string{}}
	a.owners = filepath.Join(a.dir, "owners")
	a.home, a.cwd = filepath.Join(a.dir, "home"), filepath.Join(a.dir, "work")
	a.config, a.cache = filepath.Join(a.dir, "xdg", "config"), filepath.Join(a.dir, "xdg", "cache")
	a.data, a.state = filepath.Join(a.dir, "xdg", "data"), filepath.Join(a.dir, "xdg", "state")
	a.wrapper, a.copies = filepath.Join(a.dir, "bin", "gh"), filepath.Join(a.dir, "leak-check-copies")
	opened := false
	defer func() {
		if !opened {
			_ = a.removeDir()
		}
	}()
	bundle, err := host.Credential(ctx, agent.Issue, agent.Role, agent.Repository)
	if err != nil {
		return nil, fmt.Errorf("the gh tool for %s: the %s's github credential: %w", question, agent.Role, err)
	}
	if _, err := ghconfig.WriteBundle(a.owners, bundle, paneuser.Modes{}); err != nil {
		return nil, fmt.Errorf("the gh tool for %s: write the %s's github credential: %w", question, agent.Role, err)
	}
	written := bundle.Dirs[bundle.Default]
	a.app = appauth.AppRole(written.App)
	a.defaultDir = ghconfig.Dir(a.owners, bundle.Default)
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

func (a *Answer) Close() error {
	if err := a.removeDir(); err != nil {
		return fmt.Errorf("the gh tool for %s: remove %s: %w", a.question, a.dir, err)
	}
	return nil
}

func (a *Answer) removeDir() error {
	if a.scoped != nil {
		return os.RemoveAll(a.dir)
	}
	return RemoveAnswerDir(a.dir)
}

func answerDir(stateDir, question string, scoped bool, subdirs []string) (string, error) {
	if !scoped {
		return MakeAnswerDir(stateDir, question, "gh", subdirs...)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(stateDir, "answer-gh-")
	if err != nil {
		return "", err
	}
	if err := makeDirs(dir, subdirs); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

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

func makeDirs(dir string, subdirs []string) error {
	for _, sub := range subdirs {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return err
		}
	}
	return os.Chmod(dir, 0o700)
}

func RemoveAnswerDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Remove(filepath.Dir(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	return nil
}

type Call struct {
	Answer *Answer
	Seq    int
	N      int
	Args   string
	Bounds config.AnswerBounds
}

// Bounds contains only the limits the GitHub tool enforces.
type Bounds struct {
	GHCall        time.Duration
	GHOutputChars int
	GHCalls       int
}

func ghBounds(b config.AnswerBounds) Bounds {
	return Bounds{GHCall: b.GHCall, GHOutputChars: b.GHOutputChars, GHCalls: b.GHCalls}
}

// BoundedCall is a numbered GitHub operation, independent of the answer runtime's configuration.
type BoundedCall struct {
	Answer *Answer
	Seq    int
	N      int
	Args   string
	Bounds Bounds
}

type Result struct {
	Output string
	Exit   int
	Ran    bool
}

const noRepository = "not a git repository"

func Run(ctx context.Context, call Call) Result {
	return RunBounded(ctx, BoundedCall{call.Answer, call.Seq, call.N, call.Args, ghBounds(call.Bounds)})
}

// RunBounded applies the same checks and call journal in both answer runtimes.
func RunBounded(ctx context.Context, call BoundedCall) Result {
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
	pr, review, why := reviewOf(argv, words, a.agent.Head)
	if why != "" {
		return a.refuse(ctx, call, argv, started, why)
	}
	head := ""
	if review {
		head = a.agent.Head
	}
	run, why := withFooter(argv, words, footer(a.agent, a.question, call.Seq, head))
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
	target, owner, dir, err := a.route(ctx, argv)
	if err != nil {
		return a.refuse(ctx, call, run, started, err.Error())
	}
	if why := canonicalRefusal(words, target.Command, a.usage); why != "" {
		return a.refuse(ctx, call, run, started, why)
	}
	if target.Watches {
		return a.refuse(ctx, call, run, started, watchRefusal(target.Command))
	}
	var writing bool
	if a.scoped != nil && !target.PrintsOnly {
		_, _, writing = writeCommand(run)
	}
	if writing {
		if a.readOnly {
			return a.refuse(ctx, call, run, started, "this is a read-only turn; a GitHub write needs a separate work assignment")
		}
		if repo := targetRepo(target); !strings.EqualFold(repo, a.agent.Repository.String()) {
			return a.refuse(ctx, call, run, started, "a GitHub write must name the claim's repository "+a.agent.Repository.String())
		}
	}
	if err := a.leakGuard(ctx, check, bytecodeEnv, run, target, dir); err != nil {
		return a.guardRefusal(ctx, call, run, started, targetRepo(target), err)
	}
	app := a.app
	if writing {
		credential, err := a.scoped.Write(ctx, a.agent, a.agent.Repository)
		if err != nil {
			return a.refuse(ctx, call, run, started, "the claim-only GitHub write credential is unavailable: "+err.Error())
		}
		dir = filepath.Join(a.dir, "write")
		if err := writeCredential(dir, credential, a.host.Now()); err != nil {
			return a.refuse(ctx, call, run, started, err.Error())
		}
		app = appauth.AppRole(credential.App)
	}
	row := a.record(call.Seq, run, owner, started)
	row.App = string(app)
	if err := a.host.Calls.StartAnswerToolCall(ctx, row); err != nil {
		result := Result{Output: fmt.Sprintf("%sthe call could not be recorded, so it did not run: %v", answercall.RefusedPrefix, err), Exit: -1}
		a.log(call.Seq, run, owner, app, result)
		return result
	}
	result := a.runGH(ctx, run, dir, call.Bounds)
	if result.Ran && result.Exit != 0 && strings.Contains(result.Output, noRepository) {
		result.Output += "\n" + a.usage
	}
	var exit *int
	if result.Ran {
		exit = &result.Exit
	}
	if err := a.host.Calls.FinishAnswerToolCall(context.WithoutCancel(ctx), a.question, call.Seq, result.Output, exit, a.host.Now()); err != nil {
		a.host.Log.Error("answers: gh call not finished in its record", "question", a.question, "seq", call.Seq, "error", err)
	}
	a.log(call.Seq, run, owner, app, result)
	return result
}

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
			"so no review is submitted from here (a review decides a round only when its footer names the pull request's current head, and the head it names is the one you read). "+
			"The round waits for the reviewer itself to read and review %s; answer with that.", pr.repo, pr.number, current, a.agent.Head, current)
	}
	return ""
}

func DecodeArgs(raw, name string) ([]string, error) {
	var argv []string
	if err := json.Unmarshal([]byte(raw), &argv); err != nil || argv == nil {
		return nil, fmt.Errorf("%sthe %s tool takes %s's arguments as a JSON array of strings, without `%s` (%q is none)", answercall.RefusedPrefix, name, name, name, raw)
	}
	return argv, nil
}

func (a *Answer) refuse(ctx context.Context, call BoundedCall, argv []string, started time.Time, why string) Result {
	result := Result{Output: RecordRefusal(ctx, a.host.Calls, a.host.Log, a.host.Now, a.record(call.Seq, argv, "", started), why, call.Bounds.GHOutputChars), Exit: -1}
	a.log(call.Seq, argv, "", a.app, result)
	return result
}

func RecordRefusal(ctx context.Context, calls CallRecorder, log *slog.Logger, now func() time.Time, call answercall.Call, why string, limit int) string {
	if !strings.HasPrefix(why, answercall.RefusedPrefix) {
		why = answercall.RefusedPrefix + why
	}
	if limit > 0 {
		why = Cut(why, max(limit, utf8.RuneCountInString(answercall.RefusedPrefix)))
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

func (a *Answer) guardRefusal(ctx context.Context, call BoundedCall, run []string, started time.Time, repository string, err error) Result {
	a.host.Log.Warn("answers: gh call refused by the leak guard", "question", a.question, "seq", call.Seq,
		"issue", a.agent.Issue, "role", a.agent.Role, "repository", repository, "why", err.Error())
	return a.refuse(ctx, call, run, started, err.Error())
}

func (a *Answer) record(seq int, argv []string, owner string, started time.Time) answercall.Call {
	return answercall.Call{Question: a.question, Seq: seq, Tool: answercall.GH, Args: argv, App: string(a.app), Owner: owner, StartedAt: started}
}

func (a *Answer) log(seq int, argv []string, owner string, app appauth.AppRole, result Result) {
	writing := false
	if result.Ran {
		_, _, writing = writeCommand(argv)
	}
	attrs := []any{"question", a.question, "seq", seq, "issue", a.agent.Issue, "role", a.agent.Role,
		"app", string(app), "appID", a.agent.AppID, "owner", owner, "args", argv, "exit", result.Exit, "ran", result.Ran,
		"write", writing}
	if !result.Ran {
		attrs = append(attrs, "refused", result.Output)
	}
	a.host.Log.Info("answers: gh", attrs...)
}
