// Package beside is Envoy's program beside an agent that Legion's launcher runs: it joins the
// launcher's connection as an ACP client and puts the messages of the agent's Envoy session into the
// conversation.
package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
)

// updateMessageState says what became of a message, by its delivery ID. updateUserMessage is the message
// itself: the launcher says it once, when it has the message and before it answers.
const (
	updateMessageState = "_message_state"
	updateUserMessage  = "user_message_chunk"
	messageSaved       = "saved"
	messageWaiting     = "waiting"
)

const (
	firstWait   = 100 * time.Millisecond
	longestWait = 5 * time.Second
	// longestRefusal is the longest wait before a message that the launcher refused goes to it again.
	longestRefusal = 5 * time.Minute
	// closedWait is the wait while the launcher takes no message at all.
	closedWait = time.Second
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
// Only the launcher knows whether a message may start a turn now: a person's stop can hold it back. It
// says so in its answer. A message that it took goes to it again only after a new join, and in the next turn
// after "dropped" or after a stop: the launcher itself repeats what the model did not read.
type Conversation struct {
	dial func(context.Context) (io.ReadWriteCloser, error)
	log  *slog.Logger

	mu      sync.Mutex
	changed chan struct{}
	open    []*entry
	current *handler
	at      moment
	runs    bool // a turn runs, as far as this connection said
	forks   bool // the agent copies its conversation for a side question
	worked  bool // a turn ran since the first join
	// closed is until when no message goes to the launcher, because it takes none.
	closed  time.Time
	session string
	sources json.RawMessage
	ended   bool
}

// moment counts each beginning and each end of a turn, and the ends that hold back what the turn did not
// read.
type moment struct{ turns, stops int }

type entry struct {
	Message
	settled []func(refused string)
	state   entryState
	stops   int  // the stops before it was sent
	dropped bool // the launcher dropped it, and its answer is not read yet
	had     bool // the launcher had it once, so the agent may have read it
	refused int
	after   time.Time
}

type entryState uint8

const (
	// toSend: the launcher is not known to have it.
	toSend entryState = iota
	// sending: it is on its way. The launcher's lines can say more of it before its answer comes.
	sending
	// sent: the launcher took it and has not said yet what became of it.
	sent
	// kept: the agent's program has it and reads it in its next turn.
	kept
	// held: the launcher does not have it, and it may start no turn. Or a stop ended its turn, and the
	// launcher does not always say then what became of it. It is offered when a turn begins or ends.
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
func (c *Conversation) Session(ctx context.Context) (session string, err error) {
	err = c.await(ctx, func() bool { session = c.session; return session != "" })
	return session, err
}

// FirstTurn waits until the agent begins a turn, or is in one when this program joins.
func (c *Conversation) FirstTurn(ctx context.Context) error {
	return c.await(ctx, func() bool { return c.worked })
}

func (c *Conversation) await(ctx context.Context, there func() bool) error {
	for {
		c.mu.Lock()
		done, wake := there(), c.changed
		c.mu.Unlock()
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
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

// TakeBack takes a message out again, and answers whether it did. It does so only for one that the launcher
// never had and says that it does not have now: the agent has not read that one, and does not get it.
func (c *Conversation) TakeBack(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry(id)
	if e == nil || e.state != held || e.had {
		return false
	}
	c.open = slices.DeleteFunc(c.open, func(each *entry) bool { return each == e })
	return true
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
		if c.over() {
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
		// The last lines of a connection are handed over after its end.
		if c.over() {
			return ErrSessionEnded
		}
		wait = min(2*wait, longestWait)
	}
}

// over reports whether the launcher said that the agent's session has ended.
func (c *Conversation) over() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ended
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
	if !conn.Steers() {
		// Steer asks the launcher whether a message may start a turn now. A message must not start one unasked.
		return nil, none, errors.Join(fmt.Errorf("the agent gets no messages of Envoy and is not listed there: %w", acpclient.ErrNoSteering), conn.Close())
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
	c.mu.Lock()
	defer c.mu.Unlock()
	if stated, err := json.Marshal(meta[keySources]); err == nil && string(stated) != "null" {
		c.sources = stated
	}
	if meta[legionacp.KeyTurn] != nil {
		c.worked = true
		c.change()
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

// next is the first message to send, or what to wait for. One that the launcher refused holds up no other, but the
// quiet ones keep their order: a later one can say that an earlier one is over.
func (c *Conversation) next() (*entry, <-chan struct{}, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if closed := time.Until(c.closed); closed > 0 {
		return nil, c.changed, closed
	}
	var wait time.Duration
	waits := false // an earlier quiet message waits for its time
	for _, e := range c.open {
		if e.state != toSend || e.Quiet && waits {
			continue
		}
		left := time.Until(e.after)
		if left <= 0 {
			return e, nil, 0
		}
		waits = waits || e.Quiet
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
	at := c.at
	e.state, e.stops, e.dropped = sending, at.stops, false
	c.mu.Unlock()
	err := session.Steer(ctx, blocks, meta)
	if errors.Is(err, acpclient.ErrIdle) && c.starts(e, at) {
		err = c.prompt(ctx, session, e, blocks, meta, at)
	}
	c.answered(ctx, e, err, at)
}

// starts reports whether a message that no running turn takes may start one. When a turn began or ended
// since the launcher was asked, a stop can hold the message back now.
func (c *Conversation) starts(e *entry, at moment) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return e.state == sending && !e.Quiet && c.at == at
}

// answered notes what the launcher said to a message that was sent at that moment. When a turn began or
// ended since, a refusal is of before, and the message is offered again. A message that the launcher has
// taken from an earlier connection has no line of its own again, so after a stop nobody knows what became of it.
func (c *Conversation) answered(ctx context.Context, e *entry, err error, at moment) {
	if errors.Is(err, acpclient.ErrNeverTaken) {
		c.settle(e.ID, acpclient.Reason(err))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.at == at
	e.had = e.had || err == nil
	switch {
	case err == nil && e.state == sending && c.at.stops == at.stops && !e.dropped:
		e.state = sent
	case err == nil && e.state == sending:
		c.forATurn(e)
	case err == nil:
	case ctx.Err() != nil, errors.Is(err, acpclient.ErrLost):
		// The next join sends it again.
	case c.entry(e.ID) != e || e.state == held || e.state == toSend:
	case now && (errors.Is(err, acpclient.ErrHeld) || errors.Is(err, acpclient.ErrIdle) && e.Quiet):
		e.state = held
	case errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrHeld), errors.Is(err, acpclient.ErrBusy):
		e.state = toSend
		c.change()
	case acpclient.Reason(err) == legionacp.ReasonAdmissionClosed:
		// The launcher refuses every message then. The first one asks again for all, so they keep their order.
		e.state, c.closed = toSend, time.Now().Add(closedWait)
		c.log.Info("the launcher takes no messages now; they are sent again", "message", e.ID)
		c.change()
	default:
		e.state, e.after = toSend, time.Now().Add(e.wait())
		c.log.Warn("the launcher refused a message; it is sent again", "message", e.ID, "error", err)
		c.change()
	}
}

// forATurn offers the message in the turn that runs, or else in the next one. The caller holds c.mu.
func (c *Conversation) forATurn(e *entry) {
	e.state = held
	if c.runs {
		e.state = toSend
	}
	c.change()
}

// took notes that the launcher has the message. A stop since it was sent came before that, and says nothing
// of it, unless no turn runs: then the message was on its way into the turn that was stopped. The caller holds
// c.mu.
func (c *Conversation) took(e *entry) {
	e.state, e.had = sent, true
	if !c.runs && c.at.stops != e.stops {
		e.state = held
	}
}

func (e *entry) wait() time.Duration {
	e.refused++
	return min(longestWait<<min(e.refused-1, 6), longestRefusal)
}

// prompt starts a turn with the message, and returns when the launcher took it. The turn goes on.
func (c *Conversation) prompt(ctx context.Context, session *acpclient.Session, e *entry, blocks []acp.ContentBlock, meta map[string]any, at moment) error {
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
					c.answered(ctx, e, err, at)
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

// handler takes the launcher's lines. Those of the agent's subagents come too, each with the subagent's
// session, and say nothing of the messages here.
type handler struct {
	refusing
	c *Conversation
}

// refusing answers no request of the agent.
type refusing struct{}

func (h *handler) Update(u acpclient.Update) {
	var line struct {
		Update struct {
			Message    string         `json:"messageId"`
			State      string         `json:"state"`
			Reason     string         `json:"reason"`
			StopReason acp.StopReason `json:"stopReason"`
		} `json:"update"`
	}
	switch u.Kind {
	case updateMessageState, updateUserMessage, legionacp.UpdateTurnStarted, legionacp.UpdateTurnComplete, legionacp.UpdateSessionEnded:
	default:
		return
	}
	if err := json.Unmarshal(u.Raw, &line); err != nil {
		h.c.log.Warn("a line of the launcher cannot be read", "kind", u.Kind, "error", err)
		return
	}
	h.c.mu.Lock()
	if h.c.current != h || h.c.session != "" && string(u.SessionID) != h.c.session {
		h.c.mu.Unlock()
		return
	}
	if u.Kind == updateMessageState && (line.Update.State == messageSaved || line.Update.State == legionacp.MessageRefused) {
		h.c.mu.Unlock()
		h.c.settle(line.Update.Message, line.Update.Reason)
		return
	}
	defer h.c.mu.Unlock()
	switch u.Kind {
	case updateUserMessage:
		if e := h.c.entry(line.Update.Message); e != nil && e.state == sending {
			h.c.took(e)
		}
	case updateMessageState:
		// A state that comes before the message's own line is one of before.
		switch e := h.c.entry(line.Update.Message); {
		case e == nil:
		case line.Update.State == messageWaiting:
			e.state = kept
		case line.Update.State == legionacp.MessageDropped && (e.state == sent || e.state == kept):
			h.c.forATurn(e)
		case line.Update.State == legionacp.MessageDropped && e.state == sending:
			// Only a repeat has no line of its own. If the answer says that the launcher has it, this came later.
			e.dropped = true
		}
	case legionacp.UpdateTurnStarted:
		h.c.at.turns++
		h.c.runs, h.c.worked = true, true
		for _, e := range h.c.open {
			switch {
			case e.ID == line.Update.Message:
				e.state = sent
			case e.state == held:
				e.state = toSend
			}
		}
	case legionacp.UpdateTurnComplete:
		h.c.at.turns++
		h.c.runs = false
		stop := holdsBack(line.Update.StopReason)
		if stop {
			h.c.at.stops++
		}
		for _, e := range h.c.open {
			switch {
			case e.state == held:
				e.state = toSend
			case e.state == sent && stop:
				e.state = held
			}
		}
	case legionacp.UpdateSessionEnded:
		h.c.ended = true
	}
	h.c.change()
}

// holdsBack reports whether a turn that ended so holds back what the model did not read. After another
// error of the model the launcher tries again itself, and says "dropped" when no try is left.
func holdsBack(reason acp.StopReason) bool {
	return reason == acp.StopReasonCancelled || reason == acp.StopReasonRefusal || reason == legionacp.StopReasonInterrupted
}

func (refusing) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (refusing) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}
