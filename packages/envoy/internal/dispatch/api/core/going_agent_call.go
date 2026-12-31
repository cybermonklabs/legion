package core

import (
	"bytes"
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// call runs one call of the agent within the time the agent gives it. A final try's write ends
// early enough in that time to store its outcome, and a final try that fails without an outcome is
// stored as failed.
func (a *AgentListener) call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	try := a.tryOf(ctx, request)
	calling := ctx
	if request.WithinMS > 0 {
		var cancel context.CancelFunc
		calling, cancel = context.WithTimeout(ctx, time.Duration(request.WithinMS)*time.Millisecond)
		defer cancel()
	}
	answer, refusal := a.callWith(calling, request, try)
	if try.final && refusal != nil && passingRefusal(refusal) {
		return a.keepFailed(ctx, request, try, refusal)
	}
	return answer, refusal
}

func (a *AgentListener) callWith(ctx context.Context, request agentwire.CallRequest, try goingTry) (answer agentwire.CallAnswer, refusal *agentwire.Error) {
	if refusal := goingRunID(request.Run, request.LeaseToken); refusal != nil {
		return answer, refusal
	}
	select {
	case a.Slots <- struct{}{}:
		a.S.GoingCallsInUse.Add(1)
		defer func() {
			a.S.GoingCallsInUse.Add(-1)
			<-a.Slots
		}()
	case <-ctx.Done():
		return answer, goingAgentRefusal(agentwire.CodeCallFailed, "the agent stopped waiting for a call slot")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			a.S.Log().Error("dispatch: command-bar call panicked", "run", request.Run, "kind", request.Kind, "stack", string(debug.Stack()))
			answer = agentwire.CallAnswer{}
			refusal = goingAgentRefusal(agentwire.CodeCallPanicked, "the server recovered a panic while running the call")
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(a.callTime, GoingCallTime))
	defer cancel()
	woken, unregister := a.S.GoingRunEvents.Wait(request.Run)
	defer unregister()
	caller, refusal := a.authorizeCall(ctx, request)
	if refusal != nil {
		return answer, refusal
	}
	switch request.Kind {
	case agentwire.KindDecision:
		var approved bool
		err := a.S.Deps.Store.Pool.QueryRow(ctx, `select coalesce((select state = 'approved'
			from going_plans where run_id = $1::uuid order by plan desc limit 1), false)`, request.Run).Scan(&approved)
		if err != nil {
			return answer, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if approved {
			return answer, goingAgentRefusal(agentwire.CodeCallRefused, "run the approved rows before making another decision")
		}
		if refusal := a.maySeeSources(ctx, request, caller); refusal != nil {
			return answer, refusal
		}
		return a.decisionCall(ctx, request, woken)
	case agentwire.KindGrant:
		return a.grantCall(ctx, request, caller)
	case agentwire.KindRoute:
		answer, refusal = a.routeCall(ctx, request, caller, try)
	case agentwire.KindReadType:
		var err error
		answer, err = a.S.goingReadType(ctx, caller.Actor, request.Arguments)
		if err != nil {
			var invalid GoingArgumentError
			if errors.As(err, &invalid) {
				refusal = goingAgentRefusal(agentwire.CodeBadRequest, "%s", invalid.Error())
			} else {
				refusal = goingAgentFailed(agentwire.CallCall, err)
			}
		}
	case agentwire.KindGitHub:
		answer, refusal = a.githubRead(ctx, request, caller)
	case agentwire.KindWeb:
		answer, refusal = a.webRead(ctx, request)
	case agentwire.KindWebSearch:
		answer, refusal = a.webSearch(ctx, request)
	case agentwire.KindBlock:
		answer, refusal = a.blockCall(ctx, request, caller)
	case agentwire.KindPlan:
		if refusal := a.keepPlanSources(ctx, request); refusal != nil {
			return answer, refusal
		}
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

func (a *AgentListener) authorizeCall(ctx context.Context, request agentwire.CallRequest) (ResolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, a.S.Deps.Store.Pool, request, a.S.goingGrantCaller)
}

func (a *AgentListener) authorizeCallOn(ctx context.Context, q Queryer, request agentwire.CallRequest, hold bool) (ResolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, q, request, func(ctx context.Context, run string, leaseEnds time.Time) (ResolvedCaller, error) {
		ctx = store.WithOwnerRules(ctx, "revalidate a leased command-bar run's credential", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
		return a.S.GoingGrantCallerOn(ctx, q, run, leaseEnds, hold)
	})
}

func (a *AgentListener) authorizeCallWith(ctx context.Context, q Queryer, request agentwire.CallRequest, grant func(context.Context, string, time.Time) (ResolvedCaller, error)) (ResolvedCaller, *agentwire.Error) {
	lease, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken)
	if err != nil {
		return ResolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	caller, err := grant(ctx, request.Run, lease.LeaseEnds)
	var ended GoingGrantEnded
	switch {
	case errors.As(err, &ended):
		return ResolvedCaller{}, &agentwire.Error{Code: agentwire.CodeGrantEnded, Message: ended.Error(), Reason: ended.Reason}
	case errors.Is(err, pgx.ErrNoRows):
		return ResolvedCaller{}, goingAgentRefusal(agentwire.CodeGrantEnded, "the run has no grant")
	case errors.Is(err, identity.ErrSignInUnavailable):
		return ResolvedCaller{}, goingAgentRefusal(agentwire.CodeSignInUnavailable, "the server could not confirm the person's sign-in")
	case err != nil:
		return ResolvedCaller{}, goingAgentFailed(agentwire.CallCall, err)
	case !caller.Actor.SameAs(model.Actor{Kind: "user", ID: lease.Login}):
		return ResolvedCaller{}, goingAgentRefusal(agentwire.CodeGrantEnded, "the grant does not name the run's owner")
	}
	if _, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken); err != nil {
		return ResolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return caller, nil
}

func (a *AgentListener) proseCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	pool := a.S.Deps.Store.Pool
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
	if a.S.Deps.Decider == nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallRefused, "no measured decision model is configured")
	}
	spent, err := goingrun.ReserveCall(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken)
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
				woken, unregister = a.S.GoingRunEvents.Wait(request.Run)
				if _, err := goingrun.ReadLease(running, a.S.Deps.Store.Pool, request.Run, request.LeaseToken); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	decider := *a.S.Deps.Decider
	if a.DecisionTime != 0 {
		decider.Timeout = a.DecisionTime
	}
	result, err := decider.decide(running, input.Questions, input.State, func(ctx context.Context) error {
		caller, refusal := a.authorizeCall(ctx, request)
		if refusal != nil {
			return refusal
		}
		if refusal := a.maySeeSources(ctx, request, caller); refusal != nil {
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
	return agentwire.CallAnswer{Status: http.StatusOK, Decision: &agentwire.DecisionAnswer{Answers: result.Answers,
		Fault: result.Fault, CallsUsed: spent, Tokens: going.SpentTokens(result.Usage)}}, nil
}

func (a *AgentListener) routeCall(ctx context.Context, request agentwire.CallRequest, caller ResolvedCaller, try goingTry) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Row != nil {
		return a.callApprovedRow(ctx, request, caller, try)
	}
	if request.Read != "" {
		return a.plannerRead(ctx, request, caller)
	}
	if request.Tool == agentwire.ToolDispatch {
		return a.dispatchToolCall(ctx, request, caller)
	}
	if request.Tool == agentwire.ReadRoster {
		answer, err := a.S.goingRosterTold(ctx, caller)
		return answer, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	path, refusal := a.readPath(ctx, request)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	before, err := a.S.ViewerOf(ctx, caller.Actor)
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	answer := a.serveRead(ctx, caller, path)
	if refusal := a.keepWorkerRead(ctx, request, caller.Actor, before, path, answer); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	return answer, nil
}

func (a *AgentListener) readPath(ctx context.Context, request agentwire.CallRequest) (string, *agentwire.Error) {
	var path string
	switch request.Tool {
	case agentwire.ToolDispatch:
		call, err := goingapi.ParseCall(request.Arguments)
		if err != nil {
			return "", goingAgentRefusal(agentwire.CodeBadRequest, "%s", err.Error())
		}
		operation, _, err := a.S.GoingAPI.Resolve(call)
		if err != nil || operation.Writes() {
			return "", goingAgentRefusal(agentwire.CodeBadRequest, "a saved dispatch call is no read this server offers")
		}
		path = call.Target(operation)
	case questionReadTool:
		return questionReadPath(request.Arguments)
	case agentwire.ReadProgress, agentwire.ReadArchitecture:
		var args goingrun.Context
		if len(request.Arguments) != 0 && json.Unmarshal(request.Arguments, &args) != nil {
			return "", goingAgentRefusal(agentwire.CodeBadRequest, "a read's arguments must be a JSON object")
		}
		if err := a.S.goingPageArguments(ctx, request.Run, request.Tool, &args); err != nil {
			return "", goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		switch {
		case request.Tool == agentwire.ReadProgress && text.IsIssueKey(args.Issue):
			path = "/api/v2/issues/" + url.PathEscape(args.Issue)
		case args.Issue == "" && ProjectKeyPattern.MatchString(args.Project):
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

func (a *AgentListener) checkSavedRead(ctx context.Context, caller ResolvedCaller, run, tool string, args json.RawMessage, saved []byte, checked map[string]bool) *agentwire.Error {
	if tool == agentwire.ReadRoster {
		answer, err := a.S.goingRosterTold(ctx, caller)
		if err != nil {
			return goingAgentFailed(agentwire.CallCall, err)
		}
		if refusal := savedReadAnswered(ctx, answer); refusal != nil {
			return refusal
		}
		if answer.Cut || !sameGoingRoster(saved, answer.Body) {
			return goingAgentRefusal(agentwire.CodeCallRefused, "the saved view of roster claims cannot be reused; read the current roster")
		}
		return nil
	}
	path, refusal := a.readPath(ctx, agentwire.CallRequest{Run: run, Tool: tool, Arguments: args})
	if refusal != nil {
		if refusal.Code != agentwire.CodeBadRequest && refusal.Code != agentwire.CodeUnknownTool {
			return refusal
		}
		return goingAgentRefusal(agentwire.CodeCallRefused, "saved evidence has no currently supported read source")
	}
	if checked[path] {
		return nil
	}
	if refusal := savedReadAnswered(ctx, a.serveRead(ctx, caller, path)); refusal != nil {
		return refusal
	}
	checked[path] = true
	return nil
}

func savedReadAnswered(ctx context.Context, answer agentwire.CallAnswer) *agentwire.Error {
	if err := ctx.Err(); err != nil {
		return goingAgentFailed(agentwire.CallCall, err)
	}
	if answer.Status == 0 || answer.Status >= http.StatusInternalServerError {
		return goingAgentRefusal(agentwire.CodeCallFailed, "could not re-read a saved evidence source (status %d)", answer.Status)
	}
	if answer.Status != http.StatusOK {
		return goingAgentRefusal(agentwire.CodeCallRefused, "a saved evidence source is no longer readable")
	}
	return nil
}

func noteRunReader(ctx context.Context, person model.Actor) {
	if person.Credential != nil && person.Credential.TokenID != "" {
		accesslog.NoteToken(ctx, accesslog.KindToken, person.ID, person.Credential.TokenID)
		return
	}
	accesslog.Note(ctx, accesslog.KindUser, person.ID)
}

func withGoingCaller(ctx context.Context, caller ResolvedCaller) context.Context {
	return accesslog.WithCaller(context.WithValue(ctx, ResolvedCallerKey{}, caller), accesslog.KindUser, caller.Actor.ID)
}

func (a *AgentListener) serveRead(ctx context.Context, caller ResolvedCaller, path string) agentwire.CallAnswer {
	return a.S.ServeAgentRead(ctx, caller, path)
}

func (s *Server) ServeAgentRead(ctx context.Context, caller ResolvedCaller, path string) agentwire.CallAnswer {
	release, taken := s.AgentReading.take(ctx)
	if !taken {
		return agentwire.CallAnswer{}
	}
	defer release()
	caller.forRun = true
	ctx = withGoingCaller(WithoutAuthTime(context.WithValue(ctx, RequestViewerKey{}, nil)), caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Deps.Origins.Canonical()+path, nil)
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	out := &goingAgentResponse{header: make(http.Header)}
	s.AgentReads.ServeHTTP(out, req)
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
