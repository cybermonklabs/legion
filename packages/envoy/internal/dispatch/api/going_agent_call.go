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
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (a *AgentListener) call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	return a.callWith(ctx, request, a.tryOf(ctx, request))
}

func (a *AgentListener) callWith(ctx context.Context, request agentwire.CallRequest, try goingTry) (answer agentwire.CallAnswer, refusal *agentwire.Error) {
	if refusal := goingRunID(request.Run, request.LeaseToken); refusal != nil {
		return answer, refusal
	}
	select {
	case a.slots <- struct{}{}:
		a.s.goingCallsInUse.Add(1)
		defer func() {
			a.s.goingCallsInUse.Add(-1)
			<-a.slots
		}()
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
		var approved bool
		err := a.s.deps.Store.Pool.QueryRow(ctx, `select coalesce((select state = 'approved'
			from going_plans where run_id = $1::uuid order by plan desc limit 1), false)`, request.Run).Scan(&approved)
		if err != nil {
			return answer, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if approved {
			return answer, goingAgentRefusal(agentwire.CodeCallRefused, "run the approved rows before making another decision")
		}
		return a.decisionCall(ctx, request, woken)
	case agentwire.KindGrant:
		if request.Prose {
			return a.proseCall(ctx, request)
		}
		return agentwire.CallAnswer{Status: http.StatusOK}, nil
	case agentwire.KindRoute:
		answer, refusal = a.routeCall(ctx, request, caller, try)
	case agentwire.KindBlock:
		answer, refusal = a.blockCall(ctx, request, caller)
	case agentwire.KindPlan:
		return a.planCall(ctx, request)
	default:
		return answer, goingAgentRefusal(agentwire.CodeBadRequest, "unsupported call kind %q", request.Kind)
	}
	if refusal != nil && refusal.Code == agentwire.CodeRowWaits {
		return agentwire.CallAnswer{}, refusal
	}
	if _, lost := a.authorizeCall(ctx, request); lost != nil {
		return agentwire.CallAnswer{}, lost
	}
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	return answer, nil
}

func (a *AgentListener) authorizeCall(ctx context.Context, request agentwire.CallRequest) (resolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, a.s.deps.Store.Pool, request, a.s.goingGrantCaller)
}

func (a *AgentListener) authorizeCallOn(ctx context.Context, q queryer, request agentwire.CallRequest, hold bool) (resolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, q, request, func(ctx context.Context, run string, leaseEnds time.Time) (resolvedCaller, error) {
		return a.s.goingGrantCallerOn(ctx, q, run, leaseEnds, hold)
	})
}

func (a *AgentListener) authorizeCallWith(ctx context.Context, q queryer, request agentwire.CallRequest, grant func(context.Context, string, time.Time) (resolvedCaller, error)) (resolvedCaller, *agentwire.Error) {
	lease, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken)
	if err != nil {
		return resolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	caller, err := grant(ctx, request.Run, lease.LeaseEnds)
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
	if _, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken); err != nil {
		return resolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return caller, nil
}

func (a *AgentListener) proseCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	pool := a.s.deps.Store.Pool
	_, err := goingrun.ReserveCall(ctx, pool, request.Run, request.LeaseToken)
	switch {
	case errors.Is(err, goingrun.ErrCallBudget):
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallBudget, "%v", err)
	case err != nil:
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	name, err := goingrun.ReadLevel(ctx, pool, request.Run)
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	level := goingrun.LevelOf(name)
	return agentwire.CallAnswer{Status: http.StatusOK, Bound: &agentwire.ProseBound{OutputTokens: level.OutputTokens, Effort: level.Effort}}, nil
}

func (a *AgentListener) decisionCall(ctx context.Context, request agentwire.CallRequest, woken <-chan struct{}) (agentwire.CallAnswer, *agentwire.Error) {
	input := request.Decision
	if input == nil || len(input.Questions) == 0 || len(input.State) == 0 {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a decision needs state and typed questions")
	}
	if a.s.deps.Decider == nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallRefused, "no measured decision model is configured")
	}
	spent, err := goingrun.ReserveCall(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken)
	switch {
	case errors.Is(err, goingrun.ErrCallBudget):
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallBudget, "%v", err)
	case err != nil:
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	running, cancel := context.WithCancel(ctx)
	defer cancel()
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
	decider := *a.s.deps.Decider
	if a.decisionTime != 0 {
		decider.timeout = a.decisionTime
	}
	result, err := decider.decide(running, input.Questions, input.State, func(ctx context.Context) error {
		if _, refusal := a.authorizeCall(ctx, request); refusal != nil {
			return refusal
		}
		return nil
	})
	cancel()
	<-watchDone
	if _, refusal := a.authorizeCall(ctx, request); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	if err != nil {
		var refused *agentwire.Error
		if errors.As(err, &refused) {
			return agentwire.CallAnswer{}, refused
		}
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallFailed, "the decision request could not be completed")
	}
	// The provider's usage goes back with the answer: a typed decision spends the run's tokens
	// as prose does, and only the worker knows what else the period spent.
	return agentwire.CallAnswer{Status: http.StatusOK, Decision: &agentwire.DecisionAnswer{Answers: result.Answers,
		Fault: result.Fault, CallsUsed: spent, Tokens: going.SpentTokens(result.Usage)}}, nil
}

func goingAgentReadRoute(pattern string) bool {
	switch pattern {
	case "/api/v1/whoami", "/api/v2/me", "/api/v1/limits", "/api/v2/priorities", "/api/v1/agents",
		"/api/v2/issues", "/api/v2/issues/{key}", "/api/v2/projects/{key}/issues",
		"/api/v2/projects/{key}/architecture",
		"/api/v1/people", "/api/v2/projects", "/api/v2/projects/{key}/labels",
		"/api/v2/issues/{key}/comments", "/api/v2/artifacts/{id}", "/api/v2/search-results":
		return true
	case "/api/v2/issues/{key}/asks", "/api/v2/issues/{key}/messages", "/api/v2/issues/{key}/handoffs",
		"/api/v2/issues/{key}/events", "/api/v2/issues/{key}/artifacts", "/api/v2/asks",
		"/api/v2/projects/{key}/artifacts", "/api/v2/artifacts/{id}/versions/{number}":
		return true
	}
	return false
}

func (a *AgentListener) routeCall(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller, try goingTry) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Row != nil || goingWriteTool(request.Tool) {
		return a.callApprovedRow(ctx, request, caller, try)
	}
	if request.Read != "" {
		return a.plannerRead(ctx, request, caller)
	}
	path, refusal := a.readPath(ctx, request)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	answer := a.serveRead(ctx, caller, path)
	if request.Tool == agentwire.ReadRoster {
		answer, err := a.s.goingRosterTold(ctx, caller.actor, answer)
		return answer, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return answer, nil
}

func (a *AgentListener) readPath(ctx context.Context, request agentwire.CallRequest) (string, *agentwire.Error) {
	var path string
	switch request.Tool {
	case "dispatch_whoami":
		path = "/api/v1/whoami"
	case "dispatch_limits":
		path = "/api/v1/limits"
	case "dispatch_priorities":
		path = "/api/v2/priorities"
	case agentwire.ReadRoster:
		path = "/api/v1/agents"
	case questionReadTool:
		return questionReadPath(request.Arguments)
	case agentwire.ReadProgress, agentwire.ReadArchitecture:
		var args goingrun.Context
		if len(request.Arguments) != 0 && json.Unmarshal(request.Arguments, &args) != nil {
			return "", goingAgentRefusal(agentwire.CodeBadRequest, "a read's arguments must be a JSON object")
		}
		if err := a.s.goingPageArguments(ctx, request.Run, request.Tool, &args); err != nil {
			return "", goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		switch {
		case request.Tool == agentwire.ReadProgress && text.IsIssueKey(args.Issue):
			path = "/api/v2/issues/" + url.PathEscape(args.Issue)
		case args.Issue == "" && projectKeyPattern.MatchString(args.Project):
			suffix := "/issues"
			if request.Tool == agentwire.ReadArchitecture {
				suffix = "/architecture"
			}
			path = "/api/v2/projects/" + url.PathEscape(args.Project) + suffix
		default:
			return "", goingAgentRefusal(agentwire.CodeBadRequest, "name an issue or project this read can use")
		}
	default:
		return "", goingAgentRefusal(agentwire.CodeUnknownTool, "%q is no read tool of this server", request.Tool)
	}
	return path, nil
}

func (a *AgentListener) checkSavedRead(ctx context.Context, caller resolvedCaller, run, tool string, args json.RawMessage, saved []byte, checked map[string]bool) *agentwire.Error {
	req := agentwire.CallRequest{Run: run, Tool: tool, Arguments: args}
	path, refusal := a.readPath(ctx, req)
	if refusal != nil {
		if refusal.Code != agentwire.CodeBadRequest && refusal.Code != agentwire.CodeUnknownTool {
			return refusal
		}
		return goingAgentRefusal(agentwire.CodeCallRefused, "saved evidence has no currently supported read source")
	}
	if tool != agentwire.ReadRoster && checked[path] {
		return nil
	}
	answer := a.serveRead(ctx, caller, path)
	if err := ctx.Err(); err != nil {
		return goingAgentFailed(agentwire.CallCall, err)
	}
	if answer.Status == 0 || answer.Status >= http.StatusInternalServerError {
		return goingAgentRefusal(agentwire.CodeCallFailed, "could not re-read a saved evidence source (status %d)", answer.Status)
	}
	if answer.Status != http.StatusOK {
		return goingAgentRefusal(agentwire.CodeCallRefused, "a saved evidence source is no longer readable")
	}
	if tool == agentwire.ReadRoster {
		answer, err := a.s.goingRosterTold(ctx, caller.actor, answer)
		if err != nil {
			return goingAgentFailed(agentwire.CallCall, err)
		}
		if answer.Cut || !sameGoingRoster(saved, answer.Body) {
			return goingAgentRefusal(agentwire.CodeCallRefused, "the saved view of roster claims cannot be reused; read the current roster")
		}
		return nil
	}
	checked[path] = true
	return nil
}

func noteRunReader(ctx context.Context, person model.Actor) {
	if person.Credential != nil && person.Credential.TokenID != "" {
		accesslog.NoteToken(ctx, accesslog.KindToken, person.ID, person.Credential.TokenID)
		return
	}
	accesslog.Note(ctx, accesslog.KindUser, person.ID)
}

func (a *AgentListener) serveRead(ctx context.Context, caller resolvedCaller, path string) agentwire.CallAnswer {
	release, taken := a.s.agentReading.take(ctx)
	if !taken {
		return agentwire.CallAnswer{}
	}
	defer release()
	caller.forRun = true
	ctx = context.WithValue(ctx, resolvedCallerKey{}, caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.s.deps.Origins.Canonical()+path, nil)
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	out := &goingAgentResponse{header: make(http.Header)}
	a.s.agentReads.ServeHTTP(out, req)
	body := out.body.Bytes()
	out.body = bytes.Buffer{}
	return agentwire.CallAnswer{Status: out.status, Body: body, Cut: out.cut,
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
