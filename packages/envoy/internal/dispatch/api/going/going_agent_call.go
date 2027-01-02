package going

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (a *AgentListener) call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	try, refusal := a.tryOf(ctx, request)
	switch {
	case refusal != nil:
		return agentwire.CallAnswer{}, refusal
	case try.spent:
		return a.keepFailed(ctx, request, try, GoingAgentRefusal(apicode.AgentCallFailed, "the change had its %d tries", agentwire.RowTries))
	}
	answer, refusal := a.callWith(ctx, request, try)
	if try.final && refusal != nil && passingRefusal(refusal) {
		return a.keepFailed(ctx, request, try, refusal)
	}
	return answer, refusal
}

func (a *AgentListener) callWith(ctx context.Context, request agentwire.CallRequest, try goingTry) (answer agentwire.CallAnswer, refusal *apirefusal.AgentRefusal) {
	if refusal := goingRunID(request.Run, request.LeaseToken); refusal != nil {
		return answer, refusal
	}
	release, err := a.place(ctx)
	if err != nil {
		return answer, GoingAgentRefusal(apicode.AgentCallFailed, "the agent stopped waiting for a call slot")
	}
	defer release()
	defer func() {
		if recovered := recover(); recovered != nil {
			a.S.Log().Error("dispatch: command-bar call panicked", "run", request.Run, "kind", request.Kind, "stack", string(debug.Stack()))
			answer = agentwire.CallAnswer{}
			refusal = GoingAgentRefusal(apicode.AgentCallPanicked, "the server recovered a panic while running the call")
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
	if request.Kind == agentwire.KindDecision {
		approved, err := goingplan.ApprovedPlanWaits(ctx, a.S.Deps.Store.Pool, request.Run)
		if err != nil {
			return answer, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
		}
		if approved {
			return answer, GoingAgentRefusal(apicode.AgentCallRefused, "run the approved rows before making another decision")
		}
		if refusal := a.maySeeSources(ctx, request, caller); refusal != nil {
			return answer, refusal
		}
		return a.decisionCall(ctx, request, woken)
	}
	if request.Kind == agentwire.KindGrant {
		return a.grantCall(ctx, request, caller)
	}
	seen, err := a.S.ViewerOf(ctx, caller.Actor)
	if err != nil {
		return answer, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	var asked string
	switch request.Kind {
	case agentwire.KindRoute:
		answer, refusal = a.routeCall(ctx, request, caller, try)
		asked = a.routeAsked(request)
	case agentwire.KindGitHub:
		answer, refusal = a.githubRead(ctx, request, caller)
	case agentwire.KindWeb:
		answer, refusal = a.webRead(ctx, request)
	case agentwire.KindWebSearch:
		answer, refusal = a.webSearch(ctx, request)
	case agentwire.KindBlock:
		answer, refusal = a.blockCall(ctx, request, caller)
	case agentwire.KindLine:
		answer, refusal = a.lineCall(ctx, request)
	case agentwire.KindPlan:
		if refusal := a.keepPlanSources(ctx, request); refusal != nil {
			return answer, refusal
		}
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
	noted := notedSources(request, asked, answer, refusal)
	if lease := a.leases.of(request.Run, request.LeaseToken); lease != nil {
		read := lease.sources.all()
		noted.Named = append(noted.Named, read.projects()...)
		noted.Repositories = read.repositories()
	}
	if err := goingrun.NoteSources(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken, caller.Actor, seen, noted); err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return answer, refusal
}

func (a *AgentListener) authorizeCall(ctx context.Context, request agentwire.CallRequest) (core.ResolvedCaller, *apirefusal.AgentRefusal) {
	return a.authorizeCallWith(ctx, a.S.Deps.Store.Pool, request, Of(a.S).goingGrantCaller)
}

func (a *AgentListener) authorizeCallOn(ctx context.Context, q core.Queryer, request agentwire.CallRequest, hold bool) (core.ResolvedCaller, *apirefusal.AgentRefusal) {
	return a.authorizeCallWith(ctx, q, request, func(ctx context.Context, run string, leaseEnds time.Time) (core.ResolvedCaller, error) {
		ctx = store.WithOwnerRules(ctx, "revalidate a leased command-bar run's credential", []store.OwnerRule{store.OwnerReadsGoingRunGrant})
		return Of(a.S).GoingGrantCallerOn(ctx, q, run, leaseEnds, hold)
	})
}

func (a *AgentListener) authorizeCallWith(ctx context.Context, q core.Queryer, request agentwire.CallRequest, grant func(context.Context, string, time.Time) (core.ResolvedCaller, error)) (core.ResolvedCaller, *apirefusal.AgentRefusal) {
	lease, err := goingrun.ReadLease(ctx, q, request.Run, request.LeaseToken)
	if err != nil {
		return core.ResolvedCaller{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	caller, err := grant(ctx, request.Run, lease.LeaseEnds)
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

func (a *AgentListener) proseCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	pool := a.S.Deps.Store.Pool
	_, err := goingrun.ReserveCall(ctx, pool, request.Run, request.LeaseToken)
	switch {
	case errors.Is(err, goingrun.ErrCallBudget):
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallBudget, "%v", err)
	case err != nil:
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	name, err := goingrun.ReadLevel(ctx, pool, request.Run)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	level := goingrun.LevelOf(name)
	return agentwire.CallAnswer{Status: http.StatusOK, Bound: &agentwire.ProseBound{OutputTokens: level.OutputTokens, Effort: level.Effort}}, nil
}

func (a *AgentListener) decisionCall(ctx context.Context, request agentwire.CallRequest, woken <-chan struct{}) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	input := request.Decision
	if input == nil || len(input.Questions) == 0 || len(input.State) == 0 {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a decision needs state and typed questions")
	}
	if a.S.Deps.Decider == nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallRefused, "no measured decision model is configured")
	}
	spent, err := goingrun.ReserveCall(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken)
	switch {
	case errors.Is(err, goingrun.ErrCallBudget):
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallBudget, "%s", goingrun.ErrCallBudget.Error())
	case err != nil:
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	running, cancel := context.WithCancel(ctx)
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
	if a.DecisionTime != 0 {
		decider.Timeout = a.DecisionTime
	}
	questions := maps.Clone(input.Questions)
	for id, long := range input.Long {
		if question, asked := questions[id]; asked {
			question.Kept, question.None = long.Kept, long.None
			questions[id] = question
		}
	}
	var reserved error
	parts := agentloop.Parts{
		Ask: func(ctx context.Context, asked map[string]agentloop.Question) (agentloop.DecideResult, error) {
			return decider.DecideForAPI(ctx, asked, input.State, func(ctx context.Context) error {
				caller, refusal := a.authorizeCall(ctx, request)
				if refusal != nil {
					return refusal
				}
				if refusal := a.maySeeSources(ctx, request, caller); refusal != nil {
					return refusal
				}
				return nil
			})
		},
		Place: a.place,
		Another: func(ctx context.Context) error {
			used, err := goingrun.ReserveCall(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken)
			if err != nil {
				reserved = err
				return err
			}
			spent = used
			return nil
		},
		State: len(input.State), Tries: goingPartTries, Pause: goingPartPause, Clear: changeplan.Clearly,
	}
	result, err := parts.Batch(running, questions)
	cancel()
	watching.Wait()
	if _, refusal := a.authorizeCall(ctx, request); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	var refused *apirefusal.AgentRefusal
	var tooMany agentloop.TooManyParts
	switch {
	case errors.Is(err, goingrun.ErrCallBudget):
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallBudget, "%s", goingrun.ErrCallBudget.Error())
	case reserved != nil:
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, reserved)
	case errors.As(err, &refused):
		return agentwire.CallAnswer{}, refused
	case errors.As(err, &tooMany):
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentDecisionTooLarge, "with its state, the long choices of this decision take %d parts, more than the %d that one decision may ask",
			tooMany.Parts, agentloop.MaxParts)
	case err != nil:
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallFailed, "the decision request could not be completed")
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Decision: &agentwire.DecisionAnswer{Answers: result.Answers,
		Fault: result.Fault, CallsUsed: spent, Tokens: going.SpentTokens(result.Usage)}}, nil
}

func (a *AgentListener) place(ctx context.Context) (func(), error) {
	select {
	case a.Slots <- struct{}{}:
		a.S.GoingCallsInUse.Add(1)
		return func() {
			a.S.GoingCallsInUse.Add(-1)
			<-a.Slots
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *AgentListener) lineCall(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	if request.Line != agentwire.LineAsk && request.Line != agentwire.LineDo {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a run settles its line as ask or do")
	}
	settled, err := goingrun.SettleLine(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken, request.Line)
	switch {
	case err != nil:
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	case !settled:
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "the run's line is set and does not become %s", request.Line)
	}
	return agentwire.CallAnswer{Status: http.StatusOK}, nil
}

func (a *AgentListener) routeCall(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller, try goingTry) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	if request.Row != nil {
		return a.callApprovedRow(ctx, request, caller, try)
	}
	if request.Tool != agentwire.ToolDispatch {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentUnknownTool, "%q is no tool of this server: every read and write is a call of %s", request.Tool, agentwire.ToolDispatch)
	}
	return a.dispatchToolCall(ctx, request, caller)
}

func (a *AgentListener) routeAsked(request agentwire.CallRequest) string {
	if request.Row == nil {
		if path, refusal := a.readPath(request); refusal == nil {
			return path
		}
	}
	return string(request.Arguments)
}

func (a *AgentListener) readPath(request agentwire.CallRequest) (string, *apirefusal.AgentRefusal) {
	if request.Tool != agentwire.ToolDispatch {
		return "", GoingAgentRefusal(apicode.AgentUnknownTool, "%q is no read tool of this server", request.Tool)
	}
	call, err := goingapi.ParseCall(request.Arguments)
	if err != nil {
		return "", GoingAgentRefusal(apicode.AgentBadRequest, "%s", err.Error())
	}
	operation, _, err := a.S.GoingAPI.Resolve(call)
	if err != nil || operation.Writes() {
		return "", GoingAgentRefusal(apicode.AgentBadRequest, "a saved dispatch call is no read this server offers")
	}
	return call.Target(operation), nil
}

func (a *AgentListener) checkSavedRead(ctx context.Context, caller core.ResolvedCaller, run, tool string, args json.RawMessage, checked map[string]bool) *apirefusal.AgentRefusal {
	path, refusal := a.readPath(agentwire.CallRequest{Run: run, Tool: tool, Arguments: args})
	if refusal != nil {
		if !refusal.HasCode(apicode.AgentBadRequest) && !refusal.HasCode(apicode.AgentUnknownTool) {
			return refusal
		}
		return GoingAgentRefusal(apicode.AgentCallRefused, "saved evidence has no currently supported read source")
	}
	if checked[path] {
		return nil
	}
	if refusal := a.savedReadAnswered(ctx, a.serveRead(ctx, caller, path)); refusal != nil {
		return refusal
	}
	checked[path] = true
	return nil
}

func (a *AgentListener) savedReadAnswered(ctx context.Context, answer agentwire.CallAnswer) *apirefusal.AgentRefusal {
	if err := ctx.Err(); err != nil {
		return Of(a.S).GoingAgentFailed(agentwire.CallCall, err)
	}
	if answer.Status == 0 || answer.Status >= http.StatusInternalServerError {
		return GoingAgentRefusal(apicode.AgentCallFailed, "could not re-read a saved evidence source (status %d)", answer.Status)
	}
	if answer.Status != http.StatusOK {
		return GoingAgentRefusal(apicode.AgentCallRefused, "a saved evidence source is no longer readable")
	}
	return nil
}

func withGoingCaller(ctx context.Context, caller core.ResolvedCaller) context.Context {
	return accesslog.WithCaller(context.WithValue(ctx, core.ResolvedCallerKey{}, caller), accesslog.KindUser, caller.Actor.ID)
}

func (a *AgentListener) serveRead(ctx context.Context, caller core.ResolvedCaller, path string) agentwire.CallAnswer {
	return Of(a.S).ServeAgentRead(ctx, caller, path)
}

func (s *Server) ServeAgentRead(ctx context.Context, caller core.ResolvedCaller, path string) agentwire.CallAnswer {
	release, taken := s.AgentReading.Take(ctx)
	if !taken {
		return agentwire.CallAnswer{}
	}
	defer release()
	caller.ForRun = true
	ctx = withGoingCaller(core.WithoutAuthTime(context.WithValue(ctx, core.RequestViewerKey{}, nil)), caller)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Deps.Origins.Canonical()+path, nil)
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	out := &goingAgentResponse{header: make(http.Header)}
	s.AgentReads.ServeHTTP(out, req)
	body := out.body.Bytes()
	out.body = bytes.Buffer{}
	answer, err := s.withholdUnseenRows(ctx, caller.Actor, path, agentwire.CallAnswer{Status: out.status, Body: body, Cut: out.cut,
		ContentType: out.header.Get("Content-Type"), ETag: out.header.Get("ETag")})
	if err != nil {
		return agentwire.CallAnswer{Status: http.StatusInternalServerError}
	}
	if out.code == apicode.OAuthScopeRequired || out.status == http.StatusForbidden && out.header.Get("WWW-Authenticate") != "" {
		answer.Challenge = new(out.header.Get("WWW-Authenticate"))
	}
	return answer
}

type goingAgentResponse struct {
	header http.Header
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
	room := agentwire.CallBodyLimit - w.body.Len()
	if len(p) > room {
		w.cut = true
	}
	_, _ = w.body.Write(p[:min(len(p), room)])
	return len(p), nil
}
