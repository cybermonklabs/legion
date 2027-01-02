// Package acprelay carries ACP between Dispatch and the program beside an agent, over NATS. Dispatch
// dials an agent's session with a Dialer, and the program answers with Serve. It carries bytes, and neither
// side reads them. A fault closes the connection of one viewer; nothing is sent again.
//
// A session the NATS auth service admits holds a grant of its own, natsgrant.Session. It answers the
// viewers of its own session on the ACP relay (envoy.acp.<session>.*); only Dispatch's grant opens a
// viewer, and no machine's grant reaches those subjects.
package acprelay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/id"
)

const (
	kind   = "Acp"
	number = "Acp-N"
	taken  = "Acp-Taken"
	room   = "Acp-Room"

	opened  = "opened"
	refused = "refused"
	data    = "data"
	closed  = "close"
	// left is the reason of an end without a fault: Dispatch closed, or the agent did and all that it said
	// is on its way. It alone reads as io.EOF.
	left = "closed"

	viewersMost = 64
	pieceMost   = 32 << 10
	// pieceCost is what NATS and the reader need for a piece beside its bytes.
	pieceCost = 512
	// roomEach is what a side may send before the other one took it. The viewers of many
	// agents share a connection of Dispatch, and NATS cuts a client for which 64 MiB wait. It counts what it
	// is just writing until all of it is written, and the readers give new room meanwhile: so twice the room
	// of all viewers, and 100 viewers fit (viewersEach). A round trip between Dispatch and an agent can take
	// 50 ms, so with less room a long answer would be slow.
	roomEach = 256 << 10

	answerWait = 10 * time.Second
	aliveEvery = 10 * time.Second
	// How long the agent has to take what a viewer sent before it left, and a viewer to get what the agent
	// said before the program ends.
	restWait = 2 * time.Second
	// A viewer can take restWait twice. The launcher ends the program after 5 seconds.
	endWait = 2 * restWait
)

var (
	// ErrNobody: no program serves the session now.
	ErrNobody = errors.New("acprelay: no program serves this session")
	// ErrRefused: the program is there, but has no connection to the agent.
	ErrRefused = errors.New("acprelay: the program beside the agent refused")
)

// Subject is a subject of the relay for one session, or for each with "*". Dispatch sends "open" and
// "down.*", and the session's own login sends "up.*".
func Subject(session, part string) string { return "envoy.acp." + session + "." + part }

// Dial opens a connection to the agent of a session. At most a hundred fit on nc; a Dialer counts them.
func Dial(ctx context.Context, nc *nats.Conn, session string) (io.ReadWriteCloser, error) {
	return within(ctx, func() (*conn, error) { return dial(ctx, nc, session) })
}

// within answers at the end of ctx also while nats.go holds a connection that stalls, for up to a minute. It
// closes a viewer that open brings after that.
func within(ctx context.Context, open func() (*conn, error)) (io.ReadWriteCloser, error) {
	type opened struct {
		viewer *conn
		err    error
	}
	came := make(chan opened, 1)
	go func() {
		viewer, err := open()
		came <- opened{viewer, err}
	}()
	select {
	case now := <-came:
		if now.err != nil {
			return nil, now.err
		}
		return now.viewer, nil
	case <-ctx.Done():
		go func() {
			if late := <-came; late.err == nil {
				_ = late.viewer.Close()
			}
		}()
		return nil, fmt.Errorf("acprelay: the dial ended without an answer: %w", context.Cause(ctx))
	}
}

func dial(ctx context.Context, nc *nats.Conn, session string) (*conn, error) {
	up := Subject(session, "up."+id.New())
	in, err := nc.SubscribeSync(up)
	if err != nil {
		return nil, err
	}
	if err := nc.PublishMsg(&nats.Msg{Subject: Subject(session, "open"), Reply: up}); err != nil {
		return nil, errors.Join(err, in.Unsubscribe())
	}
	waiting, stop := context.WithTimeout(ctx, answerWait)
	defer stop()
	answer, err := in.NextMsgWithContext(waiting)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		err = ErrNobody
	case err != nil:
		err = fmt.Errorf("acprelay: the program beside the agent did not answer: %w", err)
	case answer.Header.Get(kind) == refused:
		err = fmt.Errorf("%w: %s", ErrRefused, answer.Data)
	case answer.Header.Get(kind) != opened || !under(string(answer.Data), Subject(session, "down.")):
		err = errors.New("acprelay: the program beside the agent gave no address")
	}
	if err != nil {
		return nil, errors.Join(err, in.Unsubscribe())
	}
	return start(nc, in, string(answer.Data), aliveEvery), nil
}

// under reports whether name is one subject with one part after prefix.
func under(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	return ok && rest != "" && !strings.ContainsAny(rest, ".*> \t\r\n")
}

// Serve answers the viewers of one session until ctx ends. Each gets a connection of its own from dial.
// It returns when each viewer has ended and NATS has read what was sent to them, so the caller can close nc
// then. It returns at the latest endWait after the end of ctx: while NATS stalls, nats.go holds each call,
// whatever the call's context says.
func Serve(ctx context.Context, nc *nats.Conn, session string, dial func(context.Context) (io.ReadWriteCloser, error), log *slog.Logger) error {
	free := make(chan struct{}, viewersMost)
	in, err := nc.Subscribe(Subject(session, "open"), func(asked *nats.Msg) {
		// NATS can be made to deliver a stored message here. It sets another reply subject then.
		if !under(asked.Reply, Subject(session, "up.")) {
			return
		}
		refuse := func(why string) {
			_ = nc.PublishMsg(&nats.Msg{Subject: asked.Reply, Header: nats.Header{kind: {refused}}, Data: []byte(why)})
		}
		select {
		case free <- struct{}{}:
		default:
			refuse(fmt.Sprintf("the agent has %d viewers already", viewersMost))
			return
		}
		go func() {
			defer func() { <-free }()
			if err := view(ctx, nc, session, asked.Reply, dial); err != nil {
				log.Warn("a viewer was refused", "error", err)
				refuse(err.Error())
			}
		}()
	})
	if err != nil {
		return err
	}
	<-ctx.Done()
	rest, stop := context.WithTimeout(context.WithoutCancel(ctx), endWait)
	defer stop()
	go func() {
		defer stop()
		_ = in.Unsubscribe()
		for range viewersMost {
			free <- struct{}{}
		}
		_ = nc.FlushWithContext(rest)
	}()
	<-rest.Done()
	return ctx.Err()
}

func view(ctx context.Context, nc *nats.Conn, session, up string, dial func(context.Context) (io.ReadWriteCloser, error)) error {
	agent, err := dial(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = agent.Close() }()
	// NATS can hold each call until the viewer is there.
	opening := context.AfterFunc(ctx, func() { _ = agent.Close() })
	defer opening()
	down := Subject(session, "down."+id.New())
	in, err := nc.SubscribeSync(down)
	if err != nil {
		return err
	}
	if err := nc.PublishMsg(&nats.Msg{Subject: up, Header: nats.Header{kind: {opened}}, Data: []byte(down)}); err != nil {
		return errors.Join(err, in.Unsubscribe())
	}
	viewer := start(nc, in, up, aliveEvery)
	opening()
	said := make(chan struct{})
	go func() {
		defer close(said)
		if _, err := io.Copy(viewer, agent); err != nil {
			viewer.end("lost", err)
		}
		_ = viewer.Close()
	}()
	// Often ctx ends because the agent did, and its last words are still on their way.
	defer context.AfterFunc(ctx, func() {
		select {
		case <-said:
		case <-time.After(restWait):
			viewer.end("stopped", io.ErrClosedPipe)
		}
	})()
	emptied := make(chan struct{})
	go func() {
		_, _ = io.Copy(agent, viewer)
		close(emptied)
		// An agent that left takes nothing more, but the viewer still gets what it said before.
		_, _ = io.Copy(io.Discard, viewer)
	}()
	<-viewer.done
	rest := time.After(restWait)
	for _, last := range []chan struct{}{emptied, viewer.told} {
		select {
		case <-last:
		case <-rest:
			return nil
		}
	}
	return nil
}

// conn is one end of a viewer's connection. It sends to the subject to, and takes only what names that
// subject as its reply: a second program of the session has another one.
type conn struct {
	nc   *nats.Conn
	in   *nats.Subscription
	to   string
	done chan struct{}
	told chan struct{} // the other side was told of the end

	// patience is how long the other side may be silent, or take nothing while this one has more for it.
	patience time.Duration

	// writing is held for a whole Write.
	writing sync.Mutex

	// sending is held for one piece. A NATS connection that stalls can hold it long, so nothing that ends
	// this side waits for it.
	sending sync.Mutex
	sent    uint64
	quiet   bool

	mu    sync.Mutex
	moved *sync.Cond // got, theirs, room or cause
	got   [][]byte
	cause error
	// Bytes and the cost of each piece, all counted from the start. This side sent given; the other one
	// took theirs of it and has room up to room. Of the other's, came is here, this side took took, and
	// it said that it has room up to allowed.
	given, theirs, room int
	came, took, allowed int
	due                 chan struct{}
}

func start(nc *nats.Conn, in *nats.Subscription, to string, beat time.Duration) *conn {
	c := &conn{
		nc: nc, in: in, to: to, done: make(chan struct{}), told: make(chan struct{}), patience: 3 * beat, quiet: true,
		room: roomEach, allowed: roomEach, due: make(chan struct{}, 1),
	}
	c.moved = sync.NewCond(&c.mu)
	go c.receive()
	go c.alive(beat / 2)
	return c
}

// Read gives what came before the end, and then the cause of the end.
func (c *conn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.got) == 0 && c.cause == nil {
		c.moved.Wait()
	}
	if len(c.got) == 0 {
		return 0, c.cause
	}
	n := copy(p, c.got[0])
	c.took += n
	if c.got[0] = c.got[0][n:]; len(c.got[0]) == 0 {
		c.got = slices.Delete(c.got, 0, 1)
		c.took += pieceCost
	}
	if c.took+roomEach-c.allowed >= roomEach/4 {
		select {
		case c.due <- struct{}{}:
		default:
		}
	}
	return n, nil
}

func (c *conn) receive() {
	silent := time.AfterFunc(c.patience, func() { c.end("silent", errors.New("acprelay: the other side is silent")) })
	defer silent.Stop()
	for want := uint64(1); ; {
		msg, err := c.in.NextMsgWithContext(context.Background())
		switch {
		case err != nil:
			// Also when nobody hears the other side's subject any more: NATS says so to the sender.
			c.end("lost", fmt.Errorf("acprelay: the connection is gone: %w", err))
			return
		case msg.Reply != c.to:
			continue
		case msg.Header.Get(number) != strconv.FormatUint(want, 10):
			c.end("lost", errors.New("acprelay: a piece is lost"))
			return
		case msg.Header.Get(kind) == closed:
			cause := fmt.Errorf("acprelay: the other side ended the connection: %s", msg.Data)
			if string(msg.Data) == left {
				cause = fmt.Errorf("acprelay: the other side closed: %w", io.EOF)
			}
			c.end("", cause)
			return
		}
		want++
		silent.Reset(c.patience)
		c.take(msg)
	}
}

func (c *conn) take(msg *nats.Msg) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.moved.Broadcast()
	c.theirs, _ = strconv.Atoi(msg.Header.Get(taken))
	c.room, _ = strconv.Atoi(msg.Header.Get(room))
	if len(msg.Data) == 0 || c.cause != nil {
		return
	}
	c.got = append(c.got, msg.Data)
	if c.came += len(msg.Data) + pieceCost; c.came > c.allowed {
		c.endLocked("lost", errors.New("acprelay: the other side sends more than it may"))
	}
}

// Write waits while the other side has no room.
var Hold sync.Mutex

func (c *conn) Write(p []byte) (int, error) {
	Hold.Lock()
	defer Hold.Unlock()
	c.writing.Lock()
	defer c.writing.Unlock()
	for sent := 0; sent < len(p); {
		next := p[sent:min(len(p), sent+pieceMost)]
		c.awaitRoom(len(next) + pieceCost)
		if err := c.publish(data, next); err != nil {
			c.end("lost", err)
			return sent, err
		}
		sent += len(next)
	}
	return len(p), nil
}

// awaitRoom returns when the other side has room for a piece of that cost, or this one ended. It ends
// this one when the other side takes nothing for too long.
func (c *conn) awaitRoom(cost int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	idle := time.AfterFunc(c.patience, func() { c.end("lost", errors.New("acprelay: the other side takes nothing")) })
	defer idle.Stop()
	for seen := c.theirs; c.given+cost > c.room && c.cause == nil; {
		c.moved.Wait()
		if c.theirs != seen {
			seen = c.theirs
			idle.Reset(c.patience)
		}
	}
	c.given += cost
}

// publish sends a piece, and with it what this side took and has room for. Nothing follows the piece
// that closes.
func (c *conn) publish(what string, body []byte) error {
	c.sending.Lock()
	defer c.sending.Unlock()
	if what != closed && c.ended() {
		return io.ErrClosedPipe
	}
	c.sent++
	c.quiet = false
	c.mu.Lock()
	c.allowed = c.took + roomEach
	header := nats.Header{
		kind: {what}, number: {strconv.FormatUint(c.sent, 10)},
		taken: {strconv.Itoa(c.took)}, room: {strconv.Itoa(c.allowed)},
	}
	c.mu.Unlock()
	return c.nc.PublishMsg(&nats.Msg{Subject: c.to, Reply: c.in.Subject, Header: header, Data: body})
}

// alive sends an empty piece when the other side needs to hear how much this one took, or that it is there.
func (c *conn) alive(tick time.Duration) {
	every := time.NewTicker(tick)
	defer every.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-c.due:
			_ = c.publish(data, nil)
		case <-every.C:
			c.sending.Lock()
			quiet := c.quiet
			c.quiet = true
			c.sending.Unlock()
			if quiet {
				_ = c.publish(data, nil)
			}
		}
	}
}

func (c *conn) Close() error {
	c.end(left, io.ErrClosedPipe)
	return nil
}

func (c *conn) ended() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *conn) end(tell string, cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endLocked(tell, cause)
}

// endLocked ends this side with cause, and tells the other one, unless it ended first.
func (c *conn) endLocked(tell string, cause error) {
	if c.cause != nil {
		return
	}
	c.cause = cause
	close(c.done)
	c.moved.Broadcast()
	go func() {
		defer close(c.told)
		if tell != "" {
			_ = c.publish(closed, []byte(tell))
		}
		_ = c.in.Unsubscribe()
	}()
}
