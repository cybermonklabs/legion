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

	opened  = "opened"
	refused = "refused"
	data    = "data"
	closed  = "close"

	pieceMost   = 256 << 10
	lineMost    = 10 << 20
	viewersMost = 64
	// A side that takes nothing loses pieces past this, and sees it by the number of the next one.
	waitingMost = 32 << 20

	answerWait = 10 * time.Second
	aliveEvery = 10 * time.Second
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
	in, err := listen(nc, up)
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

func listen(nc *nats.Conn, subject string) (*nats.Subscription, error) {
	in, err := nc.SubscribeSync(subject)
	if err != nil {
		return nil, err
	}
	return in, in.SetPendingLimits(-1, waitingMost)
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
	down := Subject(session, "down."+id.New())
	in, err := listen(nc, down)
	if err != nil {
		return err
	}
	if err := nc.PublishMsg(&nats.Msg{Subject: up, Header: nats.Header{kind: {opened}}, Data: []byte(down)}); err != nil {
		return errors.Join(err, in.Unsubscribe())
	}
	viewer := start(nc, in, up, aliveEvery)
	defer func() { _ = viewer.Close() }()
	defer context.AfterFunc(ctx, func() { _ = viewer.Close() })()
	go func() {
		_, _ = io.Copy(agent, viewer)
		_ = agent.Close()
	}()
	_, _ = io.Copy(viewer, agent)
	return nil
}

// conn is one end of a viewer's connection.
type conn struct {
	nc   *nats.Conn
	in   *nats.Subscription
	to   string
	read *io.PipeReader
	got  *io.PipeWriter
	done chan struct{}

	mu    sync.Mutex
	line  []byte
	sent  uint64
	quiet bool
	ended bool
}

func start(nc *nats.Conn, in *nats.Subscription, to string, beat time.Duration) *conn {
	c := &conn{nc: nc, in: in, to: to, done: make(chan struct{}), quiet: true}
	c.read, c.got = io.Pipe()
	go c.receive(3 * beat)
	go c.alive(beat / 2)
	return c
}

func (c *conn) Read(p []byte) (int, error) { return c.read.Read(p) }

func (c *conn) receive(silence time.Duration) {
	for want := uint64(1); ; want++ {
		waiting, stop := context.WithTimeout(context.Background(), silence)
		msg, err := c.in.NextMsgWithContext(waiting)
		stop()
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			c.end("silent", errors.New("acprelay: the other side is silent"))
			return
		case errors.Is(err, nats.ErrSlowConsumer):
			c.end("lost", errors.New("acprelay: this side took too little, and pieces are lost"))
			return
		case err != nil:
			c.end("", err)
			return
		case msg.Header.Get(kind) == opened || msg.Header.Get(kind) == refused:
			// A second program of the session answered later than the one that serves this viewer.
			want--
			continue
		case msg.Header.Get(number) != strconv.FormatUint(want, 10):
			c.end("lost", errors.New("acprelay: a piece is lost"))
			return
		case msg.Header.Get(kind) == closed:
			c.end("", fmt.Errorf("acprelay: the other side closed (%s): %w", msg.Data, io.EOF))
			return
		}
		piece := msg.Data
		if len(piece) > 0 && msg.Header.Get(more) == "" {
			piece = append(piece, '\n')
		}
		if _, err := c.got.Write(piece); err != nil {
			return
		}
	}
}

// Write sends each whole line of p, and keeps the start of a line until its end comes.
func (c *conn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return 0, io.ErrClosedPipe
	}
	for rest := p; len(rest) > 0; {
		part, after, whole := bytes.Cut(rest, []byte{'\n'})
		c.line = append(c.line, part...)
		if len(c.line) > lineMost {
			c.endLocked("line_too_large", fmt.Errorf("acprelay: a line has more than %d bytes", lineMost))
			return 0, io.ErrClosedPipe
		}
		if !whole {
			break
		}
		for len(c.line) > 0 {
			piece := c.line[:min(len(c.line), pieceMost)]
			c.line = c.line[len(piece):]
			if err := c.publish(data, piece, len(c.line) > 0); err != nil {
				return 0, err
			}
		}
		c.line, rest = nil, after
	}
	return len(p), nil
}

func (c *conn) publish(what string, body []byte, goesOn bool) error {
	c.sent++
	c.quiet = false
	header := nats.Header{kind: {what}, number: {strconv.FormatUint(c.sent, 10)}}
	if goesOn {
		header.Set(more, "1")
	}
	return c.nc.PublishMsg(&nats.Msg{Subject: c.to, Header: header, Data: body})
}

func (c *conn) alive(tick time.Duration) {
	every := time.NewTicker(tick)
	defer every.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-every.C:
		}
		c.mu.Lock()
		if c.quiet && !c.ended {
			_ = c.publish(data, nil, false)
		}
		c.quiet = true
		c.mu.Unlock()
	}
}

func (c *conn) Close() error {
	c.end("closed", io.ErrClosedPipe)
	return nil
}

func (c *conn) end(tell string, cause error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endLocked(tell, cause)
}

// endLocked ends this side with cause, and tells the other one, unless it ended first.
func (c *conn) endLocked(tell string, cause error) {
	if c.ended {
		return
	}
	c.ended = true
	if tell != "" {
		_ = c.publish(closed, []byte(tell), false)
	}
	close(c.done)
	_ = c.in.Unsubscribe()
	_ = c.got.CloseWithError(cause)
}
