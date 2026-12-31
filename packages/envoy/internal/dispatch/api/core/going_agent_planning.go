package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const goingReaderPause = 2 * time.Second

type goingLeases struct {
	mu   sync.Mutex
	runs map[string]*goingLease
}

type goingLease struct {
	token   string
	origin  searchorigin.Origin
	sources goingSourceList
	stop    context.CancelFunc
	refused *agentwire.Error
	told    bool
}

func (l *goingLeases) hold(run string, lease *goingLease) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.runs == nil {
		l.runs = make(map[string]*goingLease)
	}
	if held := l.runs[run]; held != nil {
		held.stop()
	}
	l.runs[run] = lease
}

func (l *goingLeases) of(run, token string) *goingLease {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease := l.runs[run]; lease != nil && lease.token == token {
		return lease
	}
	return nil
}

func (l *goingLeases) drop(run, token string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease := l.runs[run]; lease != nil && lease.token == token {
		lease.stop()
		delete(l.runs, run)
	}
}

func (l *goingLeases) dropAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for run, lease := range l.runs {
		lease.stop()
		delete(l.runs, run)
	}
}

func (l *goingLeases) refuse(run, token string, refusal *agentwire.Error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease := l.runs[run]; lease != nil && lease.token == token {
		lease.refused = refusal
	}
}

func (l *goingLeases) refusals(named map[string]string) []agentwire.RefusedRun {
	l.mu.Lock()
	defer l.mu.Unlock()
	var refused []agentwire.RefusedRun
	for run, lease := range l.runs {
		token, held := named[run]
		if lease.refused == nil || held && token != lease.token || !held && lease.told {
			continue
		}
		lease.told = true
		refused = append(refused, agentwire.RefusedRun{Run: run, Error: lease.refused})
	}
	slices.SortFunc(refused, func(a, b agentwire.RefusedRun) int { return strings.Compare(a.Run, b.Run) })
	return refused
}

func (a *AgentListener) planningContext(ctx context.Context, run *goingrun.Claimed, caller ResolvedCaller, claimed *agentwire.ClaimedRun) (*goingLease, error) {
	pool := a.S.Deps.Store.Pool
	claimed.Person = run.Login
	plan, err := goingplan.PlanOf(ctx, pool, run.ID, run.Login)
	if err != nil {
		return nil, err
	}
	if plan != nil {
		claimed.Plan = agentwire.PlanMade
		if plan.State == agentwire.PlanWaiting {
			claimed.Plan = agentwire.PlanWaiting
		}
	}
	if claimed.Replied, err = goingRunReplied(ctx, pool, run.ID, false); err != nil {
		return nil, err
	}
	if claimed.Answered, err = goingRunReplied(ctx, pool, run.ID, true); err != nil {
		return nil, err
	}
	if claimed.Shown, err = goingRunShownUnreplied(ctx, pool, run.ID); err != nil {
		return nil, err
	}
	page, err := goingrun.ReadContext(ctx, pool, run.ID, run.Login)
	if err != nil {
		return nil, err
	}
	if page != nil && (page.Path != "" || page.Issue != "" || page.Project != "") {
		claimed.Page = &agentwire.RunPage{Path: page.Path, Issue: page.Issue, Project: page.Project}
	}
	lease := &goingLease{token: run.LeaseToken, stop: func() {}}
	if lease.origin, err = goingrun.OriginOf(ctx, pool, run.ID); err != nil {
		return nil, err
	}
	turns, err := a.earlierTurns(ctx, run.ID, run.Login, caller.Actor, &lease.sources)
	if err != nil {
		return nil, err
	}
	for _, turn := range turns {
		claimed.Earlier = append(claimed.Earlier, agentwire.EarlierTurn{Words: turn.Words, Reply: turn.Reply,
			Done: turn.Changed, Dropped: turn.Dropped, Withheld: turn.Withheld, Outside: turn.Outside})
	}
	return lease, nil
}

func goingRunReplied(ctx context.Context, q store.Queryer, run string, thenPlan bool) (bool, error) {
	var replied bool
	err := q.QueryRow(ctx, `select exists (select from going_run_events where run_id = $1::uuid
		and name = 'reply' and (coalesce(data->>'then', '') = $2) = $3)`, run, question.ThenPlan, thenPlan).Scan(&replied)
	return replied, err
}

func goingRunShownUnreplied(ctx context.Context, q store.Queryer, run string) (bool, error) {
	var shown bool
	err := q.QueryRow(ctx, `select exists (select from going_run_events where run_id = $1::uuid and name = any($2::text[])
		and sequence > coalesce((select max(sequence) from going_run_events where run_id = $1::uuid and name = $3), 0))`,
		run, []string{question.FrameText, question.FrameBlock}, question.FrameReply).Scan(&shown)
	return shown, err
}

func (a *AgentListener) holdLease(run string, lease *goingLease) {
	watching, stop := context.WithCancel(a.Ctx)
	lease.stop = stop
	a.leases.hold(run, lease)
	a.wg.Go(func() { a.watchReader(watching, run, lease.token, &lease.sources) })
}

func (a *AgentListener) watchReader(ctx context.Context, run, token string, sources *goingSourceList) {
	defer a.S.SurviveChange("check what the person of a command-bar run may see", run, func() {})
	request := agentwire.CallRequest{Run: run, LeaseToken: token}
	for pauseFor(ctx, goingReaderPause) == nil {
		caller, refusal := a.authorizeCall(ctx, request)
		switch {
		case refusal != nil && refusal.Code == agentwire.CodeStaleLease:
			a.leases.drop(run, token)
			return
		case refusal != nil && refusal.Code == agentwire.CodeGrantEnded:
		case refusal != nil:
			continue
		default:
			hidden, err := a.S.HiddenSources(ctx, caller.Actor, sources.all())
			if err != nil && ctx.Err() == nil {
				a.S.Log().Warn("dispatch: read what the person of a command-bar run may see", "run", run, "error", err)
			}
			if len(hidden) == 0 {
				continue
			}
			ended := GoingGrantEnded{Reason: goingGrantSourceLost}
			refusal = &agentwire.Error{Code: agentwire.CodeGrantEnded, Message: ended.Error(), Reason: ended.Reason}
		}
		a.leases.refuse(run, token, refusal)
		a.S.GoingRunEvents.Notify("")
		return
	}
}

func (a *AgentListener) sourcesSeen(ctx context.Context, request agentwire.CallRequest, caller ResolvedCaller) *agentwire.Error {
	lease := a.leases.of(request.Run, request.LeaseToken)
	if lease == nil {
		return nil
	}
	hidden, err := a.S.HiddenSources(ctx, caller.Actor, lease.sources.all())
	switch {
	case err != nil:
		return goingWorkerError(agentwire.CallCall, request.Run, err)
	case len(hidden) == 0:
		return nil
	}
	ended := GoingGrantEnded{Reason: goingGrantSourceLost}
	refusal := &agentwire.Error{Code: agentwire.CodeGrantEnded, Message: ended.Error(), Reason: ended.Reason}
	a.leases.refuse(request.Run, request.LeaseToken, refusal)
	a.S.GoingRunEvents.Notify("")
	return refusal
}

func (a *AgentListener) grantCall(ctx context.Context, request agentwire.CallRequest, caller ResolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	var given agentwire.GrantWords
	if len(request.Arguments) != 0 && json.Unmarshal(request.Arguments, &given) != nil {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a grant names the words a writer is given, or none")
	}
	lease := a.leases.of(request.Run, request.LeaseToken)
	if lease != nil {
		lease.sources.passOn(strings.Join(given.Words, "\n"))
	}
	if refusal := a.sourcesSeen(ctx, request, caller); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	answer := agentwire.CallAnswer{Status: http.StatusOK}
	if lease != nil {
		answer.Unsaved = lease.sources.wantsSaving()
	}
	return answer, nil
}

func (a *AgentListener) plannerRead(ctx context.Context, request agentwire.CallRequest, caller ResolvedCaller) (agentwire.CallAnswer, *agentwire.Error) {
	asked, err := url.Parse(request.Read)
	if err != nil || asked.Scheme != "" || asked.Host != "" || !strings.HasPrefix(asked.Path, "/api/") {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a read names a path of this server")
	}
	path := asked.RequestURI()
	if a.readPattern(ctx, path) == "" {
		return agentwire.CallAnswer{}, goingAgentRefusal(agentwire.CodeUnknownTool, "%q is no read of this server", asked.Path)
	}
	lease := a.leases.of(request.Run, request.LeaseToken)
	var origin searchorigin.Origin
	if lease != nil {
		origin = lease.origin
	} else if origin, err = goingrun.OriginOf(ctx, a.S.Deps.Store.Pool, request.Run); err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	var before model.Viewer
	if lease != nil {
		if before, err = a.S.ViewerOf(ctx, caller.Actor); err != nil {
			return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
		}
	}
	answer := a.serveRead(searchorigin.WithAnswerer(ctx, origin), caller, path)
	if lease == nil {
		return answer, nil
	}
	if err := a.recordRead(ctx, &lease.sources, caller.Actor, before, path, answer); err != nil {
		return agentwire.CallAnswer{}, goingWorkerError(agentwire.CallCall, request.Run, err)
	}
	answer.Unsaved = lease.sources.wantsSaving()
	return answer, nil
}

func (a *AgentListener) tryOf(ctx context.Context, request agentwire.CallRequest) goingTry {
	if !request.Last {
		return goingTry{}
	}
	ends, err := goingrun.ReleaseUnfinishedEnds(ctx, a.S.Deps.Store.Pool, request.Run)
	if err != nil || !ends {
		return goingTry{}
	}
	try := goingTry{final: true}
	if request.Named != nil && request.Named.Reason != "" {
		try.named = request.Named
	}
	return try
}
