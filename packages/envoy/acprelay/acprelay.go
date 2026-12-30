// Package acprelay carries the lines of ACP between Dispatch and the program beside an agent, over NATS.
// Dispatch dials an agent's session with Dial, and the program answers with Serve. Neither side reads
// the lines. A fault closes the connection of one viewer; nothing is sent again.
package acprelay

import (
	"bytes"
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
	more   = "Acp-More"
	taken  = "Acp-Taken"

	opened  = "opened"
	refused = "refused"
	data    = "data"
	closed  = "close"

	pieceMost   = 32 << 10
	lineMost    = 10 << 20
	viewersMost = 64
	// window is how much a side sends that the reader of the other one has not taken yet. All viewers of
	// all agents share Dispatch's one connection, and NATS cuts a client for which 64 MiB wait. A piece
	// costs its bytes and pieceCost, for what NATS and the reader need beside them.
	window    = 2 * (pieceMost + pieceCost)
	pieceCost = 512

	answerWait = 10 * time.Second
	aliveEvery = 10 * time.Second
	// How long the agent has to take what a viewer sent before it left.
	restWait = 2 * time.Second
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

// Dial opens a connection to the agent of a session.
func Dial(ctx context.Context, nc *nats.Conn, session string) (io.ReadWriteCloser, error) {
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
	return errors.Join(ctx.Err(), in.Unsubscribe())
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
	defer context.AfterFunc(ctx, func() { _ = viewer.Close() })()
	go func() {
		_, _ = io.Copy(viewer, agent)
		_ = viewer.Close()
	}()
	emptied := make(chan struct{})
	go func() {
		_, _ = io.Copy(agent, viewer)
		_ = viewer.Close()
		close(emptied)
	}()
	<-viewer.done
	select {
	case <-emptied:
	case <-time.After(restWait):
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

	// patience is how long the other side may be silent, or take nothing while this one has more for it.
	patience time.Duration

	// writing is held for a whole Write.
	writing sync.Mutex
	line    []byte

	// sending is held for one piece. A NATS connection that stalls can hold it long, so nothing that ends
	// this side waits for it.
	sending sync.Mutex
	sent    uint64
	quiet   bool

	mu    sync.Mutex
	moved *sync.Cond // got, theirs or cause
	got   []piece
	cause error
	// What this side sent and what the other one says that it took of that; what this side took of the
	// other's, and what it said of that.
	given, theirs, took, told int
	due                       chan struct{}
}

type piece struct {
	text []byte
	cost int
}

func start(nc *nats.Conn, in *nats.Subscription, to string, beat time.Duration) *conn {
	c := &conn{nc: nc, in: in, to: to, done: make(chan struct{}), patience: 3 * beat, quiet: true, due: make(chan struct{}, 1)}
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
	first := &c.got[0]
	n := copy(p, first.text)
	if first.text = first.text[n:]; len(first.text) > 0 {
		return n, nil
	}
	c.took += first.cost
	c.got = slices.Delete(c.got, 0, 1)
	if c.took-c.told >= window/4 {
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
			c.end("", fmt.Errorf("acprelay: the other side closed (%s): %w", msg.Data, io.EOF))
			return
		}
		want++
		silent.Reset(c.patience)
		theirs, _ := strconv.Atoi(msg.Header.Get(taken))
		text, cost := msg.Data, len(msg.Data)+pieceCost
		if len(text) > 0 && msg.Header.Get(more) == "" {
			text = append(text, '\n')
		}
		c.take(piece{text, cost}, theirs)
	}
}

func (c *conn) take(p piece, theirs int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.moved.Broadcast()
	c.theirs = theirs
	if len(p.text) == 0 || c.cause != nil {
		return
	}
	c.got = append(c.got, p)
	unread := 0
	for _, each := range c.got {
		unread += each.cost
	}
	if unread > window {
		c.endLocked("lost", errors.New("acprelay: the other side sends more than it may"))
	}
}

// Write sends each whole line of p, and keeps the start of a line until its end comes. It waits while
// the other side has no room.
func (c *conn) Write(p []byte) (int, error) {
	c.writing.Lock()
	defer c.writing.Unlock()
	if c.ended() {
		return 0, io.ErrClosedPipe
	}
	for rest := p; len(rest) > 0; {
		part, after, whole := bytes.Cut(rest, []byte{'\n'})
		c.line = append(c.line, part...)
		if len(c.line) > lineMost {
			c.end("line_too_large", fmt.Errorf("acprelay: a line has more than %d bytes", lineMost))
			return 0, io.ErrClosedPipe
		}
		if !whole {
			break
		}
		for len(c.line) > 0 {
			next := c.line[:min(len(c.line), pieceMost)]
			c.line = c.line[len(next):]
			c.awaitRoom(len(next) + pieceCost)
			if err := c.publish(data, next, len(c.line) > 0); err != nil {
				c.end("lost", err)
				return 0, err
			}
		}
		c.line, rest = nil, after
	}
	return len(p), nil
}

// awaitRoom returns when the other side has room for a piece of that cost, or this one ended.
func (c *conn) awaitRoom(cost int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer time.AfterFunc(c.patience, func() { c.end("lost", errors.New("acprelay: the other side takes nothing")) }).Stop()
	for c.given-c.theirs+cost > window && c.cause == nil {
		c.moved.Wait()
	}
	c.given += cost
}

// publish sends a piece, and with it how much this side took. Nothing follows the piece that closes.
func (c *conn) publish(what string, body []byte, goesOn bool) error {
	c.sending.Lock()
	defer c.sending.Unlock()
	if what != closed && c.ended() {
		return io.ErrClosedPipe
	}
	c.mu.Lock()
	c.told = c.took
	c.mu.Unlock()
	c.sent++
	c.quiet = false
	header := nats.Header{kind: {what}, number: {strconv.FormatUint(c.sent, 10)}, taken: {strconv.Itoa(c.told)}}
	if goesOn {
		header.Set(more, "1")
	}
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
			_ = c.publish(data, nil, false)
		case <-every.C:
			c.sending.Lock()
			quiet := c.quiet
			c.quiet = true
			c.sending.Unlock()
			if quiet {
				_ = c.publish(data, nil, false)
			}
		}
	}
}

func (c *conn) Close() error {
	c.end("closed", io.ErrClosedPipe)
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
		if tell != "" {
			_ = c.publish(closed, []byte(tell), false)
		}
		_ = c.in.Unsubscribe()
	}()
}
