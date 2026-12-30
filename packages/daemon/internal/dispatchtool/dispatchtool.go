package dispatchtool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type Host struct {
	Dispatch  string
	BunDir    string
	URL       string
	PublicURL string
	TokenFile string
	Transport func(session string) http.RoundTripper
	StateDir  string
	Bounds    config.AnswerBounds
	Calls     ghtool.CallRecorder
	Log       *slog.Logger
	Now       func() time.Time
}

type Answer struct {
	host             Host
	session          string
	question         string
	place            Place
	dir, home, state string
}

func Open(host Host, session, question string, place Place) (*Answer, error) {
	switch {
	case !filepath.IsAbs(host.Dispatch):
		return nil, fmt.Errorf("the dispatch tool's dispatch %q is not an absolute path", host.Dispatch)
	case !filepath.IsAbs(host.BunDir):
		return nil, fmt.Errorf("the dispatch tool's bun directory %q is not an absolute path", host.BunDir)
	case host.Transport != nil && host.TokenFile != "":
		return nil, errors.New("the delegated dispatch tool cannot also use a token file")
	case host.Transport == nil && !filepath.IsAbs(host.TokenFile):
		return nil, fmt.Errorf("the dispatch tool's token file %q is not an absolute path", host.TokenFile)
	case host.URL == "" || host.StateDir == "" || host.Calls == nil || host.Log == nil || host.Now == nil:
		return nil, errors.New("the dispatch tool's host lacks its Dispatch URL, state directory, recorder, log or clock")
	case session == "":
		return nil, fmt.Errorf("the dispatch tool for %s names no session to run as", question)
	}
	dir, err := ghtool.MakeAnswerDir(host.StateDir, question, "dispatch", "home", "state")
	if err != nil {
		return nil, err
	}
	return &Answer{host: host, session: session, question: question, place: place, dir: dir, home: filepath.Join(dir, "home"), state: filepath.Join(dir, "state")}, nil
}

func (a *Answer) Close() error {
	if err := ghtool.RemoveAnswerDir(a.dir); err != nil {
		return fmt.Errorf("the dispatch tool for %s: remove %s: %w", a.question, a.dir, err)
	}
	return nil
}

type Call struct {
	Seq   int
	N     int
	Args  string
	Stdin string
}

type Result = ghtool.Result

func (a *Answer) Run(ctx context.Context, call Call) Result {
	started := a.host.Now()
	argv, err := ghtool.DecodeArgs(call.Args, "dispatch")
	if err != nil {
		return a.refuse(ctx, call.Seq, []string{call.Args}, started, err.Error())
	}
	bounds := a.host.Bounds
	switch {
	case call.Seq < 1 || call.N < 1:
		return a.refuse(ctx, call.Seq, argv, started, fmt.Sprintf("call %d is no call of the answer: calls are numbered from 1", call.Seq))
	case bounds.GHCall <= 0 || bounds.GHOutputChars <= 0:
		return a.refuse(ctx, call.Seq, argv, started, "the dispatch tool has no time or output bound (answers.bounds), so it runs nothing")
	case call.N > bounds.GHCalls:
		return a.refuse(ctx, call.Seq, argv, started, fmt.Sprintf("this answer has made its %d dispatch calls (answers.bounds.gh_calls, counted apart from its gh calls); answer with what the calls so far found", bounds.GHCalls))
	}
	if why := refusal(argv); why != "" {
		return a.refuse(ctx, call.Seq, argv, started, why)
	}
	if why := aimRefusal(argv, call.Stdin, a.place); why != "" {
		return a.refuse(ctx, call.Seq, argv, started, why)
	}
	mark := Mark(a.question, call.Seq)
	run, stdin, longest := withMark(argv, call.Stdin, mark)
	if longest > EventBodyMax {
		markUnits := Units16(mark)
		return a.refuse(ctx, call.Seq, argv, started, fmt.Sprintf(eventRefusal, longest-markUnits, EventBodyMax, EventBodyMax-markUnits))
	}
	if err := a.host.Calls.StartAnswerToolCall(ctx, a.record(call.Seq, run, started)); err != nil {
		result := Result{Output: fmt.Sprintf("%sthe call could not be recorded, so it did not run: %v", store.RefusedPrefix, err), Exit: -1}
		a.log(call.Seq, run, result)
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, bounds.GHCall)
	defer cancel()
	result := a.runDispatch(ctx, run, stdin)
	var exit *int
	if result.Ran {
		exit = &result.Exit
	}
	if err := a.host.Calls.FinishAnswerToolCall(context.WithoutCancel(ctx), a.question, call.Seq, result.Output, exit, a.host.Now()); err != nil {
		a.host.Log.Error("answers: dispatch call not finished in its record", "question", a.question, "seq", call.Seq, "error", err)
	}
	a.log(call.Seq, run, result)
	return result
}

func (a *Answer) env(endpoint, credential string) []string {
	path := a.host.BunDir
	if path != "/bin" {
		path += string(filepath.ListSeparator) + "/bin"
	}
	env := []string{
		"PATH=" + path,
		"HOME=" + a.home,
		"DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID=" + a.session,
		"DISPATCH_URL=" + endpoint,
		credential,
		"DISPATCH_STATE_DIR=" + a.state,
	}
	if a.host.Transport != nil {
		publicURL := strings.TrimSpace(a.host.PublicURL)
		if publicURL == "" {
			publicURL = a.host.URL
		}
		env = append(env, "DISPATCH_PUBLIC_URL="+publicURL)
	}
	return env
}

func (a *Answer) runDispatch(ctx context.Context, argv []string, stdin string) Result {
	if a.host.Transport == nil {
		return a.runCommand(ctx, argv, stdin, a.host.URL, "DISPATCH_TOKEN_FILE="+a.host.TokenFile)
	}
	return dispatchBridge(ctx, a.host.URL, a.host.Transport(a.session), func(endpoint, capability string) Result {
		return a.runCommand(ctx, argv, stdin, endpoint, "DISPATCH_TOKEN="+capability)
	})
}

func (a *Answer) runCommand(ctx context.Context, argv []string, stdin, endpoint, credential string) Result {
	cmd := exec.CommandContext(ctx, a.host.Dispatch, argv...)
	cmd.Env, cmd.Dir = a.env(endpoint, credential), a.home
	cmd.Stdin = strings.NewReader(stdin)
	return ghtool.RunCapped(ctx, cmd, "dispatch", a.host.Bounds)
}

func (a *Answer) refuse(ctx context.Context, seq int, argv []string, started time.Time, why string) Result {
	result := Result{Output: ghtool.RecordRefusal(ctx, a.host.Calls, a.host.Log, a.host.Now, a.record(seq, argv, started), why, a.host.Bounds.GHOutputChars), Exit: -1}
	a.log(seq, argv, result)
	return result
}

func (a *Answer) record(seq int, argv []string, started time.Time) store.AnswerToolCall {
	return store.AnswerToolCall{Question: a.question, Seq: seq, Tool: store.ToolDispatch, Args: argv, StartedAt: started}
}

func (a *Answer) log(seq int, argv []string, result Result) {
	command := ""
	if len(argv) > 0 {
		command = argv[0]
	}
	attrs := []any{"question", a.question, "seq", seq, "session", a.session, "command", command, "args", argv, "exit", result.Exit,
		"ran", result.Ran, "write", result.Ran && writes(argv)}
	if !result.Ran {
		attrs = append(attrs, "refused", result.Output)
	}
	a.host.Log.Info("answers: dispatch", attrs...)
}
