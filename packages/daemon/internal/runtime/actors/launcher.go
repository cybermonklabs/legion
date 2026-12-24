package actors

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

type launcherRegistry struct {
	mu      sync.Mutex
	streams map[launcherKey]*launcherStream
	changed chan struct{}
}

type launcherKey struct {
	uid  string
	role claim.Role
}

type launcherStream struct {
	registry *launcherRegistry
	key      launcherKey
	row      store.ActorOwnerRecord
	hello    shimwire.LauncherHello
	onDrain  func(store.ActorOwnerRecord)
	admit    func() bool

	mu        sync.Mutex
	conn      net.Conn
	writer    *shimwire.Writer
	state     shimwire.LauncherState
	reported  bool
	ready     chan struct{}
	done      chan struct{}
	writeTurn chan struct{}
	waiter    *launcherReply
}

type launcherReply struct {
	key    string
	answer chan shimwire.Frame
}

type Launcher struct {
	owner *Runtime
	row   store.ActorOwnerRecord
}

func (r *Runtime) Launcher(ctx context.Context, row store.ActorOwnerRecord) (*Launcher, error) {
	if _, err := r.ref(row, true); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Launcher{owner: r, row: row}, nil
}

func (r *Runtime) LauncherResolver() stream.LauncherResolver {
	return func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if r.opts.ResolveLauncher == nil {
			return nil, shimwire.LauncherHelloAck{}, "actor launcher credentials are not configured"
		}
		row, err := r.opts.ResolveLauncher(ctx, hello)
		role := claim.Role(hello.Role)
		if err != nil || row.Key.Project != r.project || row.Atespace != r.atespace || row.ActorUID == "" ||
			row.ActorUID != hello.PodUID || row.ActorName != hello.Sandbox || row.IntendedState == "deleted" ||
			!slices.Contains(r.opts.RoleList(row), role) {
			return nil, shimwire.LauncherHelloAck{}, "launcher does not match a held actor and role"
		}
		s := &launcherStream{registry: &r.launchers, key: launcherKey{row.ActorUID, role}, row: row, hello: hello,
			ready: make(chan struct{}), done: make(chan struct{}), writeTurn: make(chan struct{}, 1)}
		s.onDrain = r.opts.LauncherDrain
		if r.bootstrap != nil {
			s.admit = func() bool {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				current, err := r.ActorOwner(ctx, row.Key)
				if err != nil || current.ActorUID != row.ActorUID || current.LauncherGeneration != row.LauncherGeneration || current.IntendedState == "deleted" {
					return false
				}
				_, _, err = r.store.ActorLauncherBinding(ctx, row.ActorUID, row.LauncherGeneration)
				return err == nil
			}
		}
		return s, shimwire.LauncherHelloAck{StoreDiagnostics: r.bootstrap != nil && r.bootstrap.Diagnostics}, ""
	}
}

func (g *launcherRegistry) signalLocked() {
	if g.changed != nil {
		close(g.changed)
	}
	g.changed = make(chan struct{})
}

func (g *launcherRegistry) fence(uid string, generation int64) {
	g.mu.Lock()
	var closing []*launcherStream
	for key, stream := range g.streams {
		if key.uid == uid && stream.row.LauncherGeneration == generation {
			closing = append(closing, stream)
		}
	}
	g.mu.Unlock()
	for _, stream := range closing {
		stream.close()
	}
}
func (s *launcherStream) ServeLauncher(conn net.Conn, reader *bufio.Reader, writer *shimwire.Writer) {
	s.mu.Lock()
	s.conn, s.writer = conn, writer
	s.mu.Unlock()
	g := s.registry
	g.mu.Lock()
	if s.admit != nil && !s.admit() {
		g.mu.Unlock()
		s.close()
		return
	}
	if g.streams == nil {
		g.streams = make(map[launcherKey]*launcherStream)
	}
	old := g.streams[s.key]
	g.streams[s.key] = s
	g.signalLocked()
	g.mu.Unlock()
	if old != nil {
		old.close()
	}
	defer s.close()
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
		if state, ok := frame.(shimwire.LauncherState); ok {
			s.mu.Lock()
			oldDrains := s.state.Health
			drain := state.Health != nil && state.Health.Drains > 0 && (oldDrains == nil || state.Health.Drains > oldDrains.Drains)
			s.state = state
			if !s.reported {
				s.reported = true
				close(s.ready)
			}
			s.mu.Unlock()
			if drain && s.onDrain != nil {
				go s.onDrain(s.row)
			}
			continue
		}
		key := responseKey(frame)
		if key == "" {
			continue
		}
		s.mu.Lock()
		if current := s.waiter; current != nil && current.key == key {
			select {
			case current.answer <- frame:
			default:
			}
		}
		s.mu.Unlock()
	}
}

func (s *launcherStream) close() {
	s.mu.Lock()
	select {
	case <-s.done:
		s.mu.Unlock()
		return
	default:
		close(s.done)
	}
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	s.registry.mu.Lock()
	if s.registry.streams[s.key] == s {
		delete(s.registry.streams, s.key)
		s.registry.signalLocked()
	}
	s.registry.mu.Unlock()
}

func (l *Launcher) find(role claim.Role) (*launcherStream, <-chan struct{}) {
	g := &l.owner.launchers
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.changed == nil {
		g.changed = make(chan struct{})
	}
	s := g.streams[launcherKey{l.row.ActorUID, role}]
	if s != nil && s.row.LauncherGeneration != l.row.LauncherGeneration {
		s = nil
	}
	return s, g.changed
}

func (l *Launcher) wait(ctx context.Context, role claim.Role) (*launcherStream, error) {
	for {
		s, changed := l.find(role)
		if s != nil {
			select {
			case <-s.ready:
				return s, nil
			case <-s.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			select {
			case <-changed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
}

func (s *launcherStream) ask(ctx context.Context, key string, frame shimwire.Frame) (shimwire.Frame, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	select {
	case s.writeTurn <- struct{}{}:
		defer func() { <-s.writeTurn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, net.ErrClosed
	}
	request := &launcherReply{key: key, answer: make(chan shimwire.Frame, 1)}
	s.mu.Lock()
	s.waiter = request
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.waiter = nil; s.mu.Unlock() }()
	deadline, _ := ctx.Deadline()
	if err := s.conn.SetWriteDeadline(deadline); err != nil {
		return nil, err
	}
	if err := s.writer.WriteFrame(frame); err != nil {
		s.close()
		return nil, err
	}
	select {
	case reply := <-request.answer:
		return reply, nil
	case <-ctx.Done():
		s.close()
		return nil, ctx.Err()
	case <-s.done:
		return nil, net.ErrClosed
	}
}

func responseKey(frame shimwire.Frame) string {
	var id, command string
	switch f := frame.(type) {
	case shimwire.LauncherStartResult:
		id = f.ID
	case shimwire.LauncherStopResult:
		id = f.ID
	case shimwire.LauncherAdmissionResult:
		id = f.TransitionID
	case shimwire.LauncherTransitionResult:
		id, command = f.TransitionID, f.Command
	case shimwire.LauncherNonceResult:
		id = f.ID
	case shimwire.LauncherRoleKeyResult:
		id = f.ID
	case shimwire.ActorDiagnosticResult:
		id = f.ID
	case shimwire.ReadUnpushedResult:
		id = f.ID
	case shimwire.LauncherProbeResult:
		id = f.ID
	case shimwire.WorkspaceWorkResult:
		id = f.ID
	default:
		return ""
	}
	return frame.FrameType() + "/" + command + "/" + id
}

func (l *Launcher) Start(ctx context.Context, role claim.Role, req shimwire.LauncherStart) (shimwire.LauncherStartResult, error) {
	s, err := l.wait(ctx, role)
	if err != nil {
		return shimwire.LauncherStartResult{}, err
	}
	frame, err := s.ask(ctx, responseKey(shimwire.LauncherStartResult{ID: req.ID}), req)
	if err != nil {
		return shimwire.LauncherStartResult{}, err
	}
	return frame.(shimwire.LauncherStartResult), nil
}

func (l *Launcher) Stop(ctx context.Context, role claim.Role, req shimwire.LauncherStop) error {
	s, err := l.wait(ctx, role)
	if err != nil {
		return err
	}
	frame, err := s.ask(ctx, responseKey(shimwire.LauncherStopResult{ID: req.ID}), req)
	if err != nil {
		return err
	}
	result := frame.(shimwire.LauncherStopResult)
	if !result.OK {
		return errors.New(result.Error)
	}
	return nil
}

func (l *Launcher) State(role claim.Role) (shimwire.LauncherState, bool) {
	s, _ := l.find(role)
	if s == nil {
		return shimwire.LauncherState{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.reported
}

func (l *Launcher) ReadUnpushed(ctx context.Context, req shimwire.ReadUnpushed) (shimwire.ReadUnpushedResult, error) {
	for _, role := range l.owner.opts.RoleList(l.row) {
		s, _ := l.find(role)
		if s == nil || !s.hello.ReadsWorkspace {
			continue
		}
		frame, err := s.ask(ctx, responseKey(shimwire.ReadUnpushedResult{ID: req.ID}), req)
		if err == nil {
			return frame.(shimwire.ReadUnpushedResult), nil
		}
		return shimwire.ReadUnpushedResult{}, err
	}
	return shimwire.ReadUnpushedResult{}, fmt.Errorf("no authenticated workspace reader for actor %s", l.row.ActorUID)
}
