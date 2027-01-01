// Package acpview shows an agent that Legion's launcher runs on the page that Dispatch has for every
// agent. It joins the agent over the Agent Client Protocol, as a client that only watches, and turns the
// lines of the conversation into the frames of the live stream. An agent that nobody serves over ACP
// keeps the stream that its Envoy plugin publishes.
package acpview

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	dialTimeout    = 5 * time.Second
	dialsMost      = 4
	joinTimeout    = 10 * time.Second
	readTimeout    = time.Minute
	pictureCharsIn = (contracts.AgentStreamHistoryBytes - 1024) / 4 * 4
)

var categories = map[string]acp.SessionConfigOptionCategory{
	agentstream.Model:    acp.SessionConfigOptionCategoryModel,
	agentstream.Thinking: acp.SessionConfigOptionCategoryThoughtLevel,
}

// Dial opens a connection on which the agent of a session answers ACP, one JSON object on each line. Its
// error is agentstream.ErrNoResponder when nobody serves the session.
type Dial func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error)

// Source is the live stream of a session's plugin, and that of the agent that Dial reaches when no plugin
// answers. Apart from Set and TakeBack, it dials a session only when the plugins' stream gave no answer for it, so
// a fault on the way to an agent costs a terminal whose plugin answers nothing. While a set of servers is down, the
// plugins' stream cannot say that nobody serves a terminal, and each request of one costs a dial that finds it
// answers no ACP.
type Source struct {
	dial   Dial
	others agentstream.Source
	clock  clock.Clock
	ctx    context.Context
	end    context.CancelFunc
	rows   int

	longRead int

	mu    sync.Mutex
	views map[string]*view
	reads map[string]*agentReads
}

// New returns a Source. Close ends its connections.
func New(dial Dial, others agentstream.Source, clk clock.Clock) *Source {
	ctx, end := context.WithCancel(context.Background())
	return &Source{
		dial: dial, others: others, clock: clk, ctx: ctx, end: end,
		rows: contracts.AgentStreamHistoryMessages, longRead: longRead,
		views: map[string]*view{}, reads: map[string]*agentReads{},
	}
}

// Close ends every connection to an agent.
func (s *Source) Close() {
	s.end()
	s.mu.Lock()
	views := s.views
	s.views = map[string]*view{}
	s.mu.Unlock()
	for _, v := range views {
		v.close()
	}
}

// Subscribe delivers the frames of the session, and nil when the view must start again.
func (s *Source) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	stop, err := s.others.Subscribe(sessionID, deliver)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.views[sessionID]
	if v == nil {
		v = &view{source: s, sessionID: sessionID, pages: map[int]func(agentstream.Frame){}}
		s.views[sessionID] = v
	}
	id := v.addPage(deliver)
	return func() {
		stop()
		s.leave(v, id)
	}, nil
}

func (s *Source) leave(v *view, id int) {
	s.mu.Lock()
	last := v.removePage(id)
	if last && s.views[v.sessionID] == v {
		delete(s.views, v.sessionID)
	}
	s.mu.Unlock()
	if last {
		v.close()
	}
}

func (s *Source) view(sessionID string) *view {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.views[sessionID]
}

// Replay answers the newest rows and all that is shown beside them. The page takes the to-do list and the
// subagents from live frames alone, so those two follow the answer as such, as the plugins send them.
func (s *Source) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	v := s.view(sessionID)
	var plugins error
	if v == nil || v.joined() == nil {
		answer, err := s.others.Replay(ctx, sessionID)
		if v == nil || !mayDial(err) {
			return answer, err
		}
		plugins = err
	}
	for {
		if err := v.join(ctx); err != nil {
			return nil, nobodyEither(plugins, err)
		}
		answer, lists := v.replay()
		if answer == nil {
			continue
		}
		for _, frame := range lists {
			v.deliver(agentstream.Frame(frame))
		}
		return answer, nil
	}
}

// Interrupt asks the agent to stop the turn, in the writer's name, and answers when the turn has ended.
func (s *Source) Interrupt(send, reply context.Context, sessionID, turnID, writer string) (agentstream.Frame, error) {
	var plugins error
	if v := s.view(sessionID); v == nil || v.joined() == nil {
		answer, err := s.others.Interrupt(send, reply, sessionID, turnID, writer)
		if !mayDial(err) || errors.Is(err, agentstream.ErrNoAnswer) {
			return answer, err
		}
		plugins = err
	}
	ended := make(chan string, 1)
	c, err := s.join(send, sessionID, writer, func(l line) {
		if l.update.Kind == legionacp.UpdateTurnComplete && l.update.Meta.Turn == turnID {
			ended <- l.update.StopReason
		}
	})
	if err != nil {
		return nil, nobodyEither(plugins, err)
	}
	defer func() { _ = c.conn.Close() }()
	reason := ""
	if c.turn == turnID {
		if err := c.conn.CancelTurn(send, c.log.root, turnID); err != nil {
			return nil, err
		}
		select {
		case reason = <-ended:
		case <-c.conn.Drained():
			close(ended)
			reason = <-ended
		case <-reply.Done():
		}
		if reason == "" {
			return nil, agentstream.ErrNoAnswer
		}
	}
	answer := map[string]any{"v": contracts.AgentStreamProtocol, "outcome": agentstream.NothingToStop}
	if reason == string(acp.StopReasonCancelled) {
		answer["outcome"], answer["withdrawn"] = agentstream.Stopped, []string{}
	}
	return agentstream.Frame(encode(answer)), nil
}

// Set asks the agent to change its model or its thinking level, in the writer's name. It asks no plugin: a
// terminal takes such a change as a message, so Set answers agentstream.ErrNoResponder for a session that
// Dial does not reach.
func (s *Source) Set(ctx context.Context, sessionID, setting, value, writer string) error {
	c, err := s.join(ctx, sessionID, writer, func(line) {})
	if err != nil {
		return err
	}
	defer func() { _ = c.conn.Close() }()
	id := c.option(setting)
	if id == "" {
		return &agentstream.Refused{Reason: "The agent has no such setting."}
	}
	return refused(c.conn.SetOption(ctx, c.log.root, acp.SessionConfigId(id), value))
}

func refused(err error) error {
	if refusal := (*acp.RequestError)(nil); errors.As(err, &refusal) {
		var data struct{ Details, Detail string }
		_ = json.Unmarshal(refusal.Data, &data)
		reason := cmp.Or(data.Details, data.Detail, refusal.Message)
		return &agentstream.Refused{Reason: capText(reason, contracts.AgentStreamStopReasonChars)}
	}
	if err != nil {
		return fmt.Errorf("%w: %w", agentstream.ErrNoAnswer, err)
	}
	return nil
}

// TakeBack asks the agent to take a message out of the conversation, with all that came after it, in the
// writer's name, and answers the messages that left it. Like Set, it asks no plugin.
func (s *Source) TakeBack(ctx context.Context, sessionID, cursor string, seq int64, writer string) ([]string, error) {
	var gone []string
	c, err := s.join(ctx, sessionID, writer, func(l line) {
		for _, id := range l.update.Meta.Gone {
			message, _, _ := strings.Cut(id, "@")
			gone = append(gone, message)
		}
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.conn.Close() }()
	raw, err := c.conn.Call(ctx, legionacp.MethodRewind, legionacp.RewindParams{
		SessionID: c.log.root, Cursor: cursor, Meta: acp.Meta{legionacp.KeyHeadSeq: encode(seq - c.log.start*linesPerMillisecond)},
	})
	var answer legionacp.RewindResult
	if err == nil {
		err = json.Unmarshal(raw, &answer)
	}
	if refusal := (*acp.RequestError)(nil); errors.As(err, &refusal) && refusal.Code == acp.NewInvalidParams(nil).Code {
		err = nil
	}
	if err := refused(err); err != nil {
		return nil, err
	}
	if answer.Rewound {
		_ = c.conn.Close()
		<-c.conn.Drained()
		return gone, nil
	}
	return nil, &agentstream.Refused{Reason: cmp.Or(map[string]string{
		legionacp.ReasonNewerMessage:   "Somebody else wrote to the agent after that. Read it, and then try again.",
		legionacp.ReasonBackgroundWork: "A background job of the agent still runs. Try again when it has ended.",
		"busy":                         "The agent did not end its turn in time. Try again.",
	}[answer.Reason], "This message cannot be taken back.")}
}

// Watch keeps the plugin of the session publishing. An agent behind a launcher needs no such call.
func (s *Source) Watch(sessionID string) error { return s.others.Watch(sessionID) }

// Connecting tells whether a dial of the session, or the join after it, still goes on.
func (s *Source) Connecting(sessionID string) bool {
	v := s.view(sessionID)
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.joining != nil
}

// Disconnected closes when the connection that the plugins' stream of the session uses is lost.
func (s *Source) Disconnected(sessionID string) <-chan struct{} {
	return s.others.Disconnected(sessionID)
}

// History answers the page before a place, a piece of a picture, or whether there are pages at all.
func (s *Source) History(ctx context.Context, sessionID, before string) (agentstream.Frame, error) {
	at, ours := readCursor(before)
	probe := before == contracts.AgentStreamHistoryProbe
	var c *client
	if v := s.view(sessionID); v != nil {
		c = v.joined()
	}
	var plugins error
	if known := ours || probe; c == nil || !known {
		answer, err := s.others.History(ctx, sessionID, before)
		if !known || !mayDial(err) {
			return answer, err
		}
		plugins = err
	}
	if !ours || at.picture != noPicture {
		answer, err := s.history(ctx, c, sessionID, at, ours)
		return answer, nobodyEither(plugins, err)
	}
	answer, err := s.oneRead(s.ctx, sessionID, at, func() (agentstream.Frame, error) { return s.history(s.ctx, c, sessionID, at, ours) })
	return answer, nobodyEither(plugins, err)
}

// mayDial tells whether an agent behind a launcher may still answer over ACP after the plugins' stream gave err.
// Only an answer of a plugin, or the end of the plugins' wait, leaves nothing to dial. The word that no plugin
// serves the session leaves it to be dialled, and so does any other error, as where one of two sets of servers is
// down: such an error says nothing of the agent. A request that has already ended still reaches the join, which
// tells it that the agent is being connected to.
func mayDial(err error) bool {
	return err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// nobodyEither answers the plugins' error where the dial after it found nobody: nobody is known to serve the
// session only where the plugins' stream said so too.
func nobodyEither(plugins, dialed error) error {
	if plugins != nil && !errors.Is(plugins, agentstream.ErrNoResponder) && errors.Is(dialed, agentstream.ErrNoResponder) {
		return plugins
	}
	return dialed
}

func (s *Source) history(ctx context.Context, c *client, sessionID string, at place, ours bool) (agentstream.Frame, error) {
	if c == nil {
		var err error
		if c, err = s.join(ctx, sessionID, "", func(line) {}); err != nil {
			return nil, err
		}
		defer func() { _ = c.conn.Close() }()
	}
	answer := historyPage{V: contracts.AgentStreamProtocol, Kind: "history", SessionID: sessionID, Frames: []json.RawMessage{}}
	if !ours {
		answer.Supported = new(bool)
		return agentstream.Frame(encode(answer)), nil
	}
	if at.log != c.log.nameFor(at.session) {
		return nil, fmt.Errorf("the program started again since this place was given: %w", agentstream.ErrNoResponder)
	}
	if at.picture != noPicture {
		if err := c.picture(ctx, at, &answer); err != nil {
			return nil, err
		}
		return agentstream.Frame(encode(answer)), nil
	}
	_, read, err := s.read(ctx, c, c.wanted(at), contracts.AgentStreamHistoryBytes-2)
	if err != nil {
		return nil, err
	}
	answer.Frames = append(answer.Frames, read.frames...)
	if !read.start {
		answer.Earlier = read.earlier(at.log, at.session)
	} else if read.before > 1 && at.session == "" {
		answer.Supported = new(bool)
	}
	return agentstream.Frame(encode(answer)), nil
}

func (c *client) wanted(at place) span {
	want := span{session: cmp.Or(at.session, c.log.root), to: cmp.Or(at.to, at.line-1), before: at.line, rest: at.offset, at: at.at}
	if at.line == 0 {
		want.to, want.rest = c.newest(), 0
	}
	return want
}

type historyPage struct {
	V         int               `json:"v"`
	Kind      string            `json:"kind"`
	SessionID string            `json:"session_id"`
	Frames    []json.RawMessage `json:"frames"`
	Earlier   string            `json:"earlier,omitempty"`
	Supported *bool             `json:"supported,omitempty"`
	Picture   *pictureRead      `json:"image,omitempty"`
}

type pictureRead struct {
	Data string `json:"data"`
	Next string `json:"next,omitempty"`
}

type client struct {
	conn  *acpclient.Conn
	clock clock.Clock
	log   logID
	first int64
	last  int64
	turn  string
	state []line
	take  func(line)

	takenBack []line

	mu   sync.Mutex
	seen int64
}

func (s *Source) open(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
	for dials := 1; ; dials++ {
		dialing, cancel := s.clock.WithTimeout(ctx, dialTimeout)
		rw, err := s.dial(dialing, sessionID)
		cancel()
		if ctx.Err() != nil || dials == dialsMost || !errors.Is(err, context.DeadlineExceeded) {
			return rw, err
		}
	}
}

func (s *Source) join(ctx context.Context, sessionID, writer string, take func(line)) (*client, error) {
	rw, err := s.open(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("open a connection to the agent: %w", err)
	}
	ctx, cancel := s.clock.WithTimeout(ctx, joinTimeout)
	defer cancel()
	c := &client{clock: s.clock, take: take}
	c.conn, err = acpclient.Connect(ctx, rw, acpclient.Options{
		Client: acp.Implementation{Name: "dispatch", Version: "1"}, Handler: c, Log: slog.Default(),
	})
	if err != nil {
		_ = rw.Close()
		return nil, err
	}
	if err := c.attach(ctx, writer); err != nil {
		_ = c.conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *client) attach(ctx context.Context, writer string) error {
	asked := legionacp.AttachParams{HistoryPolicy: legionacp.HistoryPendingOnly}
	if writer != "" {
		asked.Meta = acp.Meta{legionacp.KeyAccess: encode(legionacp.AccessWrite), legionacp.KeyActingFor: encode(writer)}
	}
	joined, err := c.conn.Attach(ctx, asked)
	if err != nil {
		return fmt.Errorf("join the agent's session: %w", err)
	}
	var state []json.RawMessage
	for key, into := range map[string]any{
		legionacp.KeyLog: &c.log.name, legionacp.KeyLogStart: &c.log.start, legionacp.KeyFirst: &c.first,
		legionacp.KeyLast: &c.last, legionacp.KeyTurn: &c.turn, legionacp.KeyState: &state,
	} {
		if raw, ok := joined.Meta[key]; ok {
			if err := json.Unmarshal(raw, into); err != nil {
				return fmt.Errorf("the agent's answer to the join has a wrong %s: %w", key, err)
			}
		}
	}
	c.log.root = joined.SessionID
	for _, raw := range state {
		l, ok := readLine(raw)
		if !ok {
			continue
		}
		c.state = append(c.state, l)
		if l.update.Kind == legionacp.UpdateSessionRewound {
			c.takenBack = append(c.takenBack, l)
			c.log.takenBack = max(c.log.takenBack, l.number)
		}
	}
	return nil
}

func (c *client) option(setting string) string {
	for _, l := range c.state {
		if l.session != c.log.root {
			continue
		}
		for _, option := range l.update.ConfigOptions {
			if option.Category == categories[setting] {
				return option.ID
			}
		}
	}
	return ""
}

func (c *client) newest() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(c.last, c.seen)
}

func (c *client) Update(update acpclient.Update) {
	l, ok := readLine(update.Raw)
	if !ok {
		return
	}
	c.mu.Lock()
	c.seen = l.number
	c.mu.Unlock()
	c.take(l)
}

func (c *client) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (c *client) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}

func (c *client) picture(ctx context.Context, at place, answer *historyPage) error {
	_, updates, err := c.lines(ctx, at.session, at.line, at.line)
	if err != nil {
		return err
	}
	for _, raw := range updates {
		l, _ := readLine(raw)
		blocks := readBlocks(l.update.Content)
		if at.picture >= len(blocks) {
			break
		}
		data, _, ok := blocks[at.picture].picture()
		if !ok || at.offset > len(data) {
			break
		}
		end := min(len(data), at.offset+pictureCharsIn)
		answer.Picture = &pictureRead{Data: data[at.offset:end]}
		if end < len(data) {
			at.offset = end
			answer.Picture.Next = at.cursor()
		}
		return nil
	}
	return errors.New("the agent's line has no such picture")
}

type view struct {
	source    *Source
	sessionID string
	sending   sync.Mutex

	mu      sync.Mutex
	pages   map[int]func(agentstream.Frame)
	next    int
	joining *joining
	failed  error
	client  *client
	fold    *fold
	since   time.Time
	sent    int64
	sentAt  time.Time
	timer   clock.Timer
	leave   context.CancelFunc
	closed  bool
}

type joining struct {
	done chan struct{}
	err  error
}

func (v *view) addPage(deliver func(agentstream.Frame)) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.next++
	v.pages[v.next] = deliver
	return v.next
}

func (v *view) removePage(id int) (last bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.pages, id)
	return len(v.pages) == 0
}

func (v *view) joined() *client {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.fold == nil {
		return nil
	}
	return v.client
}

func (v *view) join(ctx context.Context) error {
	v.mu.Lock()
	if v.fold != nil {
		v.mu.Unlock()
		return nil
	}
	j := v.joining
	if j == nil {
		j = &joining{done: make(chan struct{})}
		v.joining = j
		go v.connect(j, nil)
	}
	v.mu.Unlock()
	select {
	case <-j.done:
		return j.err
	case <-ctx.Done():
		v.mu.Lock()
		defer v.mu.Unlock()
		return cmp.Or(v.failed, agentstream.ErrConnecting)
	}
}

func (v *view) connect(j *joining, f *fold) {
	ctx, cancel := context.WithCancel(v.source.ctx)
	defer cancel()
	v.mu.Lock()
	v.leave = cancel
	if v.closed {
		cancel()
	}
	v.mu.Unlock()
	err := v.start(ctx, f)
	if err != nil && !errors.Is(err, agentstream.ErrTooManyViews) {
		err = fmt.Errorf("%w: %w", agentstream.ErrNoResponder, err)
	}
	v.mu.Lock()
	v.joining, v.failed, j.err = nil, err, err
	v.mu.Unlock()
	close(j.done)
}

func (v *view) start(ctx context.Context, f *fold) error {
	again := f != nil
	var early []line
	size, missed, joined := 0, again, false
	c, err := v.source.join(ctx, v.sessionID, "", func(l line) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if !joined {
			if size += l.size; size > v.source.longRead {
				early, size, missed = nil, l.size, true
			}
			early = append(early, l)
			return
		}
		v.take(l)
	})
	if err != nil {
		return err
	}
	_, err = v.source.oneRead(ctx, v.sessionID, place{}, func() (agentstream.Frame, error) {
		if !again {
			var err error
			if f, err = v.source.newest(ctx, c); err != nil {
				return nil, err
			}
		} else if c.log != f.log {
			return nil, errors.New("the program started again since the last line that the view has")
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		for missed {
			early, size, missed = nil, 0, false
			v.mu.Unlock()
			err := v.source.catchUp(ctx, c, f, again)
			v.mu.Lock()
			if err != nil {
				return nil, err
			}
		}
		if v.closed {
			return nil, errors.New("the page left")
		}
		if !again {
			v.sent = f.last
		}
		v.client, v.fold, v.since, joined = c, f, v.source.clock.Now(), true
		for _, l := range early {
			if l.number > f.last {
				v.take(l)
			}
		}
		if again || f.stale {
			v.sendSoon()
		}
		return nil, nil
	})
	if err != nil {
		_ = c.conn.Close()
		return err
	}
	go v.waitForLoss(c)
	return nil
}

func (s *Source) newest(ctx context.Context, c *client) (*fold, error) {
	f, _, err := s.read(ctx, c, span{session: c.log.root, to: c.last, live: true}, contracts.AgentStreamHistoryBytes)
	if err != nil {
		return nil, err
	}
	if c.turn != f.turnID {
		f.turn(f.last, c.turn)
	}
	return f, nil
}

func (v *view) joinAgain() bool {
	v.mu.Lock()
	if v.closed || v.fold.stale {
		v.mu.Unlock()
		return false
	}
	f, pause := v.fold, joinTimeout-v.source.clock.Now().Sub(v.since)
	j := &joining{done: make(chan struct{})}
	v.joining, v.fold, v.client = j, nil, nil
	v.mu.Unlock()
	_ = v.source.clock.Sleep(v.source.ctx, pause)
	v.connect(j, f)
	return j.err == nil
}

func (v *view) waitForLoss(c *client) {
	<-c.conn.Drained()
	v.send()
	if v.joinAgain() {
		return
	}
	v.source.mu.Lock()
	if v.source.views[v.sessionID] == v {
		delete(v.source.views, v.sessionID)
	}
	v.source.mu.Unlock()
	v.deliver(nil)
}

func (v *view) close() {
	v.mu.Lock()
	v.closed = true
	if v.leave != nil {
		v.leave()
	}
	c := v.client
	if v.timer != nil {
		v.timer.Stop()
	}
	v.mu.Unlock()
	if c != nil {
		_ = c.conn.Close()
	}
}

func (v *view) take(l line) {
	v.fold.add(l)
	v.sendSoon()
}

func (v *view) sendSoon() {
	if v.timer != nil {
		return
	}
	interval := contracts.AgentStreamSnapshotIntervalMS * time.Millisecond
	v.timer = v.source.clock.AfterFunc(max(0, interval-v.source.clock.Now().Sub(v.sentAt)), v.send)
}

func (v *view) send() {
	v.sending.Lock()
	defer v.sending.Unlock()
	v.mu.Lock()
	v.timer = nil
	if v.closed || v.fold == nil {
		v.mu.Unlock()
		return
	}
	frames := v.fold.since(v.sent)
	v.sent, v.sentAt = v.fold.last, v.source.clock.Now()
	v.fold.forget(v.source.rows)
	stale, c := v.fold.stale, v.client
	v.mu.Unlock()
	for _, frame := range frames {
		v.deliver(agentstream.Frame(frame))
	}
	if stale {
		_ = c.conn.Close()
	}
}

func (v *view) deliver(frame agentstream.Frame) {
	v.mu.Lock()
	pages := make([]func(agentstream.Frame), 0, len(v.pages))
	for _, deliver := range v.pages {
		pages = append(pages, deliver)
	}
	v.mu.Unlock()
	for _, deliver := range pages {
		deliver(frame)
	}
}

type replay struct {
	V            int               `json:"v"`
	SessionID    string            `json:"session_id"`
	Seq          int64             `json:"seq"`
	Frames       []json.RawMessage `json:"frames"`
	Conversation conversationFrame `json:"conversation"`
	Earlier      json.RawMessage   `json:"earlier,omitempty"`
}

type conversationFrame struct {
	head
	ID string `json:"id"`
}

func (v *view) replay() (answer agentstream.Frame, lists []json.RawMessage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.fold
	if f == nil {
		return nil, nil
	}
	var state []json.RawMessage
	size := contracts.AgentStreamHistoryBytes - 2
	for _, kind := range slices.Sorted(maps.Keys(f.state)) {
		frame := encode(f.state[kind].frame)
		if kind == "plan" || kind == "subagents" {
			lists = append(lists, frame)
			continue
		}
		state = append(state, frame)
		size -= len(frame) + 1
	}
	shown := f.page(v.source.rows, size)
	whole := replay{
		V: contracts.AgentStreamProtocol, SessionID: v.sessionID, Seq: f.head("", f.last).Seq, Frames: slices.Concat(shown.frames, state),
		Conversation: conversationFrame{f.head("conversation", f.log.takenBack), "log:" + f.log.nameFor("")},
	}
	if !shown.start {
		whole.Earlier = encode(shown.earlier(f.log.nameFor(""), ""))
	} else if shown.before <= 1 {
		whole.Earlier = json.RawMessage("null")
	}
	return agentstream.Frame(encode(whole)), lists
}
