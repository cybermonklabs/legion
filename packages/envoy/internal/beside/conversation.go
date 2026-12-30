// Package beside is Envoy's program beside an agent that Legion's launcher runs: it joins the
// launcher's connection as an ACP client and puts the messages of the agent's Envoy session into the
// conversation.
package beside

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
)

// The update that says what became of a message, by its delivery ID.
const (
	updateMessageState = "_message_state"
	messageSaved       = "saved"
	messageDropped     = "dropped"
)

const (
	firstWait   = 100 * time.Millisecond
	longestWait = 5 * time.Second
	// longestRefusal is the longest wait before a message that the launcher refused goes to it again.
	longestRefusal = 5 * time.Minute
)

// ErrSessionEnded is the end of Run when the agent ended, and not only its launcher.
var ErrSessionEnded = errors.New("the agent's session has ended")

// Message is one message for the conversation. The conversation takes each ID once.
type Message struct {
	ID string
	// Writer is "person:<email>", "agent:<session>" or legionacp.ActorLegion, and empty where nobody
	// vouches for one.
	Writer string
	Blocks []acp.ContentBlock
	// Quiet: it never starts a turn. It goes into the one that runs, or else into the next one.
	Quiet bool
}

// Conversation puts messages into the agent's conversation, in the order of the calls of Put.
//
// Only the launcher knows whether a person's stop holds a message back. So after each join and each end
// of a turn the message is offered again, and the launcher answers with the line "dropped" while a stop
// holds it.
type Conversation struct {
	dial func(context.Context) (io.ReadWriteCloser, error)
	log  *slog.Logger

	mu       sync.Mutex
	changed  chan struct{}
	open     []*entry
	current  *handler
	turnEnds int
	unwell   bool // the last turn that ended did not end well, so what the launcher dropped stays back
	deaf     bool // the agent takes no message during a turn
	forks    bool // the agent copies its conversation for a side question
	session  string
	sources  json.RawMessage
	ended    bool
}

type entry struct {
	Message
	settled []func(refused string)
	state   entryState
	refused int
	after   time.Time
}

type entryState uint8

const (
	// toSend: the launcher is not known to have it.
	toSend entryState = iota
	// sending: it is on its way. A line of the launcher can say more of it before the answer comes.
	sending
	// sent: the launcher took it and has not said yet what became of it.
	sent
	// held: the launcher does not have it, and it may start no turn. It is offered again when a turn
	// begins, or when one ends without a stop.
	held
)

// NewConversation returns a Conversation that dials the launcher with dial.
func NewConversation(dial func(context.Context) (io.ReadWriteCloser, error), log *slog.Logger) *Conversation {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Conversation{dial: dial, log: log, changed: make(chan struct{})}
}

// Session waits for the first join, and answers the ID of the agent's session.
func (c *Conversation) Session(ctx context.Context) (string, error) {
	for {
		c.mu.Lock()
		session, wake := c.session, c.changed
		c.mu.Unlock()
		if session != "" {
			return session, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-wake:
		}
	}
}

// Put hands over a message and returns at once. settled runs once, when the conversation has the
// message for good, or when the launcher never takes it; refused is its reason then. Until then the caller keeps the message:
// what this process knows of it ends with the process.
func (c *Conversation) Put(m Message, settled func(refused string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entry(m.ID); e != nil {
		e.settled = append(e.settled, settled)
		return
	}
	c.open = append(c.open, &entry{Message: m, settled: []func(string){settled}})
	c.change()
}

func (c *Conversation) entry(id string) *entry {
	at := slices.IndexFunc(c.open, func(e *entry) bool { return e.ID == id })
	if at < 0 {
		return nil
	}
	return c.open[at]
}

func (c *Conversation) change() {
	close(c.changed)
	c.changed = make(chan struct{})
}

// Run joins the launcher, and joins again after each lost connection, until ctx ends or the session
// does.
func (c *Conversation) Run(ctx context.Context) error {
	wait := firstWait
	for {
		began := time.Now()
		err := c.serve(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.mu.Lock()
		ended := c.ended
		c.mu.Unlock()
		if ended {
			return ErrSessionEnded
		}
		if time.Since(began) > longestWait {
			wait = firstWait
		}
		c.log.Info("the connection to the launcher ended", "error", err, "again_after", wait)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, longestWait)
	}
}

func (c *Conversation) serve(ctx context.Context) error {
	// An earlier connection can still hand over lines, and they say nothing of this one.
	lines := &handler{c: c}
	c.mu.Lock()
	c.current = lines
	c.mu.Unlock()
	conn, joined, err := attach(ctx, c.dial, lines, c.log)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	c.mu.Lock()
	c.forks = conn.Agent().AgentCapabilities.SessionCapabilities.Fork != nil
	c.mu.Unlock()
	c.began(joined.Meta)
	if !c.joined(joined.SessionID) {
		return ErrSessionEnded
	}
	session := conn.Session(acp.SessionId(joined.SessionID))
	for {
		e, wake, wait := c.next()
		if e != nil {
			c.send(ctx, conn, session, e)
			continue
		}
		var again <-chan time.Time
		if wait > 0 {
			again = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-conn.Done():
			return conn.Err()
		case <-wake:
		case <-again:
		}
	}
}

// attach joins the agent on a connection that may write. Each request on it names its own writer.
func attach(ctx context.Context, dial func(context.Context) (io.ReadWriteCloser, error), lines acpclient.Handler, log *slog.Logger) (*acpclient.Conn, legionacp.AttachResult, error) {
	var none legionacp.AttachResult
	rw, err := dial(ctx)
	if err != nil {
		return nil, none, err
	}
	conn, err := acpclient.Connect(ctx, rw, acpclient.Options{Client: acp.Implementation{Name: "envoy", Version: "1"}, Handler: lines, Log: log})
	if err != nil {
		return nil, none, err
	}
	access, err := acp.NewMeta(map[string]any{legionacp.KeyAccess: legionacp.AccessWrite})
	if err != nil {
		return nil, none, errors.Join(err, conn.Close())
	}
	joined, err := conn.Attach(ctx, legionacp.AttachParams{HistoryPolicy: legionacp.HistoryPendingOnly, Meta: access})
	if err != nil {
		return nil, none, errors.Join(err, conn.Close())
	}
	return conn, joined, nil
}

// Forks reports whether the agent can answer a side question.
func (c *Conversation) Forks() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.forks
}

// keySources is where the launcher says from which sessions the conversation came at its beginning.
const keySources = legionacp.Namespace + "/sources"

func (c *Conversation) began(meta acp.Meta) {
	if stated, err := json.Marshal(meta[keySources]); err == nil && string(stated) != "null" {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.sources = stated
	}
}

// Sources is what the launcher said of the conversation's beginning, in the form of the plugins
// (packages/contracts/src/transcript-sources.ts). Dispatch needs it to know who may read the agent.
func (c *Conversation) Sources() json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sources == nil {
		return json.RawMessage(`{"kind":"incomplete","sessions":[]}`)
	}
	return c.sources
}

// joined makes every open message one to send again: the launcher finds out by its ID whether the
// conversation has it. It answers false for another session than the first join's: that one's messages
// are not for it.
func (c *Conversation) joined(session string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == "" {
		c.session = session
		c.change()
	}
	if c.session != session {
		c.ended = true
		return false
	}
	for _, e := range c.open {
		e.state = toSend
	}
	return true
}

// next is the first message to send, or what to wait for.
func (c *Conversation) next() (*entry, <-chan struct{}, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var wait time.Duration
	for _, e := range c.open {
		if e.state != toSend {
			continue
		}
		left := time.Until(e.after)
		if left <= 0 {
			return e, nil, 0
		}
		if wait == 0 || left < wait {
			wait = left
		}
	}
	return nil, c.changed, wait
}

// send offers one message, and returns when the launcher took it, refused it or is gone.
func (c *Conversation) send(ctx context.Context, conn *acpclient.Conn, session *acpclient.Session, e *entry) {
	meta := map[string]any{legionacp.KeyDeliveryID: e.ID}
	if e.Writer != "" {
		meta[legionacp.KeyActingFor] = e.Writer
	}
	blocks := e.Blocks
	if !conn.Agent().AgentCapabilities.PromptCapabilities.Image {
		blocks = slices.DeleteFunc(slices.Clone(blocks), func(b acp.ContentBlock) bool { return b.Image != nil })
	}
	c.mu.Lock()
	ends := c.turnEnds
	e.state = sending
	c.mu.Unlock()
	err := session.Steer(ctx, blocks, meta)
	never := errors.Is(err, acpclient.ErrNoSteering)
	c.mu.Lock()
	c.deaf = never
	c.mu.Unlock()
	if (never || errors.Is(err, acpclient.ErrIdle)) && c.starts(e) {
		err = c.prompt(ctx, session, e, blocks, meta, ends)
		if never && errors.Is(err, acpclient.ErrBusy) {
			err = errors.Join(acpclient.ErrNoSteering, err)
		}
	}
	c.answered(ctx, e, err, ends)
}

// starts reports whether a message that no running turn takes may start one.
func (c *Conversation) starts(e *entry) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return e.state == sending && !e.Quiet
}

// answered notes what the launcher said to a message that was sent after the first ends ends of turns.
// A line can have said more already.
func (c *Conversation) answered(ctx context.Context, e *entry, err error, ends int) {
	if errors.Is(err, acpclient.ErrNeverTaken) {
		c.settle(e.ID, acpclient.Reason(err))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ended := c.turnEnds != ends
	switch {
	case err == nil && e.state == sending && !ended:
		e.state = sent
	case err == nil && e.state != sending:
	case ctx.Err() != nil, errors.Is(err, acpclient.ErrLost):
		// The next join sends it again.
	case c.entry(e.ID) != e || e.state == held || e.state == toSend:
	case errors.Is(err, acpclient.ErrIdle) && e.Quiet,
		errors.Is(err, acpclient.ErrNoSteering) && (e.Quiet || !ended || c.unwell):
		// A program without steering takes a message only as a turn of its own, after the one that runs.
		e.state = held
	case err == nil, errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrBusy):
		e.state = toSend
		c.change()
	default:
		e.state, e.after = toSend, time.Now().Add(e.wait())
		c.log.Warn("the launcher refused a message; it is sent again", "message", e.ID, "error", err)
		c.change()
	}
}

func (e *entry) wait() time.Duration {
	e.refused++
	return min(longestWait<<min(e.refused-1, 6), longestRefusal)
}

// prompt starts a turn with the message, and returns when the launcher took it. The turn goes on.
func (c *Conversation) prompt(ctx context.Context, session *acpclient.Session, e *entry, blocks []acp.ContentBlock, meta map[string]any, ends int) error {
	encoded, err := acp.NewMeta(meta)
	if err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() {
		_, err := session.Prompt(ctx, acp.PromptRequest{Prompt: blocks, Meta: encoded})
		ended <- err
	}()
	for {
		c.mu.Lock()
		taken, wake := e.state != sending || c.entry(e.ID) != e, c.changed
		c.mu.Unlock()
		if taken {
			go func() {
				if err := <-ended; err != nil {
					c.answered(ctx, e, err, ends)
				}
			}()
			return nil
		}
		select {
		case err := <-ended:
			return err
		case <-wake:
		}
	}
}

func (c *Conversation) settle(id, refused string) {
	c.mu.Lock()
	at := slices.IndexFunc(c.open, func(e *entry) bool { return e.ID == id })
	var settled []func(string)
	if at >= 0 {
		settled = c.open[at].settled
		c.open = slices.Delete(c.open, at, at+1)
		c.change()
	}
	c.mu.Unlock()
	for _, f := range settled {
		f(refused)
	}
}

// handler takes the launcher's lines.
type handler struct {
	refusing
	c *Conversation
}

// refusing answers no request of the agent.
type refusing struct{}

func (h *handler) Update(u acpclient.Update) {
	var line struct {
		Update struct {
			Message    string `json:"messageId"`
			State      string `json:"state"`
			StopReason string `json:"stopReason"`
		} `json:"update"`
	}
	switch u.Kind {
	case updateMessageState, legionacp.UpdateTurnStarted, legionacp.UpdateTurnComplete, legionacp.UpdateSessionEnded:
	default:
		return
	}
	if err := json.Unmarshal(u.Raw, &line); err != nil {
		h.c.log.Warn("a line of the launcher cannot be read", "kind", u.Kind, "error", err)
		return
	}
	h.c.mu.Lock()
	if h.c.current != h {
		h.c.mu.Unlock()
		return
	}
	if u.Kind == updateMessageState && line.Update.State == messageSaved {
		h.c.mu.Unlock()
		h.c.settle(line.Update.Message, "")
		return
	}
	defer h.c.mu.Unlock()
	switch u.Kind {
	case updateMessageState:
		if e := h.c.entry(line.Update.Message); e != nil && line.Update.State == messageDropped {
			e.state = held
		}
	case legionacp.UpdateTurnStarted:
		for _, e := range h.c.open {
			switch {
			case e.ID == line.Update.Message:
				e.state = sent
			case e.state == held && !h.c.deaf, e.state == sending && e.Quiet:
				e.state = toSend
			}
		}
	case legionacp.UpdateTurnComplete:
		h.c.turnEnds++
		h.c.unwell = !endsWell(acp.StopReason(line.Update.StopReason))
		for _, e := range h.c.open {
			if e.state == sent || e.state == held && !h.c.unwell {
				e.state = toSend
			}
		}
	case legionacp.UpdateSessionEnded:
		h.c.ended = true
	}
	h.c.change()
}

// endsWell reports whether an end of a turn frees what the launcher held back. A failed turn does not:
// the same message would fail the next one too, without end.
func endsWell(reason acp.StopReason) bool {
	return reason != acp.StopReasonCancelled && reason != legionacp.StopReasonFailed && reason != legionacp.StopReasonInterrupted
}

func (refusing) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (refusing) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}
