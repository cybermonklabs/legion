//go:build testhooks

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// TestExecRoute runs a command in an issue's actor, or in the project controller's actor, as a
// child of the actor's PID 1, its launcher, sent over the actor's launcher link on the worker
// stream. Only a daemon built with the testhooks tag serves it, with the operator's bearer token,
// and only a launcher built with that tag runs the command.
const TestExecRoute = "/legion/v1/test/exec"

// TestExecRequest names the actor and the command. Issue is the issue's key, or empty for the
// controller's actor. Dir is the command's working directory, the launcher's when empty. TimeoutMs
// stops the command after that long, DefaultTestExecTimeout when zero.
type TestExecRequest struct {
	Issue     string   `json:"issue,omitempty"`
	Argv      []string `json:"argv"`
	Dir       string   `json:"dir,omitempty"`
	TimeoutMs int64    `json:"timeoutMs,omitempty"`
}

// TestExecResponse is the launcher's answer: the command's exit code, -1 for one that did not exit
// on its own, how it ended, and its stdout and stderr, each up to shimwire.MaxTestExecStreamBytes,
// with whether more was left. Error says that the launcher could not run the command at all.
type TestExecResponse struct {
	ExitCode  int    `json:"exitCode"`
	Ended     string `json:"ended,omitempty"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	StdoutCut bool   `json:"stdoutCut,omitempty"`
	StderrCut bool   `json:"stderrCut,omitempty"`
	Error     string `json:"error,omitempty"`
}

// The refusal codes of the route.
const (
	TestExecInvalid     = "INVALID_TEST_EXEC"
	TestExecUnsupported = "TEST_EXEC_UNSUPPORTED"
	TestExecNoActor     = "NO_ACTOR"
	TestExecFailed      = "TEST_EXEC_FAILED"
)

// DefaultTestExecTimeout is the timeout of a request that names none.
const DefaultTestExecTimeout = time.Minute

const testExecAnswerMargin = 10 * time.Second

type testExecer interface {
	TestExec(ctx context.Context, issue string, request shimwire.LauncherTestExec) (shimwire.LauncherTestExecResult, error)
}

func (s *server) testRoutes() []route {
	return []route{{"POST " + TestExecRoute, s.operator(s.testExec)}}
}

func (s *server) testExec(w http.ResponseWriter, r *http.Request) {
	var req TestExecRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	switch {
	case req.Issue != "" && !claim.IsIssueKey(req.Issue):
		s.writeFailure(w, r, http.StatusBadRequest, TestExecInvalid, "give the key of the issue whose actor runs the command, as PROJECT-123, or no issue for the controller's actor")
		return
	case len(req.Argv) == 0 || req.Argv[0] == "":
		s.writeFailure(w, r, http.StatusBadRequest, TestExecInvalid, "give the command as argv, its program first")
		return
	case req.TimeoutMs < 0:
		s.writeFailure(w, r, http.StatusBadRequest, TestExecInvalid, fmt.Sprintf("timeoutMs is %d: give a positive timeout, or none for %s", req.TimeoutMs, DefaultTestExecTimeout))
		return
	}
	execer, ok := s.releaser.(testExecer)
	if !ok {
		s.writeFailure(w, r, http.StatusNotImplemented, TestExecUnsupported, "this daemon's runtime runs no actors")
		return
	}
	timeout := DefaultTestExecTimeout
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout+testExecAnswerMargin)
	defer cancel()
	result, err := execer.TestExec(ctx, req.Issue, shimwire.LauncherTestExec{Argv: req.Argv, Dir: req.Dir, TimeoutMs: timeout.Milliseconds()})
	switch {
	case errors.Is(err, runtime.ErrNoActor):
		s.writeFailure(w, r, http.StatusNotFound, TestExecNoActor, err.Error())
	case err != nil:
		s.writeFailure(w, r, http.StatusBadGateway, TestExecFailed, err.Error())
	default:
		s.writeAnswer(w, r, answerUnparsed, http.StatusOK, TestExecResponse{
			ExitCode: result.ExitCode, Ended: result.Ended, Stdout: string(result.Stdout), Stderr: string(result.Stderr),
			StdoutCut: result.StdoutCut, StderrCut: result.StderrCut, Error: result.Error,
		})
	}
}
