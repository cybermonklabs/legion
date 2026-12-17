package claudebridge

// The capture is the bridge's witness of the model output that reaches Claude Code. The bridge
// points Claude Code's ANTHROPIC_BASE_URL at StartCapture's loopback listener, which sends each
// request on to the provider and records each part of each answer in the journal before Claude
// Code gets it, where the journal takes the record (below). With the gate (CaptureGate) the
// bridge's hand-overs take, a journal whose capture started before a hand-over and that holds no
// model answer's response record after it shows that no byte of a model's answer was written to
// Claude Code after that hand-over's stdin write.
//
// An answer is recorded in records of kind response (JournalResponse), each with the capture's
// id and the request's number in this capture (1, 2, ...). The first, with no bytes, releases the
// answer's status line and headers, which the journal does not hold. With no body to follow, that
// record is final. Each later one releases a batch of the body, final where it holds message_stop
// or the end of a body that is not an event stream. For an answer to a model message (POST
// /v1/messages) the record also holds the batch's exact bytes and their count, the message id the
// answer named, and tool_use where the batch closes a tool_use block. An event stream is cut
// between whole events only, and a batch ends at the first content_block_stop or message_stop it
// holds, so Claude Code cannot see a block's end before its record; otherwise a batch is what the
// provider has sent so far. A body that is not an event stream is held whole, up to the hold. The
// capture writes a chunked body's end with its last batch, so it goes out under that batch's
// record. A provider that gives no answer gets Claude Code a 502 from the capture, recorded the
// same way; a request the capture does not answer at all, as when it stops, has its connection
// closed with no byte written.
//
// Every other request Claude Code sends to ANTHROPIC_BASE_URL goes through the capture too:
// count_tokens, the model list and lookup, /v1/me, and, under workload identity federation, the
// OAuth token exchange and refresh at /v1/oauth/token, whose answers are access and refresh
// tokens. Their records keep only the answer's place in the order, and no byte of the answer
// reaches the journal or the store behind it. The capture tells these answers apart by method and
// path (captureAuxiliary) and marks their records Auxiliary: they carry no model output, so
// recovery's witness ignores them (Journal.ResponseSince). Every other answer is a model answer,
// a session title's among them, which is a model message too.
//
// The first model answer after each hand-over is the one whose record keeps that hand-over from a
// replay, so while the journal cannot record a batch of it, Claude Code gets nothing more of that
// answer: a batch the journal did not write is appended again; one the store has not confirmed is
// in the file already, so the journal is flushed until the store has it, and it is never appended
// twice. Every other answer, a later model answer or an auxiliary one, goes on to Claude Code once
// the journal refuses its batch's record: a record the journal wrote to its file goes to the store
// before any later record, and one it did not write is dropped. From that refusal until the next
// record the journal makes durable (an outage), such an answer does not wait for the journal at
// all: each batch goes to Claude Code at once, and its record to an appender that appends the
// records in the order of their batches, one Append for all those queued since its last, so a
// store that hangs rather than refuses holds back none of them. Such a record keeps no hand-over
// from a replay that a durable model answer's record does not keep from it already
// (CaptureGate.answered). Each answer whose batch waits for its record counts as held for the
// bridge's loop (captureHolds), which shows the person that output is held as it does for its own
// output records (outputheld.go).
//
// The capture logs one line where the journal starts to refuse its records, one where the next
// record is durable or the capture stops, and, once each answer ends, one for an answer that
// reached Claude Code with any batch before its record was durable:
//
//	capture <id>: journal outage started: request=<n>: <error>
//	capture <id>: journal outage ended: by=record|stop duration_ms=<n> answers_unrecorded=<n> bytes_unrecorded=<n>
//	capture <id>: answer unrecorded: request=<n> kind=model|auxiliary bytes=<n> tool_use=<n>
//
// bytes count the body's bytes alone, and tool_use the tool_use blocks a model message's answer
// closed in them; the journal may still take some of those batches' records later, so they bound
// the output an outage leaves unrecorded from above.
//
// Each answer holds at most HoldLimit bytes Claude Code has not received, and then the capture
// stops reading it from the provider, so N concurrent answers hold at most N × HoldLimit. The
// bound is per answer because one budget across answers would let an answer Claude Code does not
// read stall every other answer while the journal works. A hold is at least 64 KiB, far larger
// than an event that opens or closes a message or a block, so those always arrive whole and
// classify their batch; a hold full of one unfinished event sends that part on. When Claude Code
// drops a request, at a Stop or its exit, the provider's request is cancelled at once.
//
// The capture adds no credential: Claude Code's own headers go on to the provider as they came,
// less the hop-by-hop ones, with Accept-Encoding identity so that the journal holds the bytes
// Claude Code reads. Neither the journal nor the log holds a request's headers or its body, or
// any byte of an answer that is not a model message's.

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
	// captureHoldDefault is the hold of a CaptureConfig that names none.
	captureHoldDefault = 8 << 20
	// captureHoldLeast is the least hold a capture takes, so that an event that opens or closes
	// a message or a block, which is far smaller, is always read whole.
	captureHoldLeast  = 64 << 10
	captureReadSize   = 32 << 10
	captureRetryFirst = 50 * time.Millisecond
	captureRetryMost  = time.Second
)

// CaptureGate orders the bridge's hand-overs against the capture's writes to Claude Code. A batch
// holds it shared from the append that makes its record durable, or that the journal refused,
// until its bytes are written, and a hand-over holds it whole (WithForwardPaused). So a byte of the
// first model answer written after a hand-over's stdin write has a record whose seq is above the
// hand-over's, and a byte that goes unrecorded is written only while a durable model answer's
// record follows every hand-over.
type CaptureGate struct {
	forwards sync.RWMutex
	// handovers counts the hand-overs whose record the journal wrote, so that a batch whose record
	// the store confirmed only after one knows to record its release again. A hand-over whose
	// record the journal did not write is tried again as another, and its frame goes to Claude Code
	// only then.
	handovers uint64
	// answered is handovers as it was at the newest durable record of a model answer: below
	// handovers, the newest hand-over has no model answer recorded after it yet. Batches set it
	// under the shared hold, so it changes while handovers cannot.
	answered atomic.Uint64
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
	// ID names the capture in its capture_start record and in each response record. The bridge
	// gives it to each hand-over it makes while the capture runs; no other capture of the
	// journal may have it.
	ID      string
	Journal *Journal
	// Gate is the one the bridge's hand-overs take.
	Gate *CaptureGate
	// Upstream is the provider's base URL, with no userinfo. A request's path follows its path.
	Upstream *url.URL
	// Log is where the capture says why it holds an answer back; nil logs nothing.
	Log *log.Logger
	// HoldLimit is the most bytes of one answer the capture holds that Claude Code has not
	// received: 0 is 8 MiB, and less than 64 KiB is refused.
	HoldLimit int
	// Clock is what the waits between journal retries pass on; nil is the wall clock. The
	// capture waits on no other clock.
	Clock Clock
	// ClaudeVersion and UncoveredSetting are what the capture_start record says of the Claude
	// Code this capture serves, as ClaudeVersion and Reason: its version, "" where unknown, and
	// a listed setting that can make it send a model call the coverage runs did not drive, ""
	// for none (captureCoverage). Recovery replays a hand-over that names this capture only where
	// the version is one those runs read and no setting is named (Journal.captureCoverageBar).
	ClaudeVersion, UncoveredSetting string
	// holds is where the capture counts the answers it holds back for the bridge's loop; nil
	// counts none.
	holds *captureHolds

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
		// No timeout of the transport's own: a dial or a handshake that hangs ends when Claude
		// Code drops the request, which cancels the provider's.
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

// captureOutage is a time the journal refused the capture's records: from a refused record while
// none was refused to the next record the journal made durable, or the capture's stop.
type captureOutage struct {
	mu sync.Mutex
	// since is the outage's start, zero while the journal records.
	since time.Time
	// count numbers the outages, so that an answer counts once in each.
	count uint64
	// answers and bytes are what reached Claude Code unrecorded in the outage.
	answers, bytes int
	// records counts the records the journal made durable, so that a refusal can tell whether
	// one came after its append began.
	records uint64
}

// refusedLocked starts an outage where none runs, on err, the journal's refusal of a record of
// request. The caller holds c.outage.mu.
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

// refusedAfter is refused for an append that began when records was mark: where the journal made
// a record durable since, the refusal is older than that record, and starts no outage.
func (c *capture) refusedAfter(mark, request uint64, err error) {
	c.outage.mu.Lock()
	defer c.outage.mu.Unlock()
	if c.outage.records == mark {
		c.refusedLocked(request, err)
	}
}

// recordedCount is the count of records the journal has made durable.
func (c *capture) recordedCount() uint64 {
	c.outage.mu.Lock()
	defer c.outage.mu.Unlock()
	return c.outage.records
}

// passed counts n bytes of reply's body, closing toolUse a tool_use block, that go to Claude Code
// before their record is durable, in the outage that runs. err is the journal's refusal of the
// batch's record, which starts an outage where none runs, or nil for a batch written without
// waiting for its append.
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

// refusing is whether an outage runs: the journal refused a record of the capture's and has made
// none durable since.
func (c *capture) refusing() bool {
	c.outage.mu.Lock()
	defer c.outage.mu.Unlock()
	return !c.outage.since.IsZero()
}

// captureAppender appends the records of the batches the capture wrote to Claude Code during an
// outage without waiting for them, in the order it wrote them: each round appends every record
// queued since the last in one Append, so a store that hangs holds back no such batch. A record
// the journal refuses is in its file, to go to the store before any later record, or dropped, as
// a refused record of a batch the capture waited for is.
type captureAppender struct {
	mu      sync.Mutex
	queue   []captureQueued
	running bool
}

type captureQueued struct {
	reply  *captureReply
	record JournalRecord
}

// enqueue queues record, of a batch of reply's already written to Claude Code, for the appender,
// which it starts where none runs. The appender counts as a request of the capture's, so a stop
// returns once its append answers.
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

// appendQueued appends the queued records round by round until none is queued.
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

// queuedOf answers what is closed once no record of reply waits for the appender, nil where none
// waits.
func (c *capture) queuedOf(reply *captureReply) <-chan struct{} {
	c.appender.mu.Lock()
	defer c.appender.mu.Unlock()
	if reply.queued == 0 {
		return nil
	}
	return reply.drained
}

// outageEnds ends the outage that runs, if one does, as by says: record, the journal made a record
// durable, or stop, the capture stopped.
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
	// A request the capture does not answer has its connection closed with no byte written: any
	// status written here would reach Claude Code with no record.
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
		// Claude Code acts on the capture's own error status as on the provider's, so it goes
		// as an answer, under a record.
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
	// The capture writes the answer to the connection itself, so that its end, which the server
	// would write after this handler returns, is written under the gate after a record too.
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

// captureKeepsBody is whether the journal keeps the bytes of the answer to a request: a model
// message's alone, since every other answer that comes through ANTHROPIC_BASE_URL can be a
// credential, as the answer to an OAuth token exchange or refresh is.
func captureKeepsBody(method, path string) bool {
	return method == http.MethodPost && path == "/v1/messages"
}

// captureAuxiliary is whether the answer to a request carries no model output: a token count, the
// model list or one model's lookup, the account (/v1/me), or an OAuth token exchange or refresh.
// Every other request is a model call, a session title's among them, so that one the capture does
// not know keeps a hand-over from a replay.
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

// captureReply is what the capture knows of one answer across its batches.
type captureReply struct {
	request uint64
	// auxiliary is whether the answer carries no model output (captureAuxiliary).
	auxiliary bool
	// first is whether the answer was the first model answer after a hand-over at one of its
	// batches: every later batch of it waits for its record too.
	first bool
	// unrecorded is whether any batch reached Claude Code before its record was durable, bytes and
	// toolUses what those batches held, and outage the outage it last counted in
	// (captureOutage.count).
	unrecorded      bool
	bytes, toolUses int
	outage          uint64
	// queued counts the answer's records the appender holds, and drained is closed once it has
	// none; both under captureAppender.mu.
	queued  int
	drained chan struct{}
}

// reportUnrecorded logs reply where a batch of it reached Claude Code unrecorded.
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

// captureHop are the hop-by-hop headers, which a proxy does not pass on (RFC 9110, 7.6.1).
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

// captureSent is a request body that says when the transport is done with it: the server's
// connection is taken over only then, since the body reads from it.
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

// relay forwards the provider's answer to Claude Code, its status line and headers first and
// then its body batch by batch, each once forward lets it go, and returns when the answer has
// ended, broken off, or ctx ended. keep is whether the records hold the body's bytes.
func (c *capture) relay(ctx context.Context, conn net.Conn, reply *captureReply, method string, keep bool, resp *http.Response) {
	hold := newCaptureHold(c.limit)
	context.AfterFunc(ctx, func() { hold.end(context.Cause(ctx)) })
	go hold.fill(resp.Body)
	stream := newCaptureStream(resp)
	framing := newCaptureFraming(resp, method)
	// Claude Code acts on a status alone, an error's retry among them, so the head is released
	// under a record of its own, which holds no byte of it: no header reaches the journal. With no
	// body to follow, the head is the whole answer, and its record the final one.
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

// forward makes record, of a batch of size body bytes, durable, then writes frame, holding the
// gate shared from the append until the write ends. Where the journal refuses the record, the
// first model answer after a hand-over writes nothing and tries the record again, and once Claude
// Code has dropped the request, nothing more is appended. Any other answer writes frame
// unrecorded: a durable model answer's record follows every hand-over, and the shared hold keeps
// another hand-over from coming before the write. While an outage runs, such an answer writes
// each batch at once and leaves its record to the appender, so a store that hangs does not hold
// it back; a batch whose answer still has records with the appender waits for them first, so the
// answer's records go to the journal in order. It answers false where Claude Code dropped the
// request first or the write failed. The answer counts as held until the record is durable or
// forward writes frame unrecorded or gives up, not while the write waits for Claude Code to read
// it.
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

// durable makes record durable, under the gate's shared hold. appended says the journal's file
// holds it, unconfirmed by the store, and since is the gate's hand-over count at its append.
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
		// A hand-over came after the record while the store held it, so the record's seq is
		// below the hand-over's: a record of the release with no bytes, appended now, follows
		// the hand-over's, and the bytes stay recorded once.
		record.Data, record.Bytes = nil, 0
		*appended = false
	}
}

// captureHolds is what the capture tells the bridge's loop of the answers it holds back: pending,
// those whose batch it has not made durable yet, and failing, those of them an append failed for;
// and models, the count of model requests it has taken, which shows the loop that Claude Code runs
// a turn (modelRequested). Each change wakes the loop on changed, which keeps one wake at most, so
// the capture never waits on the loop, and the loop reads the newest counts (read, modelRequests).
// hold, fail, release and requested of a nil one do nothing.
type captureHolds struct {
	mu               sync.Mutex
	pending, failing int
	models           uint64
	changed          chan struct{}
}

func newCaptureHolds() *captureHolds {
	return &captureHolds{changed: make(chan struct{}, 1)}
}

// hold counts an answer whose batch is being made durable.
func (h *captureHolds) hold() { h.add(1, 0) }

// fail counts a held answer whose append failed, once for that answer's batch.
func (h *captureHolds) fail() { h.add(0, 1) }

// release ends an answer's hold, its batch durable or never to be written; failed is whether fail
// counted it.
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

// requested counts a model request the capture has taken, as it arrives, before the provider
// answers it.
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

// read answers whether the capture holds an answer back, and whether an append of one failed.
func (h *captureHolds) read() (held, failed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pending > 0, h.failing > 0
}

// modelRequests is how many model requests the capture has taken, 0 for a nil one.
func (h *captureHolds) modelRequests() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.models
}

// wake is what the loop waits on for a change of the counts, nil for a nil one.
func (h *captureHolds) wake() <-chan struct{} {
	if h == nil {
		return nil
	}
	return h.changed
}

// captureFraming is how an answer goes to Claude Code: its head, then its bytes chunked or by
// their Content-Length, or none.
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

// frame is what goes to Claude Code with batch, and the end of a chunked body after the last.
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

// captureHold is what the capture has read from the provider and Claude Code has not received:
// buf, the bytes not yet taken into a batch, and held, all of them, the batch on its way
// included.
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

// fill reads body into the hold while it holds less than its limit, until the body or the hold
// ends.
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

// take waits for the next batch stream cuts from the hold, and answers it, what it closes,
// whether it is the last, and how the body ended: nil while it goes on, io.EOF at its end.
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

// captureCut is what a batch closes: toolUse where it closes a tool_use block, final where it
// holds message_stop or the end of a body that is not an event stream.
type captureCut struct {
	toolUse, final bool
}

// captureStream reads the provider's answer as Claude Code will, to cut it into batches.
type captureStream struct {
	// events is an event stream in plain bytes, read event by event.
	events  bool
	success bool
	// split is a body that is not an event stream, sent on before its end because it outgrew
	// the hold.
	split bool
	// tools are the open tool_use blocks, by index.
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

// cut answers how many bytes of held are the next batch, and what that batch closes; 0 waits for
// more. end is how the body ended, nil while it goes on, and full says the hold is full.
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

// readBody reads a whole body that is not an event stream for its message id, and answers
// whether it may hold a tool_use block: one it holds, or a body it cannot read as a message.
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

// read reads one whole event and answers what it closes, and whether it closes a block or the
// message.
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

// captureEventSize is the length of the first whole event in b, through the blank line that ends
// it, or -1 where b holds none.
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

// captureEventFields reads an event's name and its data, the data lines joined by newlines.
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
