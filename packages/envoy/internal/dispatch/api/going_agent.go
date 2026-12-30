package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

const (
	goingClaimWait           = 25 * time.Second
	goingSignInHold          = 15 * time.Second
	goingRenewWait           = 10 * time.Second
	goingAgentFrameTime      = 10 * time.Second
	goingCallTime            = 60 * time.Second
	goingCallSlots           = 16
	goingPlannerDecisionTime = 10 * time.Second
)

type AgentListener struct {
	s            *server
	dir          string
	listener     net.Listener
	secret       []byte
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	closed       chan struct{}
	mu           sync.Mutex
	closeIn      func()
	instance     string
	slots        chan struct{}
	leaseSlots   atomic.Int64
	decisionTime time.Duration
	renewed      atomic.Int64
	health       atomic.Pointer[agentwire.Health]
	plans        bool
	leases       goingLeases
}

func (s *server) listenAgentAtItsDirectory(runtime string) (*AgentListener, error) {
	return s.listenAgentAt(runtime, false)
}

func (s *server) listenPlannerAtItsDirectory(runtime string) (*AgentListener, error) {
	return s.listenAgentAt(runtime, true)
}

func (s *server) listenAgentAt(runtime string, plans bool) (*AgentListener, error) {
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
	ctx, cancel := context.WithCancel(context.WithoutCancel(s.lifetime))
	a := &AgentListener{s: s, dir: dir, listener: listener, secret: secret, ctx: ctx,
		cancel: cancel, closed: make(chan struct{}), slots: make(chan struct{}, goingCallSlots), plans: plans}
	if plans {
		a.decisionTime = goingPlannerDecisionTime
	}
	s.agentSockets.Add(1)
	go a.accept()
	return a, nil
}

func (a *AgentListener) Path() string   { return a.listener.Addr().String() }
func (a *AgentListener) Secret() []byte { return a.secret }

func (a *AgentListener) SetCloseStandardInput(closeIn func()) {
	a.mu.Lock()
	if a.ctx.Err() != nil {
		a.mu.Unlock()
		closeIn()
		return
	}
	a.closeIn = closeIn
	a.mu.Unlock()
}

func (a *AgentListener) Stop() {
	a.cancel()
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
	_ = a.listener.Close()
	timer := c.NewTimer(by.Sub(c.Now()))
	defer timer.Stop()
	select {
	case <-a.closed:
	case <-timer.C():
		a.s.log().Warn("dispatch: agent calls did not finish before shutdown")
	}
}

func (a *AgentListener) accept() {
	defer close(a.closed)
	defer a.s.agentSockets.Add(-1)
	defer os.Remove(a.dir)
	defer a.wg.Wait()
	for {
		conn, err := a.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				a.s.log().Error("dispatch: accept agent socket", "error", err)
			}
			return
		}
		a.wg.Go(func() {
			defer conn.Close()
			closeOnStop := context.AfterFunc(a.ctx, func() { _ = conn.Close() })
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
		a.answer(conn, "", nil, goingAgentRefusal(agentwire.CodeTooLarge, "%v", err))
		return
	}
	if err != nil {
		return
	}
	var request agentwire.Request
	if err := json.Unmarshal(payload, &request); err != nil {
		a.answer(conn, "", nil, goingAgentRefusal(agentwire.CodeBadRequest, "invalid agent frame"))
		return
	}
	if subtle.ConstantTimeCompare(request.Secret, a.secret) != 1 {
		a.answer(conn, "", nil, goingAgentRefusal(agentwire.CodeUnauthorized, "the request carries no secret of this server's agent"))
		return
	}
	if request.Version != agentwire.Version {
		a.answer(conn, "", nil, goingAgentRefusal(agentwire.CodeVersion, "this server speaks %s", agentwire.Version))
		return
	}
	switch limit := agentwire.RequestLimit(request.Call); {
	case limit == 0:
		a.answer(conn, "", nil, goingAgentRefusal(agentwire.CodeBadRequest, "unknown agent call %q", request.Call))
		return
	case len(payload) > limit:
		a.answer(conn, "", nil, goingAgentRefusal(agentwire.CodeTooLarge, "request exceeds %d bytes", limit))
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	go func() {
		var probe [1]byte
		_, _ = conn.Read(probe[:])
		cancel()
	}()
	body, refusal := a.dispatch(ctx, request)
	a.answer(conn, request.Call, body, refusal)
}

func (a *AgentListener) answer(conn net.Conn, call string, body any, refusal *agentwire.Error) {
	envelope := agentwire.Answer{Error: refusal}
	if refusal == nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			envelope.Error = goingAgentRefusal(agentwire.CodeInternal, "encode the agent answer")
		} else {
			envelope.Body = encoded
		}
	}
	frame, err := json.Marshal(envelope)
	if err != nil {
		return
	}
	limit := agentwire.AnswerLimit(call)
	if len(frame) > limit {
		frame, _ = json.Marshal(agentwire.Answer{Error: goingAgentRefusal(agentwire.CodeTooLarge, "answer exceeds %d bytes", limit)})
	}
	_ = conn.SetWriteDeadline(time.Now().Add(goingAgentFrameTime))
	_ = agentwire.WriteFrame(conn, frame, limit)
}

func (a *AgentListener) dispatch(ctx context.Context, r agentwire.Request) (any, *agentwire.Error) {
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
	return nil, goingAgentRefusal(agentwire.CodeBadRequest, "unknown agent call %q", r.Call)
}

func goingAgentDecoded[T, A any](ctx context.Context, body json.RawMessage, run func(context.Context, T) (A, *agentwire.Error)) (any, *agentwire.Error) {
	var request *T
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, goingAgentRefusal(agentwire.CodeBadRequest, "invalid call body")
	}
	return run(ctx, *request)
}

func goingAgentRefusal(code, format string, args ...any) *agentwire.Error {
	return &agentwire.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func goingAgentFailed(call string, err error) *agentwire.Error {
	slog.Error("dispatch: the server could not answer an agent call", "call", call, "error", docs.LoggedFault(err))
	return goingAgentRefusal(agentwire.CodeCallFailed, "the server could not answer the agent's %s request; its log names the fault", call)
}

func goingStaleLease(run string) *agentwire.Error {
	return goingAgentRefusal(agentwire.CodeStaleLease, "this agent no longer holds the lease of run %s", run)
}

func goingRunID(run, token string) *agentwire.Error {
	id, idErr := uuid.Parse(run)
	lease, leaseErr := uuid.Parse(token)
	if idErr != nil || leaseErr != nil || id.String() != run || lease.String() != token {
		return goingAgentRefusal(agentwire.CodeBadRequest, "run and lease must be canonical UUIDs")
	}
	return nil
}

func (a *AgentListener) claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, *agentwire.Error) {
	if request.Instance == "" {
		return agentwire.ClaimAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a claim names its instance")
	}
	wait := time.NewTimer(goingClaimWait)
	defer wait.Stop()
	var held *agentwire.Error
	for {
		woken, done := a.s.goingRunEvents.wait("")
		run, err := a.claimOne(ctx, request.Instance)
		var refusal *agentwire.Error
		if errors.As(err, &refusal) && refusal.Code == agentwire.CodeSignInUnavailable {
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
				return agentwire.ClaimAnswer{}, goingAgentFailed(agentwire.CallClaim, err)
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
	if a.plans {
		take = goingrun.ClaimSteps
	}
	run, err := take(ctx, a.s.deps.Store.Pool, instance, a.leaseSlots.Load())
	if err != nil || run == nil {
		return nil, err
	}
	authority := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken}
	caller, refusal := a.authorizeCall(ctx, authority)
	if refusal != nil {
		return nil, a.finishRefusedClaim(ctx, run, refusal)
	}
	if len(run.History) != 0 && !a.plans {
		checked := make(map[string]bool)
		for i := range run.History {
			step := &run.History[i]
			if step.Kind != agentwire.StepTool {
				continue
			}
			tool, args, err := agentwire.ReadSavedCall(step.Source)
			if err != nil {
				refusal := goingAgentRefusal(agentwire.CodeCallRefused, "saved evidence has no readable source")
				return nil, a.finishRefusedClaim(ctx, run, refusal)
			}
			if goingWriteTool(tool) {
				saved, err := a.savedGoingWrite(ctx, run.ID, step.Number)
				if err != nil {
					return nil, a.finishRefusedClaim(ctx, run, goingAgentRefusal(agentwire.CodeCallFailed, "the server could not check saved write evidence"))
				}
				if !saved {
					return nil, a.finishRefusedClaim(ctx, run, goingAgentRefusal(agentwire.CodeCallRefused, "saved write evidence has no committed row"))
				}
				step.Body, step.Note = nil, "Processed an approved change"
				continue
			}
			var roster []byte
			if tool == agentwire.ReadRoster {
				const rosterNote = "Read the roster"
				if len(step.Body) == 0 {
					step.Note = rosterNote
					continue
				}
				saved, err := agentwire.ReadSavedResult(step.Body)
				if err == nil && len(saved.Body) == 0 && !saved.Shortened && !saved.Counted {
					step.Body = nil
					step.Note = rosterNote
					continue
				}
				if err != nil || saved.Cut || saved.Shortened {
					refusal := goingAgentRefusal(agentwire.CodeCallRefused, "saved roster evidence is incomplete or unreadable")
					return nil, a.finishRefusedClaim(ctx, run, refusal)
				}
				roster = saved.Body
			}
			if saved, err := agentwire.ReadSavedResult(step.Body); err == nil && saved.Status/100 != 2 {
				continue
			}
			if refusal := a.checkSavedRead(ctx, caller, run.ID, tool, args, roster, checked); refusal != nil {
				return nil, a.finishRefusedClaim(ctx, run, refusal)
			}
		}
		if _, refusal := a.authorizeCall(ctx, authority); refusal != nil {
			return nil, a.finishRefusedClaim(ctx, run, refusal)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, a.finishRefusedClaim(ctx, run, goingAgentFailed(agentwire.CallClaim, err))
	}
	rows, err := a.pendingGoingRows(ctx, caller, run.ID)
	if err != nil {
		var refusal *agentwire.Error
		switch {
		case errors.Is(err, identity.ErrSignInUnavailable):
			refusal = goingAgentRefusal(agentwire.CodeSignInUnavailable, "the server could not confirm the reviewer's sign-in")
		case goingApprovalDenied(err):
			refusal = goingAgentRefusal(agentwire.CodeCallRefused, "the approved plan is no longer available to its owner")
		default:
			refusal = goingAgentRefusal(agentwire.CodeCallFailed, "the server could not check the approved plan")
		}
		return nil, a.finishRefusedClaim(ctx, run, refusal)
	}
	if _, refusal := a.authorizeCall(ctx, authority); refusal != nil {
		return nil, a.finishRefusedClaim(ctx, run, refusal)
	}
	claimed := &agentwire.ClaimedRun{ID: run.ID, Conversation: run.Conversation, Words: run.Words,
		Kind: run.Kind, Level: run.Level, Mode: run.Mode, Shape: run.Shape, Decider: a.s.deps.Decider != nil,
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
	if a.plans && len(rows) == 0 {
		lease, err := a.planningContext(ctx, run, caller, claimed)
		if err != nil {
			return nil, a.finishRefusedClaim(ctx, run, goingAgentFailed(agentwire.CallClaim, err))
		}
		a.holdLease(run.ID, lease)
	}
	return claimed, nil
}

func (a *AgentListener) finishRefusedClaim(ctx context.Context, run *goingrun.Claimed, refusal *agentwire.Error) *agentwire.Error {
	if refusal.Code == agentwire.CodeStaleLease {
		return refusal
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), goingClaimWait)
	defer cancel()
	pool := a.s.deps.Store.Pool
	var err error
	switch refusal.Code {
	case agentwire.CodeGrantEnded:
		reason, known := goingEndReason(refusal.Reason, "")
		if !known {
			reason, _ = goingEndReason(refusal.Code, "")
		}
		err = goingrun.Finish(a.storeContext(ctx), pool, run.ID, run.LeaseToken, goingrun.End{State: agentwire.StateStopped, Reason: reason})
	case agentwire.CodeCallRefused:
		reason, _ := goingEndReason(refusal.Code, "")
		err = goingrun.Finish(a.storeContext(ctx), pool, run.ID, run.LeaseToken, goingrun.End{State: agentwire.StateFailed, Reason: reason})
	case agentwire.CodeSignInUnavailable:
		err = goingrun.HoldClaim(ctx, pool, run.ID, run.LeaseToken, goingSignInHold)
	default:
		err = goingrun.ReleaseClaim(ctx, pool, run.ID, run.LeaseToken)
	}
	if err != nil {
		return goingWorkerError(agentwire.CallClaim, run.ID, err)
	}
	return refusal
}

func (a *AgentListener) storeContext(ctx context.Context) context.Context {
	return goingrun.WithRecordLogger(ctx, a.s.log(), a.s.deps.BuildCommit)
}

func (a *AgentListener) step(ctx context.Context, req agentwire.StepRequest) (agentwire.StepAnswer, *agentwire.Error) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.StepAnswer{}, refusal
	}
	if req.Step < 1 || req.Kind == "" || !json.Valid(req.Body) || !goingFramesValid(req.Frames) {
		return agentwire.StepAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a step needs a positive number, a kind, a JSON body and valid frames")
	}
	if req.Kind == agentwire.StepModel && a.plans {
		if lease := a.leases.of(req.Run, req.LeaseToken); lease != nil {
			body, err := lease.sources.take()
			if err != nil {
				return agentwire.StepAnswer{}, goingWorkerError(agentwire.CallStep, req.Run, err)
			}
			req.Body = body
		}
	}
	if req.Kind == agentwire.StepPerson || req.Kind == agentwire.StepReview {
		return agentwire.StepAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "only the server records plan reviews")
	}
	var whole *string
	if len(req.Whole) != 0 {
		text := string(req.Whole)
		whole = &text
	}
	step := goingrun.NewStep{Number: req.Step, Kind: req.Kind, Body: req.Body, Note: req.Note, Whole: whole, Frames: goingFrames(req.Frames)}
	if slices.ContainsFunc(req.Frames, func(f agentwire.Frame) bool { return f.Name == goingReplyFrame }) {
		caller, refusal := a.authorizeCall(ctx, agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken})
		if refusal != nil {
			return agentwire.StepAnswer{}, refusal
		}
		viewer, err := a.s.viewerOf(ctx, goingVisibilityActor(caller.actor))
		if err != nil {
			return agentwire.StepAnswer{}, goingWorkerError(agentwire.CallStep, req.Run, err)
		}
		step.PrepareFrames = func(ctx context.Context, tx pgx.Tx, frames []goingrun.Frame) error {
			return goingKeepLinkWords(ctx, tx, req.Run, caller.actor, viewer, frames)
		}
	}
	seq, err := goingrun.Step(ctx, a.s.deps.Store.Pool, req.Run, req.LeaseToken, step)
	return agentwire.StepAnswer{Sequence: seq}, goingWorkerError(agentwire.CallStep, req.Run, err)
}

func (a *AgentListener) frames(ctx context.Context, req agentwire.FramesRequest) (agentwire.FramesAnswer, *agentwire.Error) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.FramesAnswer{}, refusal
	}
	if len(req.Frames) == 0 || !goingFramesValid(req.Frames) {
		return agentwire.FramesAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a frames call needs valid frames")
	}
	if _, refusal := a.authorizeCall(ctx, agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken}); refusal != nil {
		return agentwire.FramesAnswer{}, refusal
	}
	seq, err := goingrun.Append(ctx, a.s.deps.Store.Pool, req.Run, req.LeaseToken, goingFrames(req.Frames))
	return agentwire.FramesAnswer{Sequence: seq}, goingWorkerError(agentwire.CallFrames, req.Run, err)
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

func goingBoundCode(code string) bool {
	return code == agentwire.CodeCallBudget || code == goingOutputTokens || code == goingModelCallTime
}

var goingEndWords = map[string]string{
	agentwire.CodeCallFailed:       "the agent could not finish this run",
	agentwire.CodeCallRefused:      "Dispatch refused a call this run made",
	agentwire.CodeGrantEnded:       "this run no longer holds the credential it acts with",
	agentwire.CodeWriteNotApproved: "a change this run would write is no longer approved",
	goingModelCallTime:             "the model did not answer in time",
	goingModelRefused:              "the model refused to plan this change",
	goingModelContentFilter:        "the model's content filter stopped this change",
	goingModelFailed:               "the model call failed",
	goingAgentKilled:               "the work on this run stopped",
}

func goingEndReason(code, level string) (string, bool) {
	if _, known := goingrun.Levels[level]; !known {
		level = "standard"
	}
	bound := goingrun.LevelOf(level)
	switch code {
	case "":
		return "", true
	case goingGrantSessionEnded, goingGrantSignInExpired, goingGrantTokenRevoked, goingGrantTokenExpired, goingGrantMembershipEnded,
		goingGrantSourceLost:
		return goingGrantEnded{Reason: code}.Error(), true
	case agentwire.CodeCallBudget:
		return fmt.Sprintf("%s: this run made the %d model calls a %s run may; %s", code, bound.Calls, level, goingBoundContinue), true
	case goingOutputTokens:
		return fmt.Sprintf("%s: a model call of this run wrote the %d tokens a call of a %s run may; %s", code, bound.OutputTokens, level, goingBoundContinue), true
	case goingModelCallTime:
		return fmt.Sprintf("%s: %s; %s", code, goingEndWords[code], goingBoundContinue), true
	}
	words, known := goingEndWords[code]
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

func (a *AgentListener) end(ctx context.Context, req agentwire.EndRequest) (agentwire.EndAnswer, *agentwire.Error) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.EndAnswer{}, refusal
	}
	defer a.leases.drop(req.Run, req.LeaseToken)
	if req.State == agentwire.StateWaiting {
		err := goingrun.ParkPlan(ctx, a.s.deps.Store.Pool, req.Run, req.LeaseToken, goingrun.Used{Calls: req.Used.Calls,
			WorkingMS: req.Used.WorkingMS, Tokens: req.Used.Tokens, ModelMS: req.Used.ModelMS, PaceMS: req.Used.PaceMS, ToolMS: req.Used.ToolMS})
		return agentwire.EndAnswer{}, goingWorkerError(agentwire.CallEnd, req.Run, err)
	}
	if req.State == agentwire.StateUnfinished {
		err := goingrun.ReleaseUnfinished(a.storeContext(ctx), a.s.deps.Store.Pool, req.Run, req.LeaseToken)
		return agentwire.EndAnswer{}, goingWorkerError(agentwire.CallEnd, req.Run, err)
	}
	if !goingrun.Ended(req.State) {
		return agentwire.EndAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "an end names a terminal run state")
	}
	for _, offer := range req.Offers {
		if offer != agentwire.OfferContinue {
			return agentwire.EndAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "invalid end offer %q", offer)
		}
	}
	level, offers := "", req.Offers
	if goingBoundCode(req.Reason) {
		name, err := goingrun.ReadLevel(ctx, a.s.deps.Store.Pool, req.Run)
		if err != nil {
			return agentwire.EndAnswer{}, goingWorkerError(agentwire.CallEnd, req.Run, err)
		}
		level = name
		if !slices.Contains(offers, agentwire.OfferContinue) {
			offers = append(slices.Clip(offers), agentwire.OfferContinue)
		}
	}
	reason, known := goingEndReason(req.Reason, level)
	if !known {
		return agentwire.EndAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "an end names a reason Dispatch writes, or none")
	}
	err := goingrun.Finish(a.storeContext(ctx), a.s.deps.Store.Pool, req.Run, req.LeaseToken, goingrun.End{
		State: req.State, Reason: reason, Offers: offers,
		Used: goingrun.Used{Calls: req.Used.Calls, WorkingMS: req.Used.WorkingMS, Tokens: req.Used.Tokens,
			ModelMS: req.Used.ModelMS, PaceMS: req.Used.PaceMS, ToolMS: req.Used.ToolMS},
	})
	return agentwire.EndAnswer{}, goingWorkerError(agentwire.CallEnd, req.Run, err)
}

func goingWorkerError(call, run string, err error) *agentwire.Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return goingStaleLease(run)
	default:
		return goingAgentFailed(call, err)
	}
}
