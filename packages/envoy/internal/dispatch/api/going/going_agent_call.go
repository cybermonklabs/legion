package going

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"math"
	"net/http"
	"net/url"
	"runtime/debug"
	"time"
)

func GoingAgentReadRoute(pattern string) bool {
	switch pattern {
	case "/api/v2/me", "/api/v2/schema", "/api/v2/priorities", "/api/v2/agents",
		"/api/v2/issues", "/api/v2/issues/{key}", "/api/v2/projects/{key}/issues",
		"/api/v2/projects/{key}/architecture",
		"/api/v2/users", "/api/v2/projects", "/api/v2/projects/{key}/labels",
		"/api/v2/issues/{key}/comments", "/api/v2/artifacts/{id}", "/api/v2/search-results":
		return true
	}
	return false
}

func (a *AgentListener) call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	return a.callWith(ctx, request, false)
}

func (a *AgentListener) callWith(ctx context.Context, request agentwire.CallRequest, final bool) (answer agentwire.CallAnswer, refusal *apirefusal.AgentRefusal) {
	if refusal := goingRunID(request.Run, request.LeaseToken); refusal != nil {
		return answer, refusal
	}
	select {
	case a.Slots <- struct{}{}:
		defer func() { <-a.Slots }()
	case <-ctx.Done():
		return answer, GoingAgentRefusal(apicode.AgentCallFailed, "the agent stopped waiting for a call slot")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			a.S.Log().Error("dispatch: command-bar call panicked", "run", request.Run, "kind", request.Kind, "stack", string(debug.Stack()))
			answer = agentwire.CallAnswer{}
			refusal = GoingAgentRefusal(apicode.AgentCallPanicked, "the server recovered a panic while running the call")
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
	if request.Kind == agentwire.KindDecision {
		approved, err := goingplan.ApprovedPlanWaits(ctx, a.S.Deps.Store.Pool, request.Run)
		if err != nil {
			return answer, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if approved {
			return answer, GoingAgentRefusal(apicode.AgentCallRefused, "run the approved rows before making another decision")
		}
		return a.decisionCall(ctx, request, woken)
	}
	seen, err := a.S.ViewerOf(ctx, caller.Actor)
	if err != nil {
		return answer, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	var asked string
	switch request.Kind {
	case agentwire.KindRoute:
		answer, asked, refusal = a.routeCall(ctx, request, caller, final)
	case agentwire.KindBlock:
		answer, refusal = a.blockCall(ctx, request, caller)
	case agentwire.KindPlan:
		if answer, refusal = a.planCall(ctx, request); refusal == nil {
			return answer, nil
		}
	default:
		return answer, GoingAgentRefusal(apicode.AgentBadRequest, "unsupported call kind %q", request.Kind)
	}
	if refusal.HasCode(apicode.AgentRowWaits) {
		return agentwire.CallAnswer{}, refusal
	}
	if request.Kind != agentwire.KindPlan {
		if _, lost := a.authorizeCall(ctx, request); lost != nil {
			return agentwire.CallAnswer{}, lost
		}
	}
	if refusal != nil {
		answer = agentwire.CallAnswer{}
	}
	if err := goingrun.NoteSources(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken, caller.Actor, seen,
		goingSources(request, asked, answer, refusal)); err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return answer, refusal
}

func (a *AgentListener) authorizeCall(ctx context.Context, request agentwire.CallRequest) (core.ResolvedCaller, *apirefusal.AgentRefusal) {
	return a.authorizeCallWith(ctx, a.S.Deps.Store.Pool, request, Of(a.S).goingGrantCaller)
}

func (a *AgentListener) authorizeCallOn(ctx context.Context, q core.Queryer, request agentwire.CallRequest, hold bool) (core.ResolvedCaller, *apirefusal.AgentRefusal) {
	return a.authorizeCallWith(ctx, q, request, func(ctx context.Context, run string, budgetEnds time.Time) (core.ResolvedCaller, error) {
		ctx = store.WithOwnerRules(ctx, "revalidate a leased command-bar run's credential", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
		return Of(a.S).GoingGrantCallerOn(ctx, q, run, budgetEnds, hold)
	})
}

func (a *AgentListener) authorizeCallWith(ctx context.Context, q core.Queryer, request agentwire.CallRequest, grant func(context.Context, string, time.Time) (core.ResolvedCaller, error)) (core.ResolvedCaller, *apirefusal.AgentRefusal) {
	lease, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken)
	if err != nil {
		return core.ResolvedCaller{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	caller, err := grant(ctx, request.Run, lease.BudgetEnds)
	var ended GoingGrantEnded
	switch {
	case errors.As(err, &ended):
		return core.ResolvedCaller{}, apirefusal.AgentError(apicode.AgentGrantEnded, ended.Error(), ended.Reason)
	case errors.Is(err, pgx.ErrNoRows):
		return core.ResolvedCaller{}, GoingAgentRefusal(apicode.AgentGrantEnded, "the run has no grant")
	case errors.Is(err, identity.ErrSignInUnavailable):
		return core.ResolvedCaller{}, GoingAgentRefusal(apicode.AgentSignInUnavailable, "the server could not confirm the person's sign-in")
	case err != nil:
		return core.ResolvedCaller{}, Of(a.S).GoingAgentFailed(agentwire.CallCall, err)
	case !caller.Actor.SameAs(model.Actor{Kind: "user", ID: lease.Login}):
		return core.ResolvedCaller{}, GoingAgentRefusal(apicode.AgentGrantEnded, "the grant does not name the run's owner")
	}
	if _, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken); err != nil {
		return core.ResolvedCaller{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return caller, nil
}

func (a *AgentListener) decisionCall(ctx context.Context, request agentwire.CallRequest, woken <-chan struct{}) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	input := request.Decision
	if input == nil || len(input.Questions) == 0 || len(input.State) == 0 {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a decision needs state and typed questions")
	}
	if a.S.Deps.Decider == nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallRefused, "no measured decision model is configured")
	}
	spent, remaining, err := goingrun.ReserveDecision(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken)
	switch {
	case errors.Is(err, goingrun.ErrDecisionCallBudget):
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallBudget, "%s", goingrun.ErrDecisionCallBudget.Error())
	case errors.Is(err, goingrun.ErrDecisionTimeBudget):
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentTimeBudget, "%s", goingrun.ErrDecisionTimeBudget.Error())
	case err != nil:
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	running, cancel := context.WithTimeout(ctx, remaining)
	var watching duty.Work
	defer watching.Wait()
	defer cancel()
	watching.Go(func() {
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
	})
	decider := *a.S.Deps.Decider
	if a.decisionTime != 0 {
		decider.Timeout = a.decisionTime
	}
	result, err := decider.DecideForAPI(running, input.Questions, input.State, func(ctx context.Context) error {
		if _, refusal := a.authorizeCall(ctx, request); refusal != nil {
			return refusal
		}
		return nil
	})
	cancel()
	watching.Wait()
	if _, refusal := a.authorizeCall(ctx, request); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	if err != nil {
		var refused *apirefusal.AgentRefusal
		if errors.As(err, &refused) {
			return agentwire.CallAnswer{}, refused
		}
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallFailed, "the decision request could not be completed")
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Decision: &agentwire.DecisionAnswer{Answers: result.Answers, Fault: result.Fault, CallsUsed: spent}}, nil
}

func (a *AgentListener) routeCall(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller, final bool) (answer agentwire.CallAnswer, asked string, refusal *apirefusal.AgentRefusal) {
	if request.Row != nil || goingWriteTool(request.Tool) {
		answer, refusal = a.callApprovedRow(ctx, request, caller, final)
		return answer, string(request.Arguments), refusal
	}
	asked, refusal = a.readPath(ctx, request)
	if refusal != nil {
		return answer, asked, refusal
	}
	answer, err := a.answerRead(ctx, caller, request.Tool, asked)
	return answer, asked, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
}

func (a *AgentListener) answerRead(ctx context.Context, caller core.ResolvedCaller, tool, path string) (agentwire.CallAnswer, error) {
	switch tool {
	case agentwire.ReadRoster:
	case "dispatch_limits":
		return limitsOfSchema(a.serveReadWithin(ctx, caller, path, math.MaxInt))
	default:
		return a.serveRead(ctx, caller, path), nil
	}
	var said struct {
		AbsenceUnknown bool `json:"absence_unknown"`
	}
	listed, answer, err := core.GoingPages(url.Values{"sort": {"-last_seen"}}, func(row core.AgentResponse) string { return row.SessionID },
		func(page url.Values) (agentwire.CallAnswer, error) {
			answer := a.serveRead(ctx, caller, path+"?"+page.Encode())
			if answer.Status != http.StatusOK || answer.Cut {
				return answer, nil
			}
			if page.Get("offset") == "0" {
				said.AbsenceUnknown = false
			}
			return answer, json.Unmarshal(answer.Body, &said)
		})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		return answer, err
	}
	return Of(a.S).goingRosterTold(ctx, caller.Actor, listed, said.AbsenceUnknown, answer)
}

func limitsOfSchema(answer agentwire.CallAnswer) (agentwire.CallAnswer, error) {
	if answer.Status != http.StatusOK {
		return withinCallBody(answer), nil
	}
	var schema struct {
		Limits json.RawMessage `json:"limits"`
	}
	if err := json.Unmarshal(answer.Body, &schema); err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("read the limits of %d bytes of the schema: %w", len(answer.Body), err)
	}
	answer.Body, answer.ETag = schema.Limits, ""
	return withinCallBody(answer), nil
}

func withinCallBody(answer agentwire.CallAnswer) agentwire.CallAnswer {
	if len(answer.Body) > agentwire.CallBodyLimit {
		answer.Body, answer.Cut = answer.Body[:agentwire.CallBodyLimit], true
	}
	return answer
}

func (a *AgentListener) readPath(ctx context.Context, request agentwire.CallRequest) (string, *apirefusal.AgentRefusal) {
	var path string
	switch request.Tool {
	case "dispatch_whoami":
		path = "/api/v2/me"
	case "dispatch_limits":
		path = "/api/v2/schema"
	case "dispatch_priorities":
		path = "/api/v2/priorities"
	case agentwire.ReadRoster:
		path = "/api/v2/agents"
	case agentwire.ReadProgress, agentwire.ReadArchitecture:
		var args goingrun.Context
		if len(request.Arguments) != 0 && json.Unmarshal(request.Arguments, &args) != nil {
			return "", GoingAgentRefusal(apicode.AgentBadRequest, "a read's arguments must be a JSON object")
		}
		if err := Of(a.S).goingPageArguments(ctx, request.Run, request.Tool, &args); err != nil {
			return "", Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		switch {
		case request.Tool == agentwire.ReadProgress && text.IsIssueKey(args.Issue):
			path = "/api/v2/issues/" + url.PathEscape(args.Issue)
		case args.Issue == "" && core.ProjectKeyPattern.MatchString(args.Project):
			suffix := "/issues"
			if request.Tool == agentwire.ReadArchitecture {
				suffix = "/architecture"
			}
			path = "/api/v2/projects/" + url.PathEscape(args.Project) + suffix
		default:
			return "", GoingAgentRefusal(apicode.AgentBadRequest, "name an issue or project this read can use")
		}
	default:
		return "", GoingAgentRefusal(apicode.AgentUnknownTool, "%q is no read tool of this server", request.Tool)
	}
	return path, nil
}

func (a *AgentListener) checkSavedRead(ctx context.Context, caller core.ResolvedCaller, run, tool string, args json.RawMessage, saved []byte, checked map[string]bool) *apirefusal.AgentRefusal {
	req := agentwire.CallRequest{Run: run, Tool: tool, Arguments: args}
	path, refusal := a.readPath(ctx, req)
	if refusal != nil {
		if !refusal.HasCode(apicode.AgentBadRequest) && !refusal.HasCode(apicode.AgentUnknownTool) {
			return refusal
		}
		return GoingAgentRefusal(apicode.AgentCallRefused, "saved evidence has no currently supported read source")
	}
	if tool != agentwire.ReadRoster && checked[path] {
		return nil
	}
	answer, err := a.answerRead(ctx, caller, tool, path)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return Of(a.S).GoingAgentFailed(agentwire.CallCall, err)
	}
	if answer.Status == 0 || answer.Status >= http.StatusInternalServerError {
		return GoingAgentRefusal(apicode.AgentCallFailed, "could not re-read a saved evidence source (status %d)", answer.Status)
	}
	if answer.Status != http.StatusOK {
		return GoingAgentRefusal(apicode.AgentCallRefused, "a saved evidence source is no longer readable")
	}
	if tool == agentwire.ReadRoster {
		if answer.Cut || !sameGoingRoster(saved, answer.Body) {
			return GoingAgentRefusal(apicode.AgentCallRefused, "the saved view of roster claims cannot be reused; read the current roster")
		}
		return nil
	}
	checked[path] = true
	return nil
}

func withGoingCaller(ctx context.Context, caller core.ResolvedCaller) context.Context {
	return accesslog.WithCaller(context.WithValue(ctx, core.ResolvedCallerKey{}, caller), accesslog.KindUser, caller.Actor.ID)
}

func (a *AgentListener) serveRead(ctx context.Context, caller core.ResolvedCaller, path string) agentwire.CallAnswer {
	return a.serveReadWithin(ctx, caller, path, agentwire.CallBodyLimit)
}

func (a *AgentListener) serveReadWithin(ctx context.Context, caller core.ResolvedCaller, path string, limit int) agentwire.CallAnswer {
	ctx = withGoingCaller(core.WithoutAuthTime(ctx), caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.S.Deps.Origins.Canonical()+path, nil)
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	out := &goingAgentResponse{header: make(http.Header), limit: limit}
	a.S.AgentReads.ServeHTTP(out, req)
	return agentwire.CallAnswer{Status: out.status, Body: out.body.Bytes(), Cut: out.cut,
		ContentType: out.header.Get("Content-Type"), ETag: out.header.Get("ETag")}
}

type goingAgentResponse struct {
	header http.Header
	limit  int
	body   bytes.Buffer
	status int
	cut    bool
	code   apicode.Code
}

func (w *goingAgentResponse) Header() http.Header { return w.header }
func (w *goingAgentResponse) RecordRefusalCode(code apicode.Code, _ int) {
	w.code = code
}
func (w *goingAgentResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *goingAgentResponse) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	room := w.limit - w.body.Len()
	if len(p) > room {
		w.cut = true
	}
	_, _ = w.body.Write(p[:min(len(p), room)])
	return len(p), nil
}
