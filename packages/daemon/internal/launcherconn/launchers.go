package launcherconn

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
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
	refused   map[string]bool
	arriving  map[string]int
	listening map[chan struct{}]string
	opened    uint64

	Reported  func(token claim.Token)
	podReport func(session *Session, report shimwire.Frame)
	AgentRuns AgentRuns
	log       *slog.Logger
}

type Session struct {
	owner            *Launchers
	Token            claim.Token
	Issue            string
	KeptSince        time.Time
	id               string
	connectionID     string
	PodUID           string
	resumesBySession bool
	ReadsWorkspace   bool
	TaskWorktrees    bool
	EnvoyProgram     bool
	EnvoyCommand     bool
	CredentialWait   bool
	NestedFiles      bool
	agentPrograms    []string
	sendsReports     bool
	taskStart        bool
	orders           []string
	sequence         uint64

	LeakCheckTag       string
	LeakCheckInstalled atomic.Bool

	mu                sync.Mutex
	conn              net.Conn
	write             *shimwire.Writer
	state             shimwire.LauncherState
	reported          shimwire.LauncherState
	startedGeneration uint64
	ready             chan struct{}
	waiters           map[string]chan launcherReply
	closed            bool
}

type launcherReply struct {
	frame             shimwire.Frame
	startedGeneration uint64
}

func New(agentRuns AgentRuns, podReport func(session *Session, report shimwire.Frame), log *slog.Logger) *Launchers {
	return &Launchers{sessions: map[claim.Token]*Session{}, refused: map[string]bool{}, arriving: map[string]int{}, listening: map[chan struct{}]string{}, AgentRuns: agentRuns, podReport: podReport, log: log}
}

// Accept makes the launcher of hello the current one of token. It returns nil for a pod that Refuse closed.
func (d *Launchers) Accept(token claim.Token, issue string, keptSince time.Time, hello shimwire.LauncherHello) *Session {
	s := &Session{owner: d, Token: token, Issue: issue, KeptSince: keptSince, id: hello.LauncherID, PodUID: hello.PodUID,
		connectionID: rand.Text(), ready: make(chan struct{}), waiters: map[string]chan launcherReply{},
		LeakCheckTag: hello.LeakCheckTag, resumesBySession: hello.ResumesBySession,
		ReadsWorkspace: hello.ReadsWorkspace, TaskWorktrees: hello.TaskWorktrees, CredentialWait: hello.CredentialWait,
		NestedFiles: hello.NestedFiles, agentPrograms: hello.AgentPrograms, sendsReports: hello.SendsReports,
		taskStart: hello.DispatchTaskStart, EnvoyProgram: hello.EnvoyProgram, EnvoyCommand: hello.EnvoyCommand,
		orders: hello.Orders}
	s.LeakCheckInstalled.Store(hello.LeakCheckInstalled)
	d.mu.Lock()
	if d.refused[hello.PodUID] {
		d.mu.Unlock()
		return nil
	}
	d.opened++
	s.sequence = d.opened
	old := d.sessions[token]
	d.sessions[token] = s
	d.mu.Unlock()
	if old != nil {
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
				s.mu.Unlock()
				s.owner.log.Warn("launcher: a state cannot be applied", "claim", s.Token, "launcher", s.id, "pod", s.PodUID, "error", err)
				continue
			}
			s.state = value
			s.reported = value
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
			s.mu.Lock()
			if value.OK {
				if value.RunningGeneration >= s.startedGeneration &&
					(s.state.LastExit == nil || s.state.LastExit.Generation < value.RunningGeneration) &&
					(s.state.Child == nil || s.state.Child.Generation < value.RunningGeneration) {
					s.state.Child = &shimwire.LauncherChild{Generation: value.RunningGeneration}
				}
				s.startedGeneration = max(s.startedGeneration, value.RunningGeneration)
			}
			s.mu.Unlock()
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
		case shimwire.LauncherTaskWaitsAnswer:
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
	s.closed = true
	for _, waiter := range s.waiters {
		close(waiter)
	}
	s.waiters = nil
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	s.owner.remove(s.Token, s)
}

func (s *Session) deliver(id string, frame shimwire.Frame) {
	s.owner.Lives(s.PodUID)
	s.mu.Lock()
	waiter := s.waiters[id]
	delete(s.waiters, id)
	reply := launcherReply{frame: frame, startedGeneration: s.startedGeneration}
	s.mu.Unlock()
	if waiter != nil {
		waiter <- reply
		close(waiter)
	}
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
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return shimwire.LauncherState{}, false
	}
	select {
	case <-session.ready:
	default:
		return shimwire.LauncherState{}, false
	}
	return session.state, true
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
	select {
	case <-session.ready:
	default:
		return false, false, nil
	}
	if session.closed {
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
	if session.closed {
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
	if !restarted || session.state.LastExit != nil {
		return false
	}
	select {
	case <-session.ready:
		return true
	default:
		return false
	}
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
	return !session.closed && session.resumesBySession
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
	select {
	case <-s.ready:
		return !s.closed
	default:
		return false
	}
}

// ToldState says whether the launcher told its state on this connection. Unlike Ready it takes no lock, because a
// write to a launcher that does not read holds the lock of its session.
func (s *Session) ToldState() bool {
	select {
	case <-s.ready:
		return true
	default:
		return false
	}
}

// Arrives says that a launcher of the pod reached the daemon, which now judges its hello. The caller runs judged with
// its judgement: whether that hello is a sign of life of the pod.
func (d *Launchers) Arrives(podUID string) (judged func(lives bool)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.arriving[podUID]++
	return func(lives bool) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.arriving[podUID]--; d.arriving[podUID] == 0 {
			delete(d.arriving, podUID)
		}
		if lives {
			d.tell(podUID)
		}
	}
}

// Lives says that a launcher of the pod gave a sign of life.
func (d *Launchers) Lives(podUID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.tell(podUID)
}

func (d *Launchers) tell(podUID string) {
	for heard, pod := range d.listening {
		if pod == podUID {
			close(heard)
			delete(d.listening, heard)
		}
	}
}

// Listen closes heard once a launcher of the pod gives a sign of life, until stop runs. The signs are its hello, its
// answer to an order, however late, and what its caller tells with Lives: the first state of a connection, and a
// connection that ends before the answer to a question. What a launcher sends by itself after its first state is none,
// because one that takes no orders can send it too.
func (d *Launchers) Listen(podUID string) (heard <-chan struct{}, stop func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	listens := make(chan struct{})
	d.listening[listens] = podUID
	return listens, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.listening, listens)
	}
}

// Refuse closes the pod to every further launcher until allow runs. It changes nothing and returns false where heard
// is closed, where the daemon still judges the hello of a launcher of the pod, and where a launcher of the pod is
// connected that is not silent. Where the pod is closed already, allow opens nothing: only who closed it opens it. It
// holds the lock that every connection takes, so silent must not wait.
func (d *Launchers) Refuse(podUID string, heard <-chan struct{}, silent func(*Session) bool) (allow func(), refused bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	select {
	case <-heard:
		return nil, false
	default:
	}
	if d.arriving[podUID] != 0 {
		return nil, false
	}
	for _, session := range d.sessions {
		if session.PodUID == podUID && !silent(session) {
			return nil, false
		}
	}
	if d.refused[podUID] {
		return func() {}, true
	}
	d.refused[podUID] = true
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.refused, podUID)
	}, true
}

// ReadyInPod is every launcher of the pod that is connected and has told its state.
func (d *Launchers) ReadyInPod(podUID string) []*Session {
	return slices.DeleteFunc(d.Sessions(), func(s *Session) bool { return s.PodUID != podUID || !s.Ready() })
}

// AwaitOther returns a launcher of the pod that is none of known once it has told its state, and waits for one
// until ctx ends.
func (d *Launchers) AwaitOther(ctx context.Context, podUID string, known []*Session) (*Session, error) {
	return awaitReady(ctx, func() *Session {
		for _, session := range d.Sessions() {
			if session.PodUID == podUID && !slices.Contains(known, session) && session.Ready() {
				return session
			}
		}
		return nil
	})
}

// Await returns the pod's current launcher once it has told its state, and waits for one until ctx ends.
func (d *Launchers) Await(ctx context.Context, token claim.Token, podUID string) (*Session, error) {
	return awaitReady(ctx, func() *Session { return d.forPod(token, podUID) })
}

func awaitReady(ctx context.Context, current func() *Session) (*Session, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		session := current()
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

// RequestNotWritten reports a failure before a request frame reached the writer.
type RequestNotWritten struct{ error }

func (e RequestNotWritten) Unwrap() error { return e.error }

var errClosedBeforeWrite = RequestNotWritten{errors.New("launcher connection closed")}

func (d *Launchers) RequestSession(ctx context.Context, session *Session, frame shimwire.Frame, id string) (shimwire.Frame, *Session, error) {
	answer, replied, err := d.requestSession(ctx, session, frame, id, nil)
	return answer.frame, replied, err
}

func (d *Launchers) requestSession(ctx context.Context, session *Session, frame shimwire.Frame, id string, canWrite func() bool) (launcherReply, *Session, error) {
	waiter := make(chan launcherReply, 1)
	session.mu.Lock()
	if err := ctx.Err(); err != nil {
		session.mu.Unlock()
		return launcherReply{}, nil, RequestNotWritten{err}
	}
	if session.closed || session.write == nil {
		session.mu.Unlock()
		return launcherReply{}, nil, errClosedBeforeWrite
	}
	if canWrite != nil && !canWrite() {
		session.mu.Unlock()
		return launcherReply{}, nil, RequestNotWritten{errors.New("the launcher has accounted for the start")}
	}
	session.waiters[id] = waiter
	deadline := time.Now().Add(writeBound)
	ctxBound := false
	if until, ok := ctx.Deadline(); ok && until.Before(deadline) {
		deadline, ctxBound = until, true
	}
	err := session.conn.SetWriteDeadline(deadline)
	if err == nil {
		err = d.writeFrame(ctx, session, frame)
		_ = session.conn.SetWriteDeadline(time.Time{})
	} else {
		err = RequestNotWritten{err}
	}
	session.mu.Unlock()
	defer func() {
		session.mu.Lock()
		delete(session.waiters, id)
		session.mu.Unlock()
	}()
	if err != nil {
		session.Close()
		if errors.Is(err, os.ErrDeadlineExceeded) && (ctxBound || ctx.Err() != nil) {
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
		if current != session {
			return launcherReply{}, nil, errors.New("launcher process changed before its answer was confirmed")
		}
		return answer, session, nil
	case <-ctx.Done():
		return launcherReply{}, nil, ctx.Err()
	}
}

func (d *Launchers) writeFrame(ctx context.Context, session *Session, frame shimwire.Frame) error {
	cut := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cut)
		_ = session.conn.SetWriteDeadline(time.Now())
	})
	err := session.write.WriteFrame(frame)
	if !stop() {
		<-cut
	}
	return err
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
	return !session.closed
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
	if err := d.recordAgentRun(ctx, token, session, command); err != nil {
		return RequestNotWritten{err}
	}
	if command.Agent != nil {
		order := *command.Agent
		order.CallLimits = d.AgentRuns.CallLimits()
		command.Agent = &order
	}
	answer, _, err := d.requestSession(ctx, session, command, command.ID, nil)
	if err != nil {
		return err
	}
	result, ok := answer.frame.(shimwire.LauncherStartResult)
	if !ok {
		return fmt.Errorf("launcher %s start: got %T", token, answer.frame)
	}
	if !result.OK {
		absent := result.RunningGeneration == 0 && answer.startedGeneration < command.Generation &&
			result.Disposition == shimwire.StartNotStarted
		return StartRefusal{token: token, generation: command.Generation, reason: result.Error, session: result.Session,
			waitsFor: result.WaitsFor, noProcessStarted: absent, CheckoutUnavailable: result.CheckoutUnavailable}
	}
	if result.RunningGeneration != command.Generation {
		return fmt.Errorf("launcher %s start generation %d: answered OK naming generation %d", token, command.Generation, result.RunningGeneration)
	}
	return nil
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
		if child := session.state.Child; child != nil && child.Generation == command.Generation {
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
