package launcherconn

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	writeBound  = 30 * time.Second
	cancelBound = 30 * time.Second
)

// AgentNewTries is how many times in a row an agent run tries again after a model error.
const AgentNewTries = 6

// Launchers holds the connection that each claim's launcher has open. podReport gets what a launcher
// reports about its pod. It and Reported run in the reader of that launcher's connection.
type Launchers struct {
	mu        sync.Mutex
	sessions  map[claim.Token]*Session
	accepting map[claim.Token]*Session
	opened    uint64

	Reported  func(token claim.Token)
	podReport func(session *Session, report shimwire.Frame)
	AgentRuns AgentRuns
	log       *slog.Logger
}

type Session struct {
	owner               *Launchers
	Token               claim.Token
	Issue               string
	KeptSince           time.Time
	id                  string
	connectionID        string
	PodUID              string
	resumesBySession    bool
	ReadsWorkspace      bool
	TaskWorktrees       bool
	NestedFiles         bool
	CredentialWait      bool
	GitHubFileHandoff   bool
	EnvoyProgram        bool
	PreparesHarnesses   bool
	PreparedAgentClaude bool
	DefaultOMP          *shimwire.HarnessIdentity
	draining            context.Context
	interrupt           context.CancelFunc
	ownership           context.Context
	displace            context.CancelFunc
	credential          [sha256.Size]byte
	agentPrograms       []string
	sendsReports        bool
	taskStart           bool
	orders              []string
	sequence            uint64

	LeakCheckTag       string
	LeakCheckInstalled atomic.Bool

	mu             runtime.AdmissionMutex
	conn           net.Conn
	write          *shimwire.Writer
	state          shimwire.LauncherState
	reported       shimwire.LauncherState
	invalidReport  bool
	retirement     *retirementProof
	boot           *bootLease
	observed       context.Context
	endObservation context.CancelFunc
	stateSequence  uint64
	// Only an uninterrupted first stopped report can witness the absence
	// of a held command on a newly connected launcher.
	firstStopped      *shimwire.LauncherStartResult
	lastHeldWrite     uint64
	ready             chan struct{}
	startedGeneration uint64
	waiters           map[string]launcherWaiter
	closed            bool
}

type launcherReply struct {
	frame             shimwire.Frame
	startedGeneration uint64
}

func New(agentRuns AgentRuns, podReport func(session *Session, report shimwire.Frame), log *slog.Logger) *Launchers {
	return &Launchers{sessions: map[claim.Token]*Session{}, accepting: map[claim.Token]*Session{}, AgentRuns: agentRuns, podReport: podReport, log: log}
}

func (d *Launchers) Accept(token claim.Token, issue string, keptSince time.Time, hello shimwire.LauncherHello) *Session {
	s := &Session{owner: d, Token: token, Issue: issue, KeptSince: keptSince, id: hello.LauncherID, PodUID: hello.PodUID,
		connectionID: rand.Text(), ready: make(chan struct{}), waiters: map[string]launcherWaiter{},
		LeakCheckTag: hello.LeakCheckTag, resumesBySession: hello.ResumesBySession,
		ReadsWorkspace: hello.ReadsWorkspace, TaskWorktrees: hello.TaskWorktrees, CredentialWait: hello.CredentialWait,
		NestedFiles: hello.NestedFiles, agentPrograms: hello.AgentPrograms, sendsReports: hello.SendsReports,
		taskStart:    hello.DispatchTaskStart,
		EnvoyProgram: hello.EnvoyProgram,
		orders:       hello.Orders, GitHubFileHandoff: hello.GitHubFileHandoff,
		PreparedAgentClaude: hello.PreparedAgentClaude,
		PreparesHarnesses:   hello.PreparesHarnesses, DefaultOMP: hello.DefaultOMP, credential: sha256.Sum256([]byte(hello.Token))}
	s.draining, s.interrupt = context.WithCancel(context.Background())
	s.ownership, s.displace = context.WithCancel(context.Background())
	s.LeakCheckInstalled.Store(hello.LeakCheckInstalled)
	// A writer holds only its own session mutex and a bounded write deadline.
	d.mu.Lock()
	d.opened++
	s.sequence = d.opened
	d.accepting[token] = s
	old := d.sessions[token]
	if old != nil {
		d.mu.Unlock()
		// Interrupt the bounded send, but do not revoke its authority. An
		// ordinary socket may still complete before the deadline takes effect.
		old.interrupt()
		old.mu.Lock()
		old.displace()
		d.mu.Lock()
		if d.accepting[token] != s {
			// A later authentication overtook this one while the writer drained.
			d.mu.Unlock()
			old.mu.Unlock()
			s.displace()
			s.closed = true
			return s
		}
	}
	delete(d.accepting, token)
	d.sessions[token] = s
	d.mu.Unlock()
	if old != nil {
		old.mu.Unlock()
		old.Close()
	}
	return s
}

func (s *Session) ServeLauncher(conn net.Conn, reader *bufio.Reader, writer *shimwire.Writer) {
	s.mu.Lock()
	s.conn, s.write = conn, writer
	closed := s.closed
	s.mu.Unlock()
	defer s.Close()
	if closed {
		return
	}
	serving, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames := shimwire.NewReader(reader)
	for {
		line, err := frames.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		switch value := frame.(type) {
		case shimwire.LauncherState:
			err := value.Validate()
			s.mu.Lock()
			if value.Child != nil {
				s.startedGeneration = max(s.startedGeneration, value.Child.Generation)
			}
			if value.LastExit != nil {
				s.startedGeneration = max(s.startedGeneration, value.LastExit.Generation)
			}
			if err != nil {
				s.revokeRetirementLocked()
				s.revokeBootLocked()
				s.revokeObservationLocked()
				s.firstStopped = nil
				s.invalidReport = true
				s.mu.Unlock()
				s.owner.log.Warn("launcher: a state cannot be applied", "claim", s.Token, "launcher", s.id, "pod", s.PodUID, "error", err)
				continue
			}
			if s.stateSequence == 0 && !s.invalidReport && value.Child == nil && value.LastStart != nil && !value.LastStart.OK {
				s.firstStopped = value.LastStart
			} else if !reflect.DeepEqual(s.reported, value) {
				s.firstStopped = nil
			}
			if s.observed != nil && !reflect.DeepEqual(s.reported, value) {
				s.revokeObservationLocked()
			}
			s.state = value
			s.reported = value
			s.invalidReport = false
			if s.boot != nil && !s.bootAllowedLocked(s.boot) {
				s.revokeBootLocked()
			}
			if proof := s.retirement; proof != nil && !s.retiredLocked(proof.generation) {
				s.revokeRetirementLocked()
			}
			s.stateSequence++
			select {
			case <-s.ready:
			default:
				close(s.ready)
			}
			s.mu.Unlock()
			s.agentStateTold(value)
			if s.owner.Reported != nil {
				s.owner.Reported(s.Token)
			}
		case shimwire.LauncherStartResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherPrepareHarnessResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherStopResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherRefreshGitHubResult:
			s.deliver(value.ID, value)
		case shimwire.WorkspaceWorkResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherLeakCheckResult:
			s.deliver(SliceWaiter(value.ID, value.Index), value)
		case shimwire.LauncherRestored, shimwire.LauncherMemoryKill, shimwire.LauncherVolumeReport:
			s.owner.podReport(s, value)
		case shimwire.AgentSecretsEnrollmentResult:
			s.deliver(value.ID, value)
		case shimwire.AgentSecretsTokenResult:
			s.deliver(value.ID, value)
		case shimwire.LauncherCancelTurnAnswer:
			s.deliver(value.ID, value)
		case shimwire.LauncherCompactAnswer:
			s.deliver(value.ID, value)
		case shimwire.LauncherTurnEnded:
			go s.turnEnded(serving, value)
		case shimwire.LauncherSavedReport:
			// A launcher of an earlier release: an unknown frame would end the connection, and every request on it.
			go s.refuseSavedReport(serving, value)
		default:
			return
		}
	}
}

func (s *Session) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.revokeObservationLocked()
	s.revokeRetirementLocked()
	s.revokeBootLocked()
	s.closed = true
	for _, waiter := range s.waiters {
		close(waiter.answer)
	}
	s.waiters = nil
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	s.owner.remove(s.Token, s)
}

// A contradictory report revokes the outstanding challenge permanently.
// The transaction can inspect this flag without waiting for a socket writer.
type retirementProof struct {
	id, challenge string
	generation    uint64
	revoked       atomic.Bool
}

func (s *Session) revokeRetirementLocked() {
	if proof := s.retirement; proof != nil {
		proof.revoked.Store(true)
		s.retirement = nil
	}
}

func (s *Session) acceptsGrantLocked(id, challenge string, generation uint64) bool {
	proof := s.retirement
	return proof != nil && proof.id == id && proof.challenge == challenge && proof.generation == generation && s.retiredLocked(generation)
}

// Only the ordered report stream can establish retirement. A cached stop
// result can update state without a new report from the launcher.
func (s *Session) retiredLocked(generation uint64) bool {
	return generation != 0 && s.currentStateLocked() && s.state.Child == nil && s.reported.Child == nil &&
		s.reported.LastExit != nil && s.reported.LastExit.Generation == generation &&
		s.state.LastExit != nil && s.state.LastExit.Generation == generation
}

func (s *Session) deliver(id string, frame shimwire.Frame) {
	s.mu.Lock()
	if result, ok := frame.(shimwire.LauncherStartResult); ok && s.boot != nil && id == s.boot.id && !result.OK {
		s.revokeBootLocked()
	}
	if result, ok := frame.(shimwire.LauncherStartResult); ok && result.OK {
		s.startedGeneration = max(s.startedGeneration, result.RunningGeneration)
	}
	waiter, ok := s.waiters[id]
	if !ok || !waiter.accepts(frame) {
		s.mu.Unlock()
		return
	}
	delete(s.waiters, id)
	// Check at delivery. A later state must never justify an earlier challenge.
	if result, ok := frame.(shimwire.LauncherStartResult); ok && result.Challenge != "" {
		s.revokeRetirementLocked()
		if s.stateSequence == waiter.after || !s.retiredLocked(result.StoppedGeneration) {
			s.mu.Unlock()
			close(waiter.answer)
			return
		}
		s.retirement = &retirementProof{id: id, challenge: result.Challenge, generation: result.StoppedGeneration}
	}
	reply := launcherReply{frame: frame, startedGeneration: s.startedGeneration}
	s.mu.Unlock()
	waiter.answer <- reply
	close(waiter.answer)
}

func (d *Launchers) remove(token claim.Token, session *Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions[token] == session {
		delete(d.sessions, token)
	}
}

func (d *Launchers) forPod(token claim.Token, podUID string) *Session {
	d.mu.Lock()
	defer d.mu.Unlock()
	if session := d.sessions[token]; session != nil && session.PodUID == podUID {
		return session
	}
	return nil
}

func (d *Launchers) State(token claim.Token, podUID string) (shimwire.LauncherState, bool) {
	session := d.forPod(token, podUID)
	if session == nil {
		return shimwire.LauncherState{}, false
	}
	return session.CurrentState()
}

func (s *Session) ConnectionIdentity() runtime.LauncherConnection {
	return runtime.LauncherConnection{LauncherID: s.id, ConnectionID: s.connectionID}
}

func (d *Launchers) PreparedTaskStart(token claim.Token, podUID string, generation uint64, preparedOn *runtime.LauncherConnection) (running, exited bool, empty *Session) {
	session := d.forPod(token, podUID)
	if session == nil {
		return false, false, nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.currentStateLocked() {
		return false, false, nil
	}
	for _, child := range []*shimwire.LauncherChild{session.state.Child, session.reported.Child} {
		if child != nil && child.Generation == generation {
			return true, false, nil
		}
	}
	if exit := session.state.LastExit; exit != nil && exit.Generation == generation {
		return false, true, nil
	}
	if preparedOn == nil || preparedOn.LauncherID == "" || preparedOn.ConnectionID == "" ||
		session.id != preparedOn.LauncherID || session.connectionID == preparedOn.ConnectionID || !session.hasEmptyStart(generation) {
		return false, false, nil
	}
	return false, false, session
}

func (s *Session) hasEmptyStart(generation uint64) bool {
	return s.startedGeneration < generation && s.state.Child == nil && s.reported.Child == nil &&
		(s.state.LastExit == nil || s.state.LastExit.Generation < generation)
}

// ProvePreparedTaskScopeEnd checks the empty connection returned by PreparedTaskStart.
func (d *Launchers) ProvePreparedTaskScopeEnd(ctx context.Context, session *Session, stop shimwire.LauncherStop) bool {
	stop.ID += "-" + rand.Text()
	stop.ProveScope = true
	answer, _, err := d.requestSession(ctx, session, stop, stop.ID, func() bool {
		return session.hasEmptyStart(stop.Generation)
	})
	result, ok := answer.frame.(shimwire.LauncherStopResult)
	return err == nil && ok && result.OK && result.ScopeEnded
}

func (d *Launchers) NativeScopeEnded(token claim.Token, podUID string, generation uint64, restarted bool) bool {
	session := d.forPod(token, podUID)
	if session == nil {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	// A launcher can report an exit while it still owns a child awaiting
	// namespace cleanup. Ordinary stop replies also update the process cache.
	// Only the launcher's own drained state proves the native generation ended.
	state := session.reported
	if !session.currentStateLocked() {
		return false
	}
	for _, child := range []*shimwire.LauncherChild{session.state.Child, state.Child} {
		if child != nil && child.Generation <= generation {
			return false
		}
	}
	if state.Child != nil {
		return true
	}
	if state.LastExit != nil {
		return state.LastExit.Generation >= generation
	}
	return restarted && session.state.LastExit == nil
}

func (d *Launchers) ResumesBySession(token claim.Token, podUID string) bool {
	d.mu.Lock()
	session := d.sessions[token]
	d.mu.Unlock()
	if session == nil || session.PodUID != podUID {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.ownership.Err() == nil && !session.closed && session.resumesBySession
}

// Sessions is every open connection, each once.
func (d *Launchers) Sessions() []*Session {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Collect(maps.Values(d.sessions))
}

// Ready says whether the connection is open and its launcher has told its state.
func (s *Session) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentStateLocked()
}

// Await returns the pod's current launcher once it has told its state, and waits for one until ctx ends.
func (d *Launchers) Await(ctx context.Context, token claim.Token, podUID string) (*Session, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		session := d.forPod(token, podUID)
		var told <-chan struct{}
		if session != nil {
			select {
			case <-session.ready:
				if session.Ready() {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					return session, nil
				}
			default:
				told = session.ready
			}
		}
		select {
		case <-told:
		case <-time.After(25 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (d *Launchers) request(awaiting, ctx context.Context, token claim.Token, podUID string, frame shimwire.Frame, id string) (shimwire.Frame, *Session, error) {
	session, err := d.Await(awaiting, token, podUID)
	if err != nil && ctx.Err() == nil {
		if current := d.forPod(token, podUID); current != nil && current.Ready() {
			session = current
		}
	}
	if session == nil {
		return nil, nil, fmt.Errorf("launcher %s did not connect: %w", token, err)
	}
	return d.RequestSession(ctx, session, frame, id)
}

type RequestNotWritten struct{ error }

func (e RequestNotWritten) Unwrap() error { return e.error }

var errClosedBeforeWrite = RequestNotWritten{errors.New("launcher connection closed")}

var ErrLauncherUnsent = errors.New("the launcher command was not sent")

type bootLease struct {
	id         string
	generation uint64
	prior      *shimwire.LauncherStartResult
	revoke     context.CancelFunc
	promoted   atomic.Bool
}

func (s *Session) revokeBootLocked() {
	if s.boot != nil {
		s.boot.revoke()
		s.boot = nil
	}
}

// Call with s.mu held. Accept swaps membership under owner.mu and unlocks
// it before closing the displaced session. Neither lock spans an Ack write.
func (s *Session) admitCurrentLocked(apply func() bool) bool {
	// Displacement and close require s.mu, already held by the caller.
	// Do not hold the shared registry across a callback or a bounded Ack.
	return s.draining.Err() == nil && s.ownership.Err() == nil && !s.closed && !s.invalidReport &&
		s.owner.SessionFor(s.Token) == s && apply()
}

func (s *Session) bootAllowedLocked(lease *bootLease) bool {
	last := s.state.LastStart
	if lease.promoted.Load() && (last == nil || last.ID != lease.id || !last.OK) {
		return false
	}
	if last != nil {
		if last.ID == lease.id {
			if !last.OK || s.state.Child == nil || !validFinalStart(shimwire.LauncherStart{ID: lease.id, Generation: lease.generation}, *last) {
				return false
			}
		} else if lease.prior == nil || !samePreparedResult(*last, *lease.prior) {
			return false
		}
	}
	return s.consistentStartLocked() &&
		(s.state.Child == nil || s.state.Child.Generation == lease.generation &&
			(s.state.Child.Starting == "" || s.state.Child.Starting == lease.id)) &&
		(s.state.LastExit == nil || s.state.LastExit.Generation < lease.generation)
}

func (d *Launchers) RequestSession(ctx context.Context, session *Session, frame shimwire.Frame, id string) (shimwire.Frame, *Session, error) {
	answer, replied, err := d.requestSession(ctx, session, frame, id, nil)
	return answer.frame, replied, err
}

func (d *Launchers) requestSession(ctx context.Context, session *Session, frame shimwire.Frame, id string, canWrite func() bool) (launcherReply, *Session, error) {
	return d.requestSessionAnswer(ctx, session, frame, id, 0, 0, nil, canWrite)
}

func (d *Launchers) requestSessionAnswer(ctx context.Context, session *Session, frame shimwire.Frame, id string, retired, bootGeneration uint64, match func(shimwire.Frame) bool, canWrite func() bool) (launcherReply, *Session, error) {
	// The peer can dial before our Write returns. Install a dormant lookup
	// first and let that dial wait for the result of this exact frame.
	var delivered func()
	var lease *bootLease
	var reconnect <-chan time.Time
	var accepted bool
	if allow := runtime.HarnessBootFrom(ctx); allow != nil && bootGeneration != 0 {
		ready := make(chan struct{})
		delivered = sync.OnceFunc(func() { close(ready) })
		revoked, revoke := context.WithCancel(session.ownership)
		lease = &bootLease{id: id, generation: bootGeneration, revoke: revoke}
		stop := context.AfterFunc(ctx, func() {
			session.mu.Lock()
			revoke()
			session.mu.Unlock()
		})
		var detached atomic.Bool
		valid := func(lookup context.Context) bool {
			select {
			case <-ready:
			case <-revoked.Done():
				return false
			case <-lookup.Done():
				return false
			}
			if !session.mu.LockContext(lookup) {
				return false
			}
			defer session.mu.Unlock()
			return revoked.Err() == nil && (detached.Load() || ctx.Err() == nil) &&
				session.boot == lease && session.bootAllowedLocked(lease)
		}
		finish := func(committed bool) {
			session.mu.Lock()
			defer session.mu.Unlock()
			last := session.reported.LastStart
			if committed && session.boot == lease && revoked.Err() == nil && last != nil && last.ID == lease.id &&
				last.OK && session.bootAllowedLocked(lease) {
				// Existing bindings continue to use this exact session. New callers
				// must resolve the confirmed row once the registry entry is gone.
				lease.promoted.Store(true)
				return
			}
			if session.boot == lease {
				session.boot = nil
			}
			revoke()
		}
		admitContext := func(under context.Context, apply func() bool) bool {
			if !session.mu.LockContext(under) {
				return false
			}
			defer session.mu.Unlock()
			return revoked.Err() == nil && (detached.Load() || ctx.Err() == nil) && session.boot == lease &&
				session.bootAllowedLocked(lease) && session.admitCurrentLocked(apply)
		}
		admit := func(apply func() bool) bool { return admitContext(context.Background(), apply) }
		release := allow(runtime.HarnessBoot{Valid: valid, Revoked: revoked, Admit: admit, AdmitContext: admitContext, Promoted: lease.promoted.Load, Finish: finish})
		defer func() {
			if !stop() || ctx.Err() != nil || !accepted || runtime.HarnessHandoffFrom(ctx) == nil {
				finish(false)
			} else {
				detached.Store(true)
			}
			release()
		}()
		defer delivered()
	}
	waiter := make(chan launcherReply, 1)
	session.mu.Lock()
	if err := ctx.Err(); err != nil {
		session.mu.Unlock()
		return launcherReply{}, nil, RequestNotWritten{errors.Join(ErrLauncherUnsent, err)}
	}
	if canWrite != nil && !canWrite() {
		session.mu.Unlock()
		return launcherReply{}, nil, RequestNotWritten{errors.New("the launcher has accounted for the start")}
	}
	if session.closed || session.write == nil {
		session.mu.Unlock()
		return launcherReply{}, nil, errors.Join(ErrLauncherUnsent, errClosedBeforeWrite)
	}
	if session.draining.Err() != nil || session.ownership.Err() != nil || session.invalidReport {
		session.mu.Unlock()
		return launcherReply{}, nil, RequestNotWritten{ErrLauncherUnsent}
	}
	if _, discard := frame.(shimwire.LauncherDiscardHarness); discard && !session.currentStateLocked() {
		session.mu.Unlock()
		return launcherReply{}, nil, RequestNotWritten{ErrLauncherUnsent}
	}
	if command, start := frame.(shimwire.LauncherStart); start {
		last := session.reported.LastStart
		if recovery := runtime.HarnessRecoveryFrom(ctx); recovery != nil &&
			(!session.consistentStartLocked() || session.reported.Child != nil || session.id != recovery.LauncherID ||
				last == nil || last.OK || last.ID != recovery.PriorCommand || last.Recovery == nil || *last.Recovery != recovery.Receipt ||
				session.Token != recovery.Claim || session.PodUID != recovery.PodUID || !session.MatchesCredential(recovery.Credential) ||
				command.Generation != recovery.FailedGeneration+1 || command.PreparedHarness != recovery.Receipt.ID || command.Replace != nil ||
				session.lastHeldWrite >= command.Generation ||
				recovery.Revoked != nil && (session.observed != recovery.Revoked || recovery.Revoked.Err() != nil)) {
			session.mu.Unlock()
			return launcherReply{}, nil, RequestNotWritten{errors.Join(ErrLauncherUnsent, runtime.ErrHarnessUnconfirmed)}
		}
	}
	if retired != 0 {
		grant, ok := frame.(shimwire.LauncherCredentialReady)
		if !ok || !session.acceptsGrantLocked(id, grant.Challenge, retired) {
			session.mu.Unlock()
			return launcherReply{}, nil, RequestNotWritten{ErrLauncherUnsent}
		}
		session.revokeRetirementLocked()
	}
	session.waiters[id] = launcherWaiter{answer: waiter, request: frame, match: match, after: session.stateSequence}
	deadline := time.Now().Add(writeBound)
	ctxBound := false
	if until, ok := ctx.Deadline(); ok && until.Before(deadline) {
		deadline, ctxBound = until, true
	}
	err := session.conn.SetWriteDeadline(deadline)
	if err != nil {
		err = fmt.Errorf("%w: set the write deadline: %w", ErrLauncherUnsent, err)
	} else {
		if command, start := frame.(shimwire.LauncherStart); start && runtime.HarnessRecoveryFrom(ctx) != nil {
			// Set this before entering WriteFrameStatus. A delayed prior report
			// on this stream is never negative evidence, even on a lost reply.
			session.lastHeldWrite = command.Generation
			session.firstStopped = nil
		}
		var complete bool
		complete, err = d.writeFrameStatus(ctx, session, frame)
		// A full frame with a trailing transport error still owns the exact
		// provisional lease. A reply or authenticated redial decides the result.
		if lease != nil && complete && err != nil {
			timer := time.NewTimer(writeBound)
			reconnect = timer.C
			defer timer.Stop()
			err = nil
		}
		_ = session.conn.SetWriteDeadline(time.Time{})
	}
	if lease != nil {
		lease.prior = session.reported.LastStart
	}
	if delivered != nil && err == nil && ctx.Err() == nil && session.bootAllowedLocked(lease) {
		session.revokeBootLocked()
		session.boot = lease
	}
	session.mu.Unlock()
	if delivered != nil {
		delivered()
	}
	defer func() {
		session.mu.Lock()
		delete(session.waiters, id)
		session.mu.Unlock()
	}()
	if err != nil {
		if errors.Is(err, ErrLauncherUnsent) {
			err = RequestNotWritten{err}
		}
		session.Close()
		if session.draining.Err() == nil && errors.Is(err, os.ErrDeadlineExceeded) && (ctxBound || ctx.Err() != nil) {
			<-ctx.Done()
			return launcherReply{}, nil, fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		return launcherReply{}, nil, err
	}
	select {
	case answer, ok := <-waiter:
		if !ok {
			return launcherReply{}, nil, errors.New("launcher connection closed before its answer")
		}
		d.mu.Lock()
		current := d.sessions[session.Token]
		d.mu.Unlock()
		if current != session || session.ownership.Err() != nil {
			return answer, nil, errors.New("launcher process changed before its answer was confirmed")
		}
		if result, ok := answer.frame.(shimwire.LauncherStartResult); ok {
			accepted = result.OK && result.ID == id && result.RunningGeneration == bootGeneration
		}
		return answer, session, nil
	case <-reconnect:
		session.Close()
		return launcherReply{}, nil, runtime.ErrHarnessUnconfirmed
	case <-ctx.Done():
		return launcherReply{}, nil, ctx.Err()
	}
}

func (d *Launchers) writeFrame(ctx context.Context, session *Session, frame shimwire.Frame) error {
	_, err := d.writeFrameStatus(ctx, session, frame)
	return err
}

func (d *Launchers) writeFrameStatus(ctx context.Context, session *Session, frame shimwire.Frame) (bool, error) {
	bounded, cancel := context.WithTimeout(ctx, writeBound)
	defer cancel()
	interrupt := context.AfterFunc(session.draining, cancel)
	defer interrupt()
	if ctx.Err() != nil || session.draining.Err() != nil || session.ownership.Err() != nil {
		return false, ErrLauncherUnsent
	}
	cut := make(chan struct{})
	stop := context.AfterFunc(bounded, func() {
		defer close(cut)
		_ = session.conn.SetWriteDeadline(time.Now())
	})
	complete, err := session.write.WriteFrameStatusContext(bounded, frame)
	if !stop() {
		<-cut
	}
	if !complete {
		return false, fmt.Errorf("%w: %w", ErrLauncherUnsent, err)
	}
	return true, err
}

func (d *Launchers) Current(session *Session) bool {
	d.mu.Lock()
	current := d.sessions[session.Token]
	d.mu.Unlock()
	if current != session || session.PodUID == "" {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.ownership.Err() == nil && !session.closed && d.SessionFor(session.Token) == session
}

type StartRefusal struct {
	token               claim.Token
	generation          uint64
	reason              string
	session             shimwire.SessionRefusal
	waitsFor            string
	noProcessStarted    bool
	CheckoutUnavailable bool
}

func (e StartRefusal) Error() string {
	return fmt.Sprintf("launcher %s start generation %d: %s", e.token, e.generation, e.reason)
}

func (e StartRefusal) Is(target error) bool {
	return e.noProcessStarted && target == runtime.ErrNoProcessStarted
}

func (e StartRefusal) Unwrap() error {
	switch e.session {
	case shimwire.SessionGone:
		return runtime.ErrSessionFileMissing
	case shimwire.SessionStoreUnreachable:
		return runtime.ErrSessionStore
	}
	if e.waitsFor != "" {
		return runtime.ErrReportsWait
	}
	return nil
}

func (d *Launchers) Start(ctx context.Context, token claim.Token, session *Session, command shimwire.LauncherStart) error {
	return d.StartChecked(ctx, token, session, command, nil, nil)
}

// SliceWaiter is the id under which the answer to one slice of the shared public leak check waits.
func SliceWaiter(sequence string, index int) string { return sequence + "/" + strconv.Itoa(index) }

func (d *Launchers) Stop(ctx context.Context, token claim.Token, podUID string, command shimwire.LauncherStop) error {
	return d.StopAwaiting(ctx, ctx, token, podUID, command)
}

// StopAwaiting is Stop whose wait for the pod's launcher to connect ends at awaiting,
// while the stop it sends to a connected launcher and the wait for its answer end at ctx.
// When awaiting ends while ctx is live, it still sends the stop through the pod's current launcher if that launcher has told its state.
func (d *Launchers) StopAwaiting(awaiting, ctx context.Context, token claim.Token, podUID string, command shimwire.LauncherStop) error {
	answer, session, err := d.request(awaiting, ctx, token, podUID, command, command.ID)
	return d.checkStop(session, token, command, answer, err)
}

func (d *Launchers) StopSession(ctx context.Context, session *Session, command shimwire.LauncherStop) error {
	token := session.Token
	answer, session, err := d.RequestSession(ctx, session, command, command.ID)
	return d.checkStop(session, token, command, answer, err)
}

func (d *Launchers) checkStop(session *Session, token claim.Token, command shimwire.LauncherStop, answer shimwire.Frame, err error) error {
	if err != nil {
		return err
	}
	result, ok := answer.(shimwire.LauncherStopResult)
	if !ok {
		return fmt.Errorf("launcher %s stop: got %T", token, answer)
	}
	if !result.OK {
		return fmt.Errorf("launcher %s stop generation %d: %s", token, command.Generation, result.Error)
	}
	if command.ProveScope && !result.ScopeEnded {
		return fmt.Errorf("launcher %s did not prove the process scope of generation %d ended", token, command.Generation)
	}
	if session != nil {
		session.mu.Lock()
		if session.invalidReport {
			session.mu.Unlock()
			return runtime.ErrHarnessUnconfirmed
		}
		if session.boot != nil && session.boot.generation == command.Generation {
			session.revokeBootLocked()
		}
		if child := session.state.Child; child != nil && child.Generation == command.Generation {
			session.revokeObservationLocked()
			session.state.Child = nil
			session.state.LastExit = &shimwire.LauncherExit{Generation: command.Generation, ScopeEnded: result.ScopeEnded}
		}
		session.mu.Unlock()
	}
	return nil
}

// TakesAgentRun says whether this launcher can take a start through ACP (shimwire.LauncherStart.Agent) of program:
// its hello names the program and says that it sends the reports of its agent to Dispatch itself, and that its image
// has `dispatch task start`. A launcher from v41.31.0 to v49.2.0 names the program too, but it would give each report
// to the daemon, which takes none. In an image from v54.2.0 to v57.0.0 the agent could not start its task.
func (s *Session) TakesAgentRun(program string) bool {
	return s.sendsReports && s.taskStart && slices.Contains(s.agentPrograms, program)
}

// LacksProgram reports whether the launcher of the claim in this pod is connected and takes no run of program.
func (d *Launchers) LacksProgram(token claim.Token, podUID, program string) bool {
	session := d.forPod(token, podUID)
	return session != nil && !session.TakesAgentRun(program)
}

func (d *Launchers) CheckAgentRun(token claim.Token, session *Session, command shimwire.LauncherStart) error {
	if command.Agent == nil {
		return nil
	}
	if err := command.ValidateAgentHarness(); err != nil {
		return err
	}
	if command.PreparedHarness != "" {
		if !session.PreparesHarnesses || !session.PreparedAgentClaude || command.Agent.Program != shimwire.AgentProgramClaudeCode {
			return runtime.ErrHarnessUnconfirmed
		}
		if err := command.Validate(); err != nil {
			return err
		}
	}
	if !session.TakesAgentRun(command.Agent.Program) {
		return fmt.Errorf("launcher %s start: its launcher in pod %s takes no run of %s (it runs the programs %v, sends their reports itself: %t, and its image has dispatch task start: %t): %w",
			token, session.PodUID, command.Agent.Program, session.agentPrograms, session.sendsReports, session.taskStart, runtime.ErrProgramMissing)
	}
	if d.AgentRuns == nil {
		return fmt.Errorf("launcher %s start: this daemon records no run of a %s program", token, command.Agent.Program)
	}
	return nil
}

func (d *Launchers) recordAgentRun(ctx context.Context, token claim.Token, session *Session, command shimwire.LauncherStart) error {
	if err := d.CheckAgentRun(token, session, command); err != nil {
		return err
	}
	if command.Agent == nil {
		return nil
	}
	if err := d.AgentRuns.Ordered(ctx, token, session.PodUID, command.Generation, command.Agent.Conversation); err != nil {
		return fmt.Errorf("record the agent run of %s in pod %s before its start: %w", token, session.PodUID, err)
	}
	return nil
}

type launcherWaiter struct {
	answer  chan launcherReply
	after   uint64
	request shimwire.Frame
	match   func(shimwire.Frame) bool
}

func (w launcherWaiter) accepts(frame shimwire.Frame) bool {
	if w.match != nil {
		return w.match(frame)
	}
	switch req := w.request.(type) {
	case shimwire.LauncherStart:
		result, ok := frame.(shimwire.LauncherStartResult)
		if !ok {
			return false
		}
		if req.PreparedHarness == "" {
			return result.Challenge == ""
		}
		return validRetirement(req, result) ||
			(!result.OK || !req.AwaitCredential) && validFinalStart(req, result)
	default:
		return true
	}
}

func validFinalStart(command shimwire.LauncherStart, result shimwire.LauncherStartResult) bool {
	if result.ID != command.ID || result.Challenge != "" || result.StoppedGeneration != 0 {
		return false
	}
	if result.OK {
		return result.RunningGeneration == command.Generation && result.RunningGeneration != 0 &&
			result.Error == "" && result.Session == "" && result.Recovery == nil &&
			result.PreservedGeneration == 0 && result.RetiredGeneration == 0
	}
	if result.Error == "" || result.RunningGeneration != 0 {
		return false
	}
	if command.Replace == nil {
		return result.PreservedGeneration == 0 && result.RetiredGeneration == 0 && result.Recovery == nil
	}
	previous := command.Replace.Generation
	if result.RetiredGeneration != 0 && result.RetiredGeneration != previous {
		return false
	}
	if result.PreservedGeneration != 0 {
		return result.PreservedGeneration == previous && result.RetiredGeneration == 0 && result.Recovery == nil
	}
	receipt := result.Recovery
	return receipt == nil || receipt.StoppedGeneration == previous && receipt.ID != "" &&
		receipt.ID != command.PreparedHarness && receipt.Harness.Validate() == nil
}

func validRetirement(command shimwire.LauncherStart, result shimwire.LauncherStartResult) bool {
	return command.AwaitCredential && command.Replace != nil && result.ID == command.ID && result.Challenge != "" &&
		result.StoppedGeneration == command.Replace.Generation && !result.OK && result.Error == "" &&
		result.Session == "" && result.PreservedGeneration == 0 && result.RetiredGeneration == 0 &&
		result.Recovery == nil && result.RunningGeneration == 0
}

func (d *Launchers) SessionFor(token claim.Token) *Session {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sessions[token]
}

func (s *Session) SameHarnessOwner(other *Session) bool { return sameHarnessLauncher(s, other) }

func (s *Session) ID() string { return s.id }

func (s *Session) FirstState() <-chan struct{} { return s.ready }

func (s *Session) MatchesCredential(hash [sha256.Size]byte) bool {
	return subtle.ConstantTimeCompare(hash[:], s.credential[:]) == 1
}

func (s *Session) CurrentState() (shimwire.LauncherState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.currentStateLocked() {
		return shimwire.LauncherState{}, false
	}
	return s.state, true
}

// A ready channel records first contact. Only a later valid report can
// restore confidence after an invalid one. Accept releases owner.mu before
// closing a displaced session, so readers may check ownership under s.mu.
func (s *Session) currentStateLocked() bool {
	if s.ownership.Err() != nil || s.closed || s.invalidReport {
		return false
	}
	select {
	case <-s.ready:
		return s.owner.SessionFor(s.Token) == s
	default:
		return false
	}
}

func sameHarnessLauncher(first, second *Session) bool {
	return first != nil && second != nil && first.Token == second.Token && first.id != "" && first.id == second.id &&
		first.PodUID != "" && first.PodUID == second.PodUID && second.MatchesCredential(first.credential)
}

func (d *Launchers) PrepareHarness(ctx context.Context, session *Session, generation uint64, harness shimwire.HarnessIdentity, env []string) (string, error) {
	if !session.PreparesHarnesses {
		return "", fmt.Errorf("launcher %s did not advertise harness preparation for %s %s", session.Token, harness.Tool, harness.Version)
	}
	preparation := shimwire.LauncherPrepareHarness{ID: rand.Text(), Generation: generation, Harness: harness, Env: env}
	answer, _, err := d.RequestSession(ctx, session, preparation, preparation.ID)
	if err != nil {
		return "", err
	}
	result, ok := answer.(shimwire.LauncherPrepareHarnessResult)
	if !ok {
		return "", fmt.Errorf("launcher %s harness preparation answered with %T", session.Token, answer)
	}
	if !result.OK {
		return "", errors.New(result.Error)
	}
	if result.Harness != harness {
		return "", fmt.Errorf("launcher %s prepared %v, want %v", session.Token, result.Harness, harness)
	}
	return preparation.ID, nil
}

func (d *Launchers) DiscardHarness(ctx context.Context, launcher *Session, generation uint64, id string) {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelBound)
	defer cancel()
	d.mu.Lock()
	session := d.sessions[launcher.Token]
	d.mu.Unlock()
	if sameHarnessLauncher(launcher, session) {
		_, _, _ = d.RequestSession(bounded, session, shimwire.LauncherDiscardHarness{ID: id, Generation: generation}, id)
	}
}

// A real report installs both views together. Acknowledgments can then
// replace individual fields in the effective view before the next report.
// PreparedHandoff preserves the existing command id, including its opaque
// preparation component. It does not grant access to the new generation.
func (s *Session) PreparedHandoff(target runtime.Locator, command shimwire.LauncherStart) (runtime.HarnessHandoff, error) {
	if target.Validate() != nil || target.Sandbox == nil || target.Claim != s.Token || target.Sandbox.PodUID != s.PodUID ||
		target.Sandbox.Generation != command.Generation || command.PreparedHarness == "" || command.ID == "" || s.id == "" {
		return runtime.HarnessHandoff{}, runtime.ErrHarnessUnconfirmed
	}
	h := runtime.HarnessHandoff{Target: target, Command: command.ID, Launcher: s.id, Credential: s.credential,
		Preparation: command.PreparedHarness, Held: command.Replace == nil,
		Fresh: s.Token.IsController() && command.Replace != nil && command.ResumeFile == "" && command.ResumeSessionID == "" && command.ResumeSession == ""}
	if command.Agent != nil {
		h.Agent, h.Conversation = true, command.Agent.Conversation
	}
	return h, nil
}

// HarnessOwner pins one authenticated connection and its observed report.
// A new connection must independently prove ownership on a later attempt.
func (d *Launchers) HarnessOwner(h runtime.HarnessHandoff) func() bool {
	observation := d.WatchHarness(h)
	if observation.Valid == nil || observation.Terminal {
		return nil
	}
	return observation.Current
}

func (s *Session) revokeObservationLocked() {
	if s.endObservation != nil {
		s.endObservation()
		s.observed, s.endObservation = nil, nil
	}
}

// Pin the exact report, including its credential and both state views. A
// changed report requires reconciliation even when its generation agrees.
func (d *Launchers) WatchHarness(h runtime.HarnessHandoff) runtime.HarnessObservation {
	return d.watchHarness(h, false)
}

func (d *Launchers) WatchStartingHarness(h runtime.HarnessHandoff) runtime.HarnessObservation {
	return d.watchHarness(h, true)
}

func (d *Launchers) watchHarness(h runtime.HarnessHandoff, starting bool) runtime.HarnessObservation {
	var none runtime.HarnessObservation
	loc := h.Target
	s := d.SessionFor(loc.Claim)
	if s == nil || loc.Sandbox == nil || loc.Validate() != nil || loc.Sandbox.PodUID != s.PodUID ||
		h.Command == "" || h.Launcher == "" || h.Launcher != s.id || !s.MatchesCredential(h.Credential) {
		return none
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.reported
	generation := loc.Sandbox.Generation
	if !s.consistentStartLocked() || state.LastStart == nil {
		return none
	}
	last := *state.LastStart
	if starting {
		// The boot commitment is checked separately against the presenting
		// client. Neither the generation nor a previous result grants service.
		prev := h.Previous
		if h.Agent || h.Preparation == "" || last.ID == h.Command || last.ID == "" ||
			state.Child == nil || state.Child.Starting != h.Command || state.Child.PID <= 0 || state.Child.Generation != generation ||
			state.LastExit == nil || state.LastExit.Generation >= generation || prev == nil || prev.Validate() != nil ||
			prev.Sandbox == nil || prev.Claim != loc.Claim || prev.Sandbox.PodUID != s.PodUID ||
			prev.Sandbox.Generation == 0 || prev.Sandbox.Generation >= generation {
			return none
		}
		stopped := prev.Sandbox.Generation
		if h.Held {
			prior := h.RetryOf
			if h.Fresh || prior == nil || prior.Preparation == "" || prior.Command != last.ID ||
				prior.Generation <= stopped || prior.Generation+1 != generation || prior.Receipt.ID != h.Preparation ||
				last.OK || last.RetiredGeneration != stopped || last.Recovery == nil || *last.Recovery != prior.Receipt ||
				state.LastExit.Generation != stopped && state.LastExit.Generation != prior.Generation ||
				!validFinalStart(shimwire.LauncherStart{ID: prior.Command, Generation: prior.Generation,
					PreparedHarness: prior.Preparation, Replace: &shimwire.LauncherStop{Generation: stopped}}, last) {
				return none
			}
		} else if h.RetryOf != nil || state.LastExit.Generation != stopped || !last.OK ||
			!validFinalStart(shimwire.LauncherStart{ID: last.ID, Generation: stopped}, last) {
			return none
		}
		return s.observationLocked(loc, none)
	}
	var result runtime.HarnessObservation
	// The launcher completes each decoded start synchronously before serving
	// another connection. A fresh first report still holding the exact prior
	// refusal establishes that no complete retry was consumed. No inference
	// follows from a timeout, an absent result or a later stale report.
	if last.ID != h.Command {
		prior := h.RetryOf
		if !h.Held || h.Fresh || prior == nil || prior.Command == "" || prior.Preparation == "" ||
			prior.Generation == 0 || prior.Generation+1 != generation || prior.Command != last.ID ||
			s.firstStopped == nil || !samePreparedResult(*s.firstStopped, last) || s.lastHeldWrite >= generation ||
			state.Child != nil || last.OK || last.Recovery == nil || *last.Recovery != prior.Receipt ||
			prior.Receipt.ID != h.Preparation || h.Previous == nil || h.Previous.Sandbox == nil ||
			prior.Receipt.StoppedGeneration != h.Previous.Sandbox.Generation || prior.Generation <= prior.Receipt.StoppedGeneration {
			return none
		}
		result.Unsent = true
		h.Command, h.Preparation, h.Held = prior.Command, prior.Preparation, false
		generation = prior.Generation
	}
	command := shimwire.LauncherStart{ID: h.Command, Generation: generation, PreparedHarness: h.Preparation}
	var previous uint64
	if p := h.Previous; p != nil {
		if p.Validate() != nil || p.Claim != loc.Claim || p.Sandbox == nil || p.Sandbox.PodUID != s.PodUID || p.Sandbox.Generation >= generation {
			return none
		}
		previous = p.Sandbox.Generation
		if !h.Held {
			command.Replace = &shimwire.LauncherStop{Generation: previous}
		}
	}
	if !validFinalStart(command, last) || last.PreservedGeneration != 0 {
		return none
	}
	if state.Child != nil {
		if state.Child.Starting != "" || !last.OK || state.Child.Generation != generation || state.LastExit != nil && state.LastExit.Generation >= generation {
			return none
		}
		agent := state.Child.Agent
		if h.Agent && (agent == nil || agent.Conversation == "" || h.Conversation != "" && h.Conversation != agent.Conversation) {
			return none
		}
	} else {
		priorExit := h.Held && h.RetryOf != nil && h.RetryOf.Generation+1 == generation &&
			state.LastExit != nil && state.LastExit.Generation == h.RetryOf.Generation
		if state.LastExit == nil || state.LastExit.Generation == 0 || !priorExit && state.LastExit.Generation != generation && state.LastExit.Generation != previous {
			return none
		}
		if last.OK {
			if state.LastExit.Generation != generation {
				return none
			}
		} else if h.Held {
			if last.Recovery != nil || last.RetiredGeneration != 0 {
				return none
			}
		} else {
			if previous == 0 || last.RetiredGeneration != previous || h.Preparation == "" {
				return none
			}
			if held := last.Recovery; held != nil {
				if h.Fresh || held.StoppedGeneration != previous {
					return none
				}
				result.Recovery = &runtime.HarnessStartRecovery{Claim: loc.Claim, PodUID: s.PodUID, LauncherID: s.id,
					FailedGeneration: generation, Receipt: *held, Credential: s.credential,
					PriorCommand: h.Command, PriorPreparation: h.Preparation, Cause: runtime.ErrHarnessUnconfirmed}
			} else if h.Fresh && loc.Claim.IsController() && last.Session == "" {
				result.Fresh = true
			}
		}
		result.Terminal = true
	}
	return s.observationLocked(loc, result)
}

func (s *Session) observationLocked(loc runtime.Locator, result runtime.HarnessObservation) runtime.HarnessObservation {
	if s.observed == nil {
		s.observed, s.endObservation = context.WithCancel(s.ownership)
	}
	result.Revoked = s.observed
	observed := result.Revoked
	result.Valid = func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.observed == observed && (!result.Unsent || s.firstStopped != nil && s.lastHeldWrite < loc.Sandbox.Generation) && s.consistentStartLocked()
	}
	if !result.Terminal {
		result.AdmitContext = func(ctx context.Context, apply func() bool) bool {
			if !s.mu.LockContext(ctx) {
				return false
			}
			defer s.mu.Unlock()
			return s.observed == observed && s.consistentStartLocked() && s.admitCurrentLocked(apply)
		}
		result.Admit = func(apply func() bool) bool { return result.AdmitContext(context.Background(), apply) }
	}
	if result.Recovery != nil {
		result.Recovery.Revoked = observed
	}
	return result
}

func (d *Launchers) ServingGeneration(loc runtime.Locator) bool {
	return d.WatchGeneration(loc).Current()
}

func (d *Launchers) WatchGeneration(loc runtime.Locator) runtime.HarnessObservation {
	s := d.SessionFor(loc.Claim)
	if s == nil || loc.Sandbox == nil || s.PodUID != loc.Sandbox.PodUID {
		return runtime.HarnessObservation{}
	}
	g := loc.Sandbox.Generation
	admitContext := func(ctx context.Context, apply func() bool) bool {
		if !s.mu.LockContext(ctx) {
			return false
		}
		defer s.mu.Unlock()
		return s.currentStateLocked() && s.state.Child != nil && s.state.Child.Starting == "" && s.state.Child.Generation == g &&
			(s.state.LastExit == nil || s.state.LastExit.Generation < g) &&
			(s.reported.LastExit == nil || s.reported.LastExit.Generation < g) && s.admitCurrentLocked(apply)
	}
	admit := func(apply func() bool) bool { return admitContext(context.Background(), apply) }
	return runtime.HarnessObservation{Revoked: s.ownership, Admit: admit, AdmitContext: admitContext,
		Valid: func() bool { return admit(func() bool { return true }) }}
}

func (s *Session) consistentStartLocked() bool {
	return s.currentStateLocked() && s.state.Child == s.reported.Child &&
		s.state.LastExit == s.reported.LastExit && s.state.LastStart == s.reported.LastStart
}

func (d *Launchers) reconcilePrepared(ctx context.Context, token claim.Token, original *Session, command shimwire.LauncherStart) (shimwire.Frame, error) {
	original.Close()
	observe, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeBound)
	defer cancel()
	session, err := d.Await(observe, token, original.PodUID)
	if err != nil || !sameHarnessLauncher(original, session) || session == original || !session.MatchesCredential(original.credential) {
		return nil, errors.Join(runtime.ErrHarnessUnconfirmed, err)
	}
	if !session.mu.LockContext(observe) {
		return nil, errors.Join(runtime.ErrHarnessUnconfirmed, context.Cause(observe))
	}
	defer session.mu.Unlock()
	if !session.consistentStartLocked() {
		return nil, runtime.ErrHarnessUnconfirmed
	}
	state := session.reported
	if result := state.LastStart; result != nil && result.ID == command.ID {
		return *result, nil
	}
	if command.Replace != nil && state.Child != nil && state.Child.Generation == command.Replace.Generation {
		return shimwire.LauncherStartResult{ID: command.ID, PreservedGeneration: state.Child.Generation, Error: "the serving client is still running"}, nil
	}
	return nil, runtime.ErrHarnessUnconfirmed
}

func (d *Launchers) preparedResult(owner *Session, command shimwire.LauncherStart, result shimwire.LauncherStartResult, retired, published, lostRetirement bool) bool {
	session := d.SessionFor(owner.Token)
	if !sameHarnessLauncher(owner, session) || !session.MatchesCredential(owner.credential) || owner.id == "" ||
		!validFinalStart(command, result) {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.consistentStartLocked() {
		return false
	}
	state := session.reported
	if result.OK || result.Recovery != nil {
		if state.LastStart == nil || !samePreparedResult(result, *state.LastStart) {
			return false
		}
	}
	live := func(generation uint64) bool {
		return state.Child != nil && state.Child.Starting == "" && state.Child.Generation == generation &&
			(state.LastExit == nil || state.LastExit.Generation < generation)
	}
	if result.OK {
		if command.AwaitCredential && !published || !live(command.Generation) {
			return false
		}
		if command.Agent != nil {
			agent := state.Child.Agent
			return agent != nil && agent.Conversation != "" && (command.Agent.Conversation == "" || command.Agent.Conversation == agent.Conversation)
		}
		return true
	}
	if command.Replace == nil {
		return true
	}
	old := command.Replace.Generation
	if lostRetirement && (result.Recovery != nil || result.RetiredGeneration != 0) && (state.LastExit == nil || state.LastExit.Generation != old) {
		return false
	}
	if result.PreservedGeneration != 0 {
		return !retired && live(old)
	}
	if retired && owner.Token.IsController() && result.Recovery == nil && command.ResumeFile == "" && command.ResumeSession == "" && command.ResumeSessionID == "" {
		return result.Session == "" && state.Child == nil && state.LastStart != nil && samePreparedResult(result, *state.LastStart) &&
			state.LastExit != nil && (state.LastExit.Generation == old || state.LastExit.Generation == command.Generation)
	}
	return state.Child == nil && result.Recovery != nil && (state.LastExit == nil ||
		state.LastExit.Generation == old || state.LastExit.Generation == command.Generation)
}

func (d *Launchers) retirementProof(ctx context.Context, session *Session, receipt shimwire.LauncherStartResult) *retirementProof {
	deadline, bounded := ctx.Deadline()
	if ctx.Err() != nil || bounded && !time.Now().Before(deadline) || !d.Current(session) {
		return nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.acceptsGrantLocked(receipt.ID, receipt.Challenge, receipt.StoppedGeneration) {
		return nil
	}
	return session.retirement
}

func (d *Launchers) StartChecked(ctx context.Context, token claim.Token, session *Session, command shimwire.LauncherStart, files *shimwire.LauncherGitHubFiles, confirm func() error) error {
	publish := runtime.HarnessCredentialFrom(ctx)
	if publish != nil {
		if command.PreparedHarness == "" || command.Replace == nil {
			return runtime.ErrHarnessUnconfirmed
		}
		command.AwaitCredential = true
	}
	credential := command.GitHubCredential
	delayedGitHub := credential != nil && credential.AfterStop
	fileReadback := credential != nil && (delayedGitHub || len(credential.FileDigests) != 0)
	if (files != nil) != (delayedGitHub && credential.DirectDelivery) ||
		delayedGitHub && publish == nil || fileReadback && !session.GitHubFileHandoff {
		return runtime.ErrHarnessUnconfirmed
	}
	if files != nil {
		reply := shimwire.LauncherCredentialReady{ID: command.ID, Challenge: strings.Repeat("0", 32), Ready: true, GitHub: files}
		if size, err := shimwire.FrameLen(reply); err != nil || size > shimwire.MaxFrameBytes {
			return errors.New("the slot's GitHub files do not fit a retirement handoff")
		}
	}
	var before uint64
	if command.PreparedHarness != "" {
		session.mu.Lock()
		before = session.stateSequence
		session.mu.Unlock()
	}
	if command.Agent != nil {
		if err := d.CheckAgentRun(token, session, command); err != nil {
			return RequestNotWritten{err}
		}
	}
	if confirm != nil {
		if err := confirm(); err != nil {
			return err
		}
	}
	if err := d.recordAgentRun(ctx, token, session, command); err != nil {
		return RequestNotWritten{err}
	}
	if command.Agent != nil {
		order := *command.Agent
		order.CallLimits = d.AgentRuns.CallLimits()
		command.Agent = &order
	}
	var bootGeneration uint64
	if command.PreparedHarness != "" && !command.AwaitCredential && runtime.HarnessRecoveryFrom(ctx) != nil {
		bootGeneration = command.Generation
	}
	firstReply, _, err := d.requestSessionAnswer(ctx, session, command, command.ID, 0, bootGeneration, nil, nil)
	answer := firstReply.frame
	var lostRetirement error
	published := false
	receipt, ok := answer.(shimwire.LauncherStartResult)
	retired := ok && validRetirement(command, receipt)
	if retired && err == nil {
		proof := d.retirementProof(ctx, session, receipt)
		switch {
		case publish == nil || proof == nil:
			err = runtime.ErrHarnessUnconfirmed
		default:
			commit := runtime.WithHarnessRetirement(ctx, func() bool {
				return session.ownership.Err() == nil && d.SessionFor(token) == session && !proof.revoked.Load()
			})
			denied := publish(commit)
			if errors.Is(denied, runtime.ErrHarnessRetirementChanged) {
				lostRetirement, err = denied, denied
				break
			}
			reply := shimwire.LauncherCredentialReady{ID: command.ID, Challenge: receipt.Challenge}
			if d.retirementProof(ctx, session, receipt) != proof {
				lostRetirement, err = runtime.ErrHarnessRetirementChanged, runtime.ErrHarnessUnconfirmed
				break
			}
			published = denied == nil
			reply.Ready = published
			if published {
				reply.GitHub = files
				bootGeneration = command.Generation
			}
			var finalReply launcherReply
			finalReply, _, err = d.requestSessionAnswer(ctx, session, reply, command.ID, receipt.StoppedGeneration, bootGeneration, func(frame shimwire.Frame) bool {
				final, ok := frame.(shimwire.LauncherStartResult)
				return ok && (!final.OK || reply.Ready) && final.PreservedGeneration == 0 && validFinalStart(command, final)
			}, nil)
			answer = finalReply.frame
			if errors.Is(err, ErrLauncherUnsent) {
				published = false
			}
			if denied != nil && err != nil {
				err = errors.Join(denied, err)
			}
		}
	}
	if result, ok := answer.(shimwire.LauncherStartResult); ok && err == nil && command.PreparedHarness != "" && (retired || result.OK || result.Recovery != nil) {
		session.mu.Lock()
		if session.invalidReport {
			session.mu.Unlock()
			return runtime.ErrHarnessUnconfirmed
		}
		saved := session.reported.LastStart
		fresh := session.currentStateLocked() && session.stateSequence != before && saved != nil && samePreparedResult(result, *saved)
		session.mu.Unlock()
		if !fresh {
			observed, readErr := d.reconcilePrepared(ctx, token, session, command)
			if readErr != nil {
				return readErr
			}
			saved, ok := observed.(shimwire.LauncherStartResult)
			if !ok || !samePreparedResult(result, saved) {
				return runtime.ErrHarnessUnconfirmed
			}
		}
	}
	if err != nil && command.PreparedHarness != "" {
		answer, err = d.reconcilePrepared(ctx, token, session, command)
		if lostRetirement != nil {
			// No grant crossed the wire. Only an exact readback can distinguish
			// the live incumbent, held recovery, or a fresh controller stop.
			observed, ok := answer.(shimwire.LauncherStartResult)
			fresh := token.IsController() && command.Replace != nil && command.ResumeFile == "" && command.ResumeSession == "" && command.ResumeSessionID == "" &&
				observed.Recovery == nil && observed.RetiredGeneration == command.Replace.Generation
			if err != nil || !ok || observed.OK || observed.PreservedGeneration == 0 && observed.Recovery == nil && !fresh {
				return errors.Join(lostRetirement, runtime.ErrHarnessUnconfirmed, err)
			}
			retired = observed.Recovery != nil || fresh
		}
	}
	if err != nil {
		return err
	}
	result, ok := answer.(shimwire.LauncherStartResult)
	if !ok {
		if command.PreparedHarness != "" {
			return runtime.ErrHarnessUnconfirmed
		}
		return fmt.Errorf("launcher %s start: got %T", token, answer)
	}
	if command.PreparedHarness != "" {
		retired = retired || result.RetiredGeneration != 0
		if !d.preparedResult(session, command, result, retired, published, lostRetirement != nil) {
			return runtime.ErrHarnessUnconfirmed
		}
	}
	if !result.OK {
		absent := command.PreparedHarness == "" && result.RunningGeneration == 0 && firstReply.startedGeneration < command.Generation &&
			result.Disposition == shimwire.StartNotStarted
		refused := StartRefusal{token: token, generation: command.Generation, reason: result.Error, session: result.Session,
			waitsFor: result.WaitsFor, noProcessStarted: absent, CheckoutUnavailable: result.CheckoutUnavailable}
		if command.PreparedHarness != "" && command.Replace != nil && result.PreservedGeneration == command.Replace.Generation {
			return &runtime.HarnessStartPreserved{
				Previous: runtime.Locator{Claim: token, Sandbox: &runtime.SandboxLocator{PodUID: session.PodUID, Generation: result.PreservedGeneration}},
				Cause:    refused,
			}
		}
		if retired && result.Recovery == nil {
			return errors.Join(runtime.ErrFreshHarnessRefused, refused)
		}
		if receipt := result.Recovery; receipt != nil && command.PreparedHarness != "" && command.Replace != nil &&
			result.PreservedGeneration == 0 && receipt.StoppedGeneration == command.Replace.Generation &&
			receipt.ID != "" && receipt.Harness.Validate() == nil && session.id != "" {
			return &runtime.HarnessStartRecovery{Cause: refused, Claim: token, PodUID: session.PodUID,
				LauncherID: session.id, FailedGeneration: command.Generation, Receipt: *receipt, Credential: session.credential,
				PriorCommand: command.ID, PriorPreparation: command.PreparedHarness}
		}
		return refused
	}
	if result.RunningGeneration != command.Generation {
		return fmt.Errorf("launcher %s start generation %d: answered OK naming generation %d", token, command.Generation, result.RunningGeneration)
	}
	if command.PreparedHarness == "" {
		session.mu.Lock()
		if session.invalidReport {
			session.mu.Unlock()
			return runtime.ErrHarnessUnconfirmed
		}
		if command.Generation >= session.startedGeneration && (session.state.LastExit == nil || session.state.LastExit.Generation < command.Generation) &&
			(session.state.Child == nil || session.state.Child.Generation < command.Generation) {
			session.revokeObservationLocked()
			session.state.Child = &shimwire.LauncherChild{Generation: command.Generation}
		}
		session.mu.Unlock()
	}
	return nil
}

func samePreparedResult(first, second shimwire.LauncherStartResult) bool {
	if first.Recovery != nil && second.Recovery != nil && *first.Recovery == *second.Recovery {
		first.Recovery, second.Recovery = nil, nil
	}
	return first == second
}
