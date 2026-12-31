package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	changeRunSlots     = 4
	changeRunTime      = 3 * time.Minute
	changeDecisionTime = 10 * time.Second
	changeTries        = 3
	changeRetryPause   = 500 * time.Millisecond
	changeClaimPause   = time.Second
	changeEndTime      = 10 * time.Second
	changeRowTime      = time.Minute
	changeReaderPause  = 2 * time.Second
	changeLongestPause = 5 * time.Second

	changeOnlyReply    = "I can only make changes for now. Say what to change."
	changeRefusedReply = "I could not turn that into a change. Say it in other words, with the issue's key."
)

// ChangeWriter writes the words of a plan that the person did not give, and says how many tokens
// that took.
type ChangeWriter interface {
	Write(ctx context.Context, system, input string) (string, int, error)
}

func (s *Server) PlansChanges() bool {
	return s.Deps.Decider != nil && s.Deps.ChangeWriter != nil
}

func (s *Server) RunChangePlanner(ctx context.Context) {
	if s.PlansChanges() {
		s.Log().Info("dispatch: the change planner started")
		s.changePlanner(ctx).planChanges(ctx)
	}
}

func (s *Server) changePlanner(ctx context.Context) *AgentListener {
	a := &AgentListener{S: s, Ctx: ctx, Cancel: func() {}, Slots: make(chan struct{}, GoingCallSlots),
		decisionTime: changeDecisionTime, rowTime: changeRowTime, runTime: changeRunTime, stepsOnly: true, triesRowOnce: true}
	a.leaseSlots.Store(changeRunSlots)
	return a
}

func (a *AgentListener) planChanges(ctx context.Context) {
	s, instance := a.S, "change-planner:"+uuid.NewString()
	var working sync.WaitGroup
	for ctx.Err() == nil {
		claim, refusal := a.claimChange(ctx, instance)
		if refusal != nil {
			if ctx.Err() == nil {
				s.Log().Warn("dispatch: claim a command-bar run", "error", refusal)
			}
			_ = pauseFor(ctx, changeClaimPause)
			continue
		}
		if run := claim.Run; run != nil {
			working.Go(func() {
				defer s.SurviveChange("work on a command-bar run", run.ID, func() {})
				a.workChange(ctx, instance, *run)
			})
		}
	}
	working.Wait()
	releasing, done := context.WithTimeout(context.WithoutCancel(ctx), changeEndTime)
	defer done()
	freed, _, err := goingrun.ReleaseInstance(a.storeContext(releasing), s.Deps.Store.Pool, instance, false)
	if err != nil {
		s.Log().Warn("dispatch: give back the command-bar runs", "error", err)
	}
	if freed != 0 {
		s.GoingRunEvents.Wake()
	}
}

func (s *Server) SurviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.Log().Error("dispatch: "+doing+" panicked", "run", run, "panic", recovered, "stack", string(debug.Stack()))
		then()
	}
}

func (a *AgentListener) claimChange(ctx context.Context, instance string) (claim agentwire.ClaimAnswer, refusal *agentwire.Error) {
	defer a.S.SurviveChange("claim a command-bar run", "", func() {
		refusal = goingAgentRefusal(agentwire.CodeCallPanicked, "the claim of a command-bar run panicked")
	})
	return a.claim(ctx, agentwire.ClaimRequest{Instance: instance})
}

var (
	errChangeWaits   = errors.New("the plan waits for its person again")
	errRowsUnwritten = errors.New("the approved changes are not all written")
)

type changeWork struct {
	a         *AgentListener
	run       agentwire.ClaimedRun
	step      int
	tokens    int
	lastClaim bool
	lastTry   bool
	sources   goingSourceList
	filed     string
}

func (a *AgentListener) workChange(process context.Context, instance string, run agentwire.ClaimedRun) {
	started := time.Now()
	bounded, cancel := context.WithTimeout(process, a.runTime)
	ctx, stop := context.WithCancelCause(bounded)
	var holding sync.WaitGroup
	defer holding.Wait()
	defer cancel()
	defer stop(nil)
	holding.Go(func() { a.holdChange(ctx, cancel, instance, run) })
	w := &changeWork{a: a, run: run}
	if len(run.Rows) == 0 {
		holding.Go(func() { w.watchReader(ctx, stop) })
	}
	for _, saved := range run.History {
		w.step = max(w.step, saved.Step)
	}
	state, err := w.do(ctx)
	var ended *agentwire.Error
	lost := errors.As(context.Cause(ctx), &ended)
	if process.Err() != nil || !lost && errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, errChangeWaits) {
		return
	}
	if lost && err != nil {
		err = ended
	}
	if errors.Is(err, errRowsUnwritten) {
		a.S.Log().Warn("dispatch: approved command-bar changes wait to be written", "run", run.ID, "error", err)
		releasing, done := context.WithTimeout(a.storeContext(context.WithoutCancel(ctx)), changeEndTime)
		defer done()
		if err := goingrun.ReleaseUnfinished(releasing, a.S.Deps.Store.Pool, run.ID, run.LeaseToken); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			a.S.Log().Error("dispatch: give back a command-bar run", "run", run.ID, "error", err)
		}
		return
	}
	end := agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: state,
		Used: agentwire.Budget{WorkingMS: time.Since(started).Milliseconds(), Tokens: w.tokens}}
	if err != nil {
		end.State, end.Reason = changeEnding(err)
		a.S.Log().Warn("dispatch: a command-bar change did not finish", "run", run.ID, "state", end.State, "error", err)
	}
	if w.filed != "" {
		end.Issue, end.Offers = w.filed, append(end.Offers, agentwire.OfferUndo)
	}
	ending, done := context.WithTimeout(context.WithoutCancel(ctx), changeEndTime)
	defer done()
	if _, refusal := a.end(ending, end); refusal != nil && refusal.Code != agentwire.CodeStaleLease {
		a.S.Log().Error("dispatch: end a command-bar run", "run", run.ID, "error", refusal)
	}
}

func (a *AgentListener) holdChange(ctx context.Context, cancel context.CancelFunc, instance string, run agentwire.ClaimedRun) {
	defer a.S.SurviveChange("hold a command-bar run", run.ID, cancel)
	for {
		woken, done := a.S.GoingRunEvents.Wait(run.ID)
		_, err := goingrun.Renew(ctx, a.S.Deps.Store.Pool, run.ID, instance, run.LeaseToken)
		if errors.Is(err, pgx.ErrNoRows) {
			done()
			cancel()
			return
		}
		wait := time.NewTimer(goingRenewWait)
		select {
		case <-woken:
		case <-wait.C:
		case <-ctx.Done():
		}
		wait.Stop()
		done()
		if ctx.Err() != nil {
			return
		}
	}
}

func (w *changeWork) watchReader(ctx context.Context, stop context.CancelCauseFunc) {
	defer w.a.S.SurviveChange("check what the person of a command-bar run may see", w.run.ID, func() {})
	for pauseFor(ctx, changeReaderPause) == nil {
		if refusal := w.readerLost(ctx); refusal != nil {
			stop(refusal)
			return
		}
	}
}

func (w *changeWork) readerLost(ctx context.Context) *agentwire.Error {
	err := w.maySeeSources(ctx)
	var refusal *agentwire.Error
	switch {
	case errors.As(err, &refusal) && refusal.Code == agentwire.CodeGrantEnded:
		return refusal
	case err != nil && refusal == nil && ctx.Err() == nil:
		w.a.S.Log().Warn("dispatch: read what the person of a command-bar run may see", "run", w.run.ID, "error", err)
	}
	return nil
}

// maySeeSources comes before each call of a model, whose input holds words of what the run read
// and of the earlier answers it follows.
func (w *changeWork) maySeeSources(ctx context.Context) error {
	caller, refusal := w.a.authorizeCall(ctx, agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken})
	if refusal != nil {
		return refusal
	}
	hidden, err := w.a.S.HiddenSources(ctx, caller.Actor, w.sources.all())
	switch {
	case err != nil:
		return err
	case len(hidden) != 0:
		ended := GoingGrantEnded{Reason: goingGrantSourceLost}
		return &agentwire.Error{Code: agentwire.CodeGrantEnded, Message: ended.Error(), Reason: ended.Reason}
	}
	return nil
}

// whileSeen calls a model for as long as the person sees the sources: a call can wait for its turn
// and can be tried again, and a source can be lost meanwhile.
func (w *changeWork) whileSeen(ctx context.Context, call func(context.Context) error) error {
	if err := w.maySeeSources(ctx); err != nil {
		return err
	}
	var lost error
	err := call(agentloop.WithGate(ctx, func(ctx context.Context) error {
		lost = w.maySeeSources(ctx)
		return lost
	}))
	if lost != nil {
		return lost
	}
	return err
}

func (w *changeWork) request(kind string) agentwire.CallRequest {
	return agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step + 1, Call: 1, Kind: kind}
}

func (w *changeWork) retried(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	if request.Kind == agentwire.KindPlan {
		var refusal *agentwire.Error
		if request, refusal = w.keepPlanSources(ctx, request); refusal != nil {
			return agentwire.CallAnswer{}, refusal
		}
	}
	for try := 1; ; try++ {
		answer, refusal := w.a.call(ctx, request)
		if refusal == nil || refusal.Code != agentwire.CodeCallFailed || try == changeTries || pauseFor(ctx, changeRetryPause) != nil {
			return answer, refusal
		}
	}
}

func (w *changeWork) keepPlanSources(ctx context.Context, request agentwire.CallRequest) (agentwire.CallRequest, *agentwire.Error) {
	if request.Proposal != nil {
		encoded, err := json.Marshal(request.Proposal)
		if err != nil {
			return request, goingAgentFailed(agentwire.CallStep, err)
		}
		words, err := GoingFrameWords(encoded)
		if err != nil {
			return request, goingAgentFailed(agentwire.CallStep, err)
		}
		w.sources.passOn(words)
	}
	if !w.sources.wantsSaving() {
		return request, nil
	}
	err := w.saveSources(ctx)
	var refusal *agentwire.Error
	switch {
	case errors.As(err, &refusal):
		return request, refusal
	case err != nil:
		return request, goingAgentFailed(agentwire.CallStep, err)
	}
	request.Step = w.step + 1
	return request, nil
}

func (w *changeWork) do(ctx context.Context) (state string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			w.a.S.Log().Error("dispatch: planning a change panicked", "run", w.run.ID, "stack", string(debug.Stack()))
			err = goingAgentRefusal(agentwire.CodeCallPanicked, "%v", recovered)
		}
	}()
	if len(w.run.Rows) != 0 && !goingFiledRun(w.run) {
		return w.carryOut(ctx)
	}
	pool := w.a.S.Deps.Store.Pool
	lease, err := goingrun.ReadLease(ctx, pool, w.run.ID, w.run.LeaseToken)
	if err != nil {
		return "", err
	}
	plan, err := goingplan.PlanOf(ctx, pool, w.run.ID, lease.Login)
	if err != nil {
		return "", err
	}
	if goingFiledRun(w.run) {
		return w.fileIssue(ctx, lease.Login, plan)
	}
	switch {
	case plan != nil && plan.State == "waiting":
		return agentwire.StateWaiting, nil
	case plan != nil:
		return agentwire.StateDone, nil
	}
	if replied, err := w.repliedWith(ctx, false); err != nil || replied {
		return agentwire.StateDone, err
	}
	if w.run.Line == agentwire.LineAsk {
		return w.answerQuestion(ctx, lease.Login)
	}
	if w.run.Line == agentwire.LineFile {
		return agentwire.StateDone, w.reply(ctx, changeOnlyReply)
	}
	answered := false
	if w.run.Line == agentwire.LineDo {
		if answered, err = w.answerFirst(ctx, lease.Login); err != nil {
			return "", err
		}
	}
	return w.propose(ctx, lease.Login, answered)
}

func (w *changeWork) carryOut(ctx context.Context) (string, error) {
	last, err := goingrun.ReleaseUnfinishedEnds(ctx, w.a.S.Deps.Store.Pool, w.run.ID)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errRowsUnwritten, err)
	}
	w.lastClaim = last
	first := w.step + 1
	for i, row := range w.run.Rows {
		request := w.request(agentwire.KindRoute)
		request.Step, request.Row, request.Tool, request.Arguments = first+row.Row, &row.PlanRow, row.Tool, row.Arguments
		refusal := w.write(ctx, request, len(w.run.Rows)-i)
		switch {
		case refusal == nil || refusal.Code == agentwire.CodeRowSkipped:
		case refusal.Code == agentwire.CodeRowWaits:
			return "", errChangeWaits
		case passingRefusal(refusal):
			return "", fmt.Errorf("%w: change %d: %w", errRowsUnwritten, row.Row+1, refusal)
		default:
			return "", refusal
		}
	}
	return agentwire.StateDone, nil
}

func (w *changeWork) write(ctx context.Context, request agentwire.CallRequest, left int) *agentwire.Error {
	started, try := time.Now(), goingTry{}
	tries, final := ctx, ctx
	if end, bounded := ctx.Deadline(); w.lastClaim && bounded {
		share := time.Until(end) / time.Duration(left)
		var stopTries, stopFinal context.CancelFunc
		tries, stopTries = context.WithTimeout(ctx, share/2)
		defer stopTries()
		final, stopFinal = context.WithTimeout(ctx, share)
		defer stopFinal()
	}
	for pause := changeRetryPause; ; pause = min(2*pause, changeLongestPause) {
		call := tries
		if try.final {
			call = final
		}
		_, refusal := w.a.callWith(call, request, try)
		if refusal == nil || !passingRefusal(refusal) {
			return refusal
		}
		if try.final {
			return w.keepFailed(ctx, request, try, refusal)
		}
		if refusal.Reason != "" {
			try.named = refusal
		}
		switch {
		case w.lastTry:
			try.final = true
		case time.Since(started) < w.a.rowTime && pauseFor(tries, pause) == nil:
		case !w.lastClaim || errors.Is(ctx.Err(), context.Canceled):
			return refusal
		default:
			w.lastTry, try.final = true, true
		}
	}
}

func (w *changeWork) keepFailed(run context.Context, request agentwire.CallRequest, try goingTry, refusal *agentwire.Error) *agentwire.Error {
	if refusal.Code != agentwire.CodeCallFailed || errors.Is(run.Err(), context.Canceled) {
		return refusal
	}
	code, told := apicode.InternalError.Name(), goingRowUnwrittenWords
	if try.named != nil {
		code, told = try.named.Reason, try.named.Message
	}
	storing, done := context.WithTimeout(context.WithoutCancel(run), goingStoreTime)
	defer done()
	landing := goingplan.Landing{Plan: request.Row.Plan, Row: request.Row.Row, Step: request.Step, Call: request.Call,
		Answer: agentwire.CallAnswer{Status: http.StatusInternalServerError, Body: goingRowRefusal(code, told), ContentType: "application/json"}}
	if _, err := w.a.finishGoingCall(storing, request, landing, "failed"); err != nil {
		var stopped *agentwire.Error
		if errors.As(err, &stopped) {
			return stopped
		}
		return refusal
	}
	return nil
}

func passingRefusal(refusal *agentwire.Error) bool {
	return refusal.Code == agentwire.CodeCallFailed || refusal.Code == agentwire.CodeSignInUnavailable
}

func (w *changeWork) asked(ctx context.Context, login string) (changeplan.Request, error) {
	page, err := goingrun.ReadContext(ctx, w.a.S.Deps.Store.Pool, w.run.ID, login)
	if err != nil {
		return changeplan.Request{}, err
	}
	turns, err := w.earlierTurns(ctx, login)
	if err != nil {
		return changeplan.Request{}, err
	}
	asked := changeplan.Request{Words: w.run.Words, Person: login, Now: w.a.S.Clock().Now()}
	if page != nil {
		asked.Issue, asked.Project, asked.Selected, asked.Session = page.Issue, page.Project, page.Issues, page.Session
		if asked.Selection, err = w.selection(ctx, page); err != nil {
			return changeplan.Request{}, err
		}
		if asked.Selection != "" {
			asked.Blocks = page.Blocks
		}
	}
	for _, turn := range turns {
		asked.Earlier = append(asked.Earlier, changeplan.Turn{Words: turn.Words, Reply: turn.Reply, Done: turn.Changed, Dropped: turn.Dropped})
	}
	return asked, nil
}

func (w *changeWork) propose(ctx context.Context, login string, answered bool) (string, error) {
	asked, err := w.asked(ctx, login)
	if err != nil {
		return "", err
	}
	outcome, err := changeplan.Plan(ctx, w, asked)
	if err != nil {
		return "", err
	}
	switch {
	case outcome.Proposal == nil && outcome.NoChange && answered:
		return agentwire.StateDone, nil
	case outcome.Proposal == nil:
		return agentwire.StateDone, w.reply(ctx, outcome.Question)
	}
	if err := w.saveSources(ctx); err != nil {
		return "", err
	}
	request := w.request(agentwire.KindPlan)
	request.Proposal = outcome.Proposal
	_, refusal := w.retried(ctx, request)
	switch {
	case refusal == nil:
		return agentwire.StateWaiting, nil
	case refusal.Code == agentwire.CodeCallRefused:
		w.a.S.Log().Warn("dispatch: a planned change was refused", "run", w.run.ID, "error", refusal)
		return agentwire.StateDone, w.reply(ctx, changeRefusedReply)
	default:
		return "", refusal
	}
}

func (w *changeWork) reply(ctx context.Context, words string) error {
	return w.show(ctx, "Replied", GoingReplyFrame, map[string]string{"text": words})
}

const (
	goingModelCallTime      = "MODEL_CALL_TIME"
	goingModelRefused       = "MODEL_REFUSED"
	goingModelContentFilter = "MODEL_CONTENT_FILTER"
	goingModelFailed        = "MODEL_FAILED"
	goingAgentKilled        = "AGENT_KILLED"
)

func changeEnding(err error) (state, reason string) {
	var refusal *agentwire.Error
	var fault changeplan.ModelFault
	var unfiled goingFilingFailed
	switch {
	case errors.As(err, &unfiled):
		return agentwire.StateFailed, unfiled.code
	case errors.Is(err, context.DeadlineExceeded):
		return agentwire.StateFailed, goingModelCallTime
	case errors.As(err, &fault):
		return agentwire.StateFailed, changeFaultCode(fault.Fault)
	case !errors.As(err, &refusal):
		return agentwire.StateFailed, agentwire.CodeCallFailed
	case refusal.Code == agentwire.CodeGrantEnded && refusal.Reason != "" && goingEndKnown(refusal.Reason):
		return agentwire.StateStopped, refusal.Reason
	case refusal.Code == agentwire.CodeCallBudget, refusal.Code == agentwire.CodeTimeBudget:
		return agentwire.StateStopped, refusal.Code
	case refusal.Code == agentwire.CodeCallPanicked:
		return agentwire.StateFailed, goingAgentKilled
	case refusal.Code != "" && goingEndKnown(refusal.Code):
		return agentwire.StateFailed, refusal.Code
	}
	return agentwire.StateFailed, agentwire.CodeCallFailed
}

func goingEndKnown(code string) bool {
	_, known := GoingEndReason(code)
	return known
}

func changeFaultCode(fault agentloop.Fault) string {
	switch fault {
	case agentloop.FaultTime:
		return goingModelCallTime
	case agentloop.FaultRefusal:
		return goingModelRefused
	case agentloop.FaultContentFilter:
		return goingModelContentFilter
	}
	return goingModelFailed
}
