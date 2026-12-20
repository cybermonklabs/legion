// Package gateway serves harness sessions to clients over ACP, the Agent Client Protocol (version
// 1). It writes only what clients send, inputs and cancel and compaction requests, to the session
// log, and it streams each session's committed events back as session/update notifications. It
// drives no turn: a driver that holds the session's lease does. So a client needs no connection to
// any driver, and the gateway keeps no session state that the log does not hold.
//
// ACP v1 has no delivery id, no wake flag and no turn-result code; the gateway reads them from
// session/prompt's _meta, answers them in the Legion methods and notification of legion.go, all
// named under Namespace, and states these extensions in initialize.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Log is the part of the session log the gateway reads and writes. sessionlog.Log has it.
type Log interface {
	Create(ctx context.Context, s sessionlog.SessionSpec) (uuid.UUID, error)
	AppendInput(ctx context.Context, sid uuid.UUID, in event.Event) (seq int64, dup bool, err error)
	Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error)
	Range(ctx context.Context, sid uuid.UUID, from, to int64) ([]event.Event, error)
	Wake(ctx context.Context) (<-chan uuid.UUID, error)
}

// Options configure a Gateway.
type Options struct {
	// Agent is the agent definition of a session that session/new names none for.
	Agent string
	// Executor names the executor whose machine holds the cwd of session/new: the workspace of a
	// new session is that directory on that executor.
	Executor string
	// Version is the agentInfo version initialize answers.
	Version string
	// Logger takes the gateway's diagnostics and each connection's; nil is slog.Default().
	Logger *slog.Logger
}

// Gateway serves sessions over ACP. Each connection, over stdio or a network listener, gets its
// own ACP agent; every connection of one Gateway shares its log and its wake listener.
type Gateway struct {
	log  Log
	opts Options

	mu      sync.Mutex
	streams map[uuid.UUID]map[*stream]struct{}
}

// New is a Gateway on log. It listens for the log's wakes until ctx ends: the streams of every
// connection move only on them.
func New(ctx context.Context, log Log, opts Options) (*Gateway, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	wakes, err := log.Wake(ctx)
	if err != nil {
		return nil, fmt.Errorf("gateway: listen for the log's wakes: %w", err)
	}
	g := &Gateway{log: log, opts: opts, streams: map[uuid.UUID]map[*stream]struct{}{}}
	go g.relayWakes(ctx, wakes)
	return g, nil
}

// relayWakes kicks the streams of each session the log reports, and every stream on uuid.Nil,
// which the log yields after it redialled: a notification sent while it was down is lost.
func (g *Gateway) relayWakes(ctx context.Context, wakes <-chan uuid.UUID) {
	for {
		select {
		case <-ctx.Done():
			return
		case sid, ok := <-wakes:
			if !ok {
				if ctx.Err() == nil {
					g.opts.Logger.Error("gateway: the log's wake channel closed; streams no longer move")
				}
				return
			}
			g.mu.Lock()
			for sessionID, streams := range g.streams {
				if sid != uuid.Nil && sessionID != sid {
					continue
				}
				for s := range streams {
					s.kickNow()
				}
			}
			g.mu.Unlock()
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

// Delta is a piece of a model reply still streaming. Only a driver in this process sees one, so
// clients get token deltas only when the gateway and the driver run together; apart, a client
// sees each reply when it commits.
type Delta struct {
	Session uuid.UUID
	Turn    int
	Step    int
	// Thought marks reasoning text rather than the reply's message.
	Thought bool
	Text    string
	// Failed says the model's attempt at this step stopped part way and the next listed model
	// answers instead; Text, if any, says why. ACP cannot take back text a client already shows,
	// so the client is told in the stream, before the next model's text.
	Failed bool
}

// Delta hands d to every connection streaming its session. It never blocks the caller: a stream
// whose client reads too slowly drops it, and then shows the committed reply whole.
func (g *Gateway) Delta(d Delta) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for s := range g.streams[d.Session] {
		s.offerDelta(d)
	}
}

// ServeStdio serves one ACP connection that reads its client's messages from in and writes its
// own to out, as an agent a client starts as a child process does. It returns when the client
// disconnects or ctx ends.
func (g *Gateway) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	c := newConn(ctx, g)
	defer c.close()
	side := acp.NewAgentSideConnection(c, out, gatedReader{r: in, open: c.ready})
	side.SetLogger(g.opts.Logger)
	c.side = side
	close(c.ready)
	select {
	case <-side.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// gatedReader reads r once open is closed. NewAgentSideConnection starts reading before it sets
// the field its request handlers read (acp-go-sdk v0.20.0, agent.go), so a request that arrived
// at once raced the constructor; nothing is read until the constructor has returned.
type gatedReader struct {
	r    io.Reader
	open <-chan struct{}
}

func (g gatedReader) Read(p []byte) (int, error) {
	<-g.open
	return g.r.Read(p)
}

// Serve accepts ACP connections on ln, each carrying the same newline-delimited JSON-RPC as
// stdio, until ctx ends; then it closes ln and every connection it accepted.
func (g *Gateway) Serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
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
			_ = g.ServeStdio(ctx, nc, nc)
		}()
	}
}
