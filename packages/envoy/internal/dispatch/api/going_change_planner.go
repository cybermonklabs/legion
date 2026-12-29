package api

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	changeRunSlots     = 4
	changeCallGrace    = 10 * time.Second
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

// ChangeWriter writes the words of a plan that the person did not give, within the bound of the
// run's level, and says what the call spent: its tokens and the time it waited for the model pacer.
type ChangeWriter interface {
	Write(ctx context.Context, bound changeplan.Bound, system, input string) (changeplan.Written, error)
}

func (s *server) plansChanges() bool {
	return s.deps.Decider != nil && s.deps.ChangeWriter != nil
}

func (s *server) worksRuns() bool {
	return s.plansChanges() || s.agentSockets.Load() > 0
}

func (s *server) runChangePlanner(ctx context.Context) {
	if s.plansChanges() {
		s.log().Info("dispatch: the change planner started")
		s.changePlanner(ctx).planChanges(ctx)
	}
}

func (s *server) changePlanner(ctx context.Context) *AgentListener {
	a := &AgentListener{s: s, ctx: ctx, cancel: func() {}, slots: make(chan struct{}, goingCallSlots),
		decisionTime: changeDecisionTime, rowTime: changeRowTime, proseTime: going.ProseTime + changeCallGrace, stepsOnly: true}
	a.leaseSlots.Store(changeRunSlots)
	return a
}

func (a *AgentListener) planChanges(ctx context.Context) {
	s, instance := a.s, "change-planner:"+uuid.NewString()
	var working sync.WaitGroup
	for ctx.Err() == nil {
		claim, refusal := a.claimChange(ctx, instance)
		if refusal != nil {
			if ctx.Err() == nil {
				s.log().Warn("dispatch: claim a command-bar run", "error", refusal)
			}
			_ = pauseFor(ctx, changeClaimPause)
			continue
		}
		if run := claim.Run; run != nil {
			working.Go(func() {
				defer s.surviveChange("work on a command-bar run", run.ID, func() {})
				a.workChange(ctx, instance, *run)
			})
		}
	}
	working.Wait()
	releasing, done := context.WithTimeout(context.WithoutCancel(ctx), changeEndTime)
	defer done()
	freed, _, err := goingrun.ReleaseInstance(a.storeContext(releasing), s.deps.Store.Pool, instance, false)
	if err != nil {
		s.log().Warn("dispatch: give back the command-bar runs", "error", err)
	}
	if freed != 0 {
		s.goingRunEvents.Wake()
	}
}

func (s *server) surviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.log().Error("dispatch: "+doing+" panicked", "run", run, "panic", recovered, "stack", string(debug.Stack()))
		then()
	}
}

func (a *AgentListener) claimChange(ctx context.Context, instance string) (claim agentwire.ClaimAnswer, refusal *agentwire.Error) {
	defer a.s.surviveChange("claim a command-bar run", "", func() {
		refusal = goingAgentRefusal(agentwire.CodeCallPanicked, "the claim of a command-bar run panicked")
	})
	return a.claim(ctx, agentwire.ClaimRequest{Instance: instance})
}

var (
	errChangeWaits   = errors.New("the plan waits for its person again")
	errRowsUnwritten = errors.New("the approved changes are not all written")
	errCallOverdue   = errors.New("a call of the run went past its deadline")
)

// changeWork is one period of work on one run. Its counters are what the period spends, and
// the planner's reads run in parallel, so each is atomic.
type changeWork struct {
	a       *AgentListener
	run     agentwire.ClaimedRun
	stop    context.CancelCauseFunc
	step    int
	tokens  atomic.Int64
	model   atomic.Int64
	pace    atomic.Int64
	tool    atomic.Int64
	lastTry bool
	sources goingSourceList
}

func (w *changeWork) within(limit time.Duration) func() bool {
	if w.stop == nil {
		return func() bool { return true }
	}
	return time.AfterFunc(limit, func() { w.stop(errCallOverdue) }).Stop
}

// took adds the time since started to one of the period's counters.
func took(counter *atomic.Int64, started time.Time) {
	counter.Add(int64(time.Since(started)))
}

// used is what the period has spent, with working the time since it claimed the run. The
// counters hold nanoseconds, which only becomes milliseconds here, so a period of many short
// calls reports the time they add up to rather than a count of zeroes.
func (w *changeWork) used(started time.Time) agentwire.Budget {
	return agentwire.Budget{
		WorkingMS: time.Since(started).Milliseconds(),
		Tokens:    int(w.tokens.Load()),
		ModelMS:   time.Duration(w.model.Load()).Milliseconds(),
		PaceMS:    time.Duration(w.pace.Load()).Milliseconds(),
		ToolMS:    time.Duration(w.tool.Load()).Milliseconds(),
	}
}

func (a *AgentListener) workChange(process context.Context, instance string, run agentwire.ClaimedRun) {
	started := time.Now()
	working, cancel := context.WithCancel(process)
	ctx, stop := context.WithCancelCause(working)
	var holding sync.WaitGroup
	defer holding.Wait()
	defer cancel()
	defer stop(nil)
	holding.Go(func() { a.holdChange(ctx, cancel, instance, run) })
	w := &changeWork{a: a, run: run, stop: stop}
	if len(run.Rows) == 0 {
		holding.Go(func() { w.watchReader(ctx, stop) })
	}
	for _, saved := range run.History {
		w.step = max(w.step, saved.Step)
	}
	state, err := w.do(ctx)
	var ended *agentwire.Error
	lost := errors.As(context.Cause(ctx), &ended)
	if process.Err() != nil || !lost && errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	if errors.Is(err, errChangeWaits) {
		// The route parked the run itself when a row's target changed. The period still worked,
		// so it reports what it spent as any other period does.
		state, err = agentwire.StateWaiting, nil
	}
	if lost && err != nil {
		err = ended
	}
	if errors.Is(err, errRowsUnwritten) {
		a.s.log().Warn("dispatch: approved command-bar changes wait to be written", "run", run.ID, "error", err)
		releasing, done := context.WithTimeout(a.storeContext(context.WithoutCancel(ctx)), changeEndTime)
		defer done()
		if err := goingrun.ReleaseUnfinished(releasing, a.s.deps.Store.Pool, run.ID, run.LeaseToken); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			a.s.log().Error("dispatch: give back a command-bar run", "run", run.ID, "error", err)
		}
		return
	}
	end := agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: state, Used: w.used(started)}
	if err != nil {
		end.State, end.Reason, end.Offers = changeEnding(err, run.Level)
		a.s.log().Warn("dispatch: a command-bar change did not finish", "run", run.ID, "state", end.State, "error", err)
	}
	ending, done := context.WithTimeout(context.WithoutCancel(ctx), changeEndTime)
	defer done()
	if _, refusal := a.end(ending, end); refusal != nil && refusal.Code != agentwire.CodeStaleLease {
		a.s.log().Error("dispatch: end a command-bar run", "run", run.ID, "error", refusal)
	}
}

func (a *AgentListener) holdChange(ctx context.Context, cancel context.CancelFunc, instance string, run agentwire.ClaimedRun) {
	defer a.s.surviveChange("hold a command-bar run", run.ID, cancel)
	for {
		woken, done := a.s.goingRunEvents.wait(run.ID)
		_, err := goingrun.Renew(ctx, a.s.deps.Store.Pool, run.ID, instance, run.LeaseToken)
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
	defer w.a.s.surviveChange("check what the person of a command-bar run may see", w.run.ID, func() {})
	for pauseFor(ctx, changeReaderPause) == nil {
		if refusal := w.readerLost(ctx); refusal != nil {
			stop(refusal)
			return
		}
	}
}

func (w *changeWork) readerLost(ctx context.Context) *agentwire.Error {
	caller, refusal := w.a.authorizeCall(ctx, agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken})
	switch {
	case refusal != nil && refusal.Code == agentwire.CodeGrantEnded:
		return refusal
	case refusal != nil:
		return nil
	}
	hidden, err := w.a.s.hiddenSources(ctx, goingVisibilityActor(caller.actor), w.sources.all())
	if err != nil && ctx.Err() == nil {
		w.a.s.log().Warn("dispatch: read what the person of a command-bar run may see", "run", w.run.ID, "error", err)
	}
	if len(hidden) == 0 {
		return nil
	}
	ended := goingGrantEnded{Reason: goingGrantSourceLost}
	return &agentwire.Error{Code: agentwire.CodeGrantEnded, Message: ended.Error(), Reason: ended.Reason}
}

func (w *changeWork) request(kind string) agentwire.CallRequest {
	return agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step + 1, Call: 1, Kind: kind}
}

func (w *changeWork) retried(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	for try := 1; ; try++ {
		done := w.within(goingCallTime + changeCallGrace)
		answer, refusal := w.a.call(ctx, request)
		done()
		if refusal == nil || refusal.Code != agentwire.CodeCallFailed || try == changeTries || pauseFor(ctx, changeRetryPause) != nil {
			return answer, refusal
		}
	}
}

func (w *changeWork) do(ctx context.Context) (state string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			w.a.s.log().Error("dispatch: planning a change panicked", "run", w.run.ID, "stack", string(debug.Stack()))
			err = goingAgentRefusal(agentwire.CodeCallPanicked, "%v", recovered)
		}
	}()
	if len(w.run.Rows) != 0 {
		return w.carryOut(ctx)
	}
	pool := w.a.s.deps.Store.Pool
	lease, err := goingrun.ReadLease(ctx, pool, w.run.ID, w.run.LeaseToken)
	if err != nil {
		return "", err
	}
	plan, err := goingplan.PlanOf(ctx, pool, w.run.ID, lease.Login)
	switch {
	case err != nil:
		return "", err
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
	if w.run.Line == agentwire.LineDo {
		if err := w.answerFirst(ctx, lease.Login); err != nil {
			return "", err
		}
	}
	return w.propose(ctx, lease.Login)
}

func (w *changeWork) carryOut(ctx context.Context) (string, error) {
	first := w.step + 1
	for _, row := range w.run.Rows {
		request := w.request(agentwire.KindRoute)
		request.Step, request.Row, request.Tool, request.Arguments = first+row.Row, &row.PlanRow, row.Tool, row.Arguments
		refusal := w.write(ctx, request)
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

func (w *changeWork) write(ctx context.Context, request agentwire.CallRequest) *agentwire.Error {
	// A write of Dispatch's routes is the period's tool time, its pauses between tries included.
	defer took(&w.tool, time.Now())
	started, try := time.Now(), goingTry{}
	for pause := changeRetryPause; ; pause = min(2*pause, changeLongestPause) {
		done := w.within(goingCallTime + changeCallGrace)
		_, refusal := w.a.callWith(ctx, request, try)
		done()
		if refusal == nil || !passingRefusal(refusal) || try.final {
			return refusal
		}
		if refusal.Reason != "" {
			try.named = refusal
		}
		switch {
		case w.lastTry:
			try.final = true
		case time.Since(started) < w.a.rowTime:
			if pauseFor(ctx, pause) != nil {
				return refusal
			}
		default:
			ends, err := goingrun.ReleaseUnfinishedEnds(ctx, w.a.s.deps.Store.Pool, w.run.ID)
			if err != nil || !ends {
				return refusal
			}
			w.lastTry, try.final = true, true
		}
	}
}

func passingRefusal(refusal *agentwire.Error) bool {
	return refusal.Code == agentwire.CodeCallFailed || refusal.Code == agentwire.CodeSignInUnavailable
}

func (w *changeWork) propose(ctx context.Context, login string) (string, error) {
	page, err := goingrun.ReadContext(ctx, w.a.s.deps.Store.Pool, w.run.ID, login)
	if err != nil {
		return "", err
	}
	turns, err := w.earlierTurns(ctx, login)
	if err != nil {
		return "", err
	}
	asked := changeplan.Request{Words: w.run.Words, Person: login, Now: w.a.s.clock().Now()}
	if page != nil {
		asked.Issue, asked.Project = page.Issue, page.Project
	}
	for _, turn := range turns {
		asked.Earlier = append(asked.Earlier, changeplan.Turn{Words: turn.Words, Reply: turn.Reply, Done: turn.Changed, Dropped: turn.Dropped})
	}
	outcome, err := changeplan.Plan(ctx, w, asked)
	if err != nil {
		return "", err
	}
	if outcome.Proposal == nil {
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
		w.a.s.log().Warn("dispatch: a planned change was refused", "run", w.run.ID, "error", refusal)
		return agentwire.StateDone, w.reply(ctx, changeRefusedReply)
	default:
		return "", refusal
	}
}

func (w *changeWork) reply(ctx context.Context, words string) error {
	return w.show(ctx, "Replied", goingReplyFrame, map[string]string{"text": words})
}

func changeEnding(err error, level string) (state, reason string, offers []string) {
	var refusal *agentwire.Error
	var fault changeplan.ModelFault
	bounds := goingrun.LevelOf(level)
	stopped := func(format string, args ...any) (string, string, []string) {
		return agentwire.StateStopped, fmt.Sprintf(format, args...) + "; Continue starts a new run with a new budget", []string{agentwire.OfferContinue}
	}
	switch {
	case errors.As(err, &fault) && fault.Fault == agentloop.FaultLength:
		return stopped("OUTPUT_TOKEN_BUDGET: a model call of this run wrote the %d tokens a call of a %s run may", bounds.OutputTokens, level)
	case errors.As(err, &fault):
		return agentwire.StateFailed, changeFaultCode(fault.Fault) + ": " + string(fault.Fault), nil
	case !errors.As(err, &refusal):
		return agentwire.StateFailed, agentwire.CodeCallFailed, nil
	case refusal.Code == agentwire.CodeGrantEnded && refusal.Reason != "":
		return agentwire.StateStopped, refusal.Reason, nil
	case refusal.Code == agentwire.CodeCallBudget:
		return stopped("CALL_BUDGET: this run made the %d model calls a %s run may", bounds.Calls, level)
	case refusal.Code == agentwire.CodeCallPanicked:
		return agentwire.StateFailed, "AGENT_KILLED: planning the change panicked", nil
	}
	return agentwire.StateFailed, refusal.Code, nil
}

func changeFaultCode(fault agentloop.Fault) string {
	switch fault {
	case agentloop.FaultTime:
		return "MODEL_CALL_TIME"
	case agentloop.FaultRefusal:
		return "MODEL_REFUSED"
	case agentloop.FaultContentFilter:
		return "MODEL_CONTENT_FILTER"
	}
	return "MODEL_FAILED"
}
