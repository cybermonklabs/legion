package going

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/changeplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	changeRunSlots     = 4
	changeRunTime      = 3 * time.Minute
	changeDecisionTime = 10 * time.Second
	changeTries        = 3
	changeRetryPause   = 500 * time.Millisecond
	changeClaimPause   = time.Second
	changeEndTime      = 10 * time.Second
	changeEarlierTurns = 8
	changeRowTime      = time.Minute
	changeLongestPause = 5 * time.Second

	changeOnlyReply    = "I can only make changes for now. Say what to change."
	changeRefusedReply = "I could not turn that into a change. Say it in other words, with the issue's key."
)

func (s *Server) PlansChanges() bool {
	return s.Deps.Decider != nil && s.Deps.ChangeWriter != nil
}

func (s *Server) RunChangePlanner(ctx context.Context) {
	if s.PlansChanges() {
		s.changePlanner(ctx).planChanges(ctx)
	}
}

func (s *Server) changePlanner(ctx context.Context) *AgentListener {
	a := &AgentListener{S: s.Server, Ctx: ctx, Cancel: func() {}, Slots: make(chan struct{}, GoingCallSlots),
		decisionTime: changeDecisionTime, rowTime: changeRowTime, triesRowOnce: true}
	a.leaseSlots.Store(changeRunSlots)
	return a
}

func (a *AgentListener) planChanges(ctx context.Context) {
	s, instance := a.S, "change-planner:"+uuid.NewString()
	var working duty.Work
	for ctx.Err() == nil {
		claim, refusal := a.claimChange(ctx, instance)
		if refusal != nil {
			if ctx.Err() == nil {
				s.Log().Warn("dispatch: claim a command-bar run", apirefusal.LogFields(refusal)...)
			}
			_ = s.Clock().Sleep(ctx, changeClaimPause)
			continue
		}
		if run := claim.Run; run != nil {
			working.Go(func() {
				defer Of(s).surviveChange("work on a command-bar run", run.ID, func() {})
				a.workChange(ctx, instance, *run)
			})
		}
	}
	working.Wait()
	releasing, done := context.WithTimeout(context.WithoutCancel(ctx), changeEndTime)
	defer done()
	freed, _, err := goingrun.ReleaseInstance(a.storeContext(releasing), s.Deps.Store.Pool, instance, false)
	if err != nil {
		s.Log().Warn("dispatch: give back the command-bar runs", apirefusal.LogFields(err)...)
	}
	if freed != 0 {
		s.GoingRunEvents.Wake()
	}
}

func (s *Server) surviveChange(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		s.Log().Error("dispatch: "+doing+" panicked", "run", run, "panic_type", fmt.Sprintf("%T", recovered), "stack", string(debug.Stack()))
		then()
	}
}

func (a *AgentListener) claimChange(ctx context.Context, instance string) (claim agentwire.ClaimAnswer, refusal *apirefusal.AgentRefusal) {
	defer Of(a.S).surviveChange("claim a command-bar run", "", func() {
		refusal = GoingAgentRefusal(apicode.AgentCallPanicked, "the claim of a command-bar run panicked")
	})
	return a.claim(ctx, agentwire.ClaimRequest{Instance: instance})
}

var (
	errChangeWaits   = errors.New("the plan waits for its person again")
	errRowsUnwritten = errors.New("the approved changes are not all written")
)

type rowUnwritten struct {
	change  int
	refusal *apirefusal.AgentRefusal
}

func (e rowUnwritten) Error() string {
	return fmt.Sprintf("%v: change %d: %v", errRowsUnwritten, e.change, e.refusal)
}

func (e rowUnwritten) Unwrap() []error { return []error{errRowsUnwritten, e.refusal} }

// RefusalLogFields names the approved change that waits.
func (e rowUnwritten) RefusalLogFields() []any { return []any{"change", e.change} }

type changeWork struct {
	a      *AgentListener
	run    agentwire.ClaimedRun
	step   int
	tokens int
}

func (a *AgentListener) workChange(process context.Context, instance string, run agentwire.ClaimedRun) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(process, changeRunTime)
	var holding duty.Work
	defer holding.Wait()
	defer cancel()
	holding.Go(func() { a.holdChange(ctx, cancel, instance, run) })
	w := &changeWork{a: a, run: run}
	for _, saved := range run.History {
		w.step = max(w.step, saved.Step)
	}
	state, err := w.do(ctx)
	if process.Err() != nil || errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, errChangeWaits) {
		return
	}
	if errors.Is(err, errRowsUnwritten) {
		a.S.Log().Warn("dispatch: approved command-bar changes wait to be written", append([]any{"run", run.ID}, apirefusal.LogFields(err)...)...)
		releasing, done := context.WithTimeout(a.storeContext(context.WithoutCancel(ctx)), changeEndTime)
		defer done()
		if err := goingrun.ReleaseUnfinished(releasing, a.S.Deps.Store.Pool, run.ID, run.LeaseToken); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			a.S.Log().Error("dispatch: give back a command-bar run", append([]any{"run", run.ID}, apirefusal.LogFields(err)...)...)
		}
		return
	}
	end := agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: state,
		Used: agentwire.Budget{WorkingMS: time.Since(started).Milliseconds(), Tokens: w.tokens}}
	if err != nil {
		end.State, end.Reason = changeEnding(err)
		a.S.Log().Warn("dispatch: a command-bar change did not finish",
			append([]any{"run", run.ID, "state", end.State, "reason", end.Reason}, apirefusal.LogFields(err)...)...)
	}
	ending, done := context.WithTimeout(context.WithoutCancel(ctx), changeEndTime)
	defer done()
	if _, refusal := a.end(ending, end); refusal != nil && !refusal.HasCode(apicode.AgentStaleLease) {
		a.S.Log().Error("dispatch: end a command-bar run", append([]any{"run", run.ID}, apirefusal.LogFields(refusal)...)...)
	}
}

func (a *AgentListener) holdChange(ctx context.Context, cancel context.CancelFunc, instance string, run agentwire.ClaimedRun) {
	defer Of(a.S).surviveChange("hold a command-bar run", run.ID, cancel)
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

func (w *changeWork) request(kind string) agentwire.CallRequest {
	return agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step + 1, Call: 1, Kind: kind}
}

func (w *changeWork) retried(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	for try := 1; ; try++ {
		answer, refusal := w.a.call(ctx, request)
		if refusal == nil || !refusal.HasCode(apicode.AgentCallFailed) || try == changeTries || w.a.S.Clock().Sleep(ctx, changeRetryPause) != nil {
			return answer, refusal
		}
	}
}

func (w *changeWork) do(ctx context.Context) (state string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			w.a.S.Log().Error("dispatch: planning a change panicked", "run", w.run.ID, "stack", string(debug.Stack()))
			err = GoingAgentRefusal(apicode.AgentCallPanicked, "planning the change panicked")
		}
	}()
	if len(w.run.Rows) != 0 {
		return w.carryOut(ctx)
	}
	pool := w.a.S.Deps.Store.Pool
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
	if replied, err := goingrun.Replied(ctx, pool, w.run.ID); err != nil || replied {
		return agentwire.StateDone, err
	}
	if w.run.Line == agentwire.LineAsk || w.run.Line == agentwire.LineFile {
		return agentwire.StateDone, w.reply(ctx, changeOnlyReply)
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
		case refusal == nil || refusal.HasCode(apicode.AgentRowSkipped):
		case refusal.HasCode(apicode.AgentRowWaits):
			return "", errChangeWaits
		case passingRefusal(refusal):
			return "", rowUnwritten{change: row.Row + 1, refusal: refusal}
		default:
			return "", refusal
		}
	}
	return agentwire.StateDone, nil
}

func (w *changeWork) write(ctx context.Context, request agentwire.CallRequest) *apirefusal.AgentRefusal {
	ctx = store.WithTurnClock(ctx)
	started, final := w.a.S.Clock().Now(), false
	backoff := retry.Backoff{Base: changeRetryPause, Cap: changeLongestPause}
	for attempt := 1; ; attempt++ {
		_, refusal := w.a.callWith(ctx, request, final)
		switch {
		case refusal == nil || !passingRefusal(refusal) || final:
			return refusal
		case w.a.S.Clock().Now().Sub(started) < w.a.rowTime:
			if w.a.S.Clock().Sleep(ctx, backoff.Ceiling(attempt)) != nil {
				return refusal
			}
		default:
			ends, err := goingrun.ReleaseUnfinishedEnds(ctx, w.a.S.Deps.Store.Pool, w.run.ID, w.run.LeaseToken)
			if err != nil || !ends {
				return refusal
			}
			final = true
		}
	}
}

func passingRefusal(refusal *apirefusal.AgentRefusal) bool {
	return refusal.HasCode(apicode.AgentCallFailed) || refusal.HasCode(apicode.AgentSignInUnavailable)
}

func (w *changeWork) propose(ctx context.Context, login string) (string, error) {
	pool := w.a.S.Deps.Store.Pool
	page, err := goingrun.ReadContext(ctx, pool, w.run.ID, login)
	if err != nil {
		return "", err
	}
	caller, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute))
	if refusal != nil {
		return "", refusal
	}
	turns, err := goingrun.EarlierTurns(ctx, pool, w.run.ID, caller.Actor, changeEarlierTurns)
	if err != nil {
		return "", err
	}
	asked := changeplan.Request{Words: w.run.Words, Person: login, Now: w.a.S.Clock().Now()}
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
	request := w.request(agentwire.KindPlan)
	request.Proposal = outcome.Proposal
	_, refusal = w.retried(ctx, request)
	switch {
	case refusal == nil:
		return agentwire.StateWaiting, nil
	case refusal.HasCode(apicode.AgentCallRefused):
		w.a.S.Log().Warn("dispatch: a planned change was refused", append([]any{"run", w.run.ID}, apirefusal.LogFields(refusal)...)...)
		return agentwire.StateDone, w.reply(ctx, changeRefusedReply)
	default:
		return "", refusal
	}
}

func (w *changeWork) reply(ctx context.Context, words string) error {
	return w.show(ctx, "Replied", goingReplyFrame, map[string]string{"text": words})
}

func changeEnding(err error) (state, reason string) {
	var refusal *apirefusal.AgentRefusal
	var fault changeplan.ModelFault
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return agentwire.StateFailed, "MODEL_CALL_TIME: the change was not planned in time"
	case errors.As(err, &fault):
		return agentwire.StateFailed, changeFaultCode(fault.Fault) + ": " + string(fault.Fault)
	case !errors.As(err, &refusal):
		return agentwire.StateFailed, apicode.AgentCallFailed.FrameName()
	case refusal.HasCode(apicode.AgentGrantEnded) && refusal.Reason != "":
		return agentwire.StateStopped, refusal.Reason
	case refusal.HasCode(apicode.AgentCallBudget), refusal.HasCode(apicode.AgentTimeBudget):
		return agentwire.StateStopped, refusal.Code
	case refusal.HasCode(apicode.AgentCallPanicked):
		return agentwire.StateFailed, "AGENT_KILLED: planning the change panicked"
	}
	return agentwire.StateFailed, refusal.Code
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
