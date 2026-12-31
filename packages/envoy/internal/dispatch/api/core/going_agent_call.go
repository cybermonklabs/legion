package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (a *AgentListener) call(ctx context.Context, request agentwire.CallRequest) (answer agentwire.CallAnswer, refusal *agentwire.Error) {
	if refusal := goingRunID(request.Run, request.LeaseToken); refusal != nil {
		return answer, refusal
	}
	select {
	case a.Slots <- struct{}{}:
		defer func() { <-a.Slots }()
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
	ctx, cancel := context.WithTimeout(ctx, GoingCallTime)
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
		return a.decisionCall(ctx, request, woken)
	case agentwire.KindRoute:
		answer, refusal = a.routeCall(ctx, request, caller)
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

func (a *AgentListener) authorizeCall(ctx context.Context, request agentwire.CallRequest) (ResolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, a.S.Deps.Store.Pool, request, a.S.GoingGrantCaller)
}

func (a *AgentListener) authorizeCallOn(ctx context.Context, q Queryer, request agentwire.CallRequest, hold bool) (ResolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, q, request, func(ctx context.Context, run string, budgetEnds time.Time) (ResolvedCaller, error) {
		return a.S.GoingGrantCallerOn(ctx, q, run, budgetEnds, hold)
	})
}

func (a *AgentListener) authorizeCallWith(ctx context.Context, q Queryer, request agentwire.CallRequest, grant func(context.Context, string, time.Time) (ResolvedCaller, error)) (ResolvedCaller, *agentwire.Error) {
	lease, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken)
	if err != nil {
		return ResolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	caller, err := grant(ctx, request.Run, lease.BudgetEnds)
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
	viewer, err := access.Resolve(ctx, q, caller.Actor)
	if err != nil {
		return ResolvedCaller{}, goingAgentFailed(agentwire.CallCall, err)
	}
	var seen bool
	if err := q.QueryRow(ctx, `select exists (select from going_runs r where r.id=$1::uuid and `+
		access.StoredRowReadable("going_runs", "r", "$2")+`)`, request.Run, access.VisibilityArgument(viewer)).Scan(&seen); err != nil {
		return ResolvedCaller{}, goingAgentFailed(agentwire.CallCall, err)
	}
	if !seen {
		return ResolvedCaller{}, goingAgentRefusal(agentwire.CodeCallRefused, "the run does not exist or is not available to this person")
	}
	if _, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken); err != nil {
		return ResolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return caller, nil
}

func (a *AgentListener) decisionCall(ctx context.Context, request agentwire.CallRequest, woken <-chan struct{}) (agentwire.CallAnswer, *agentwire.Error) {
	input := request.Decision
	if input == nil || len(input.Questions) == 0 || len(input.State) == 0 {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a decision needs state and typed questions")
	}
	if a.S.Deps.Decider == nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallRefused, "no measured decision model is configured")
	}
	spent, remaining, err := goingrun.ReserveDecision(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken)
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
	result, err := a.S.Deps.Decider.decide(running, input.Questions, input.State, func(ctx context.Context) error {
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
	return agentwire.CallAnswer{Status: http.StatusOK, Decision: &agentwire.DecisionAnswer{Answers: result.Answers, Fault: result.Fault, CallsUsed: spent}}, nil
}

func (a *AgentListener) routeCall(ctx context.Context, request agentwire.CallRequest, caller ResolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Row != nil || goingWriteTool(request.Tool) {
		return a.callApprovedRow(ctx, request, caller)
	}
	path, refusal := a.readPath(ctx, request)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	answer, err := a.serveRead(ctx, caller, request.Run, path)
	return answer, goingWorkerError(agentwire.CallCall, request.Run, err)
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
	answer, err := a.serveRead(ctx, caller, run, path)
	if err != nil {
		return goingAgentFailed(agentwire.CallCall, err)
	}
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
		if answer.Cut || !sameGoingRoster(saved, answer.Body) {
			return goingAgentRefusal(agentwire.CodeCallRefused, "the saved view of roster claims cannot be reused; read the current roster")
		}
		return nil
	}
	checked[path] = true
	return nil
}

func withGoingCaller(ctx context.Context, caller ResolvedCaller) context.Context {
	return accesslog.WithCaller(context.WithValue(ctx, ResolvedCallerKey{}, caller), accesslog.KindUser, caller.Actor.ID)
}

func (a *AgentListener) serveRead(ctx context.Context, caller ResolvedCaller, run, path string) (agentwire.CallAnswer, error) {
	ctx, protection := withContentProtection(ctx)
	roster := path == "/api/v1/agents"
	if roster {
		protection.listed = map[string]*GoingCopyProtection{}
	}
	ctx = withGoingCaller(ctx, caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.S.Deps.Origins.Canonical()+path, nil)
	if err != nil {
		return agentwire.CallAnswer{}, err
	}
	out := &goingAgentResponse{header: make(http.Header)}
	a.S.AgentReads.ServeHTTP(out, req)
	answer := out.answer()
	answer.ETag = out.header.Get("ETag")
	if roster {
		unknown, err := protection.fillListed(ctx, a.S)
		if err != nil {
			return agentwire.CallAnswer{}, err
		}
		if answer, err = goingRosterWithoutTitles(answer, unknown); err != nil {
			return agentwire.CallAnswer{}, err
		}
		if answer, err = a.S.goingRosterTold(ctx, caller.Actor, answer); err != nil {
			return agentwire.CallAnswer{}, err
		}
	}
	if answer.Status == http.StatusOK {
		copied := protection.take()
		if err := copied.addAgents(out.body.Bytes()); err != nil {
			return agentwire.CallAnswer{}, err
		}
		if ctx, err = a.S.FillGoingSources(ctx, &copied); err != nil {
			return agentwire.CallAnswer{}, err
		}
		if err := KeepGoingCopyProtection(ctx, a.S.Deps.Store.Pool, keepGoingRunProtection, run, copied); err != nil {
			return agentwire.CallAnswer{}, err
		}
	}
	return answer, nil
}

func goingRosterWithoutTitles(answer agentwire.CallAnswer, sessions []string) (agentwire.CallAnswer, error) {
	if len(sessions) == 0 || answer.Cut {
		return answer, nil
	}
	var listed []AgentResponse
	if err := json.Unmarshal(answer.Body, &listed); err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("decode the agent roster: %w", err)
	}
	for index := range listed {
		if slices.Contains(sessions, listed[index].SessionID) {
			listed[index].Title = ""
		}
	}
	var err error
	answer.Body, err = json.Marshal(listed)
	return answer, err
}

type goingAgentResponse struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (w *goingAgentResponse) Header() http.Header { return w.header }
func (w *goingAgentResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *goingAgentResponse) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(p)
}

func (w *goingAgentResponse) answer() agentwire.CallAnswer {
	whole := w.body.Bytes()
	return agentwire.CallAnswer{Status: w.status, Body: whole[:min(len(whole), agentwire.CallBodyLimit)],
		Cut: len(whole) > agentwire.CallBodyLimit, ContentType: w.header.Get("Content-Type")}
}
