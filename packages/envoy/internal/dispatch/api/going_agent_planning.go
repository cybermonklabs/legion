package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

func (a *AgentListener) planningContext(ctx context.Context, run *goingrun.Claimed, claimed *agentwire.ClaimedRun) error {
	pool := a.s.deps.Store.Pool
	claimed.Person = run.Login
	plan, err := goingplan.PlanOf(ctx, pool, run.ID, run.Login)
	if err != nil {
		return err
	}
	if plan != nil {
		claimed.Plan = agentwire.PlanMade
		if plan.State == agentwire.PlanWaiting {
			claimed.Plan = agentwire.PlanWaiting
		}
	}
	if claimed.Replied, err = goingrun.Replied(ctx, pool, run.ID); err != nil {
		return err
	}
	page, err := goingrun.ReadContext(ctx, pool, run.ID, run.Login)
	if err != nil {
		return err
	}
	if page != nil && (page.Issue != "" || page.Project != "") {
		claimed.Page = &agentwire.RunPage{Issue: page.Issue, Project: page.Project}
	}
	turns, err := goingrun.EarlierTurns(ctx, pool, run.ID, run.Login, agentwire.EarlierTurns)
	if err != nil {
		return err
	}
	for _, turn := range turns {
		claimed.Earlier = append(claimed.Earlier, agentwire.EarlierTurn{Words: turn.Words,
			Reply: turn.Reply, Done: turn.Changed, Dropped: turn.Dropped})
	}
	kind, err := access.MemberKind(ctx, pool, run.Login)
	if err != nil {
		return err
	}
	claimed.Restricted = kind == model.MemberRestricted
	return nil
}

func (a *AgentListener) plannerRead(ctx context.Context, request agentwire.CallRequest, caller resolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	asked, err := url.Parse(request.Read)
	if err != nil || asked.Scheme != "" || asked.Host != "" || !strings.HasPrefix(asked.Path, "/") {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a read names a path of this server")
	}
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, a.s.deps.Origins.Canonical()+asked.Path, nil)
	if err != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a read names a path of this server")
	}
	if _, pattern := a.s.agentReadRoutes.Handler(probe); pattern == "" {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeUnknownTool, "%q is no read of this server", asked.Path)
	}
	if asked.Path == goingSearchPath {
		origin, err := goingrun.OriginOf(ctx, a.s.deps.Store.Pool, request.Run)
		if err != nil {
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
		ctx = searchorigin.WithAnswerer(ctx, origin)
	}
	caller.actor = goingVisibilityActor(caller.actor)
	return a.serveRead(ctx, caller, asked.RequestURI()), nil
}

func (a *AgentListener) lastTry(ctx context.Context, request agentwire.CallRequest) bool {
	if !request.Last {
		return false
	}
	ends, err := goingrun.ReleaseUnfinishedEnds(ctx, a.s.deps.Store.Pool, request.Run, request.LeaseToken)
	return err == nil && ends
}

const goingSearchPath = "/api/v2/search-results"
