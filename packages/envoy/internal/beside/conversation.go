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
	// Stopped: a stop dropped it, or may have. It starts no turn until one has ended without a stop.
	Stopped bool
	// Dropped runs when a stop drops it, or may have.
	Dropped func()
}

// Conversation puts messages into the agent's conversation, in the order of the calls of Put.
type Conversation struct {
	dial func(context.Context) (io.ReadWriteCloser, error)
	log  *slog.Logger

	mu       sync.Mutex
	changed  chan struct{}
	open     []*entry
	turnEnds int
	session  string
	sources  json.RawMessage
	ended    bool
}

type entry struct {
	Message
	settled []func(refused string)
	state   entryState
	// heard: this connection told of the drop. The launcher tells of it again each time it gets the
	// message while no turn runs.
	heard bool
	// again: a line told of a drop that was heard, while the message was on its way. The answer says
	// whether it is a new one.
	again   bool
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
	// dropped: the launcher does not have it, and it waits for the next turn.
	dropped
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
	rw, err := c.dial(ctx)
	if err != nil {
		return err
	}
	conn, err := acpclient.Connect(ctx, rw, acpclient.Options{
		Client: acp.Implementation{Name: "envoy", Version: "1"}, Handler: handler{c}, Log: c.log,
	})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	access, err := acp.NewMeta(map[string]any{legionacp.KeyAccess: legionacp.AccessWrite})
	if err != nil {
		return err
	}
	joined, err := conn.Attach(ctx, legionacp.AttachParams{HistoryPolicy: legionacp.HistoryPendingOnly, Meta: access})
	if err != nil {
		return err
	}
	c.began(joined.Meta)
	_, turn := joined.Meta[legionacp.KeyTurn]
	if !c.joined(joined.SessionID, turn) {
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

// joined makes every message that the launcher took and did not settle one to send again: the
// launcher finds out by its ID whether the conversation has it. It answers false for another session
// than the first join's: that one's messages are not for it.
func (c *Conversation) joined(session string, turn bool) bool {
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
		e.heard = false
		if e.state != dropped || turn {
			e.state = toSend
		}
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
	e.state, e.again = sending, false
	c.mu.Unlock()
	err := session.Steer(ctx, blocks, meta)
	never := errors.Is(err, acpclient.ErrNoSteering)
	if (never || errors.Is(err, acpclient.ErrIdle)) && c.starts(e) {
		err = c.prompt(ctx, session, e, blocks, meta)
		if never && errors.Is(err, acpclient.ErrBusy) {
			c.turnEnd(ctx, conn, ends)
		}
	}
	c.answered(ctx, e, err)
}

// starts reports whether a message that no running turn takes may start one.
func (c *Conversation) starts(e *entry) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return e.state == sending && !e.waits()
}

func (e *entry) waits() bool { return e.Quiet || e.Stopped }

func (e *entry) stopped() {
	e.Stopped = true
	if e.Dropped != nil {
		e.Dropped()
	}
}

// answered notes what the launcher said to a message. A line can have said more already.
func (c *Conversation) answered(ctx context.Context, e *entry, err error) {
	if errors.Is(err, acpclient.ErrNeverTaken) {
		c.settle(e.ID, acpclient.Reason(err))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err == nil && e.state == sending && e.again:
		e.state = toSend
		e.stopped()
		c.change()
	case err == nil && e.state == sending:
		e.state, e.heard = sent, false
	case err == nil:
	case ctx.Err() != nil, errors.Is(err, acpclient.ErrLost):
		// The next join sends it again.
	case c.entry(e.ID) != e || e.state == dropped || e.state == toSend:
	case (errors.Is(err, acpclient.ErrIdle) || errors.Is(err, acpclient.ErrNoSteering)) && e.waits():
		e.state = dropped
	case errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrNoSteering), errors.Is(err, acpclient.ErrBusy):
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
func (c *Conversation) prompt(ctx context.Context, session *acpclient.Session, e *entry, blocks []acp.ContentBlock, meta map[string]any) error {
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
					c.answered(ctx, e, err)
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

// turnEnd returns when a turn ended after the first ends ones, or the connection did.
func (c *Conversation) turnEnd(ctx context.Context, conn *acpclient.Conn, ends int) {
	for {
		c.mu.Lock()
		ended, wake := c.turnEnds != ends, c.changed
		c.mu.Unlock()
		if ended {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-conn.Done():
			return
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
type handler struct{ c *Conversation }

func (h handler) Update(u acpclient.Update) {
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
	if u.Kind == updateMessageState && line.Update.State == messageSaved {
		h.c.settle(line.Update.Message, "")
		return
	}
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	switch u.Kind {
	case updateMessageState:
		if e := h.c.entry(line.Update.Message); e != nil && line.Update.State == messageDropped {
			if e.heard && e.state == sending {
				e.again = true
				return
			}
			e.state, e.heard = dropped, true
			e.stopped()
		}
	case legionacp.UpdateTurnStarted:
		for _, e := range h.c.open {
			switch {
			case e.ID == line.Update.Message:
				e.state, e.heard = sent, false
			case e.state == dropped, e.state == sent, e.state == sending && e.waits():
				// The launcher takes each message once. After a stop it does not say of every one what
				// became of it.
				e.state = toSend
			}
		}
	case legionacp.UpdateTurnComplete:
		h.c.turnEnds++
		for _, e := range h.c.open {
			switch {
			case line.Update.StopReason == string(acp.StopReasonCancelled):
				if e.state == sent {
					e.stopped()
				}
			case e.Stopped:
				e.Stopped = false
				if e.state != sending && !e.Quiet {
					e.state = toSend
				}
			}
		}
	case legionacp.UpdateSessionEnded:
		h.c.ended = true
	}
	h.c.change()
}

func (h handler) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (h handler) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}
