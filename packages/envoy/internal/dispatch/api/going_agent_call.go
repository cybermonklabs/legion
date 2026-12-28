package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (a *AgentListener) call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	if refusal := goingRunID(request.Run, request.LeaseToken); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	case <-ctx.Done():
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeCallFailed, "the agent stopped waiting for a call slot")
	}
	ctx, cancel := context.WithTimeout(ctx, goingCallTime)
	defer cancel()
	woken, unregister := a.s.goingRunEvents.wait(request.Run)
	defer unregister()
	caller, refusal := a.authorizeWorker(ctx, request)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	var answer agentwire.CallAnswer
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
	case agentwire.KindRoute:
		answer, refusal = a.routeCall(ctx, request, caller)
		if request.Row == nil && !goingWriteTool(request.Tool) &&
			(a.private != nil && refusal != nil || answer.Status == http.StatusOK && !answer.Cut) {
			return answer, refusal
		}
	case agentwire.KindReadType:
		var err error
		answer, err = a.s.goingReadType(ctx, caller.actor, request.Arguments)
		if err != nil {
			var invalid GoingArgumentError
			if errors.As(err, &invalid) {
				refusal = goingAgentRefusal(agentwire.CodeBadRequest, "%s", invalid.Error())
			} else {
				refusal = goingAgentFailed(agentwire.CallCall, err)
			}
		}
	case agentwire.KindIssueCandidates, agentwire.KindPeopleCandidates:
		return a.plannerCandidates(ctx, request, caller)
	case agentwire.KindBlock:
		if a.private != nil {
			return a.workerBlockCall(ctx, request)
		}
		answer, refusal = a.blockCall(ctx, a.s.deps.Store.Pool, request, caller)
		if refusal == nil && answer.Status == http.StatusOK {
			return a.releaseWorkerBlock(ctx, request, answer)
		}
	case agentwire.KindPlan:
		return a.planCall(ctx, request, caller, woken)
	default:
		return answer, goingAgentRefusal(agentwire.CodeBadRequest, "unsupported call kind %q", request.Kind)
	}
	if refusal != nil && refusal.Code == agentwire.CodeRowWaits {
		return agentwire.CallAnswer{}, refusal
	}
	if _, lost := a.authorizeWorker(ctx, request); lost != nil {
		if (a.private != nil || request.Row != nil) && refusal != nil && lost.Code == agentwire.CodeStaleLease &&
			(refusal.Code == agentwire.CodeGrantEnded || refusal.Code == agentwire.CodeCallRefused) {
			return agentwire.CallAnswer{}, refusal
		}
		return agentwire.CallAnswer{}, lost
	}
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	return answer, nil
}

func (a *AgentListener) authorizeWorker(ctx context.Context, request agentwire.CallRequest) (resolvedCaller, *agentwire.Error) {
	if a.private == nil {
		return a.authorizeCall(ctx, request)
	}
	var caller resolvedCaller
	check := func() *agentwire.Error {
		err := goingrun.WithLeasedPublication(a.publicationContext(ctx, request.Run), a.s.deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) error {
			current, refusal := a.authorizeCallOn(ctx, tx, request, true)
			if refusal != nil {
				return a.markDeniedPublication(refusal)
			}
			if _, refusal := holdGoingCookie(ctx, tx, request.Run); refusal != nil {
				return a.markDeniedPublication(refusal)
			}
			caller = current
			return nil
		})
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	refusal := check()
	if refusal != nil && refusal.Code == agentwire.CodeSignInUnavailable {
		_, refreshRefusal := a.authorizeCall(ctx, request)
		if refreshRefusal != nil && refreshRefusal.Code != agentwire.CodeGrantEnded {
			return resolvedCaller{}, refreshRefusal
		}
		refusal = check()
	}
	return caller, refusal
}

func (a *AgentListener) releaseWorkerBlock(ctx context.Context, request agentwire.CallRequest, answer agentwire.CallAnswer) (agentwire.CallAnswer, *agentwire.Error) {
	err := goingrun.WithLeasedPublication(a.workerReleaseContext(ctx, request.Run), a.s.deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) error {
		return a.confirmWorkerPublication(ctx, tx, request.Run, request.LeaseToken)
	})
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return answer, nil
}

func (a *AgentListener) authorizeCall(ctx context.Context, request agentwire.CallRequest) (resolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, a.s.deps.Store.Pool, request, a.s.goingGrantCaller)
}

func (a *AgentListener) authorizeCallOn(ctx context.Context, q queryer, request agentwire.CallRequest, hold bool) (resolvedCaller, *agentwire.Error) {
	return a.authorizeCallWith(ctx, q, request, func(ctx context.Context, run string, budgetEnds time.Time) (resolvedCaller, error) {
		return a.s.goingGrantCallerOn(ctx, q, run, budgetEnds, hold)
	})
}

func (a *AgentListener) authorizeCallWith(ctx context.Context, q queryer, request agentwire.CallRequest, grant func(context.Context, string, time.Time) (resolvedCaller, error)) (resolvedCaller, *agentwire.Error) {
	lease, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken)
	if err != nil {
		return resolvedCaller{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	caller, err := grant(ctx, request.Run, lease.BudgetEnds)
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
	result, err := a.s.deps.Decider.decide(running, input.Questions, input.State, func(ctx context.Context) error {
		if _, refusal := a.authorizeWorker(ctx, request); refusal != nil {
			return refusal
		}
		return nil
	})
	cancel()
	<-watchDone
	if _, refusal := a.authorizeWorker(ctx, request); refusal != nil {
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

func goingAgentReadRoute(pattern string) bool {
	switch pattern {
	case "/api/v1/whoami", "/api/v1/limits", "/api/v2/priorities", "/api/v1/agents",
		goingtools.Issue, goingtools.IssueResolve, goingtools.IssueDocument, goingtools.Document, goingtools.People,
		"/api/v2/projects/{key}/issues", "/api/v2/projects/{key}/architecture":
		return true
	}
	return false
}

func (a *AgentListener) routeCall(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Row != nil || goingWriteTool(request.Tool) {
		return a.callApprovedRow(ctx, request, caller)
	}
	route, refusal := a.readRoute(ctx, request)
	if refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	answer := a.serveRead(ctx, caller, route)
	paths := []string{route.path}
	if request.Tool == agentwire.ReadRoster {
		var err error
		answer, err = a.s.goingRosterTold(ctx, goingReadCaller(caller).actor, answer)
		if err != nil {
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	if answer.Status != http.StatusOK {
		return answer, nil
	}
	if answer.Cut && (request.Tool == agentwire.ReadProgress || request.Tool == agentwire.ReadRoster) {
		answer.Body = nil
		return answer, nil
	}
	var projected []string
	var err error
	switch request.Tool {
	case agentwire.ReadRoster:
		projected, err = goingRosterSources(answer.Body)
		paths = nil
	case agentwire.ReadProgress:
		projected, err = goingIssueRelationshipSources(answer.Body, route.project != "")
	}
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	paths = append(paths, projected...)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	err = goingrun.WithLeasedPublication(a.workerReleaseContext(ctx, request.Run), a.s.deps.Store.Pool, request.Run, request.LeaseToken, func(tx pgx.Tx) error {
		current, refusal := a.authorizeCallOn(ctx, tx, request, true)
		if refusal != nil {
			return a.markDeniedPublication(refusal)
		}
		if err := recordGoingSources(ctx, tx, request.Run, request.Tool, paths, nil); err != nil {
			return err
		}
		if err := checkWorkerSourcePaths(ctx, tx, current, request.Tool, paths); err != nil {
			return a.markDeniedPublication(err)
		}
		if _, refusal := holdGoingCookie(ctx, tx, request.Run); refusal != nil {
			return a.markDeniedPublication(refusal)
		}
		return goingrun.LockLease(ctx, tx, request.Run, request.LeaseToken)
	})
	if err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return answer, nil
}

type agentReadRoute struct {
	path    string
	issue   string
	project string
}

func (a *AgentListener) readRoute(ctx context.Context, request agentwire.CallRequest) (agentReadRoute, *agentwire.Error) {
	var route agentReadRoute
	switch request.Tool {
	case "dispatch_whoami":
		route.path = "/api/v1/whoami"
	case "dispatch_limits":
		route.path = "/api/v1/limits"
	case "dispatch_priorities":
		route.path = "/api/v2/priorities"
	case agentwire.ReadRoster:
		route.path = "/api/v1/agents"
	case agentwire.ReadProgress, agentwire.ReadArchitecture:
		var args goingrun.Context
		if len(request.Arguments) != 0 && json.Unmarshal(request.Arguments, &args) != nil {
			return agentReadRoute{}, goingAgentRefusal(agentwire.CodeBadRequest, "a read's arguments must be a JSON object")
		}
		if err := a.s.goingPageArguments(ctx, request.Run, request.Tool, &args); err != nil {
			return agentReadRoute{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		switch {
		case request.Tool == agentwire.ReadProgress && text.IsIssueKey(args.Issue):
			route.issue = args.Issue
			route.path = "/api/v2/issues/" + url.PathEscape(route.issue)
		case args.Issue == "" && projectKeyPattern.MatchString(args.Project):
			route.project = args.Project
			suffix := "/issues"
			if request.Tool == agentwire.ReadArchitecture {
				suffix = "/architecture"
			}
			route.path = "/api/v2/projects/" + url.PathEscape(route.project) + suffix
		default:
			return agentReadRoute{}, goingAgentRefusal(agentwire.CodeBadRequest, "name an issue or project this read can use")
		}
	default:
		return agentReadRoute{}, goingAgentRefusal(agentwire.CodeUnknownTool, "%q is no read tool of this server", request.Tool)
	}
	return route, nil
}

func (a *AgentListener) checkSavedRead(ctx context.Context, caller resolvedCaller, run, tool string, args json.RawMessage, saved []byte, checked map[string]bool) *agentwire.Error {
	req := agentwire.CallRequest{Run: run, Tool: tool, Arguments: args}
	route, refusal := a.readRoute(ctx, req)
	if refusal != nil {
		if refusal.Code != agentwire.CodeBadRequest && refusal.Code != agentwire.CodeUnknownTool {
			return refusal
		}
		return goingAgentRefusal(agentwire.CodeCallRefused, "saved evidence has no currently supported read source")
	}
	if tool != agentwire.ReadRoster && checked[route.path] {
		return nil
	}
	answer := a.serveRead(ctx, caller, route)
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
		answer, err := a.s.goingRosterTold(ctx, goingReadCaller(caller).actor, answer)
		if err != nil {
			return goingAgentFailed(agentwire.CallCall, err)
		}
		if answer.Cut || !sameGoingRoster(saved, answer.Body) {
			return goingAgentRefusal(agentwire.CodeCallRefused, "the saved view of roster claims cannot be reused; read the current roster")
		}
		return nil
	}
	checked[route.path] = true
	return nil
}

func (a *AgentListener) readableProject(ctx context.Context, caller resolvedCaller, route agentReadRoute) (string, int) {
	project := route.project
	if route.issue != "" {
		err := a.s.deps.Store.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, route.issue).Scan(&project)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", http.StatusNotFound
		}
		if err != nil {
			return "", http.StatusInternalServerError
		}
	}
	if project != "" {
		viewer, err := a.s.viewerOf(ctx, caller.actor)
		if err != nil {
			return "", http.StatusInternalServerError
		}
		if !viewerReads(viewer, project) {
			return "", http.StatusNotFound
		}
	}
	return project, http.StatusOK
}

func (a *AgentListener) serveRead(ctx context.Context, caller resolvedCaller, route agentReadRoute) agentwire.CallAnswer {
	caller = goingReadCaller(caller)
	project, status := a.readableProject(ctx, caller, route)
	if status != http.StatusOK {
		return agentwire.CallAnswer{Status: status}
	}
	ctx = context.WithValue(ctx, resolvedCallerKey{}, caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.s.deps.Origins.Canonical()+route.path, nil)
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	out := &goingAgentResponse{header: make(http.Header)}
	a.s.agentReads.ServeHTTP(out, req)
	if project != "" && out.status == http.StatusOK {
		current, status := a.readableProject(ctx, caller, route)
		if status != http.StatusOK {
			return agentwire.CallAnswer{Status: status}
		}
		if current != project {
			return agentwire.CallAnswer{Status: http.StatusNotFound}
		}
	}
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
