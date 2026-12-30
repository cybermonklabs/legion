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
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

const (
	goingClaimWait      = 25 * time.Second
	goingRenewWait      = 10 * time.Second
	goingAgentFrameTime = 10 * time.Second
	goingCallTime       = 60 * time.Second
	goingCallSlots      = 16
)

type AgentListener struct {
	s          *server
	dir        string
	listener   net.Listener
	secret     []byte
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	closed     chan struct{}
	mu         sync.Mutex
	closeIn    func()
	instance   string
	slots      chan struct{}
	leaseSlots atomic.Int64
	renewed    atomic.Int64
	health     atomic.Pointer[agentwire.Health]
}

func (s *server) listenAgentAtItsDirectory(runtime string) (*AgentListener, error) {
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
		cancel: cancel, closed: make(chan struct{}), slots: make(chan struct{}, goingCallSlots)}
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
	defer os.Remove(a.dir)
	defer a.wg.Wait()
	for {
		conn, err := a.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				a.s.log().Error("dispatch: accept agent socket", apirefusal.LogFields(err)...)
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
		a.answer(conn, "", nil, goingAgentRefusal(apicode.AgentTooLarge, "%s", large.Error()))
		return
	}
	if err != nil {
		return
	}
	var request agentwire.Request
	if err := json.Unmarshal(payload, &request); err != nil {
		a.answer(conn, "", nil, goingAgentRefusal(apicode.AgentBadRequest, "invalid agent frame"))
		return
	}
	if subtle.ConstantTimeCompare(request.Secret, a.secret) != 1 {
		a.answer(conn, "", nil, goingAgentRefusal(apicode.Unauthorized, "the request carries no secret of this server's agent"))
		return
	}
	if request.Version != agentwire.Version {
		a.answer(conn, "", nil, goingAgentRefusal(apicode.AgentVersionUnsupported, "this server speaks %s", agentwire.Version))
		return
	}
	switch limit := agentwire.RequestLimit(request.Call); {
	case limit == 0:
		a.answer(conn, "", nil, goingAgentRefusal(apicode.AgentBadRequest, "unknown agent call %q", request.Call))
		return
	case len(payload) > limit:
		a.answer(conn, "", nil, goingAgentRefusal(apicode.AgentTooLarge, "request exceeds %d bytes", limit))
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
	return nil, goingAgentRefusal(apicode.AgentBadRequest, "unknown agent call %q", r.Call)
}

func goingAgentDecoded[T, A any](ctx context.Context, body json.RawMessage, run func(context.Context, T) (A, *apirefusal.AgentRefusal)) (any, *apirefusal.AgentRefusal) {
	var request *T
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, goingAgentRefusal(apicode.AgentBadRequest, "invalid call body")
	}
	return run(ctx, *request)
}

func goingAgentRefusal(code apicode.Code, format string, args ...any) *apirefusal.AgentRefusal {
	return apirefusal.AgentError(code, fmt.Sprintf(format, args...), "")
}

func (s *server) goingAgentFailed(call string, err error) *apirefusal.AgentRefusal {
	s.log().Error("dispatch: agent request failed",
		append([]any{"code", apicode.AgentCallFailed.FrameName(), "operation", call}, apirefusal.LogFields(err)...)...)
	return goingAgentRefusal(apicode.AgentCallFailed, "the server could not complete the agent request")
}

func goingStaleLease(run string) *apirefusal.AgentRefusal {
	return goingAgentRefusal(apicode.AgentStaleLease, "this agent no longer holds the lease of run %s", run)
}

func goingRunID(run, token string) *apirefusal.AgentRefusal {
	id, idErr := uuid.Parse(run)
	lease, leaseErr := uuid.Parse(token)
	if idErr != nil || leaseErr != nil || id.String() != run || lease.String() != token {
		return goingAgentRefusal(apicode.AgentBadRequest, "run and lease must be canonical UUIDs")
	}
	return nil
}

func (a *AgentListener) claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, *apirefusal.AgentRefusal) {
	if request.Instance == "" {
		return agentwire.ClaimAnswer{}, goingAgentRefusal(apicode.AgentBadRequest, "a claim names its instance")
	}
	wait := time.NewTimer(goingClaimWait)
	defer wait.Stop()
	for {
		woken, done := a.s.goingRunEvents.wait("")
		run, err := a.claimOne(ctx, request.Instance)
		if run != nil || err != nil {
			done()
			if err != nil {
				var refusal *apirefusal.AgentRefusal
				if errors.As(err, &refusal) {
					return agentwire.ClaimAnswer{}, refusal
				}
				return agentwire.ClaimAnswer{}, a.s.goingAgentFailed(agentwire.CallClaim, err)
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
	run, err := goingrun.Claim(ctx, a.s.deps.Store.Pool, instance, a.leaseSlots.Load())
	if err != nil || run == nil {
		return nil, err
	}
	authority := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken}
	caller, refusal := a.authorizeCall(ctx, authority)
	if refusal != nil {
		return nil, a.finishRefusedClaim(ctx, run, refusal)
	}
	if len(run.History) != 0 {
		checked := make(map[string]bool)
		for i := range run.History {
			step := &run.History[i]
			if step.Kind != agentwire.StepTool {
				continue
			}
			tool, args, err := agentwire.ReadSavedCall(step.Source)
			if err != nil {
				refusal := goingAgentRefusal(apicode.AgentCallRefused, "saved evidence has no readable source")
				return nil, a.finishRefusedClaim(ctx, run, refusal)
			}
			if goingWriteTool(tool) {
				saved, err := a.savedGoingWrite(ctx, run.ID, step.Number)
				if err != nil {
					return nil, a.finishRefusedClaim(ctx, run, goingAgentRefusal(apicode.AgentCallFailed, "the server could not check saved write evidence"))
				}
				if !saved {
					return nil, a.finishRefusedClaim(ctx, run, goingAgentRefusal(apicode.AgentCallRefused, "saved write evidence has no committed row"))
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
					refusal := goingAgentRefusal(apicode.AgentCallRefused, "saved roster evidence is incomplete or unreadable")
					return nil, a.finishRefusedClaim(ctx, run, refusal)
				}
				roster = saved.Body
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
		return nil, a.finishRefusedClaim(ctx, run, a.s.goingAgentFailed(agentwire.CallClaim, err))
	}
	rows, err := a.pendingGoingRows(ctx, caller, run.ID)
	if err != nil {
		var refusal *apirefusal.AgentRefusal
		switch {
		case errors.Is(err, identity.ErrSignInUnavailable):
			refusal = goingAgentRefusal(apicode.AgentSignInUnavailable, "the server could not confirm the reviewer's sign-in")
		case goingApprovalDenied(err):
			refusal = goingAgentRefusal(apicode.AgentCallRefused, "the approved plan is no longer available to its owner")
		default:
			refusal = goingAgentRefusal(apicode.AgentCallFailed, "the server could not check the approved plan")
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
	return claimed, nil
}

func (a *AgentListener) finishRefusedClaim(ctx context.Context, run *goingrun.Claimed, refusal *apirefusal.AgentRefusal) *apirefusal.AgentRefusal {
	code := agentFrameCodes[refusal.Code]
	if code == apicode.AgentStaleLease {
		return refusal
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), goingClaimWait)
	defer cancel()
	pool := a.s.deps.Store.Pool
	var err error
	switch code {
	case apicode.AgentGrantEnded:
		reason := refusal.Reason
		if reason == "" {
			reason = refusal.Code
		}
		err = goingrun.Finish(a.storeContext(ctx), pool, run.ID, run.LeaseToken, goingrun.End{State: agentwire.StateStopped, Reason: reason})
	case apicode.AgentCallRefused:
		err = goingrun.Finish(a.storeContext(ctx), pool, run.ID, run.LeaseToken, goingrun.End{State: agentwire.StateFailed, Reason: refusal.Code})
	default:
		err = goingrun.ReleaseClaim(ctx, pool, run.ID, run.LeaseToken)
	}
	if err != nil {
		return a.s.goingWorkerError(agentwire.CallClaim, run.ID, err)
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
	return goingrun.WithRecordLogger(ctx, a.s.log(), a.s.deps.BuildCommit)
}

func (a *AgentListener) step(ctx context.Context, req agentwire.StepRequest) (agentwire.StepAnswer, *apirefusal.AgentRefusal) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.StepAnswer{}, refusal
	}
	if req.Step < 1 || req.Kind == "" || !json.Valid(req.Body) || !goingFramesValid(req.Frames) {
		return agentwire.StepAnswer{}, goingAgentRefusal(apicode.AgentBadRequest, "a step needs a positive number, a kind, a JSON body and valid frames")
	}
	if req.Kind == agentwire.StepPerson || req.Kind == agentwire.StepReview {
		return agentwire.StepAnswer{}, goingAgentRefusal(apicode.AgentBadRequest, "only the server records plan reviews")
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
			return agentwire.StepAnswer{}, a.s.goingWorkerError(agentwire.CallStep, req.Run, err)
		}
		step.PrepareFrames = func(ctx context.Context, tx pgx.Tx, frames []goingrun.Frame) error {
			return goingKeepLinkWords(ctx, tx, req.Run, caller.actor, viewer, frames)
		}
	}
	seq, err := goingrun.Step(ctx, a.s.deps.Store.Pool, req.Run, req.LeaseToken, step)
	return agentwire.StepAnswer{Sequence: seq}, a.s.goingWorkerError(agentwire.CallStep, req.Run, err)
}

func (a *AgentListener) frames(ctx context.Context, req agentwire.FramesRequest) (agentwire.FramesAnswer, *apirefusal.AgentRefusal) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.FramesAnswer{}, refusal
	}
	if len(req.Frames) == 0 || !goingFramesValid(req.Frames) {
		return agentwire.FramesAnswer{}, goingAgentRefusal(apicode.AgentBadRequest, "a frames call needs valid frames")
	}
	seq, err := goingrun.Append(ctx, a.s.deps.Store.Pool, req.Run, req.LeaseToken, goingFrames(req.Frames))
	return agentwire.FramesAnswer{Sequence: seq}, a.s.goingWorkerError(agentwire.CallFrames, req.Run, err)
}

func goingFramesValid(frames []agentwire.Frame) bool {
	for _, frame := range frames {
		if frame.Name == "" || !json.Valid(frame.Data) {
			return false
		}
	}
	return true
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
	if req.State == agentwire.StateWaiting {
		err := goingrun.ParkPlan(ctx, a.s.deps.Store.Pool, req.Run, req.LeaseToken)
		return agentwire.EndAnswer{}, a.s.goingWorkerError(agentwire.CallEnd, req.Run, err)
	}
	if !goingrun.Ended(req.State) {
		return agentwire.EndAnswer{}, goingAgentRefusal(apicode.AgentBadRequest, "an end names a terminal run state")
	}
	for _, offer := range req.Offers {
		if offer != agentwire.OfferContinue {
			return agentwire.EndAnswer{}, goingAgentRefusal(apicode.AgentBadRequest, "invalid end offer %q", offer)
		}
	}
	err := goingrun.Finish(a.storeContext(ctx), a.s.deps.Store.Pool, req.Run, req.LeaseToken, goingrun.End{
		State: req.State, Reason: req.Reason, Offers: req.Offers,
		Used: goingrun.Used{Calls: req.Used.Calls, WorkingMS: req.Used.WorkingMS, Tokens: req.Used.Tokens,
			ModelMS: req.Used.ModelMS, PaceMS: req.Used.PaceMS, ToolMS: req.Used.ToolMS},
	})
	return agentwire.EndAnswer{}, a.s.goingWorkerError(agentwire.CallEnd, req.Run, err)
}

func (s *server) goingWorkerError(call, run string, err error) *apirefusal.AgentRefusal {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		return goingStaleLease(run)
	default:
		return s.goingAgentFailed(call, err)
	}
}
