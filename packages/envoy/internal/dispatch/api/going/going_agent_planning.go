package going

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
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
	refused *apirefusal.AgentRefusal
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

func (l *goingLeases) refuse(run, token string, refusal *apirefusal.AgentRefusal) {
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
		said := lease.refused
		refused = append(refused, agentwire.RefusedRun{Run: run, Error: &agentwire.Error{Code: said.Code, Message: said.Message, Reason: said.Reason}})
	}
	slices.SortFunc(refused, func(a, b agentwire.RefusedRun) int { return strings.Compare(a.Run, b.Run) })
	return refused
}

func (a *AgentListener) planningContext(ctx context.Context, run *goingrun.Claimed, caller core.ResolvedCaller, claimed *agentwire.ClaimedRun) (*goingLease, error) {
	pool := a.S.Deps.Store.Pool
	claimed.Person = run.Login
	plan, err := goingplan.PlanOf(ctx, pool, run.ID, run.Login)
	if err != nil {
		return nil, err
	}
	var carry *goingCarried
	if plan != nil {
		claimed.Plan = agentwire.PlanMade
		if plan.State == agentwire.PlanWaiting {
			claimed.Plan = agentwire.PlanWaiting
		}
		claimed.RowsWait = goingRowsWait(plan)
	} else {
		carry, err = goingCarryOf(ctx, pool, run.Continues, run.Words, caller.Actor, func(ctx context.Context, earlier string) (bool, error) {
			return Of(a.S).HidesRunWords(ctx, caller.Actor, earlier)
		})
		if err != nil {
			return nil, err
		}
		if carry != nil {
			claimed.Carry = &carry.proposal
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
	if err := Of(a.S).HideLostPlaces(ctx, caller.Actor, &page); err != nil {
		return nil, err
	}
	var onPage going.Page
	if page != nil {
		onPage = page.Page()
	}
	claimed.LineAnswers = a.S.GoingLines.Held(caller.Actor, claimed.Words, onPage, a.S.Clock().Now())
	if page != nil && (page.Path != "" || page.Issue != "" || page.Project != "" || page.Block != "" || page.Session != "" ||
		len(page.Blocks) != 0 || page.Selection != "" || len(page.Issues) != 0) {
		claimed.Page = &agentwire.RunPage{Path: page.Path, Issue: page.Issue, Project: page.Project, Block: page.Block, Blocks: page.Blocks,
			Selection: page.Selection, Issues: page.Issues, Session: page.Session}
	}
	lease := &goingLease{token: run.LeaseToken, stop: func() {}}
	recorded, err := runsMadeFrom(ctx, pool, []string{run.ID})
	if err != nil {
		return nil, err
	}
	lease.sources.hold(recorded[run.ID].madeFrom)
	lease.sources.record(goingPlaceSources(page))
	if carry != nil {
		lease.sources.record(carry.sources)
	}
	if lease.origin, err = goingrun.OriginOf(ctx, pool, run.ID); err != nil {
		return nil, err
	}
	turns, err := a.earlierTurns(ctx, run.ID, caller.Actor, &lease.sources)
	if err != nil {
		return nil, err
	}
	for _, turn := range turns {
		claimed.Earlier = append(claimed.Earlier, agentwire.EarlierTurn{Words: turn.Words, Reply: turn.Reply,
			Done: turn.Changed, Dropped: turn.Dropped, Withheld: turn.Withheld, Outside: turn.Outside, Question: turn.Question})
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
	a.calls.Go(func() { a.watchReader(watching, run, lease.token, &lease.sources) })
}

func (a *AgentListener) watchReader(ctx context.Context, run, token string, sources *goingSourceList) {
	defer a.S.SurviveChange("check what the person of a command-bar run may see", run, func() {})
	request := agentwire.CallRequest{Run: run, LeaseToken: token}
	for pauseFor(ctx, goingReaderPause) == nil {
		caller, refusal := a.authorizeCall(ctx, request)
		switch {
		case refusal != nil && refusal.Code == apicode.AgentStaleLease.FrameName():
			a.leases.drop(run, token)
			return
		case refusal != nil && refusal.Code == apicode.AgentGrantEnded.FrameName():
		case refusal != nil:
			continue
		default:
			hidden, err := Of(a.S).HiddenSources(ctx, caller.Actor, sources.all())
			if err != nil && ctx.Err() == nil {
				a.S.Log().Warn("dispatch: read what the person of a command-bar run may see", "run", run, "error", err)
			}
			if len(hidden) == 0 {
				continue
			}
			refusal = goingSourceLost()
		}
		a.leases.refuse(run, token, refusal)
		a.S.GoingRunEvents.Notify("")
		return
	}
}

func (a *AgentListener) plannerRead(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller, path string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	lease := a.leases.of(request.Run, request.LeaseToken)
	var origin searchorigin.Origin
	var err error
	if lease != nil {
		origin = lease.origin
	} else if origin, err = goingrun.OriginOf(ctx, a.S.Deps.Store.Pool, request.Run); err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if lease == nil {
		return a.unleasedRead(searchorigin.WithAnswerer(ctx, origin), request, caller, path)
	}
	before, err := a.S.ViewerOf(ctx, caller.Actor)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	answer := a.serveRead(withGoingReadViewer(searchorigin.WithAnswerer(ctx, origin), before), caller, path)
	read, mentioned, err := a.readSources(ctx, caller.Actor, before, path, answer, lease.sources.offer)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if refusal := unnamedRefusal(read, path); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	lease.sources.record(read, mentioned...)
	answer.Unsaved = lease.sources.wantsSaving()
	return answer, nil
}

func unnamedRefusal(read goingSources, path string) *apirefusal.AgentRefusal {
	for source := range read {
		if source.kind == sourceUnknown {
			return GoingAgentRefusal(apicode.AgentCallRefused, "Dispatch cannot say what the answer of %q is made from, so a run may not read it", path)
		}
	}
	return nil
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

func passingRefusal(refusal *apirefusal.AgentRefusal) bool {
	return refusal.Code == apicode.AgentCallFailed.FrameName() || refusal.Code == apicode.AgentSignInUnavailable.FrameName()
}

// maySeeSources comes before each call of a model, whose input holds words of what the run read
// and of the earlier answers it follows: a person who lost a source of the run ends it.
func (a *AgentListener) maySeeSources(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller) *apirefusal.AgentRefusal {
	lease := a.leases.of(request.Run, request.LeaseToken)
	if lease == nil {
		return nil
	}
	hidden, err := Of(a.S).HiddenSources(ctx, caller.Actor, lease.sources.all())
	switch {
	case err != nil:
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	case len(hidden) != 0:
		return goingSourceLost()
	}
	return nil
}

func goingSourceLost() *apirefusal.AgentRefusal {
	ended := GoingGrantEnded{Reason: goingGrantSourceLost}
	return apirefusal.AgentError(apicode.AgentGrantEnded, ended.Error(), ended.Reason)
}

// grantCall answers the agent's check before a model request: the projects the model's words
// name count as read, and the person must still see all that the run read.
func (a *AgentListener) grantCall(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	if lease := a.leases.of(request.Run, request.LeaseToken); lease != nil && len(request.Projects) != 0 {
		lease.sources.passOnKeys(request.Projects)
		if refusal := a.keepLeaseSources(ctx, request.Run, request.LeaseToken, lease); refusal != nil {
			return agentwire.CallAnswer{}, refusal
		}
	}
	if refusal := a.maySeeSources(ctx, request, caller); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	if request.Prose {
		return a.proseCall(ctx, request)
	}
	return agentwire.CallAnswer{Status: http.StatusOK}, nil
}

// keepPlanSources counts the projects a proposal names as read, and keeps them before the plan.
func (a *AgentListener) keepPlanSources(ctx context.Context, request agentwire.CallRequest) *apirefusal.AgentRefusal {
	lease := a.leases.of(request.Run, request.LeaseToken)
	if lease == nil || request.Proposal == nil {
		return nil
	}
	encoded, err := json.Marshal(request.Proposal)
	if err != nil {
		return Of(a.S).GoingAgentFailed(agentwire.CallCall, err)
	}
	words, err := GoingFrameWords(encoded)
	if err != nil {
		return Of(a.S).GoingAgentFailed(agentwire.CallCall, err)
	}
	lease.sources.passOn(words.Words)
	return a.keepLeaseSources(ctx, request.Run, request.LeaseToken, lease)
}

// keepLeaseSources writes what the run read and has not saved into its read record, before the
// words that came from it are kept.
func (a *AgentListener) keepLeaseSources(ctx context.Context, run, token string, lease *goingLease) *apirefusal.AgentRefusal {
	if !lease.sources.pending() {
		return nil
	}
	body, err := lease.sources.take()
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, run, err)
	}
	var taken goingMadeFrom
	if err := json.Unmarshal(body, &taken); err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, run, err)
	}
	return Of(a.S).GoingWorkerError(agentwire.CallCall, run, a.keepReadRecord(ctx, run, token, taken.MadeFrom, strings.Fields(taken.Mentioned)))
}

// keepFailed keeps an approved change whose final try failed as failed, with the words of the
// refusal its tries met, so that the last try gives each change a result.
func (a *AgentListener) keepFailed(run context.Context, request agentwire.CallRequest, try goingTry, refusal *apirefusal.AgentRefusal) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	code, told := try.refusal()
	return a.keepFailedAs(run, request, code, told, refusal)
}

func (a *AgentListener) keepFailedAs(run context.Context, request agentwire.CallRequest, code apicode.Code, told string, refusal *apirefusal.AgentRefusal) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	if refusal.Code != apicode.AgentCallFailed.FrameName() || request.Row == nil || errors.Is(run.Err(), context.Canceled) {
		return agentwire.CallAnswer{}, refusal
	}
	storing, done := context.WithTimeout(context.WithoutCancel(run), goingStoreTime)
	defer done()
	landing := goingplan.Landing{Plan: request.Row.Plan, Row: request.Row.Row, Step: request.Step, Call: request.Call,
		Answer: agentwire.CallAnswer{Status: http.StatusInternalServerError, Body: apirefusal.AgentBody(code, told), ContentType: "application/json"}}
	kept, err := a.finishGoingCall(storing, request, landing, "failed")
	if err != nil {
		var stopped *apirefusal.AgentRefusal
		if errors.As(err, &stopped) {
			return agentwire.CallAnswer{}, stopped
		}
		return agentwire.CallAnswer{}, refusal
	}
	return kept, nil
}

func (a *AgentListener) keepUntried(ctx context.Context, request agentwire.CallRequest, try goingTry) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	if !try.final || request.Row == nil {
		return agentwire.CallAnswer{}, GoingAgentRefusal(apicode.AgentCallRefused, "only a run's last try leaves an approved change untried")
	}
	return a.keepFailedAs(ctx, request, apicode.AgentLastTryTime, goingRowUntriedWords, GoingAgentRefusal(apicode.AgentCallFailed, "%s", goingRowUntriedWords))
}

func pauseFor(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
