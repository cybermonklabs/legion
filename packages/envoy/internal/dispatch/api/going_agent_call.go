package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (a *AgentListener) call(ctx context.Context, request agentwire.CallRequest) (answer agentwire.CallAnswer, refusal *agentwire.Error) {
	if refusal := goingRunID(request.Run, request.LeaseToken); refusal != nil {
		return answer, refusal
	}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	case <-ctx.Done():
		return answer, goingAgentRefusal(agentwire.CodeCallFailed, "the agent stopped waiting for a call slot")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			a.s.log().Error("dispatch: command-bar call panicked", "run", request.Run, "kind", request.Kind, "stack", string(debug.Stack()))
			answer = agentwire.CallAnswer{}
			refusal = goingAgentRefusal(agentwire.CodeCallPanicked, "the server recovered a panic while running the call")
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, goingCallTime)
	defer cancel()
	woken, unregister := a.s.goingRunEvents.wait(request.Run)
	defer unregister()
	caller, refusal := a.authorizeCall(ctx, request)
	if refusal != nil {
		return answer, refusal
	}
	switch request.Kind {
	case agentwire.KindDecision:
		return a.decisionCall(ctx, request, woken)
	case agentwire.KindRoute:
		return a.routeCall(ctx, request, caller)
	case agentwire.KindBlock:
		return a.blockCall(ctx, request)
	default:
		return answer, goingAgentRefusal(agentwire.CodeBadRequest, "unsupported call kind %q", request.Kind)
	}
}

func (a *AgentListener) authorizeCall(ctx context.Context, request agentwire.CallRequest) (resolvedCaller, *agentwire.Error) {
	lease, err := goingrun.ReadLease(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken)
	if err != nil {
		return resolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	caller, err := a.s.goingGrantCaller(ctx, request.Run, lease.BudgetEnds)
	var ended goingGrantEnded
	switch {
	case errors.As(err, &ended):
		return resolvedCaller{}, &agentwire.Error{Code: agentwire.CodeGrantEnded, Message: ended.Error(), Reason: ended.Reason}
	case errors.Is(err, pgx.ErrNoRows):
		return resolvedCaller{}, goingAgentRefusal(agentwire.CodeGrantEnded, "the run has no grant")
	case errors.Is(err, identity.ErrSignInUnavailable):
		return resolvedCaller{}, goingAgentRefusal(agentwire.CodeSignInUnavailable, "the server could not confirm the person's sign-in")
	case err != nil:
		return resolvedCaller{}, goingAgentFailed(agentwire.CallCall, err)
	case !caller.actor.SameAs(model.Actor{Kind: "user", ID: lease.Login}):
		return resolvedCaller{}, goingAgentRefusal(agentwire.CodeGrantEnded, "the grant does not name the run's owner")
	}
	return caller, nil
}

func (a *AgentListener) decisionCall(ctx context.Context, request agentwire.CallRequest, woken <-chan struct{}) (agentwire.CallAnswer, *agentwire.Error) {
	input := request.Decision
	if input == nil || len(input.Questions) == 0 || len(input.State) == 0 {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a decision needs state and typed questions")
	}
	if a.s.deps.Decider == nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallRefused, "no measured decision model is configured")
	}
	spent, remaining, err := goingrun.ReserveDecision(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken)
	switch {
	case errors.Is(err, goingrun.ErrDecisionCallBudget):
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallBudget, "%v", err)
	case errors.Is(err, goingrun.ErrDecisionTimeBudget):
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeTimeBudget, "%v", err)
	case err != nil:
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	running, cancel := context.WithTimeout(ctx, remaining)
	defer cancel()
	// Register before checking authority: Stop cannot fall between the authorization and the subscription.
	// A wake may just be a frame or a reconnection. Recheck the actual lease instead of treating it as Stop.
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		unregister := func() {}
		defer func() { unregister() }()
		for {
			select {
			case <-running.Done():
				return
			case <-woken:
				unregister()
				woken, unregister = a.s.goingRunEvents.wait(request.Run)
				if _, err := goingrun.ReadLease(running, a.s.deps.Store.Pool, request.Run, request.LeaseToken); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	// The grant check may have blocked on membership after the first lease read.
	if _, err := goingrun.ReadLease(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken); err != nil {
		cancel()
		<-watchDone
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	result, err := a.s.deps.Decider.Decide(running, input.Questions, input.State)
	cancel()
	<-watchDone
	// The provider may return concurrently with Stop or a takeover. No result is sent under a lost lease.
	if _, refusal := a.authorizeCall(ctx, request); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	if _, leaseErr := goingrun.ReadLease(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken); leaseErr != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, leaseErr)
	}
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallFailed, "the decision request could not be completed")
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Decision: &agentwire.DecisionAnswer{Answers: result.Answers, Fault: result.Fault, CallsUsed: spent}}, nil
}

// These are the routes the socket can address before the full tool catalogue is installed.
func goingAgentReadRoute(pattern string) bool {
	switch pattern {
	case "/api/v1/whoami", "/api/v1/limits", "/api/v2/priorities", "/api/v1/agents",
		"/api/v2/issues/{key}", "/api/v2/projects/{key}/issues",
		"/api/v2/projects/{key}/architecture":
		return true
	}
	return false
}

func (a *AgentListener) routeCall(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Row != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeWriteNotApproved, "this server does not run worker writes")
	}
	var path string
	switch request.Tool {
	case "dispatch_whoami":
		path = "/api/v1/whoami"
	case "dispatch_limits":
		path = "/api/v1/limits"
	case "dispatch_priorities":
		path = "/api/v2/priorities"
	case going.ReadRoster:
		answer, err := a.s.goingRosterTold(ctx, caller.actor, a.serveRead(ctx, caller, "/api/v1/agents"))
		return answer, goingWorkerError(agentwire.CallCall, request.Run, err)
	case going.ReadProgress, going.ReadArchitecture:
		var args goingrun.Context
		if len(request.Arguments) != 0 && json.Unmarshal(request.Arguments, &args) != nil {
			return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a read's arguments must be a JSON object")
		}
		if err := a.s.goingPageArguments(ctx, request.Run, request.Tool, &args); err != nil {
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		switch {
		case request.Tool == going.ReadProgress && issueKeyPattern.MatchString(args.Issue):
			path = "/api/v2/issues/" + url.PathEscape(args.Issue)
		case args.Issue == "" && projectKeyPattern.MatchString(args.Project):
			suffix := "/issues"
			if request.Tool == going.ReadArchitecture {
				suffix = "/architecture"
			}
			path = "/api/v2/projects/" + url.PathEscape(args.Project) + suffix
		default:
			return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "name an issue or project this read can use")
		}
	default:
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeUnknownTool, "%q is no read tool of this server", request.Tool)
	}
	return a.serveRead(ctx, caller, path), nil
}

func (a *AgentListener) serveRead(ctx context.Context, caller resolvedCaller, path string) agentwire.CallAnswer {
	ctx = context.WithValue(ctx, resolvedCallerKey{}, caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.s.deps.Origins.Canonical()+path, nil)
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	out := &goingAgentResponse{header: make(http.Header)}
	a.s.agentReads.ServeHTTP(out, req)
	return agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut,
		ContentType: out.header.Get("Content-Type"), ETag: out.header.Get("ETag")}
}

type goingAgentResponse struct {
	header http.Header
	body   bytes.Buffer
	status int
	cut    bool
}

func (w *goingAgentResponse) Header() http.Header { return w.header }
func (w *goingAgentResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *goingAgentResponse) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	room := agentwire.CallBodyLimit - w.body.Len()
	if len(p) > room {
		w.cut = true
	}
	_, _ = w.body.Write(p[:min(len(p), room)])
	return len(p), nil
}
