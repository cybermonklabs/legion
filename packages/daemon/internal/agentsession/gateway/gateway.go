package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"path"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type Log interface {
	Create(ctx context.Context, creator event.Actor, s sessionlog.SessionSpec) (uuid.UUID, error)
	CreateWithOpts(ctx context.Context, creator event.Actor, s sessionlog.SessionSpec, opts sessionlog.CreateOpts) (uuid.UUID, error)
	AppendInput(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Event, opts sessionlog.AppendOpts) (seq int64, dup bool, err error)
	Permit(ctx context.Context, sid uuid.UUID, actor event.Actor, action access.Action) error
	OpenReplay(ctx context.Context, sid uuid.UUID, afterSeq *int64) (*sessionlog.Replay, sessionlog.ReplayStart, error)
	Head(ctx context.Context, sid uuid.UUID) (sessionlog.Head, error)
	TurnAt(ctx context.Context, sid uuid.UUID, seq int64) (int, error)
	StopOutcome(ctx context.Context, sid uuid.UUID, deliveryID string) (sessionlog.StopOutcome, error)
	WaitStopOutcome(ctx context.Context, sid uuid.UUID, deliveryID string) (sessionlog.StopOutcome, error)
	StopStatus(ctx context.Context, sid uuid.UUID) (sessionlog.StopStatus, error)
	Activities(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]sessionlog.Activity, error)
	Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error)
	Follow(ctx context.Context, subscriber string) (<-chan sessionlog.Notice, error)
	PutAgentDefinition(ctx context.Context, name string, body []byte) (digest string, err error)
	InputAgent(ctx context.Context, sid uuid.UUID) (sessionlog.SessionSpec, []byte, *event.WindowHead, error)
}

type Options struct {
	Agent               string
	Agents              func(name string) (body []byte, path string, err error)
	Deployment          agentdef.Deployment
	SkillDirs           []string
	Rules               []string
	Executor            string
	Version             string
	StdioActor          event.Actor
	RequireToolUser     bool
	ToolUsers           map[string]bool
	PeerUsers           map[uint32]PeerUser
	PeerSessions        SessionCgroupLookup
	Pods                Pods
	Retirements         Retirements
	PeerCgroupRoot      string
	Logger              *slog.Logger
	ConnectionActivity  func(delta int)
	beforePromptHandler func()
	beforeStopCommit    func()
}

type Gateway struct {
	log             Log
	opts            Options
	checkPromptSize bool
	stopped         chan struct{}

	mu      sync.Mutex
	streams map[uuid.UUID]map[*stream]struct{}
}

var ErrNoticesStopped = errors.New("gateway: the log's commit notices stopped, so no stream can move")

var errLiveConnectionBudget = errors.New("gateway: ACP connection exceeded its 16 MiB pending live update budget")

func New(ctx context.Context, log Log, opts Options) (*Gateway, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.RequireToolUser && len(opts.ToolUsers) == 0 {
		return nil, errors.New("gateway: owner isolation requires a nonempty tool-user list")
	}
	if err := validatePeerUsers(opts.ToolUsers, opts.PeerUsers); err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	if len(opts.PeerUsers) != 0 && (opts.PeerSessions == nil || !path.IsAbs(opts.PeerCgroupRoot) || path.Clean(opts.PeerCgroupRoot) != opts.PeerCgroupRoot) {
		return nil, errors.New("gateway: peer users need the delegated cgroup root and its session lookup")
	}
	opts.ToolUsers = maps.Clone(opts.ToolUsers)
	opts.PeerUsers = maps.Clone(opts.PeerUsers)
	notices, err := log.Follow(ctx, "gateway")
	if err != nil {
		return nil, fmt.Errorf("gateway: follow the log's commits: %w", err)
	}
	g := &Gateway{log: log, opts: opts, stopped: make(chan struct{}), streams: map[uuid.UUID]map[*stream]struct{}{}}
	g.checkPromptSize = len(opts.Deployment.Providers) != 0
	go g.follow(ctx, notices)
	return g, nil
}

func (g *Gateway) follow(ctx context.Context, notices <-chan sessionlog.Notice) {
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-notices:
			if !ok {
				if ctx.Err() == nil {
					g.opts.Logger.Error(ErrNoticesStopped.Error())
					close(g.stopped)
				}
				return
			}
			g.kickNotice(n.Session, n.StateChanged)
		}
	}
}

func (g *Gateway) kick(sid uuid.UUID) {
	g.kickNotice(sid, false)
}

func (g *Gateway) kickNotice(sid uuid.UUID, stateChanged bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if sid != uuid.Nil {
		for s := range g.streams[sid] {
			if stateChanged {
				s.kickState()
			} else {
				s.kickNow()
			}
		}
		return
	}
	for _, streams := range g.streams {
		for s := range streams {
			s.kickState()
			s.kickNow()
		}
	}
}

func (g *Gateway) attach(s *stream) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.streams[s.sid] == nil {
		g.streams[s.sid] = map[*stream]struct{}{}
	}
	g.streams[s.sid][s] = struct{}{}
}

func (g *Gateway) detach(s *stream) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.streams[s.sid], s)
	if len(g.streams[s.sid]) == 0 {
		delete(g.streams, s.sid)
	}
}

func (g *Gateway) Delta(session uuid.UUID, turn, step int, thought bool, text string) {
	g.offer(session, live{turn: turn, step: step, thought: thought, text: text})
}

func (g *Gateway) AttemptFailed(session uuid.UUID, turn, step int, reason string) {
	g.offer(session, live{turn: turn, step: step, failed: true, text: reason})
}

func (g *Gateway) Wait(session uuid.UUID, turn int, until time.Time, reason string) {
	g.offer(session, live{turn: turn, waitUntil: &until, text: reason})
}

func (g *Gateway) Committed(ev event.Event) {
	g.kick(ev.Session)
}

func (g *Gateway) offer(session uuid.UUID, l live) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for s := range g.streams[session] {
		s.offerLive(l)
	}
}

func (g *Gateway) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	if !directActor(g.opts.StdioActor) {
		return fmt.Errorf("gateway: invalid stdio actor %q; name a person or service with harness.stdio_actor or --stdio-actor", g.opts.StdioActor)
	}
	return g.serve(ctx, in, out, nil, g.opts.StdioActor, "")
}

func (g *Gateway) Serve(ctx context.Context, ln net.Listener, callers []access.Caller) error {
	if len(callers) == 0 {
		return errors.New("gateway: a listener needs at least one caller")
	}
	identities := make([]tokenCaller, 0, len(callers))
	seen := make(map[[sha256.Size]byte]event.Actor, len(callers))
	for i, caller := range callers {
		if !directActor(caller.Actor) {
			return fmt.Errorf("gateway: caller %d has invalid actor %q; name a person or service", i+1, caller.Actor)
		}
		if len(caller.Token) == 0 {
			return fmt.Errorf("gateway: caller %s has an empty token", caller.Actor)
		}
		if g.opts.RequireToolUser && !g.opts.ToolUsers[caller.ToolUser] {
			return fmt.Errorf("gateway: caller %s has no listed tool user", caller.Actor)
		}
		sum := sha256.Sum256(caller.Token)
		if other, ok := seen[sum]; ok {
			return fmt.Errorf("gateway: callers %s and %s share a token", other, caller.Actor)
		}
		seen[sum] = caller.Actor
		identities = append(identities, tokenCaller{actor: caller.Actor, digest: sum, toolUser: caller.ToolUser})
	}
	return g.acceptLoop(ctx, ln, identities, func() (net.Conn, identify, error) {
		nc, err := ln.Accept()
		return nc, nil, err
	})
}

// identify names an accepted connection before it is served: its actor and tool user.
type identify func(context.Context) (event.Actor, string, error)

func (g *Gateway) acceptLoop(ctx context.Context, ln io.Closer, callers []tokenCaller, accept func() (net.Conn, identify, error)) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-ctx.Done():
		case <-g.stopped:
			cancel(ErrNoticesStopped)
		}
		_ = ln.Close()
	}()
	for {
		nc, who, err := accept()
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("gateway: accept: %w", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			stop := context.AfterFunc(ctx, func() { _ = nc.Close() })
			defer stop()
			defer nc.Close()
			actor, toolUser := event.Actor{}, ""
			if who != nil {
				var err error
				if actor, toolUser, err = who(ctx); err != nil {
					g.opts.Logger.Warn("gateway: refused a connection", "error", err)
					return
				}
			}
			_ = g.serve(ctx, nc, nc, callers, actor, toolUser)
		}()
	}
}

func directActor(actor event.Actor) bool {
	return (actor.Kind == event.ActorPerson || actor.Kind == event.ActorService) && actor.Via == "" && actor.CanAct()
}

type tokenCaller struct {
	actor    event.Actor
	digest   [sha256.Size]byte
	toolUser string
}

func (g *Gateway) serve(ctx context.Context, in io.Reader, out io.Writer, callers []tokenCaller, actor event.Actor, toolUser string) error {
	if g.opts.ConnectionActivity != nil {
		g.opts.ConnectionActivity(1)
		defer g.opts.ConnectionActivity(-1)
	}
	c := newConn(ctx, g, callers, actor)
	c.toolUser = toolUser
	defer c.close()
	side := acp.NewAgentSideConnection(c, responseWatch{w: out, c: c}, newDeliveryReader(in, c.id, c.arrive, c.ready))
	side.SetLogger(g.opts.Logger)
	c.side = side
	close(c.ready)
	select {
	case <-side.Done():
		return nil
	case <-c.ctx.Done():
		cause := context.Cause(c.ctx)
		if errors.Is(cause, errLiveConnectionBudget) {
			g.opts.Logger.Warn("gateway: closing a slow ACP connection", "connection", c.id, "error", cause)
		}
		return cause
	case <-g.stopped:
		return ErrNoticesStopped
	}
}
