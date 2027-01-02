// Package beside is Envoy's program beside an agent of Legion. It puts the messages of the agent's Envoy session into
// the conversation: beside an agent that Legion's launcher runs, it joins the launcher's connection as an ACP client;
// beside a conversation of Legion's harness, it submits them at the harness's gateway (Submitter).
//
// It relies on these rules of Envoy's listener:
//   - The listener sends a message again after bus.SessionConsumerAckWait without a word about it. It can send as
//     soon as it answers a registration, so the program subscribes at the hub before.
//   - It can store one event twice, for two topics or for the next holder of a role. The copies share the event's
//     ID or its key, and not always both.
//   - It takes an envelope of Dispatch only from Dispatch's own login, so the envelope alone says who wrote a
//     message.
//   - An unsubscribe without topics ends every subscription. A topic that the listener does not register is named
//     only in a warning, in an answer with status 200.
//   - It frees a role an hour after it last heard of the session. It gives a role to no second instance while the
//     claim of the first is fresh, so the program keeps its instance ID on the disk.
//   - A claim names one earlier conversation, whose messages then go to the session that named it, also when that
//     conversation has no role and no registration any more. While the holder of the role counts as alive, only a
//     claim that names the holder gets the role.
//   - When a registration has ended, another session that asks for the role gets it, and a message to the session
//     or to the role wakes the agent.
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

const (
	updateMessageState = "_message_state"
	updateUserMessage  = "user_message_chunk"
	messageSaved       = "saved"
	messageWaiting     = "waiting"
)

const (
	firstWait      = 100 * time.Millisecond
	longestWait    = 5 * time.Second
	longestRefusal = 5 * time.Minute
	closedWait     = time.Second

	refusalsInOrder = 5
)

// ErrSessionEnded is the end of Run when the agent ended, and not only its launcher.
var ErrSessionEnded = errors.New("the agent's session has ended")

// Message is one message for the conversation. The conversation takes each ID once. Writer is "person:<email>",
// "agent:<session>" or legionacp.ActorLegion, and is empty where nobody vouches for one. A Quiet message never
// starts a turn: it goes into the one that runs, or else into the next one. Role is the role that it was sent to, and
// is empty for a message to the session or to a topic.
type Message struct {
	ID           string
	Role         string
	Key          string
	Writer       string
	Blocks       []acp.ContentBlock
	Quiet        bool
	canWrite     func() (bool, <-chan struct{})
	writeFailed  func()
	textForWrite func() string
}

// Conversation puts messages into the agent's conversation, in the order of the calls of Put.
//
// Only the launcher knows whether a message may start a turn now: a person's stop can hold it back. It says so in
// its answer. A message that it took goes to it again only after a new join, after "dropped", and in the next turn
// after a stop that this program saw: the launcher itself repeats what the model did not read. While the launcher
// takes no message at all, the first one asks again for all, so they keep their order.
//
// A message of a role that the launcher refused for now holds back the later ones of that role until it goes in. After
// refusalsInOrder refusals the others go on: the launcher does not say that it can never take a message, and a role
// must not get nothing more because of one.
//
// The launcher says each message once, when it has it and before it answers. Of one that it has from an earlier
// connection it says nothing again. The lines of the agent's subagents come on the same connection, each with the
// subagent's session.
type Conversation struct {
	dial func(context.Context) (io.ReadWriteCloser, error)
	log  *slog.Logger

	mu      sync.Mutex
	changed chan struct{}
	open    []*entry
	current *handler
	at      moment
	runs    bool
	stopped bool
	worked  bool
	closed  time.Time
	session string
	sources json.RawMessage
	forks   bool
	shell   bool
	ended   bool
}

type moment struct{ turns, stops int }

type entry struct {
	Message
	settled   []func(refused string)
	state     entryState
	stops     int
	dropped   bool
	had       bool
	refused   int
	after     time.Time
	writeWait <-chan struct{}
}

type entryState uint8

const (
	toSend entryState = iota
	sending
	sent
	kept
	held
	releasing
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

// Forget offers a message no more, and answers whether it did: one that is on its way to the launcher stays. The
// launcher can have the message already.
func (c *Conversation) Forget(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entry(id); e != nil && e.state == sending {
		return false
	}
	c.open = slices.DeleteFunc(c.open, func(e *entry) bool { return e.ID == id })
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
	c.forks, c.shell = conn.Forks(), conn.Offers(legionacp.MethodShell)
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

func attach(ctx context.Context, dial func(context.Context) (io.ReadWriteCloser, error), lines acpclient.Handler, log *slog.Logger) (*acpclient.Conn, legionacp.AttachResult, error) {
	var none legionacp.AttachResult
	rw, err := dial(ctx)
	if err != nil {
		return nil, none, err
	}
	conn, err := acpclient.Connect(ctx, rw, acpclient.Options{
		Client: acp.Implementation{Name: "envoy", Version: "1"}, Handler: lines, Log: log,
	})
	if err != nil {
		return nil, none, err
	}
	if !conn.Steers() {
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

// Shell reports whether the launcher runs a person's command.
func (c *Conversation) Shell() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shell
}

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

func (c *Conversation) joined(session string) bool {
	c.mu.Lock()
	if c.session == "" {
		c.session = session
		c.change()
	}
	if c.session != session {
		c.ended = true
		c.mu.Unlock()
		return false
	}
	var reset []func()
	for _, e := range c.open {
		e.state, e.writeWait = toSend, nil
		if e.writeFailed != nil {
			reset = append(reset, e.writeFailed)
		}
	}
	c.mu.Unlock()
	for _, failed := range reset {
		failed()
	}
	return true
}

func (c *Conversation) next() (*entry, <-chan struct{}, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if closed := time.Until(c.closed); closed > 0 {
		return nil, c.changed, closed
	}
	var wait time.Duration
	waits, behind := false, map[string]bool{}
	for _, e := range c.open {
		if e.state != toSend || e.writeWait != nil || e.Quiet && waits || behind[e.Role] {
			continue
		}
		left := time.Until(e.after)
		if left <= 0 {
			return e, nil, 0
		}
		waits = waits || e.Quiet
		behind[e.Role] = e.Role != "" && e.refused < refusalsInOrder
		if wait == 0 || left < wait {
			wait = left
		}
	}
	return nil, c.changed, wait
}

func (c *Conversation) send(ctx context.Context, conn *acpclient.Conn, session *acpclient.Session, e *entry) {
	c.mu.Lock()
	if c.entry(e.ID) != e {
		c.mu.Unlock()
		return
	}
	at := c.at
	e.state, e.stops, e.dropped = sending, at.stops, false
	c.mu.Unlock()
	meta := map[string]any{legionacp.KeyDeliveryID: e.ID}
	if e.Writer != "" {
		meta[legionacp.KeyActingFor] = e.Writer
	}
	if e.Key != "" {
		meta[legionacp.KeyMessageKey] = e.Key
	}
	blocks := e.Blocks
	if !conn.Agent().AgentCapabilities.PromptCapabilities.Image {
		blocks = slices.DeleteFunc(slices.Clone(blocks), func(b acp.ContentBlock) bool { return b.Image != nil })
	}
	if !c.canWrite(ctx, e) {
		return
	}
	if e.textForWrite != nil {
		blocks = textBlocks(e.textForWrite())
	}
	err := session.Steer(ctx, blocks, meta)
	if errors.Is(err, acpclient.ErrIdle) && c.starts(e, at) {
		if e.writeFailed != nil {
			e.writeFailed()
		}
		if !c.canWrite(ctx, e) {
			return
		}
		if e.textForWrite != nil {
			blocks = textBlocks(e.textForWrite())
		}
		err = c.prompt(ctx, session, e, blocks, meta, at)
	}
	c.answered(ctx, e, err, at)
}

const checksSuperseded = "checks_superseded"

func (c *Conversation) canWrite(ctx context.Context, e *entry) bool {
	if e.canWrite == nil {
		return true
	}
	write, wait := e.canWrite()
	if write {
		return true
	}
	if wait == nil {
		c.settle(e.ID, checksSuperseded)
		return false
	}
	c.mu.Lock()
	if c.entry(e.ID) != e {
		c.mu.Unlock()
		return false
	}
	e.state, e.writeWait = toSend, wait
	c.mu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-wait:
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if e.writeWait == wait {
			e.writeWait = nil
			c.change()
		}
	}()
	return false
}

func (c *Conversation) starts(e *entry, at moment) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return e.state == sending && !e.Quiet && c.at == at
}

func (c *Conversation) answered(ctx context.Context, e *entry, err error, at moment) {
	if err != nil && e.writeFailed != nil {
		e.writeFailed()
	}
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
		c.releaseDropped(e, toSend)
	case err == nil:
	case ctx.Err() != nil, errors.Is(err, acpclient.ErrLost):
	case c.entry(e.ID) != e || e.state == held || e.state == toSend:
	case now && (errors.Is(err, acpclient.ErrHeld) || errors.Is(err, acpclient.ErrIdle) && e.Quiet):
		e.state = held
	case errors.Is(err, acpclient.ErrIdle), errors.Is(err, acpclient.ErrHeld), errors.Is(err, acpclient.ErrBusy):
		e.state = toSend
		c.change()
	case acpclient.Reason(err) == legionacp.ReasonAdmissionClosed:
		e.state, c.closed = toSend, time.Now().Add(closedWait)
		c.log.Info("the launcher takes no messages now; they are sent again", "message", e.ID)
		c.change()
	default:
		e.state, e.after = toSend, time.Now().Add(e.wait())
		c.log.Warn("the launcher refused a message; it is sent again", "message", e.ID, "error", err)
		c.change()
	}
}

func (c *Conversation) releaseDropped(e *entry, next entryState) {
	if e.writeFailed != nil {
		e.state = releasing
		c.mu.Unlock()
		e.writeFailed()
		c.mu.Lock()
		if c.entry(e.ID) != e || e.state != releasing {
			return
		}
	}
	e.state = next
	c.change()
}

func (c *Conversation) took(e *entry) {
	e.state, e.had = sent, true
	if !c.runs && c.stopped && c.at.stops != e.stops {
		e.state = held
	}
}

func (e *entry) wait() time.Duration {
	e.refused++
	return min(longestWait<<min(e.refused-1, 6), longestRefusal)
}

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
		switch e := h.c.entry(line.Update.Message); {
		case e == nil:
		case line.Update.State == messageWaiting:
			e.state = kept
		case line.Update.State == legionacp.MessageDropped && (e.state == sent || e.state == kept):
			h.c.releaseDropped(e, toSend)
		case line.Update.State == legionacp.MessageDropped && e.state == held:
			h.c.releaseDropped(e, held)
		case line.Update.State == legionacp.MessageDropped && e.state == sending:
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
		h.c.stopped = stop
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

func holdsBack(reason acp.StopReason) bool {
	return reason == acp.StopReasonCancelled || reason == acp.StopReasonRefusal || reason == legionacp.StopReasonInterrupted
}

func (refusing) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (refusing) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}
