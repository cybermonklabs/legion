package going

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

const (
	goingCallSlots           = GoingCallSlots
	goingPlannerDecisionTime = 10 * time.Second
)

func (s *Server) ListenAgentAtItsDirectory(runtime string) (*AgentListener, error) {
	return s.listenAgentAt(runtime, false)
}

func (s *Server) ListenPlannerAtItsDirectory(runtime string) (*AgentListener, error) {
	return s.listenAgentAt(runtime, true)
}

func (s *Server) listenAgentAt(runtime string, plans bool) (*AgentListener, error) {
	if runtime == "" {
		runtime = os.TempDir()
	}
	dir, err := os.MkdirTemp(runtime, "dispatch-agent-")
	if err != nil {
		return nil, fmt.Errorf("create the agent socket directory: %w", err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		_ = os.Remove(dir)
		return nil, fmt.Errorf("listen for the agent: %w", err)
	}
	secret := make([]byte, agentwire.SecretSize)
	_, _ = rand.Read(secret)
	ctx, cancel := context.WithCancel(context.WithoutCancel(s.Lifetime))
	a := &AgentListener{S: s.Server, Dir: dir, Listener: listener, SecretForAPI: secret, Ctx: ctx,
		Cancel: cancel, Closed: make(chan struct{}), Slots: make(chan struct{}, goingCallSlots), Plans: plans,
		Web: NewGoingWebReader()}
	if plans {
		a.DecisionTime = goingPlannerDecisionTime
	}
	if !s.AgentListeners.Go(a.Accept) {
		cancel()
		_ = listener.Close()
		_ = os.Remove(dir)
		return nil, core.ErrShuttingDown
	}
	return a, nil
}

func goingReasonDispatchWrote(reason string) bool {
	if reason == GoingEndUnknown || reason == goingStoppedByPerson || reason == goingSupersededByPerson || goingrun.DispatchReason(reason) {
		return true
	}
	for _, code := range slices.Concat(GoingGrantEndCodes, GoingBoundCodes, slices.Collect(maps.Keys(GoingEndWords))) {
		for level := range goingrun.Levels {
			if words, _ := GoingEndReason(code, level); words == reason {
				return true
			}
		}
	}
	return false
}

const (
	goingClaimWait      = 25 * time.Second
	goingSignInHold     = 15 * time.Second
	goingRenewWait      = 10 * time.Second
	goingAgentFrameTime = 10 * time.Second
	GoingCallTime       = 60 * time.Second
	goingTurnWait       = 10 * time.Second
	goingStoreTime      = 5 * time.Second
	GoingCallSlots      = 16
)

type AgentListener struct {
	S            *core.Server       `json:"-" dispatch:"private"`
	Dir          string             `json:"-" dispatch:"private"`
	Listener     net.Listener       `json:"-" dispatch:"private"`
	SecretForAPI []byte             `json:"-" dispatch:"private"`
	Ctx          context.Context    `json:"-" dispatch:"private"`
	Cancel       context.CancelFunc `json:"-" dispatch:"private"`
	calls        duty.Work
	Closed       chan struct{} `json:"-" dispatch:"private"`
	mu           sync.Mutex
	closeIn      func()
	instance     string
	Slots        chan struct{} `json:"-" dispatch:"private"`
	rows         rowsInOrder
	leaseSlots   atomic.Int64
	DecisionTime time.Duration `json:"-" dispatch:"private"`
	callTime     time.Duration
	renewed      atomic.Int64
	health       atomic.Pointer[agentwire.Health]
	Plans        bool `json:"-" dispatch:"private"`
	leases       goingLeases
	Web          GoingWebReader `json:"-" dispatch:"private"`
}

func (a *AgentListener) Path() string   { return a.Listener.Addr().String() }
func (a *AgentListener) Secret() []byte { return a.SecretForAPI }

func (a *AgentListener) SetCloseStandardInput(closeIn func()) {
	a.mu.Lock()
	if a.Ctx.Err() != nil {
		a.mu.Unlock()
		closeIn()
		return
	}
	a.closeIn = closeIn
	a.mu.Unlock()
}

func (a *AgentListener) Stop() {
	a.Cancel()
	a.mu.Lock()
	closeIn := a.closeIn
	a.closeIn = nil
	a.mu.Unlock()
	if closeIn != nil {
		closeIn()
	}
}

func (a *AgentListener) Close(c clock.Clock, by time.Time) {
	a.Stop()
	_ = a.Listener.Close()
	timer := c.NewTimer(by.Sub(c.Now()))
	defer timer.Stop()
	select {
	case <-a.Closed:
	case <-timer.C():
		a.S.Log().Warn("dispatch: agent calls did not finish before shutdown")
	}
}

func (a *AgentListener) Accept() {
	defer close(a.Closed)
	defer os.Remove(a.Dir)
	defer a.calls.Wait()
	for {
		conn, err := a.Listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				a.S.Log().Error("dispatch: accept agent socket", apirefusal.LogFields(err)...)
			}
			return
		}
		a.calls.Go(func() {
			defer conn.Close()
			closeOnStop := core.OnContextEnd(a.Ctx, func() { _ = conn.Close() })
			defer closeOnStop()
			a.serve(conn)
		})
	}
}

func (a *AgentListener) serve(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(goingAgentFrameTime))
	payload, err := agentwire.ReadFrame(conn, agentwire.MaxRequestLimit)
	var large agentwire.FrameTooLargeError
	if errors.As(err, &large) {
		a.answer(conn, "", nil, GoingAgentRefusal(apicode.AgentTooLarge, "%s", large.Error()))
		return
	}
	if err != nil {
		return
	}
	var request agentwire.Request
	if err := json.Unmarshal(payload, &request); err != nil {
		a.answer(conn, "", nil, GoingAgentRefusal(apicode.AgentBadRequest, "invalid agent frame"))
		return
	}
	if subtle.ConstantTimeCompare(request.Secret, a.SecretForAPI) != 1 {
		a.answer(conn, "", nil, GoingAgentRefusal(apicode.Unauthorized, "the request carries no secret of this server's agent"))
		return
	}
	if request.Version != agentwire.Version {
		a.answer(conn, "", nil, GoingAgentRefusal(apicode.AgentVersionUnsupported, "this server speaks %s", agentwire.Version))
		return
	}
	switch limit := agentwire.RequestLimit(request.Call); {
	case limit == 0:
		a.answer(conn, "", nil, GoingAgentRefusal(apicode.AgentBadRequest, "unknown agent call %q", request.Call))
		return
	case len(payload) > limit:
		a.answer(conn, "", nil, GoingAgentRefusal(apicode.AgentTooLarge, "request exceeds %d bytes", limit))
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	ctx, cancel := context.WithCancel(a.Ctx)
	defer cancel()
	var probeWork duty.Work
	defer func() {
		_ = conn.Close()
		probeWork.Wait()
	}()
	probeWork.Go(func() {
		var probe [1]byte
		_, _ = conn.Read(probe[:])
		cancel()
	})
	body, refusal := a.dispatch(ctx, request)
	a.answer(conn, request.Call, body, refusal)
}

func (a *AgentListener) answer(conn net.Conn, call string, body any, refusal *apirefusal.AgentRefusal) {
	limit := agentwire.AnswerLimit(call)
	frame, err := apirefusal.AgentFrame(body, refusal, limit)
	if err != nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(goingAgentFrameTime))
	_ = agentwire.WriteFrame(conn, frame, limit)
}

func (a *AgentListener) dispatch(ctx context.Context, r agentwire.Request) (any, *apirefusal.AgentRefusal) {
	switch r.Call {
	case agentwire.CallHello:
		return goingAgentDecoded(ctx, r.Body, a.hello)
	case agentwire.CallClaim:
		return goingAgentDecoded(ctx, r.Body, a.claim)
	case agentwire.CallRenew:
		return goingAgentDecoded(ctx, r.Body, a.renew)
	case agentwire.CallStep:
		return goingAgentDecoded(ctx, r.Body, a.step)
	case agentwire.CallFrames:
		return goingAgentDecoded(ctx, r.Body, a.frames)
	case agentwire.CallCall:
		return goingAgentDecoded(ctx, r.Body, a.call)
	case agentwire.CallEnd:
		return goingAgentDecoded(ctx, r.Body, a.end)
	}
	return nil, GoingAgentRefusal(apicode.AgentBadRequest, "unknown agent call %q", r.Call)
}

func goingAgentDecoded[T, A any](ctx context.Context, body json.RawMessage, run func(context.Context, T) (A, *apirefusal.AgentRefusal)) (any, *apirefusal.AgentRefusal) {
	var request *T
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, GoingAgentRefusal(apicode.AgentBadRequest, "invalid call body")
	}
	return run(ctx, *request)
}

func GoingAgentRefusal(code apicode.Code, format string, args ...any) *apirefusal.AgentRefusal {
	return apirefusal.AgentError(code, fmt.Sprintf(format, args...), "")
}

func (s *Server) GoingAgentFailed(call string, err error) *apirefusal.AgentRefusal {
	s.Log().Error("dispatch: the server could not answer an agent call",
		append([]any{"code", apicode.AgentCallFailed.FrameName(), "operation", call, "fault", docs.LoggedFault(err)}, apirefusal.LogFields(err)...)...)
	return GoingAgentRefusal(apicode.AgentCallFailed, "the server could not answer the agent's %s request; its log names the fault", call)
}

func goingStaleLease(run string) *apirefusal.AgentRefusal {
	return GoingAgentRefusal(apicode.AgentStaleLease, "this agent no longer holds the lease of run %s", run)
}

func goingRunID(run, token string) *apirefusal.AgentRefusal {
	id, idErr := uuid.Parse(run)
	lease, leaseErr := uuid.Parse(token)
	if idErr != nil || leaseErr != nil || id.String() != run || lease.String() != token {
		return GoingAgentRefusal(apicode.AgentBadRequest, "run and lease must be canonical UUIDs")
	}
	return nil
}

func (a *AgentListener) claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, *apirefusal.AgentRefusal) {
	if request.Instance == "" {
		return agentwire.ClaimAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a claim names its instance")
	}
	wait := time.NewTimer(goingClaimWait)
	defer wait.Stop()
	var held *apirefusal.AgentRefusal
	for {
		woken, done := a.S.GoingRunEvents.Wait("")
		run, err := a.claimOne(ctx, request.Instance)
		var refusal *apirefusal.AgentRefusal
		if errors.As(err, &refusal) && refusal.Code == apicode.AgentSignInUnavailable.FrameName() {
			done()
			held = refusal
			continue
		}
		if run == nil && err == nil && held != nil {
			done()
			return agentwire.ClaimAnswer{}, held
		}
		if run != nil || err != nil {
			done()
			if refusal != nil {
				return agentwire.ClaimAnswer{}, refusal
			}
			if err != nil {
				return agentwire.ClaimAnswer{}, Of(a.S).GoingAgentFailed(agentwire.CallClaim, err)
			}
			return agentwire.ClaimAnswer{Run: run}, nil
		}
		select {
		case <-woken:
			done()
		case <-wait.C:
			done()
			return agentwire.ClaimAnswer{}, nil
		case <-ctx.Done():
			done()
			return agentwire.ClaimAnswer{}, nil
		}
	}
}

func (a *AgentListener) claimOne(ctx context.Context, instance string) (*agentwire.ClaimedRun, error) {
	take := goingrun.Claim
	if a.Plans {
		take = goingrun.ClaimSteps
	}
	run, err := take(ctx, a.S.Deps.Store.Pool, instance, a.leaseSlots.Load())
	if err != nil || run == nil {
		return nil, err
	}
	authority := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken}
	caller, refusal := a.authorizeCall(ctx, authority)
	if refusal != nil {
		return nil, a.finishRefusedClaim(ctx, run, refusal)
	}
	if len(run.History) != 0 && !a.Plans {
		checked := make(map[string]bool)
		for i := range run.History {
			step := &run.History[i]
			if step.Kind != agentwire.StepTool {
				continue
			}
			tool, args, err := agentwire.ReadSavedCall(step.Source)
			if err != nil {
				refusal := GoingAgentRefusal(apicode.AgentCallRefused, "saved evidence has no readable source")
				return nil, a.finishRefusedClaim(ctx, run, refusal)
			}
			if goingDispatchWrite(tool, args) {
				saved, err := a.savedGoingWrite(ctx, run.ID, step.Number)
				if err != nil {
					return nil, a.finishRefusedClaim(ctx, run, GoingAgentRefusal(apicode.AgentCallFailed, "the server could not check saved write evidence"))
				}
				if !saved {
					return nil, a.finishRefusedClaim(ctx, run, GoingAgentRefusal(apicode.AgentCallRefused, "saved write evidence has no committed row"))
				}
				step.Body, step.Note = nil, "Processed an approved change"
				continue
			}
			if saved, err := agentwire.ReadSavedResult(step.Body); err == nil && saved.Status/100 != 2 {
				continue
			}
			if refusal := a.checkSavedRead(ctx, caller, run.ID, tool, args, checked); refusal != nil {
				return nil, a.finishRefusedClaim(ctx, run, refusal)
			}
		}
		if _, refusal := a.authorizeCall(ctx, authority); refusal != nil {
			return nil, a.finishRefusedClaim(ctx, run, refusal)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, a.finishRefusedClaim(ctx, run, Of(a.S).GoingAgentFailed(agentwire.CallClaim, err))
	}
	rows, err := a.pendingGoingRows(ctx, caller, run.ID)
	if err != nil {
		var refusal *apirefusal.AgentRefusal
		var ended GoingGrantEnded
		switch {
		case errors.Is(err, identity.ErrSignInUnavailable):
			refusal = GoingAgentRefusal(apicode.AgentSignInUnavailable, "the server could not confirm the reviewer's sign-in")
		case errors.As(err, &ended):
			refusal = apirefusal.AgentError(apicode.AgentGrantEnded, ended.Error(), ended.Reason)
		case goingApprovalDenied(err):
			refusal = GoingAgentRefusal(apicode.AgentCallRefused, "the approved plan is no longer available to its owner")
		default:
			refusal = GoingAgentRefusal(apicode.AgentCallFailed, "the server could not check the approved plan")
		}
		return nil, a.finishRefusedClaim(ctx, run, refusal)
	}
	if _, refusal := a.authorizeCall(ctx, authority); refusal != nil {
		return nil, a.finishRefusedClaim(ctx, run, refusal)
	}
	claimed := &agentwire.ClaimedRun{ID: run.ID, Conversation: run.Conversation, Words: run.Words,
		Kind: run.Kind, Level: run.Level, Mode: run.Mode, Shape: run.Shape, Decider: a.S.Deps.Decider != nil,
		LeaseToken: run.LeaseToken, LeaseEndsAt: run.LeaseEndsAt, CallLimit: run.CallLimit,
		BudgetUsed: agentwire.Budget{Calls: run.Used.Calls, WorkingMS: run.Used.WorkingMS, Tokens: run.Used.Tokens,
			ModelMS: run.Used.ModelMS, PaceMS: run.Used.PaceMS, ToolMS: run.Used.ToolMS},
		History: make([]agentwire.SavedStep, 0, len(run.History)), Turns: []agentwire.Turn{}, Rows: rows}
	if run.Line != nil {
		claimed.Line = *run.Line
	}
	if run.Continues != nil {
		claimed.Continues = *run.Continues
	}
	for _, step := range run.History {
		claimed.History = append(claimed.History, agentwire.SavedStep{Step: step.Number, Kind: step.Kind, Body: step.Body, Note: step.Note})
	}
	if a.Plans && len(rows) != 0 {
		last, err := goingrun.ReleaseUnfinishedEnds(ctx, a.S.Deps.Store.Pool, run.ID)
		if err != nil {
			return nil, a.finishRefusedClaim(ctx, run, Of(a.S).GoingAgentFailed(agentwire.CallClaim, err))
		}
		claimed.LastClaim = last
	}
	if a.Plans && len(rows) == 0 {
		lease, err := a.planningContext(ctx, run, caller, claimed)
		if refused, ok := errors.AsType[*apirefusal.AgentRefusal](err); ok {
			return nil, a.finishRefusedClaim(ctx, run, refused)
		}
		if err != nil {
			return nil, a.finishRefusedClaim(ctx, run, Of(a.S).GoingAgentFailed(agentwire.CallClaim, err))
		}
		a.holdLease(run.ID, lease)
	}
	return claimed, nil
}

func (a *AgentListener) finishRefusedClaim(ctx context.Context, run *goingrun.Claimed, refusal *apirefusal.AgentRefusal) *apirefusal.AgentRefusal {
	code := agentFrameCodes[refusal.Code]
	if code == apicode.AgentStaleLease {
		return refusal
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), goingClaimWait)
	defer cancel()
	pool := a.S.Deps.Store.Pool
	var err error
	switch code {
	case apicode.AgentGrantEnded:
		reason, known := GoingEndReason(refusal.Reason, "")
		if refusal.Reason == "" || !known {
			reason, _ = GoingEndReason(refusal.Code, "")
		}
		err = goingrun.Finish(a.storeContext(ctx), pool, run.ID, run.LeaseToken, goingrun.End{State: agentwire.StateStopped, Reason: reason})
	case apicode.AgentCallRefused:
		reason, _ := GoingEndReason(refusal.Code, "")
		err = goingrun.Finish(a.storeContext(ctx), pool, run.ID, run.LeaseToken, goingrun.End{State: agentwire.StateFailed, Reason: reason})
	case apicode.AgentSignInUnavailable:
		err = goingrun.HoldClaim(ctx, pool, run.ID, run.LeaseToken, goingSignInHold)
	default:
		err = goingrun.ReleaseClaim(ctx, pool, run.ID, run.LeaseToken)
	}
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallClaim, run.ID, err)
	}
	return refusal
}

var agentFrameCodes = func() map[string]apicode.Code {
	codes := map[string]apicode.Code{}
	for _, code := range apicode.All() {
		if name := code.FrameName(); name != "" {
			codes[name] = code
		}
	}
	return codes
}()

func (a *AgentListener) storeContext(ctx context.Context) context.Context {
	return goingrun.WithRecordLogger(ctx, a.S.Log(), a.S.Deps.BuildCommit)
}

// step saves a step of a leased run. A planner's model step is saved with the sources the run
// read in place of the agent's body; any other step is saved without the fields only the server
// writes.
func (a *AgentListener) step(ctx context.Context, req agentwire.StepRequest) (agentwire.StepAnswer, *apirefusal.AgentRefusal) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.StepAnswer{}, refusal
	}
	if req.Step < 1 || req.Kind == "" || !json.Valid(req.Body) || !goingFramesValid(req.Frames) {
		return agentwire.StepAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a step needs a positive number, a kind, a JSON body and valid frames")
	}
	serverBody := false
	if req.Kind == agentwire.StepModel && a.Plans {
		if lease := a.leases.of(req.Run, req.LeaseToken); lease != nil {
			if err := lease.sources.passOnFrames(req.Frames...); err != nil {
				return agentwire.StepAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallStep, req.Run, err)
			}
			body, err := lease.sources.take()
			if err != nil {
				return agentwire.StepAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallStep, req.Run, err)
			}
			req.Body, serverBody = body, true
		}
	}
	if req.Kind == agentwire.StepPerson || req.Kind == agentwire.StepReview {
		return agentwire.StepAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "only the server records plan reviews")
	}
	if !serverBody {
		if body, held := goingWithoutServerFields(req.Body); held {
			req.Body = body
		}
	}
	var whole *string
	if len(req.Whole) != 0 {
		text := string(req.Whole)
		whole = &text
	}
	step := goingrun.NewStep{Number: req.Step, Kind: req.Kind, Body: req.Body, Note: req.Note, Whole: whole, Frames: goingFrames(req.Frames)}
	if slices.ContainsFunc(req.Frames, func(f agentwire.Frame) bool { return f.Name == GoingReplyFrame }) {
		caller, refusal := a.authorizeCall(ctx, agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken})
		if refusal != nil {
			return agentwire.StepAnswer{}, refusal
		}
		viewer, err := a.S.ViewerOf(ctx, caller.Actor)
		if err != nil {
			return agentwire.StepAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallStep, req.Run, err)
		}
		step.PrepareFrames = func(ctx context.Context, tx pgx.Tx, frames []goingrun.Frame) error {
			linked, err := goingKeepLinkWords(ctx, tx, req.Run, caller.Actor, viewer, frames)
			if err != nil {
				return err
			}
			return goingrun.NoteSources(ctx, tx, req.Run, req.LeaseToken, caller.Actor, viewer, linked)
		}
	}
	seq, err := goingrun.Step(ctx, a.S.Deps.Store.Pool, req.Run, req.LeaseToken, step)
	return agentwire.StepAnswer{Sequence: seq}, Of(a.S).GoingWorkerError(agentwire.CallStep, req.Run, err)
}

var goingServerFields = []string{"made_from", goingReadNames, goingMentionedNames}

func goingWithoutServerFields(raw json.RawMessage) (json.RawMessage, bool) {
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || body == nil {
		return nil, false
	}
	held := false
	for _, field := range goingServerFields {
		_, at := body[field]
		held = held || at
		delete(body, field)
	}
	if !held {
		return nil, false
	}
	kept, err := json.Marshal(body)
	return kept, err == nil
}

func (a *AgentListener) frames(ctx context.Context, req agentwire.FramesRequest) (agentwire.FramesAnswer, *apirefusal.AgentRefusal) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.FramesAnswer{}, refusal
	}
	if len(req.Frames) == 0 || !goingFramesValid(req.Frames) {
		return agentwire.FramesAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a frames call needs valid frames")
	}
	if _, refusal := a.authorizeCall(ctx, agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken}); refusal != nil {
		return agentwire.FramesAnswer{}, refusal
	}
	if lease := a.leases.of(req.Run, req.LeaseToken); lease != nil {
		if err := lease.sources.passOnFrames(req.Frames...); err != nil {
			return agentwire.FramesAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallFrames, req.Run, err)
		}
		if refusal := a.keepLeaseSources(ctx, req.Run, req.LeaseToken, lease); refusal != nil {
			return agentwire.FramesAnswer{}, refusal
		}
	}
	seq, err := goingrun.Append(ctx, a.S.Deps.Store.Pool, req.Run, req.LeaseToken, goingFrames(req.Frames))
	return agentwire.FramesAnswer{Sequence: seq}, Of(a.S).GoingWorkerError(agentwire.CallFrames, req.Run, err)
}

func goingFramesValid(frames []agentwire.Frame) bool {
	for _, frame := range frames {
		if !goingrun.WorkerFrame(frame.Name) || !json.Valid(frame.Data) {
			return false
		}
	}
	return true
}

const (
	goingModelCallTime      = "MODEL_CALL_TIME"
	goingModelRefused       = "MODEL_REFUSED"
	goingModelContentFilter = "MODEL_CONTENT_FILTER"
	goingModelFailed        = "MODEL_FAILED"
	goingAgentKilled        = "AGENT_KILLED"
	goingOutputTokens       = "OUTPUT_TOKEN_BUDGET"
)

const goingBoundContinue = "Continue starts a new run with a new budget"

var GoingBoundCodes = []string{apicode.AgentCallBudget.FrameName(), goingOutputTokens, goingModelCallTime}

func goingBoundCode(code string) bool {
	return slices.Contains(GoingBoundCodes, code)
}

const GoingEndUnknown = "The agent ended this run for a reason that Dispatch does not know."

var GoingEndWords = map[string]string{
	apicode.AgentCallFailed.FrameName():       "the agent could not finish this run",
	apicode.AgentCallRefused.FrameName():      "Dispatch refused a call this run made",
	apicode.AgentGrantEnded.FrameName():       "this run no longer holds the credential it acts with",
	apicode.AgentWriteNotApproved.FrameName(): "a change this run would write is no longer approved",
	apicode.AgentTooLarge.FrameName():         "a call of this run was too large to send or to answer",
	goingModelCallTime:                        "the model did not answer in time",
	goingModelRefused:                         "the model refused to plan this change",
	goingModelContentFilter:                   "the model's content filter stopped this change",
	goingModelFailed:                          "the model call failed",
	goingAgentKilled:                          "planning the change panicked",
}

var GoingGrantEndCodes = []string{goingGrantSessionEnded, goingGrantSignInExpired, goingGrantTokenRevoked, goingGrantTokenExpired, goingGrantMembershipEnded,
	goingGrantSourceLost}

func GoingEndReason(code, level string) (string, bool) {
	if _, known := goingrun.Levels[level]; !known {
		level = "standard"
	}
	bound := goingrun.LevelOf(level)
	switch {
	case code == "":
		return "", true
	case slices.Contains(GoingGrantEndCodes, code), code == goingGrantSourceLost:
		return GoingGrantEnded{Reason: code}.Error(), true
	case code == apicode.AgentCallBudget.FrameName():
		return fmt.Sprintf("%s: this run made the %d model calls a %s run may; %s", code, bound.Calls, level, goingBoundContinue), true
	case code == goingOutputTokens:
		return fmt.Sprintf("%s: a model call of this run wrote the %d tokens a call of a %s run may; %s", code, bound.OutputTokens, level, goingBoundContinue), true
	case code == goingModelCallTime:
		return fmt.Sprintf("%s: %s; %s", code, GoingEndWords[code], goingBoundContinue), true
	}
	words, known := GoingEndWords[code]
	if !known {
		return "", false
	}
	return code + ": " + words, true
}

func goingFrames(frames []agentwire.Frame) []goingrun.Frame {
	out := make([]goingrun.Frame, len(frames))
	for i, frame := range frames {
		out[i] = goingrun.Frame{Name: frame.Name, Data: frame.Data}
	}
	return out
}

func (a *AgentListener) end(ctx context.Context, req agentwire.EndRequest) (agentwire.EndAnswer, *apirefusal.AgentRefusal) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.EndAnswer{}, refusal
	}
	defer a.leases.drop(req.Run, req.LeaseToken)
	if req.State == agentwire.StateWaiting {
		err := goingrun.ParkPlan(ctx, a.S.Deps.Store.Pool, req.Run, req.LeaseToken, goingrun.Used{Calls: req.Used.Calls,
			WorkingMS: req.Used.WorkingMS, Tokens: req.Used.Tokens, ModelMS: req.Used.ModelMS, PaceMS: req.Used.PaceMS, ToolMS: req.Used.ToolMS})
		return agentwire.EndAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallEnd, req.Run, err)
	}
	if req.State == agentwire.StateUnfinished {
		err := goingrun.ReleaseUnfinished(a.storeContext(ctx), a.S.Deps.Store.Pool, req.Run, req.LeaseToken)
		return agentwire.EndAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallEnd, req.Run, err)
	}
	if !goingrun.Ended(req.State) {
		return agentwire.EndAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "an end names a terminal run state")
	}
	for _, offer := range req.Offers {
		if offer != agentwire.OfferContinue {
			return agentwire.EndAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "invalid end offer %q", offer)
		}
	}
	level, offers := "", req.Offers
	if goingBoundCode(req.Reason) {
		name, err := goingrun.ReadLevel(ctx, a.S.Deps.Store.Pool, req.Run)
		if err != nil {
			return agentwire.EndAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallEnd, req.Run, err)
		}
		level = name
		if !slices.Contains(offers, agentwire.OfferContinue) {
			offers = append(slices.Clip(offers), agentwire.OfferContinue)
		}
	}
	reason, known := GoingEndReason(req.Reason, level)
	if !known {
		reason = GoingEndUnknown
	}
	err := goingrun.Finish(a.storeContext(ctx), a.S.Deps.Store.Pool, req.Run, req.LeaseToken, goingrun.End{
		State: req.State, Reason: reason, Offers: offers,
		Used: goingrun.Used{Calls: req.Used.Calls, WorkingMS: req.Used.WorkingMS, Tokens: req.Used.Tokens,
			ModelMS: req.Used.ModelMS, PaceMS: req.Used.PaceMS, ToolMS: req.Used.ToolMS},
	})
	return agentwire.EndAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallEnd, req.Run, err)
}

func (s *Server) GoingWorkerError(call, run string, err error) *apirefusal.AgentRefusal {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return goingStaleLease(run)
	default:
		return s.GoingAgentFailed(call, err)
	}
}
