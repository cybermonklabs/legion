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
	StartAnswerToolCall(ctx context.Context, call store.AnswerToolCall) error
	FinishAnswerToolCall(ctx context.Context, question string, seq int, result string, exit *int, at time.Time) error
}

type Recorder interface {
	CallRecorder
	AnswerToolCall(ctx context.Context, question string, seq int) (store.AnswerToolCall, bool, error)
}

type Host struct {
	GH         string
	Git        string
	Legion     string
	StateDir   string
	Credential appauth.RoleCredential
	// WriteCredential is the lease a write uses, narrowed to the repository it names. It is unset
	// where the deployment serves no repository-scoped credential, and a stopped answer's write is
	// then refused rather than served an owner-wide one.
	WriteCredential         func(context.Context, appauth.AppRole, ghrepo.Repository) (appauth.Lease, error)
	Calls                   Recorder
	Log                     *slog.Logger
	Now                     func() time.Time
	LeakCheck               LeakChecker
	LeakCheckManifestSHA256 string
	PrivateNameRules        string
	Environ                 []string

	// SubmitApproval is the daemon's recorded submission route for a stopped answer's
	// pr review --approve. Where it is set, such a call goes through the daemon's record rather
	// than straight to GitHub, so one approval is committed and a replay submits none.
	SubmitApproval func(context.Context, Agent, string, int, string) (int64, error)
	// LookupApproval reads committed provenance only. It must never submit or apply a review.
	LookupApproval func(context.Context, Agent, string, int, string, time.Time) (int64, error)
}

type Answer struct {
	host                                  Host
	agent                                 Agent
	app                                   appauth.AppRole
	question                              string
	dir                                   string
	owners                                string
	defaultDir, writeDir                  string
	home, config, cache, data, state, cwd string
	copies                                string
	rules                                 string
	wrapper                               string
	usage                                 string
	helpsMu                               sync.Mutex
	helps                                 map[string]string
}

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
	if err := RemoveAnswerDir(a.dir); err != nil {
		return fmt.Errorf("the gh tool for %s: remove %s: %w", a.question, a.dir, err)
	}
	return nil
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

type Result struct {
	Output string
	Exit   int
	Ran    bool
}

const noRepository = "not a git repository"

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
	if target.Watches {
		return a.refuse(ctx, call, run, started, watchRefusal(target.Command))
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
	if err := a.host.Calls.FinishAnswerToolCall(context.WithoutCancel(ctx), a.question, call.Seq, result.Output, exit, a.host.Now()); err != nil {
		a.host.Log.Error("answers: gh call not finished in its record", "question", a.question, "seq", call.Seq, "error", err)
	}
	a.log(call.Seq, run, owner, result)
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
			"so no review is submitted from here. "+
			"The round waits for the reviewer itself to read and review %s; answer with that.", pr.repo, pr.number, current, a.agent.Head, current)
	}
	return ""
}

func DecodeArgs(raw, name string) ([]string, error) {
	var argv []string
	if err := json.Unmarshal([]byte(raw), &argv); err != nil || argv == nil {
		return nil, fmt.Errorf("%sthe %s tool takes %s's arguments as a JSON array of strings, without `%s` (%q is none)", store.RefusedPrefix, name, name, name, raw)
	}
	return argv, nil
}

func (a *Answer) refuse(ctx context.Context, call Call, argv []string, started time.Time, why string) Result {
	result := Result{Output: RecordRefusal(ctx, a.host.Calls, a.host.Log, a.host.Now, a.record(call.Seq, argv, "", started), why, call.Bounds.GHOutputChars), Exit: -1}
	a.log(call.Seq, argv, "", result)
	return result
}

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

func (a *Answer) guardRefusal(ctx context.Context, call Call, run []string, started time.Time, repository string, err error) Result {
	a.host.Log.Warn("answers: gh call refused by the leak guard", "question", a.question, "seq", call.Seq,
		"issue", a.agent.Issue, "role", a.agent.Role, "repository", repository, "why", err.Error())
	return a.refuse(ctx, call, run, started, err.Error())
}

func (a *Answer) record(seq int, argv []string, owner string, started time.Time) store.AnswerToolCall {
	return store.AnswerToolCall{Question: a.question, Seq: seq, Tool: store.ToolGH, Args: argv, App: string(a.app), Owner: owner, StartedAt: started}
}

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
