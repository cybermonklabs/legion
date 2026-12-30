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
	joinTimeout    = 10 * time.Second
	readTimeout    = time.Minute
	readAtMost     = 4 << 20
	keptRows       = 1000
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
// answers. Apart from Set, it dials no session whose plugin does, so a fault on the way to an agent costs a
// terminal nothing.
type Source struct {
	dial   Dial
	others agentstream.Source
	clock  clock.Clock
	ctx    context.Context
	end    context.CancelFunc
	rows   int

	mu    sync.Mutex
	views map[string]*view
}

// New returns a Source. Close ends its connections.
func New(dial Dial, others agentstream.Source, clk clock.Clock) *Source {
	ctx, end := context.WithCancel(context.Background())
	return &Source{
		dial: dial, others: others, clock: clk, ctx: ctx, end: end,
		rows: contracts.AgentStreamHistoryMessages, views: map[string]*view{},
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
	if v == nil || v.joined() == nil {
		answer, err := s.others.Replay(ctx, sessionID)
		if v == nil || !errors.Is(err, agentstream.ErrNoResponder) {
			return answer, err
		}
	}
	if err := v.join(ctx); err != nil {
		return nil, err
	}
	answer, lists := v.replay()
	for _, frame := range lists {
		v.deliver(agentstream.Frame(frame))
	}
	return answer, nil
}

// Interrupt asks the agent to stop the turn, in the writer's name, and answers when the turn has ended.
func (s *Source) Interrupt(send, reply context.Context, sessionID, turnID, writer string) (agentstream.Frame, error) {
	if v := s.view(sessionID); v == nil || v.joined() == nil {
		answer, err := s.others.Interrupt(send, reply, sessionID, turnID, writer)
		if !errors.Is(err, agentstream.ErrNoResponder) {
			return answer, err
		}
	}
	ended := make(chan string, 1)
	c, err := s.join(send, sessionID, writer, func(l line) {
		if l.update.Kind == legionacp.UpdateTurnComplete && l.update.Meta.Turn == turnID {
			ended <- l.update.StopReason
		}
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.conn.Close() }()
	reason := ""
	if c.turn == turnID {
		if err := c.conn.CancelTurn(send, c.log.root, turnID); err != nil {
			return nil, err
		}
		select {
		case reason = <-ended:
		case <-c.conn.Done():
			return nil, agentstream.ErrNoAnswer
		case <-reply.Done():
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
	err = c.conn.SetOption(ctx, c.log.root, acp.SessionConfigId(id), value)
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

// Watch keeps the plugin of the session publishing. An agent behind a launcher needs no such call.
func (s *Source) Watch(sessionID string) error { return s.others.Watch(sessionID) }

// Disconnected closes when the connection that the plugins' stream uses is lost.
func (s *Source) Disconnected() <-chan struct{} { return s.others.Disconnected() }

// History answers the page before a place, a piece of a picture, or whether there are pages at all.
func (s *Source) History(ctx context.Context, sessionID, before string) (agentstream.Frame, error) {
	at, ours := readCursor(before)
	probe := before == contracts.AgentStreamHistoryProbe
	var c *client
	if v := s.view(sessionID); v != nil {
		c = v.joined()
	}
	if known := ours || probe; c == nil || !known {
		answer, err := s.others.History(ctx, sessionID, before)
		if !known || !errors.Is(err, agentstream.ErrNoResponder) {
			return answer, err
		}
	}
	if c == nil {
		var err error
		if c, err = s.join(ctx, sessionID, "", func(line) {}); err != nil {
			return nil, err
		}
		defer func() { _ = c.conn.Close() }()
	}
	answer := historyPage{V: contracts.AgentStreamProtocol, Kind: "history", SessionID: sessionID, Frames: []json.RawMessage{}}
	if !ours {
		return agentstream.Frame(encode(answer)), nil
	}
	if at.log != c.log.name {
		return nil, fmt.Errorf("the program started again since this place was given: %w", agentstream.ErrNoResponder)
	}
	if at.picture != noPicture {
		if err := c.picture(ctx, at, &answer); err != nil {
			return nil, err
		}
		return agentstream.Frame(encode(answer)), nil
	}
	want := span{session: cmp.Or(at.session, c.log.root), to: at.line - 1, at: at.at, given: at.offset}
	if at.line == 0 {
		want.to = c.newest()
	}
	_, read, err := c.read(ctx, want, s.rows, contracts.AgentStreamHistoryBytes-2)
	if err != nil {
		return nil, err
	}
	answer.Frames = append(answer.Frames, read.frames...)
	if !read.start {
		answer.Earlier = read.earlier(c.log.name, at.session)
	}
	return agentstream.Frame(encode(answer)), nil
}

type historyPage struct {
	V         int               `json:"v"`
	Kind      string            `json:"kind"`
	SessionID string            `json:"session_id"`
	Frames    []json.RawMessage `json:"frames"`
	Earlier   string            `json:"earlier,omitempty"`
	Picture   *pictureRead      `json:"image,omitempty"`
}

type pictureRead struct {
	Data string `json:"data"`
	Next string `json:"next,omitempty"`
}

type client struct {
	conn  *acpclient.Conn
	log   logID
	first int64
	last  int64
	turn  string
	state []line
	take  func(line)

	mu   sync.Mutex
	seen int64
}

func (s *Source) join(ctx context.Context, sessionID, writer string, take func(line)) (*client, error) {
	rw, err := s.dial(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("open a connection to the agent: %w", err)
	}
	c := &client{take: take}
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
		if l, ok := readLine(raw); ok {
			c.state = append(c.state, l)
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

func (c *client) lines(ctx context.Context, session string, from, to int64) (int64, []json.RawMessage, error) {
	raw, err := c.conn.Call(ctx, legionacp.MethodSessionHistory, legionacp.SessionHistoryParams{SessionID: session, From: from, To: to})
	if err != nil {
		return 0, nil, fmt.Errorf("read the agent's earlier lines: %w", err)
	}
	var answer legionacp.SessionHistoryResult[json.RawMessage]
	if err := json.Unmarshal(raw, &answer); err != nil {
		return 0, nil, fmt.Errorf("the agent's earlier lines do not decode: %w", err)
	}
	return min(answer.From, to), answer.Updates, nil
}

type span struct {
	session string
	to      int64
	at      int64
	given   int
	live    bool
}

func (c *client) read(ctx context.Context, want span, rows, size int) (*fold, cut, error) {
	var lines []line
	bytesRead := 0
	first, from := c.first, want.to+1
	for from > first {
		start, updates, err := c.lines(ctx, want.session, first, from-1)
		if gone := goneUntil(err); gone >= from {
			first = gone
			break
		}
		if err != nil {
			return nil, cut{}, err
		}
		from = start
		older := make([]line, 0, len(updates)+len(lines))
		for _, raw := range updates {
			bytesRead += len(raw)
			if l, ok := readLine(raw); ok {
				older = append(older, l)
			}
		}
		lines = append(older, lines...)
		if from > first && len(updates) == 0 {
			continue
		}
		f := c.fold(want, from, from <= first, lines)
		enough := bytesRead >= readAtMost
		if read, ok := f.page(rows, size, enough); ok && (read.start || read.full || enough) {
			return c.endOpenCalls(ctx, f, read, rows, size)
		}
	}
	f := c.fold(want, from, true, lines)
	read, _ := f.page(rows, size, false)
	return f, read, nil
}

func (c *client) endOpenCalls(ctx context.Context, f *fold, read cut, rows, size int) (*fold, cut, error) {
	if f.whole || f.stop.number < read.place {
		return f, read, nil
	}
	open, err := c.openCalls(ctx, f.session, f.from-1)
	if err != nil {
		return nil, cut{}, err
	}
	if len(open) == 0 {
		return f, read, nil
	}
	f.know(open)
	for _, call := range f.running(0) {
		if call.unread {
			f.stopCall(call, f.stop)
		}
	}
	read, _ = f.page(rows, size, true)
	return f, read, nil
}

func (c *client) openCalls(ctx context.Context, session string, last int64) (open []*call, err error) {
	ended := map[string]bool{}
	for from := last + 1; from > c.first; {
		start, updates, err := c.lines(ctx, session, c.first, from-1)
		if goneUntil(err) >= from {
			break
		}
		if err != nil {
			return nil, err
		}
		from = start
		for _, raw := range slices.Backward(updates) {
			l, _ := readLine(raw)
			id := l.update.ToolCallID
			switch {
			case l.update.endsTurn():
				return open, nil
			case l.update.ends():
				ended[id] = true
			case l.update.Kind == "tool_call" && !ended[id]:
				open = append(open, &call{id: id, first: l.number, unread: true})
			}
		}
	}
	return open, nil
}

func goneUntil(err error) (first int64) {
	var refusal *acp.RequestError
	if errors.As(err, &refusal) {
		var data map[string]json.RawMessage
		_ = json.Unmarshal(refusal.Data, &data)
		_ = json.Unmarshal(data[legionacp.KeyFirst], &first)
	}
	return first
}

func (c *client) fold(want span, from int64, whole bool, lines []line) *fold {
	f := newFold(c.log, want.session, from, whole)
	f.given = want.given
	for _, l := range c.state {
		if l.number < from {
			f.setState(l)
		}
	}
	timed := slices.IndexFunc(lines, func(l line) bool { return l.at != 0 })
	at := cmp.Or(want.at, c.log.start)
	if timed >= 0 {
		at = lines[timed].at
	}
	for _, l := range lines {
		at = cmp.Or(l.at, at)
		l.at = at
		f.add(l)
	}
	if f.open != nil {
		f.open.streaming = want.live
	}
	return f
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

	mu      sync.Mutex
	pages   map[int]func(agentstream.Frame)
	next    int
	joining *joining
	client  *client
	fold    *fold
	held    []line
	sent    int64
	sentAt  time.Time
	timer   clock.Timer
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
		go v.connect(j)
	}
	v.mu.Unlock()
	select {
	case <-j.done:
		return j.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (v *view) connect(j *joining) {
	ctx, cancel := v.source.clock.WithTimeout(v.source.ctx, joinTimeout)
	defer cancel()
	err := v.start(ctx)
	v.mu.Lock()
	v.joining, j.err = nil, err
	v.mu.Unlock()
	close(j.done)
}

func (v *view) start(ctx context.Context) error {
	joined, early := false, []line(nil)
	c, err := v.source.join(ctx, v.sessionID, "", func(l line) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if !joined {
			early = append(early, l)
			return
		}
		v.take(l)
	})
	if err != nil {
		return err
	}
	reading, cancel := v.source.clock.WithTimeout(v.source.ctx, readTimeout)
	defer cancel()
	f, _, err := c.read(reading, span{session: c.log.root, to: c.last, live: true}, v.source.rows, contracts.AgentStreamHistoryBytes)
	if err != nil {
		_ = c.conn.Close()
		return err
	}
	for _, l := range c.state {
		if l.number >= f.from {
			f.setState(l)
		}
	}
	f.last = max(f.last, c.last)
	if c.turn != f.turnID {
		f.turn(f.last, c.turn)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		_ = c.conn.Close()
		return errors.New("the page left")
	}
	v.client, v.fold, v.sent, joined = c, f, f.last, true
	for _, l := range early {
		if l.number > c.last {
			v.take(l)
		}
	}
	go v.waitForLoss(c)
	return nil
}

func (v *view) waitForLoss(c *client) {
	<-c.conn.Done()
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
	c := v.client
	if v.timer != nil {
		v.timer.Stop()
	}
	v.mu.Unlock()
	if c != nil {
		_ = c.conn.Close()
	}
}

func (v *view) readCalls() {
	ctx, cancel := v.source.clock.WithTimeout(v.source.ctx, readTimeout)
	defer cancel()
	open, err := v.client.openCalls(ctx, v.client.log.root, v.fold.from-1)
	v.mu.Lock()
	v.fold.know(open)
	held := v.held
	v.held, v.fold.callsRead = nil, true
	for _, l := range held {
		v.take(l)
	}
	v.mu.Unlock()
	if err != nil {
		v.send()
		_ = v.client.conn.Close()
	}
}

func (v *view) take(l line) {
	if f := v.fold; v.held == nil && l.session == f.session && l.update.stops() && f.turnEnd == 0 && !f.whole && !f.callsRead {
		v.held = []line{}
		go v.readCalls()
	}
	if v.held != nil {
		v.held = append(v.held, l)
		return
	}
	v.fold.add(l)
	if v.timer != nil {
		return
	}
	interval := contracts.AgentStreamSnapshotIntervalMS * time.Millisecond
	v.timer = v.source.clock.AfterFunc(max(0, interval-v.source.clock.Now().Sub(v.sentAt)), v.send)
}

func (v *view) send() {
	v.mu.Lock()
	v.timer = nil
	if v.closed {
		v.mu.Unlock()
		return
	}
	frames := v.fold.since(v.sent)
	v.sent, v.sentAt = v.fold.last, v.source.clock.Now()
	v.fold.forget(keptRows)
	v.mu.Unlock()
	for _, frame := range frames {
		v.deliver(agentstream.Frame(frame))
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
	Frames       []json.RawMessage `json:"frames"`
	Conversation conversationFrame `json:"conversation"`
	Earlier      *string           `json:"earlier"`
}

type conversationFrame struct {
	head
	ID string `json:"id"`
}

func (v *view) replay() (answer agentstream.Frame, lists []json.RawMessage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.fold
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
	shown, ok := f.page(v.source.rows, size, false)
	if !ok {
		shown, ok = f.page(v.source.rows, size, true)
	}
	whole := replay{
		V: contracts.AgentStreamProtocol, SessionID: v.sessionID, Frames: slices.Concat(shown.frames, state),
		Conversation: conversationFrame{f.head("conversation", 0), f.log.name},
	}
	if !ok {
		shown.place, shown.at = f.last+1, f.at
	}
	if !shown.start {
		earlier := shown.earlier(f.log.name, "")
		whole.Earlier = &earlier
	}
	return agentstream.Frame(encode(whole)), lists
}
