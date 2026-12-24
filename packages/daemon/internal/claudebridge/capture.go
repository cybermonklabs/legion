package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	captureHoldDefault = 8 << 20
	captureHoldLeast   = 64 << 10
	captureReadSize    = 32 << 10
	captureRetryFirst  = 50 * time.Millisecond
	captureRetryMost   = time.Second
)

// CaptureGate orders the bridge's hand-overs against the capture's writes to Claude Code. A batch
// holds it shared from the append that makes its record durable, or that the journal refused,
// until its bytes are written, and a hand-over holds it whole (WithForwardPaused). So a byte of the
// first model answer written after a hand-over's stdin write has a record whose seq is above the
// hand-over's, and a byte that goes unrecorded is written only while a durable model answer's
// record follows every hand-over.
type CaptureGate struct {
	forwards  sync.RWMutex
	handovers uint64
	answered  atomic.Uint64
}

// WithForwardPaused runs handover, the hand-over's append and its stdin write, once no batch is
// between its record and the end of its write, while no other starts, and returns its error. A
// batch whose write Claude Code does not read holds handover back until Claude Code reads it.
func (g *CaptureGate) WithForwardPaused(handover func() error) error {
	g.forwards.Lock()
	defer g.forwards.Unlock()
	err := handover()
	if !errors.Is(err, ErrJournalNotWritten) {
		g.handovers++
	}
	return err
}

// CaptureConfig is a capture's inputs.
type CaptureConfig struct {
	ID                              string
	Journal                         *Journal
	Gate                            *CaptureGate
	Upstream                        *url.URL
	Log                             *log.Logger
	HoldLimit                       int
	Clock                           Clock
	ClaudeVersion, UncoveredSetting string
	holds                           *captureHolds

	transport http.RoundTripper
	listener  func(net.Listener) net.Listener
	keepsBody func(method, path string) bool
}

// StartCapture records the capture's start in cfg.Journal, durably, and then serves on a
// loopback port until stop is called or ctx ends. baseURL is the listener's, for
// ANTHROPIC_BASE_URL. stop cancels every request and returns once each has ended; a request
// whose journal append is under way ends once the append answers.
func StartCapture(ctx context.Context, cfg CaptureConfig) (baseURL string, stop func() error, err error) {
	switch {
	case cfg.ID == "":
		return "", nil, errors.New("a capture needs an id")
	case cfg.Journal == nil:
		return "", nil, errors.New("a capture needs the journal it records in")
	case cfg.Gate == nil:
		return "", nil, errors.New("a capture needs the gate the bridge's hand-overs take")
	case cfg.Upstream == nil || cfg.Upstream.Scheme == "" || cfg.Upstream.Host == "":
		return "", nil, errors.New("a capture needs the provider's absolute URL")
	case cfg.Upstream.User != nil:
		return "", nil, errors.New("a capture adds no credential, so the provider's URL may carry none")
	case cfg.HoldLimit != 0 && cfg.HoldLimit < captureHoldLeast:
		return "", nil, fmt.Errorf("a capture's hold of %d bytes is less than %d", cfg.HoldLimit, captureHoldLeast)
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	c := &capture{id: cfg.ID, journal: cfg.Journal, gate: cfg.Gate, upstream: cfg.Upstream, log: cfg.Log, limit: cfg.HoldLimit, clock: cfg.Clock, transport: cfg.transport, holds: cfg.holds, keepsBody: cfg.keepsBody}
	if c.keepsBody == nil {
		c.keepsBody = captureKeepsBody
	}
	if c.limit == 0 {
		c.limit = captureHoldDefault
	}
	if c.log == nil {
		c.log = log.New(io.Discard, "", 0)
	}
	if c.clock == nil {
		c.clock = wallClock{}
	}
	if c.transport == nil {
		c.transport = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, MaxIdleConns: 100}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	if err := cfg.Journal.Append(JournalRecord{Kind: JournalCaptureStart, CaptureID: cfg.ID, ClaudeVersion: cfg.ClaudeVersion, Reason: cfg.UncoveredSetting}); err != nil {
		_ = listener.Close()
		return "", nil, fmt.Errorf("record the capture's start: %w", err)
	}
	baseURL = "http://" + listener.Addr().String()
	if cfg.listener != nil {
		listener = cfg.listener(listener)
	}
	serving, cancel := context.WithCancel(ctx)
	server := &http.Server{Handler: c, BaseContext: func(net.Listener) context.Context { return serving }, ErrorLog: c.log}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	var once sync.Once
	var stopErr error
	stop = func() error {
		once.Do(func() {
			c.mu.Lock()
			c.stopped = true
			c.mu.Unlock()
			cancel()
			stopErr = server.Close()
			<-served
			c.running.Wait()
			c.outageEnds("stop")
			if idle, ok := c.transport.(interface{ CloseIdleConnections() }); ok {
				idle.CloseIdleConnections()
			}
		})
		return stopErr
	}
	go func() {
		<-serving.Done()
		_ = stop()
	}()
	return baseURL, stop, nil
}

type capture struct {
	id        string
	journal   *Journal
	gate      *CaptureGate
	upstream  *url.URL
	log       *log.Logger
	limit     int
	clock     Clock
	transport http.RoundTripper
	holds     *captureHolds
	keepsBody func(method, path string) bool
	requests  atomic.Uint64
	outage    captureOutage
	appender  captureAppender

	mu      sync.Mutex
	stopped bool
	running sync.WaitGroup
}

type captureOutage struct {
	mu             sync.Mutex
	since          time.Time
	count          uint64
	answers, bytes int
	records        uint64
}

func (c *capture) refusedLocked(request uint64, err error) {
	o := &c.outage
	if !o.since.IsZero() {
		return
	}
	o.since, o.count, o.answers, o.bytes = time.Now(), o.count+1, 0, 0
	c.log.Printf("capture %s: journal outage started: request=%d: %v", c.id, request, err)
}

func (c *capture) refused(request uint64, err error) {
	c.outage.mu.Lock()
	defer c.outage.mu.Unlock()
	c.refusedLocked(request, err)
}

func (c *capture) refusedAfter(mark, request uint64, err error) {
	c.outage.mu.Lock()
	defer c.outage.mu.Unlock()
	if c.outage.records == mark {
		c.refusedLocked(request, err)
	}
}

func (c *capture) recordedCount() uint64 {
	c.outage.mu.Lock()
	defer c.outage.mu.Unlock()
	return c.outage.records
}

func (c *capture) passed(reply *captureReply, err error, n int, toolUse bool) {
	reply.unrecorded = true
	reply.bytes += n
	if toolUse {
		reply.toolUses++
	}
	o := &c.outage
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil {
		c.refusedLocked(reply.request, err)
	}
	if o.since.IsZero() {
		return
	}
	if reply.outage != o.count {
		reply.outage = o.count
		o.answers++
	}
	o.bytes += n
}

func (c *capture) refusing() bool {
	c.outage.mu.Lock()
	defer c.outage.mu.Unlock()
	return !c.outage.since.IsZero()
}

type captureAppender struct {
	mu      sync.Mutex
	queue   []captureQueued
	running bool
}

type captureQueued struct {
	reply  *captureReply
	record JournalRecord
}

func (c *capture) enqueue(reply *captureReply, record JournalRecord) {
	a := &c.appender
	a.mu.Lock()
	defer a.mu.Unlock()
	a.queue = append(a.queue, captureQueued{reply: reply, record: record})
	if reply.queued == 0 {
		reply.drained = make(chan struct{})
	}
	reply.queued++
	if !a.running {
		a.running = true
		c.running.Add(1)
		go c.appendQueued()
	}
}

func (c *capture) appendQueued() {
	defer c.running.Done()
	a := &c.appender
	for {
		a.mu.Lock()
		round := a.queue
		a.queue = nil
		if len(round) == 0 {
			a.running = false
			a.mu.Unlock()
			return
		}
		a.mu.Unlock()
		records := make([]JournalRecord, len(round))
		for i, q := range round {
			records[i] = q.record
		}
		mark := c.recordedCount()
		if err := c.journal.Append(records...); err != nil {
			c.refusedAfter(mark, round[0].reply.request, err)
		} else {
			c.outageEnds("record")
		}
		a.mu.Lock()
		for _, q := range round {
			if q.reply.queued--; q.reply.queued == 0 {
				close(q.reply.drained)
			}
		}
		a.mu.Unlock()
	}
}

func (c *capture) queuedOf(reply *captureReply) <-chan struct{} {
	c.appender.mu.Lock()
	defer c.appender.mu.Unlock()
	if reply.queued == 0 {
		return nil
	}
	return reply.drained
}

func (c *capture) outageEnds(by string) {
	o := &c.outage
	o.mu.Lock()
	defer o.mu.Unlock()
	if by == "record" {
		o.records++
	}
	if o.since.IsZero() {
		return
	}
	c.log.Printf("capture %s: journal outage ended: by=%s duration_ms=%d answers_unrecorded=%d bytes_unrecorded=%d",
		c.id, by, time.Since(o.since).Milliseconds(), o.answers, o.bytes)
	o.since = time.Time{}
}

func (c *capture) enter() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return false
	}
	c.running.Add(1)
	return true
}

func (c *capture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !c.enter() {
		panic(http.ErrAbortHandler)
	}
	defer c.running.Done()
	request := c.requests.Add(1)
	auxiliary := captureAuxiliary(r.Method, r.URL.Path)
	if !auxiliary {
		c.holds.requested()
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	out := r.Clone(ctx)
	out.RequestURI, out.Host, out.URL = "", "", c.target(r.URL)
	captureDropHop(out.Header)
	out.Header.Set("Accept-Encoding", "identity")
	var sent chan struct{}
	if r.Body != nil && r.Body != http.NoBody {
		body := &captureSent{ReadCloser: r.Body, done: make(chan struct{})}
		out.Body, sent = body, body.done
	}
	resp, err := c.transport.RoundTrip(out)
	if err != nil {
		c.log.Printf("capture %s: request %d: the provider did not answer: %v", c.id, request, err)
		resp = &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{}, Body: http.NoBody}
	}
	defer resp.Body.Close()
	if sent != nil {
		select {
		case <-sent:
		case <-ctx.Done():
			panic(http.ErrAbortHandler)
		}
	}
	conn, client, err := http.NewResponseController(w).Hijack()
	if err != nil {
		c.log.Printf("capture %s: request %d: the connection could not be taken over: %v", c.id, request, err)
		panic(http.ErrAbortHandler)
	}
	defer conn.Close()
	context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	go func() {
		_, _ = io.Copy(io.Discard, client.Reader)
		cancel()
	}()
	reply := &captureReply{request: request, auxiliary: auxiliary}
	c.relay(ctx, conn, reply, r.Method, c.keepsBody(r.Method, r.URL.Path), resp)
	c.reportUnrecorded(reply)
}

func captureKeepsBody(method, path string) bool {
	return method == http.MethodPost && path == "/v1/messages"
}

func captureAuxiliary(method, path string) bool {
	switch method {
	case http.MethodPost:
		return path == "/v1/messages/count_tokens" || path == "/v1/oauth/token"
	case http.MethodGet:
		model, lookup := strings.CutPrefix(path, "/v1/models/")
		return path == "/v1/models" || path == "/v1/me" || lookup && model != "" && !strings.Contains(model, "/")
	}
	return false
}

type captureReply struct {
	request         uint64
	auxiliary       bool
	first           bool
	unrecorded      bool
	bytes, toolUses int
	outage          uint64
	queued          int
	drained         chan struct{}
}

func (c *capture) reportUnrecorded(reply *captureReply) {
	if !reply.unrecorded {
		return
	}
	kind := "model"
	if reply.auxiliary {
		kind = "auxiliary"
	}
	c.log.Printf("capture %s: answer unrecorded: request=%d kind=%s bytes=%d tool_use=%d", c.id, reply.request, kind, reply.bytes, reply.toolUses)
}

func (c *capture) target(in *url.URL) *url.URL {
	out := *c.upstream
	out.Path = strings.TrimSuffix(c.upstream.Path, "/") + in.Path
	out.RawPath = strings.TrimSuffix(c.upstream.EscapedPath(), "/") + in.EscapedPath()
	out.RawQuery = in.RawQuery
	out.Fragment, out.RawFragment = "", ""
	return &out
}

var captureHop = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func captureDropHop(h http.Header) {
	for _, value := range h.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			if name = textproto.TrimString(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range captureHop {
		h.Del(name)
	}
}

type captureSent struct {
	io.ReadCloser
	done chan struct{}
	once sync.Once
}

func (b *captureSent) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { close(b.done) })
	return err
}

func (c *capture) relay(ctx context.Context, conn net.Conn, reply *captureReply, method string, keep bool, resp *http.Response) {
	hold := newCaptureHold(c.limit)
	context.AfterFunc(ctx, func() { hold.end(context.Cause(ctx)) })
	go hold.fill(resp.Body)
	stream := newCaptureStream(resp)
	framing := newCaptureFraming(resp, method)
	head := JournalRecord{Kind: JournalResponse, CaptureID: c.id, Request: reply.request, Final: framing.bodiless, Auxiliary: reply.auxiliary}
	if !c.forward(ctx, reply, head, 0, net.Buffers{framing.head}, conn) || framing.bodiless {
		return
	}
	for {
		batch, cut, last, end := hold.take(stream)
		if ctx.Err() != nil {
			return
		}
		broken := last && !errors.Is(end, io.EOF)
		if broken {
			c.log.Printf("capture %s: request %d: the provider's answer broke off: %v", c.id, reply.request, end)
			if len(batch) == 0 {
				return
			}
		}
		record := JournalRecord{Kind: JournalResponse, CaptureID: c.id, Request: reply.request, Final: cut.final, Auxiliary: reply.auxiliary}
		if keep {
			record.Bytes, record.Data, record.ToolUse, record.MessageID = len(batch), batch, cut.toolUse, stream.messageID
		}
		if !c.forward(ctx, reply, record, len(batch), framing.frame(batch, last && !broken), conn) {
			return
		}
		hold.release(len(batch))
		if last {
			return
		}
	}
}

func (c *capture) forward(ctx context.Context, reply *captureReply, record JournalRecord, size int, frame net.Buffers, conn net.Conn) bool {
	appended := false
	var since uint64
	held := false
	c.holds.hold()
	for wait := captureRetryFirst; ; wait = min(2*wait, captureRetryMost) {
		c.gate.forwards.RLock()
		if ctx.Err() != nil {
			c.gate.forwards.RUnlock()
			c.holds.release(held)
			return false
		}
		if !reply.auxiliary && c.gate.answered.Load() < c.gate.handovers {
			reply.first = true
		}
		if !reply.first && c.refusing() {
			c.passed(reply, nil, size, record.ToolUse)
			c.enqueue(reply, record)
			c.holds.release(false)
			_, err := frame.WriteTo(conn)
			c.gate.forwards.RUnlock()
			return err == nil
		}
		if drained := c.queuedOf(reply); drained != nil {
			c.gate.forwards.RUnlock()
			select {
			case <-ctx.Done():
				c.holds.release(held)
				return false
			case <-drained:
			}
			continue
		}
		err := c.durable(&record, &appended, &since)
		if err == nil {
			if !reply.auxiliary {
				c.gate.answered.Store(c.gate.handovers)
			}
			c.outageEnds("record")
			c.holds.release(held)
			_, err = frame.WriteTo(conn)
			c.gate.forwards.RUnlock()
			if held {
				c.log.Printf("capture %s: request %d: the journal recorded the held batch", c.id, reply.request)
			}
			return err == nil
		}
		if !reply.first {
			c.passed(reply, err, size, record.ToolUse)
			c.holds.release(false)
			_, err = frame.WriteTo(conn)
			c.gate.forwards.RUnlock()
			return err == nil
		}
		c.refused(reply.request, err)
		c.gate.forwards.RUnlock()
		if !held {
			c.log.Printf("capture %s: request %d: holding the answer, since the journal did not record its batch: %v", c.id, reply.request, err)
			held = true
			c.holds.fail()
		}
		select {
		case <-ctx.Done():
			c.holds.release(held)
			return false
		case <-c.clock.After(wait):
		}
	}
}

func (c *capture) durable(record *JournalRecord, appended *bool, since *uint64) error {
	for {
		if !*appended {
			*since = c.gate.handovers
			err := c.journal.Append(*record)
			*appended = errors.Is(err, ErrJournalUnconfirmed)
			return err
		}
		if err := c.journal.Flush(); err != nil {
			return err
		}
		if *since == c.gate.handovers {
			return nil
		}
		record.Data, record.Bytes = nil, 0
		*appended = false
	}
}

type captureHolds struct {
	mu               sync.Mutex
	pending, failing int
	models           uint64
	changed          chan struct{}
}

func newCaptureHolds() *captureHolds {
	return &captureHolds{changed: make(chan struct{}, 1)}
}

func (h *captureHolds) hold() { h.add(1, 0) }

func (h *captureHolds) fail() { h.add(0, 1) }

func (h *captureHolds) release(failed bool) {
	if failed {
		h.add(-1, -1)
		return
	}
	h.add(-1, 0)
}

func (h *captureHolds) add(pending, failing int) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.pending += pending
	h.failing += failing
	h.mu.Unlock()
	h.notify()
}

func (h *captureHolds) requested() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.models++
	h.mu.Unlock()
	h.notify()
}

func (h *captureHolds) notify() {
	select {
	case h.changed <- struct{}{}:
	default:
	}
}

func (h *captureHolds) read() (held, failed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pending > 0, h.failing > 0
}

func (h *captureHolds) modelRequests() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.models
}

func (h *captureHolds) wake() <-chan struct{} {
	if h == nil {
		return nil
	}
	return h.changed
}

type captureFraming struct {
	head     []byte
	chunked  bool
	bodiless bool
}

func newCaptureFraming(resp *http.Response, method string) *captureFraming {
	header := resp.Header.Clone()
	captureDropHop(header)
	header.Del("Content-Length")
	framing := &captureFraming{}
	switch {
	case method == http.MethodHead || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified:
		framing.bodiless = true
		if resp.ContentLength > 0 {
			header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
		}
	case resp.ContentLength >= 0:
		framing.bodiless = resp.ContentLength == 0
		header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	default:
		header.Set("Transfer-Encoding", "chunked")
		framing.chunked = true
	}
	header.Set("Connection", "close")
	var head bytes.Buffer
	fmt.Fprintf(&head, "HTTP/1.1 %03d %s\r\n", resp.StatusCode, http.StatusText(resp.StatusCode))
	_ = header.Write(&head)
	head.WriteString("\r\n")
	framing.head = head.Bytes()
	return framing
}

func (f *captureFraming) frame(batch []byte, end bool) net.Buffers {
	var frame net.Buffers
	if !f.chunked {
		if len(batch) > 0 {
			frame = append(frame, batch)
		}
		return frame
	}
	if len(batch) > 0 {
		frame = append(frame, []byte(strconv.FormatInt(int64(len(batch)), 16)+"\r\n"), batch, []byte("\r\n"))
	}
	if end {
		frame = append(frame, []byte("0\r\n\r\n"))
	}
	return frame
}

type captureHold struct {
	mu    sync.Mutex
	more  *sync.Cond
	buf   []byte
	held  int
	limit int
	ended error
}

func newCaptureHold(limit int) *captureHold {
	h := &captureHold{limit: limit}
	h.more = sync.NewCond(&h.mu)
	return h
}

func (h *captureHold) fill(body io.Reader) {
	for {
		h.mu.Lock()
		for h.held >= h.limit && h.ended == nil {
			h.more.Wait()
		}
		if h.ended != nil {
			h.mu.Unlock()
			return
		}
		want := min(captureReadSize, h.limit-h.held)
		h.buf = slices.Grow(h.buf, want)
		room := h.buf[len(h.buf) : len(h.buf)+want]
		h.mu.Unlock()
		n, err := body.Read(room)
		h.mu.Lock()
		h.buf = h.buf[:len(h.buf)+n]
		h.held += n
		if err != nil && h.ended == nil {
			h.ended = err
		}
		h.more.Broadcast()
		h.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (h *captureHold) end(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ended == nil {
		h.ended = err
	}
	h.more.Broadcast()
}

func (h *captureHold) take(stream *captureStream) (batch []byte, cut captureCut, last bool, end error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for {
		n, cut := stream.cut(h.buf, h.ended, h.held >= h.limit)
		if n > 0 || h.ended != nil {
			batch, h.buf = h.buf[:n:n], h.buf[n:]
			return batch, cut, h.ended != nil && len(h.buf) == 0, h.ended
		}
		h.more.Wait()
	}
}

func (h *captureHold) release(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held -= n
	h.more.Broadcast()
}

type captureCut struct {
	toolUse, final bool
}

type captureStream struct {
	events    bool
	success   bool
	split     bool
	tools     map[int]bool
	messageID string
}

func newCaptureStream(resp *http.Response) *captureStream {
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	coding := resp.Header.Get("Content-Encoding")
	return &captureStream{
		events:  media == "text/event-stream" && (coding == "" || strings.EqualFold(coding, "identity")),
		success: resp.StatusCode >= 200 && resp.StatusCode < 300,
	}
}

func (s *captureStream) cut(held []byte, end error, full bool) (int, captureCut) {
	if !s.events {
		switch {
		case end != nil:
			cut := captureCut{final: errors.Is(end, io.EOF)}
			cut.toolUse = cut.final && s.success && (s.split || s.readBody(held))
			return len(held), cut
		case full:
			s.split = true
			return len(held), captureCut{}
		}
		return 0, captureCut{}
	}
	taken := 0
	for {
		size := captureEventSize(held[taken:])
		if size < 0 {
			break
		}
		taken += size
		if cut, closes := s.read(held[taken-size : taken]); closes {
			return taken, cut
		}
	}
	if taken == 0 && (end != nil || full) {
		return len(held), captureCut{}
	}
	return taken, captureCut{}
}

func (s *captureStream) readBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var message struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
		} `json:"content"`
	}
	if json.Unmarshal(body, &message) != nil {
		return true
	}
	if message.Type == "message" {
		s.messageID = message.ID
	}
	return slices.ContainsFunc(message.Content, func(block struct {
		Type string `json:"type"`
	}) bool {
		return block.Type == "tool_use"
	})
}

func (s *captureStream) read(event []byte) (captureCut, bool) {
	name, data := captureEventFields(event)
	switch string(name) {
	case "", "message_start", "content_block_start", "content_block_stop", "message_stop":
	default:
		return captureCut{}, false
	}
	var e struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
		ContentBlock struct {
			Type string `json:"type"`
		} `json:"content_block"`
	}
	if json.Unmarshal(data, &e) != nil {
		return captureCut{}, false
	}
	switch e.Type {
	case "message_start":
		s.messageID = e.Message.ID
		clear(s.tools)
	case "content_block_start":
		if e.ContentBlock.Type == "tool_use" {
			if s.tools == nil {
				s.tools = make(map[int]bool)
			}
			s.tools[e.Index] = true
		}
	case "content_block_stop":
		toolUse := s.tools[e.Index]
		delete(s.tools, e.Index)
		return captureCut{toolUse: toolUse}, true
	case "message_stop":
		return captureCut{final: true}, true
	}
	return captureCut{}, false
}

func captureEventSize(b []byte) int {
	for start := 0; ; {
		i := bytes.IndexByte(b[start:], '\n')
		if i < 0 {
			return -1
		}
		line := b[start : start+i]
		start += i + 1
		if len(line) == 0 || (len(line) == 1 && line[0] == '\r') {
			return start
		}
	}
}

func captureEventFields(event []byte) (name, data []byte) {
	lines := 0
	for rest := event; len(rest) > 0; {
		var line []byte
		line, rest, _ = bytes.Cut(rest, []byte{'\n'})
		field, value, _ := bytes.Cut(bytes.TrimSuffix(line, []byte{'\r'}), []byte{':'})
		value = bytes.TrimPrefix(value, []byte{' '})
		switch string(field) {
		case "event":
			name = value
		case "data":
			if lines > 0 {
				data = append(append(data[:len(data):len(data)], '\n'), value...)
			} else {
				data = value
			}
			lines++
		}
	}
	return name, data
}
