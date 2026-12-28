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
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	goingClaimWait            = 25 * time.Second
	goingRenewWait            = 10 * time.Second
	goingAgentFrameTime       = 10 * time.Second
	goingCallTime             = 60 * time.Second
	goingCallSlots            = 16
	goingUnauthenticatedReads = 16
)

type AgentListener struct {
	s          *server
	dir        string
	listener   net.Listener
	secret     []byte
	private    *privateWorker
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
	if a.dir != "" {
		defer os.Remove(a.dir)
	}
	defer a.wg.Wait()
	admissions := make(chan struct{}, goingUnauthenticatedReads)
	for {
		conn, err := a.listener.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				a.s.log().Error("dispatch: accept agent socket", "error", err)
			}
			return
		}
		select {
		case admissions <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		a.wg.Go(func() {
			defer conn.Close()
			closeOnStop := context.AfterFunc(a.ctx, func() { _ = conn.Close() })
			defer closeOnStop()
			a.serve(conn, admissions)
		})
	}
}

func (a *AgentListener) serve(conn net.Conn, admissions chan struct{}) {
	defer func() {
		if admissions != nil {
			<-admissions
		}
	}()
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
	_ = conn.SetReadDeadline(time.Time{})
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	go func() {
		var probe [1]byte
		_, _ = conn.Read(probe[:])
		cancel()
	}()
	var authenticated bool
	if a.private == nil {
		authenticated = subtle.ConstantTimeCompare(request.Secret, a.secret) == 1
	} else {
		verify, stop := context.WithTimeout(ctx, goingAgentFrameTime)
		authenticated = a.private.verify(verify, string(request.Secret))
		stop()
	}
	if !authenticated {
		a.answer(conn, "", nil, goingAgentRefusal(agentwire.CodeUnauthorized, "the worker credential is not valid"))
		return
	}
	request.Secret = nil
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
	<-admissions
	admissions = nil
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

func (a *AgentListener) dispatch(ctx context.Context, r agentwire.Request) (body any, refusal *agentwire.Error) {
	defer func() {
		if recover() != nil {
			a.s.log().Error("dispatch: command-bar socket request panicked", "call", r.Call, "stack", string(debug.Stack()))
			body = nil
			refusal = goingAgentRefusal(agentwire.CodeCallPanicked, "the server recovered a panic while running the call")
		}
	}()
	switch r.Call {
	case agentwire.CallHello:
		return goingAgentDecoded(ctx, r.Body, a.hello)
	case agentwire.CallClaim:
		return goingAgentDecoded(ctx, r.Body, a.claim)
	case agentwire.CallChat:
		return goingAgentDecoded(ctx, r.Body, a.chat)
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
	return goingAgentRefusal(agentwire.CodeCallFailed, "%s: %v", call, err)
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
	var done func()
	defer func() {
		if done != nil {
			done()
		}
	}()
	for {
		var woken <-chan struct{}
		woken, done = a.s.goingRunEvents.wait("")
		run, err := a.claimOne(ctx, request.Instance)
		if run != nil || err != nil {
			if err != nil {
				var refusal *agentwire.Error
				if errors.As(err, &refusal) {
					return agentwire.ClaimAnswer{}, refusal
				}
				return agentwire.ClaimAnswer{}, goingAgentFailed(agentwire.CallClaim, err)
			}
			return agentwire.ClaimAnswer{Run: run}, nil
		}
		select {
		case <-woken:
			done()
			done = nil
		case <-wait.C:
			return agentwire.ClaimAnswer{}, nil
		case <-ctx.Done():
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
				refusal := goingAgentRefusal(agentwire.CodeCallRefused, "saved evidence has no readable source")
				return nil, a.finishRefusedClaim(ctx, run, refusal)
			}
			if goingWriteTool(tool) {
				saved, err := savedGoingWrite(ctx, a.s.deps.Store.Pool, run.ID, step.Number)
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
	rows, hasPlan, err := a.pendingGoingRows(ctx, caller, run.ID)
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
	if run.Continues != nil {
		turns, refusal := a.priorWorkerTurns(ctx, run, caller)
		if refusal != nil {
			return nil, a.finishRefusedClaim(ctx, run, refusal)
		}
		if _, refusal := a.authorizeCall(ctx, authority); refusal != nil {
			return nil, a.finishRefusedClaim(ctx, run, refusal)
		}
		claimed.Turns = turns
	}
	if a.private != nil && claimed.Line == agentwire.LineDo {
		claimed.HasPlan = hasPlan
	}
	if a.private != nil && (claimed.Line == agentwire.LineDo || claimed.Line == agentwire.LineAsk) && !hasPlan && caller.hasGoingSignIn() {
		page, refusal := a.plannerPage(ctx, authority, caller)
		if refusal != nil {
			switch refusal.Code {
			case agentwire.CodeGrantEnded, agentwire.CodeCallRefused, agentwire.CodeStaleLease:
				return nil, refusal
			}
			return nil, a.finishRefusedClaim(ctx, run, refusal)
		}
		claimed.Context = page
		caller, refusal = a.authorizeCall(ctx, authority)
		if refusal != nil {
			return nil, a.finishRefusedClaim(ctx, run, refusal)
		}
		if !caller.hasGoingSignIn() {
			return nil, a.finishRefusedClaim(ctx, run, goingAgentRefusal(agentwire.CodeGrantEnded, "the run no longer has a sign-in"))
		}
		if claimed.Line == agentwire.LineDo {
			claimed.ActingLogin = model.CanonicalLogin(caller.actor.ID)
		}
	}
	disclosesHistory := slices.ContainsFunc(claimed.History, func(step agentwire.SavedStep) bool {
		switch step.Kind {
		case agentwire.StepTool:
			return len(step.Body) != 0 || step.Note != "Read the roster"
		case agentwire.StepModel:
			return step.Note != "" || !emptyWorkerModelBody(step.Body)
		default:
			return true
		}
	})
	if hasPlan || len(claimed.Turns) != 0 || len(claimed.Context) != 0 || disclosesHistory || a.private != nil && len(claimed.History) != 0 {
		err := goingrun.WithLeasedPublication(a.workerReleaseContext(ctx, run.ID), a.s.deps.Store.Pool, run.ID, run.LeaseToken, func(tx pgx.Tx) error {
			current, refusal := a.authorizeCallOn(ctx, tx, authority, true)
			if refusal != nil {
				return a.markDeniedPublication(refusal)
			}
			if len(claimed.Turns) != 0 {
				turns, err := a.carryPriorWorkerSources(ctx, tx, current, run.ID, claimed.Turns)
				if err != nil {
					return a.markDeniedPublication(err)
				}
				claimed.Turns = turns
			}
			if err := confirmReleasedWorkerSources(ctx, tx, current, run.ID); err != nil {
				return a.markDeniedPublication(err)
			}
			return goingrun.LockLease(ctx, tx, run.ID, run.LeaseToken)
		})
		if err != nil {
			refusal := goingWorkerError(agentwire.CallClaim, run.ID, err)
			if a.private == nil {
				return nil, a.finishRefusedClaim(ctx, run, refusal)
			}
			return nil, refusal
		}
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
	if end, denied := workerRefusalEnd(refusal); denied {
		err = goingrun.Finish(a.storeContext(ctx), pool, run.ID, run.LeaseToken, end, nil)
	} else {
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

func emptyWorkerModelBody(body json.RawMessage) bool {
	return len(body) == 0 || bytes.Equal(bytes.TrimSpace(body), []byte("{}"))
}

func (a *AgentListener) step(ctx context.Context, req agentwire.StepRequest) (agentwire.StepAnswer, *agentwire.Error) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.StepAnswer{}, refusal
	}
	if req.Step < 1 || req.Kind == "" || !json.Valid(req.Body) || !goingFramesValid(req.Frames) {
		return agentwire.StepAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a step needs a positive number, a kind, a JSON body and valid frames")
	}
	if req.Kind == agentwire.StepPerson || req.Kind == agentwire.StepReview {
		return agentwire.StepAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "only the server records plan reviews")
	}
	var reply, block bool
	for _, frame := range req.Frames {
		switch frame.Name {
		case goingReplyFrame:
			reply = true
		case goingBlockFrame:
			block = true
		}
	}
	var prose struct {
		Used *agentwire.Budget `json:"sourced_prose_used"`
	}
	modelReply := reply && req.Kind == agentwire.StepModel
	proseReply := modelReply && json.Unmarshal(req.Body, &prose) == nil && prose.Used != nil
	saved := block || a.private != nil && reply || proseReply
	if saved && a.private == nil {
		if refusal := a.verifyWorkerEvidence(ctx, req.Run, req.LeaseToken); refusal != nil {
			return agentwire.StepAnswer{}, refusal
		}
	}
	var whole *string
	if len(req.Whole) != 0 {
		text := string(req.Whole)
		whole = &text
	}
	step := goingrun.NewStep{Number: req.Step, Kind: req.Kind, Body: req.Body, Note: req.Note, Whole: whole, Frames: goingFrames(req.Frames),
		Confirm: a.workerPublicationConfirmEvidence(req.Run, req.LeaseToken, saved)}
	if a.private == nil && req.Kind == agentwire.StepModel && req.Note == "" && len(req.Whole) == 0 &&
		len(req.Frames) == 0 && emptyWorkerModelBody(req.Body) {
		step.Confirm = func(ctx context.Context, tx pgx.Tx) error {
			if _, refusal := a.authorizeCallOn(ctx, tx, agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken}, true); refusal != nil {
				return markDeniedWorkerPublication(refusal)
			}
			if _, refusal := holdGoingCookie(ctx, tx, req.Run); refusal != nil {
				return markDeniedWorkerPublication(refusal)
			}
			return nil
		}
	}
	if reply {
		caller, refusal := a.authorizeWorker(ctx, agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken})
		if refusal != nil {
			return agentwire.StepAnswer{}, refusal
		}
		step.PrepareFrames = func(ctx context.Context, tx pgx.Tx, frames []goingrun.Frame) error {
			return goingKeepLinkWords(ctx, tx, req.Run, goingReadCaller(caller).actor, frames)
		}
		var stepKind struct {
			Clarification bool `json:"clarification"`
		}
		if a.private != nil && modelReply && json.Unmarshal(req.Body, &stepKind) == nil && stepKind.Clarification {
			confirmSources := step.Confirm
			var expires *time.Time
			step.Confirm = func(ctx context.Context, tx pgx.Tx) error {
				if err := confirmSources(ctx, tx); err != nil {
					return err
				}
				authority := agentwire.CallRequest{Run: req.Run, LeaseToken: req.LeaseToken}
				current, refusal := a.authorizeCallOn(ctx, tx, authority, true)
				if refusal != nil {
					return a.markDeniedPublication(refusal)
				}
				deadline, refusal := holdPlannerSignIn(ctx, tx, req.Run, current)
				if refusal != nil {
					return a.markDeniedPublication(refusal)
				}
				expires = deadline
				return nil
			}
			step.CheckExpiry = func() error {
				if expires != nil {
					if refusal := goingCookieExpiry(expires); refusal != nil {
						return a.markDeniedPublication(refusal)
					}
				}
				return nil
			}
		}
	}
	seq, err := goingrun.Step(a.workerReleaseContext(ctx, req.Run), a.s.deps.Store.Pool, req.Run, req.LeaseToken, step)
	return agentwire.StepAnswer{Sequence: seq}, goingWorkerError(agentwire.CallStep, req.Run, err)
}

func (a *AgentListener) frames(ctx context.Context, req agentwire.FramesRequest) (agentwire.FramesAnswer, *agentwire.Error) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.FramesAnswer{}, refusal
	}
	if len(req.Frames) == 0 || !goingFramesValid(req.Frames) {
		return agentwire.FramesAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a frames call needs valid frames")
	}
	saved := slices.ContainsFunc(req.Frames, func(f agentwire.Frame) bool {
		return f.Name == goingBlockFrame || isWorkerDraft(f)
	})
	if saved && a.private == nil {
		if refusal := a.verifyWorkerEvidence(ctx, req.Run, req.LeaseToken); refusal != nil {
			return agentwire.FramesAnswer{}, refusal
		}
	}
	seq, err := goingrun.Append(a.workerReleaseContext(ctx, req.Run), a.s.deps.Store.Pool, req.Run, req.LeaseToken, goingFrames(req.Frames),
		a.workerPublicationConfirmEvidence(req.Run, req.LeaseToken, saved))
	return agentwire.FramesAnswer{Sequence: seq}, goingWorkerError(agentwire.CallFrames, req.Run, err)
}

func isWorkerDraft(frame agentwire.Frame) bool {
	var data struct{ Kind string }
	return frame.Name == "call" && json.Unmarshal(frame.Data, &data) == nil && data.Kind == "model"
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

func (a *AgentListener) end(ctx context.Context, req agentwire.EndRequest) (agentwire.EndAnswer, *agentwire.Error) {
	if refusal := goingRunID(req.Run, req.LeaseToken); refusal != nil {
		return agentwire.EndAnswer{}, refusal
	}
	if a.private != nil && req.State == agentwire.StateDone {
		var awaiting bool
		if err := a.s.deps.Store.Pool.QueryRow(ctx, `select exists (
			select from going_plans p join going_runs r on r.id=p.run_id
			where p.run_id=$1::uuid and r.lease_token=$2::uuid and r.mode='auto_review' and p.state='waiting'
		)`, req.Run, req.LeaseToken).Scan(&awaiting); err != nil {
			return agentwire.EndAnswer{}, goingWorkerError(agentwire.CallEnd, req.Run, err)
		}
		if awaiting {
			req.State = agentwire.StateWaiting
		}
	}
	if req.State == agentwire.StateWaiting {
		err := goingrun.ParkPlan(a.workerReleaseContext(ctx, req.Run), a.s.deps.Store.Pool, req.Run, req.LeaseToken, a.workerPublicationConfirm(req.Run, req.LeaseToken))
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
	err := goingrun.Finish(a.workerReleaseContext(ctx, req.Run), a.s.deps.Store.Pool, req.Run, req.LeaseToken, goingrun.End{
		State: req.State, Reason: req.Reason, Offers: req.Offers,
		Used: goingrun.Used{Calls: req.Used.Calls, WorkingMS: req.Used.WorkingMS, Tokens: req.Used.Tokens,
			ModelMS: req.Used.ModelMS, PaceMS: req.Used.PaceMS, ToolMS: req.Used.ToolMS},
	}, a.workerPublicationConfirm(req.Run, req.LeaseToken))
	return agentwire.EndAnswer{}, goingWorkerError(agentwire.CallEnd, req.Run, err)
}

func workerRefusalEnd(refusal *agentwire.Error) (goingrun.End, bool) {
	switch refusal.Code {
	case agentwire.CodeGrantEnded:
		reason := refusal.Reason
		if reason == "" {
			reason = refusal.Code
		}
		return goingrun.End{State: agentwire.StateStopped, Reason: reason}, true
	case agentwire.CodeCallRefused:
		return goingrun.End{State: agentwire.StateFailed, Reason: refusal.Code}, true
	default:
		return goingrun.End{}, false
	}
}

func (a *AgentListener) markDeniedPublication(err error) error {
	if a.private == nil {
		return err
	}
	return markDeniedWorkerPublication(err)
}

func markDeniedWorkerPublication(err error) error {
	var refusal *agentwire.Error
	if errors.As(err, &refusal) {
		if end, denied := workerRefusalEnd(refusal); denied {
			return goingrun.RefusePublication(refusal, end)
		}
	}
	return err
}

func goingWorkerError(call, run string, err error) *agentwire.Error {
	var refusal *agentwire.Error
	switch {
	case err == nil:
		return nil
	// A confirmation that runs inside the writing transaction refuses with its own code; the
	// store returns it as an ordinary error, so it reaches the worker as the refusal it is.
	case errors.As(err, &refusal):
		return refusal
	case errors.Is(err, pgx.ErrNoRows):
		return goingStaleLease(run)
	default:
		return goingAgentFailed(call, err)
	}
}
