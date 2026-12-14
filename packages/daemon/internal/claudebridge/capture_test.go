package claudebridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The fixture credentials are no credential: only these tests send them, to a stand-in provider.
const (
	captureFixtureToken = "fixture-only-token-c4f3a9d2"
	captureFixtureKey   = "fixture-only-api-key-7be1"
	captureMessageID    = "msg_capture_fixture"
)

func captureEvent(name, data string) string {
	return "event: " + name + "\ndata: " + data + "\n\n"
}

var captureStart = captureEvent("message_start", `{"type":"message_start","message":{"id":"`+captureMessageID+
	`","type":"message","role":"assistant","model":"claude-standin","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`)

var captureEnd = captureEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":16}}`) +
	captureEvent("message_stop", `{"type":"message_stop"}`)

func captureBlockStop(index int) string {
	return captureEvent("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, index))
}

func captureText(index int, text string) string {
	return captureEvent("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":""}}`, index)) +
		captureEvent("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"text_delta","text":%q}}`, index, text)) +
		captureBlockStop(index)
}

func captureToolUse(index int) string {
	return captureEvent("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":{"type":"tool_use","id":"toolu_capture","name":"Read","input":{}}}`, index)) +
		captureEvent("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\":\"/tmp/fixture\"}"}}`, index)) +
		captureBlockStop(index)
}

// captureStepped is a stand-in provider that streams each step it is given, and ends the stream
// when steps closes.
func captureStepped(steps <-chan string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		flusher.Flush()
		for {
			select {
			case step, ok := <-steps:
				if !ok {
					return
				}
				_, _ = io.WriteString(w, step)
				flusher.Flush()
			case <-r.Context().Done():
				return
			}
		}
	}
}

func captureWhole(body string) http.HandlerFunc {
	steps := make(chan string, 1)
	steps <- body
	close(steps)
	return captureStepped(steps)
}

type captureRig struct {
	id      string
	journal *Journal
	gate    *CaptureGate
	files   *journalFiles
	store   *journalStore
	path    string
	url     string
	log     *captureLog
	// The latest hand-over's record seq and stdin stamp, and the first write a record did not
	// cover as it ended (checkWrite).
	lastSeq   atomic.Uint64
	lastStdin atomic.Int64
	uncovered atomic.Pointer[string]
}

type captureRigOptions struct {
	store     bool
	openFile  func(name string, flag int, perm os.FileMode) (journalFile, error)
	holdLimit int
	transport http.RoundTripper
	listener  func(net.Listener) net.Listener
	clock     Clock
	keepsBody func(method, path string) bool
}

// newCaptureRig starts a stand-in provider and a capture in front of it, recording in a journal
// whose syncs the test can hold.
func newCaptureRig(t *testing.T, provider http.Handler, opts captureRigOptions) *captureRig {
	t.Helper()
	server := httptest.NewServer(provider)
	t.Cleanup(server.Close)
	upstream, err := url.Parse(server.URL + "/provider")
	if err != nil {
		t.Fatal(err)
	}
	rig := &captureRig{id: "capture-" + t.Name(), gate: &CaptureGate{}, files: &journalFiles{}, path: claudelaunch.JournalPath(t.TempDir(), "session"), log: &captureLog{}}
	jopts := JournalOptions{Path: rig.path, openFile: rig.files.open}
	if opts.openFile != nil {
		jopts.openFile = opts.openFile
	}
	if opts.store {
		rig.store = &journalStore{}
		jopts.Sink = rig.store
	}
	rig.journal = journalOpen(t, jopts)
	base, stop, err := StartCapture(context.Background(), CaptureConfig{
		ID: rig.id, Journal: rig.journal, Gate: rig.gate, Upstream: upstream, Log: log.New(rig.log, "", 0),
		HoldLimit: opts.holdLimit, Clock: opts.clock, transport: opts.transport, listener: opts.listener, keepsBody: opts.keepsBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	rig.url = base
	return rig
}

func (rig *captureRig) setStoreFailure(err error) {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	rig.store.failure = err
}

func (rig *captureRig) storeCalls() int {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	return len(rig.store.calls)
}

// handOver hands a frame over as the bridge does, while the capture's forwards wait: first runs
// first (nil runs nothing), then the frame's record is appended, then its stdin write, which it
// stamps on clock. It notes the hand-over as the latest, and answers its record's seq and the
// stamp.
func (rig *captureRig) handOver(id string, clock *atomic.Int64, first func()) (uint64, int64, error) {
	var seq uint64
	var stdin int64
	err := rig.gate.WithForwardPaused(func() error {
		if first != nil {
			first()
		}
		frame := journalFrame(id)
		frame.CaptureID = rig.id
		if err := rig.journal.Append(frame); err != nil {
			return err
		}
		for _, r := range rig.journal.Records() {
			if r.Kind == JournalHandover && r.ID == id {
				seq = r.Seq
			}
		}
		rig.lastSeq.Store(seq)
		stdin = clock.Add(1)
		rig.lastStdin.Store(stdin)
		return nil
	})
	return seq, stdin, err
}

// checkWrite runs as each write to Claude Code ends, stamped on the hand-overs' clock. It notes a
// write after the latest hand-over's stdin write that no durable response record after that
// hand-over covers at that moment, when a crash would leave the journal certifying no release.
func (rig *captureRig) checkWrite(stamp int64) {
	seq, stdin := rig.lastSeq.Load(), rig.lastStdin.Load()
	if stdin == 0 || stamp < stdin {
		return
	}
	if forwarded, _ := rig.journal.ResponseSince(rig.id, seq); !forwarded {
		found := fmt.Sprintf("the write stamped %d ended after hand-over seq %d's stdin write (stamp %d) while the journal held no response record after it", stamp, seq, stdin)
		rig.uncovered.CompareAndSwap(nil, &found)
	}
}

func (rig *captureRig) requireNoUncoveredWrite(t *testing.T) {
	t.Helper()
	if found := rig.uncovered.Load(); found != nil {
		t.Fatal(*found)
	}
}

// captureFreeSyncs stops holding the journal's syncs and frees each one held.
func captureFreeSyncs(files *journalFiles) {
	files.mu.Lock()
	files.hold = false
	parked := files.parked
	files.mu.Unlock()
	for _, h := range parked {
		h.free()
	}
}

type captureLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *captureLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *captureLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// captureClient is Claude Code's side: a client on a transport of its own, which counts each byte
// it reads from the capture.
func captureClient(t *testing.T) (*http.Client, *atomic.Int64) {
	received := &atomic.Int64{}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return captureCounted{Conn: conn, read: received}, nil
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}, received
}

type captureCounted struct {
	net.Conn
	read *atomic.Int64
}

func (c captureCounted) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func captureRequest(t *testing.T, ctx context.Context, base string, credential bool) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/messages?beta=true", strings.NewReader(`{"model":"claude-standin","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if credential {
		req.Header.Set("Authorization", "Bearer "+captureFixtureToken)
		req.Header.Set("X-Api-Key", captureFixtureKey)
	}
	return req
}

type captureAnswer struct {
	status int
	body   string
	err    error
}

func captureCall(client *http.Client, req *http.Request) captureAnswer {
	resp, err := client.Do(req)
	if err != nil {
		return captureAnswer{err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return captureAnswer{status: resp.StatusCode, body: string(body), err: err}
}

// captureBody reads a response body for as long as it goes on, as Claude Code does.
type captureBody struct {
	mu   sync.Mutex
	got  []byte
	err  error
	done chan struct{}
}

func captureReadAll(body io.ReadCloser) *captureBody {
	b := &captureBody{done: make(chan struct{})}
	go func() {
		defer close(b.done)
		defer body.Close()
		chunk := make([]byte, 4096)
		for {
			n, err := body.Read(chunk)
			b.mu.Lock()
			b.got = append(b.got, chunk[:n]...)
			if err != nil && !errors.Is(err, io.EOF) {
				b.err = err
			}
			b.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return b
}

func (b *captureBody) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.got)
}

func (b *captureBody) wait(t *testing.T) string {
	t.Helper()
	testwait.Receive(t, "the end of the client's answer", b.done)
	if b.err != nil {
		t.Fatalf("the client's read of the answer failed: %v", b.err)
	}
	return b.String()
}

func captureResponses(records []JournalRecord) []JournalRecord {
	var responses []JournalRecord
	for _, r := range records {
		if r.Kind == JournalResponse {
			responses = append(responses, r)
		}
	}
	return responses
}

func captureJoined(responses []JournalRecord) string {
	var joined []byte
	for _, r := range responses {
		joined = append(joined, r.Data...)
	}
	return string(joined)
}

// captureEnding is the response record whose bytes end with event.
func captureEnding(responses []JournalRecord, event string) (JournalRecord, bool) {
	for _, r := range responses {
		if strings.HasSuffix(string(r.Data), event) {
			return r, true
		}
	}
	return JournalRecord{}, false
}

func TestCaptureForwardsNoByteBeforeItsRecordIsDurable(t *testing.T) {
	t.Parallel()
	body := captureStart + captureText(0, "Nothing reaches Claude Code before its record.") + captureEnd
	rig := newCaptureRig(t, captureWhole(body), captureRigOptions{})
	rig.files.holdSyncs(t)
	client, received := captureClient(t)
	req := captureRequest(t, context.Background(), rig.url, true)
	answer := make(chan captureAnswer, 1)
	go func() { answer <- captureCall(client, req) }()

	testwait.ReceiveWithin(t, 10*time.Second, "the journal's sync of the first response batch", "the capture forwarded the answer with no record", rig.files.held)
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return received.Load() > 0 }) {
		t.Fatalf("%d bytes reached the client while the first batch's record was not durable", received.Load())
	}
	captureFreeSyncs(rig.files)
	got := testwait.Receive(t, "the client's answer", answer)
	if got.err != nil || got.status != http.StatusOK || got.body != body {
		t.Fatalf("the client got %d %q (%v), want 200 and the provider's bytes %q", got.status, got.body, got.err, body)
	}
	responses := captureResponses(rig.journal.Records())
	if joined := captureJoined(responses); joined != body {
		t.Fatalf("the journal's response bytes are %q, want exactly what the client got, %q", joined, body)
	}
	if head := responses[0]; head.Bytes != 0 || head.MessageID != "" || head.Final {
		t.Fatalf("the first response record is %+v, want the head's: no bytes, no message id, not final", head)
	}
	finals := 0
	for _, r := range responses {
		if r.CaptureID != rig.id || r.Request != 1 || r.Bytes != len(r.Data) || r.ToolUse {
			t.Fatalf("response record %+v, want capture %s, request 1, its byte count and no tool use", r, rig.id)
		}
		if r.Bytes > 0 && r.MessageID != captureMessageID {
			t.Fatalf("response record %+v names another message than %s", r, captureMessageID)
		}
		if r.Final {
			finals++
		}
	}
	if last, ok := captureEnding(responses, captureEvent("message_stop", `{"type":"message_stop"}`)); !ok || !last.Final || finals != 1 {
		t.Fatalf("message_stop's record is %+v (found %v) among %d final records, want it the one final record", last, ok, finals)
	}
}

func TestCaptureRecordsAToolUseBatchBeforeTheClientSeesItsBlockStop(t *testing.T) {
	t.Parallel()
	steps := make(chan string, 2)
	rig := newCaptureRig(t, captureStepped(steps), captureRigOptions{})
	head := captureStart + captureText(0, "Reading the file.") + captureToolUse(1)
	steps <- head
	client, _ := captureClient(t)
	resp, err := client.Do(captureRequest(t, context.Background(), rig.url, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	events := bufio.NewReader(resp.Body)
	seen := make(chan string, 1)
	go func() {
		var got strings.Builder
		for !strings.HasSuffix(got.String(), captureBlockStop(1)) {
			line, err := events.ReadString('\n')
			got.WriteString(line)
			if err != nil {
				break
			}
		}
		seen <- got.String()
	}()

	got := testwait.ReceiveWithin(t, 10*time.Second, "the tool_use block's content_block_stop at the client",
		"the capture held a closed block back until the message stopped", seen)
	if got != head {
		t.Fatalf("the client read %q up to the tool_use block's stop, want %q", got, head)
	}
	responses := captureResponses(rig.journal.Records())
	if tool, ok := captureEnding(responses, captureBlockStop(1)); !ok || !tool.ToolUse || tool.Final {
		t.Fatalf("when the client saw the tool_use block's stop, its batch's record was %+v (found %v), want tool_use and not final", tool, ok)
	}
	if text, ok := captureEnding(responses, captureBlockStop(0)); !ok || text.ToolUse {
		t.Fatalf("the text block's closing record is %+v (found %v), want one without tool_use", text, ok)
	}
	for _, r := range responses {
		if r.Final {
			t.Fatalf("a record is final before message_stop: %+v", r)
		}
	}

	steps <- captureEnd
	close(steps)
	rest, err := io.ReadAll(events)
	if err != nil || got+string(rest) != head+captureEnd {
		t.Fatalf("the client read %q (%v), want %q", got+string(rest), err, head+captureEnd)
	}
	responses = captureResponses(rig.journal.Records())
	if joined := captureJoined(responses); joined != head+captureEnd {
		t.Fatalf("the journal's response bytes are %q, want %q", joined, head+captureEnd)
	}
	var finals []JournalRecord
	for _, r := range responses {
		if r.Bytes > 0 && r.MessageID != captureMessageID {
			t.Fatalf("record %+v names another message than %s", r, captureMessageID)
		}
		if r.Final {
			finals = append(finals, r)
		}
	}
	if len(finals) != 1 || !strings.HasSuffix(string(finals[0].Data), captureEvent("message_stop", `{"type":"message_stop"}`)) || finals[0].ToolUse {
		t.Fatalf("final records %+v, want one, ending with message_stop and with no tool_use", finals)
	}
}

// captureSyncFailures is the journal's file under a test that fails every sync while it says so.
type captureSyncFailures struct {
	failing atomic.Bool
	failed  atomic.Int64
}

type captureFailingFile struct {
	*os.File
	owner *captureSyncFailures
}

func (f *captureSyncFailures) open(name string, flag int, perm os.FileMode) (journalFile, error) {
	file, err := os.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return captureFailingFile{File: file, owner: f}, nil
}

func (f captureFailingFile) Sync() error {
	if f.owner.failing.Load() {
		f.owner.failed.Add(1)
		return errors.New("the disk refused the sync")
	}
	return f.File.Sync()
}

func TestCaptureHoldsTheResponseWhileTheJournalCannotRecordIt(t *testing.T) {
	t.Parallel()
	for _, unwritable := range []string{"store", "local sync"} {
		t.Run(unwritable, func(t *testing.T) {
			t.Parallel()
			steps := make(chan string, 3)
			syncs := &captureSyncFailures{}
			opts := captureRigOptions{store: unwritable == "store"}
			if unwritable == "local sync" {
				opts.openFile = syncs.open
			}
			rig := newCaptureRig(t, captureStepped(steps), opts)
			fail, heal, attempts := func() { syncs.failing.Store(true) }, func() { syncs.failing.Store(false) }, func() int { return int(syncs.failed.Load()) }
			if opts.store {
				fail, heal, attempts = func() { rig.setStoreFailure(errors.New("the store is unreachable")) }, func() { rig.setStoreFailure(nil) }, rig.storeCalls
			}
			client, received := captureClient(t)
			// The capture writes the answer's head with its first batch, so that comes first.
			first := captureStart + captureText(0, "Recorded before the journal failed.")
			steps <- first
			resp, err := client.Do(captureRequest(t, context.Background(), rig.url, true))
			if err != nil {
				t.Fatal(err)
			}
			body := captureReadAll(resp.Body)
			testwait.Eventually(t, "the first block at the client", func() bool { return body.String() == first })

			fail()
			tried := attempts()
			held := captureText(1, "Written while the journal could not record it.")
			steps <- held
			testwait.Eventually(t, "the capture's failed attempt to record the held block", func() bool { return attempts() > tried })
			before := received.Load()
			if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return received.Load() != before || body.String() != first }) {
				t.Fatalf("bytes reached the client while the journal could not record them: %q", body.String())
			}
			heal()
			testwait.Eventually(t, "the held block at the client once the journal works", func() bool { return body.String() == first+held })
			steps <- captureEnd
			close(steps)
			want := first + held + captureEnd
			if got := body.wait(t); got != want {
				t.Fatalf("the client got %q, want every byte once: %q", got, want)
			}
			if joined := captureJoined(captureResponses(rig.journal.Records())); joined != want {
				t.Fatalf("the journal's response bytes are %q, want each byte once: %q", joined, want)
			}
			if opts.store {
				if joined := captureJoined(captureResponses(rig.store.stored(t))); joined != want {
					t.Fatalf("the store's response bytes are %q, want each byte once: %q", joined, want)
				}
			}
		})
	}
}

func TestCaptureRetriesTheJournalOnlyOnItsClock(t *testing.T) {
	t.Parallel()
	body := captureStart + captureText(0, "Held until the capture's clock lets it retry.") + captureEnd
	syncs := &captureSyncFailures{}
	clock := &stopClock{}
	rig := newCaptureRig(t, captureWhole(body), captureRigOptions{openFile: syncs.open, clock: clock})
	client, received := captureClient(t)
	syncs.failing.Store(true)
	answer := make(chan captureAnswer, 1)
	req := captureRequest(t, context.Background(), rig.url, true)
	go func() { answer <- captureCall(client, req) }()
	testwait.Eventually(t, "the capture's failed attempt to record the answer's head", func() bool { return syncs.failed.Load() > 0 })
	syncs.failing.Store(false)
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return received.Load() > 0 }) {
		t.Fatalf("%d bytes reached the client though the capture's clock never let its retry run", received.Load())
	}
	clock.raise(time.Minute)
	if got := testwait.Receive(t, "the answer once the clock lets the retry run", answer); got.err != nil || got.body != body {
		t.Fatalf("the call got %q (%v), want %q", got.body, got.err, body)
	}
	if joined := captureJoined(captureResponses(rig.journal.Records())); joined != body {
		t.Fatalf("the journal's response bytes are %q, want each byte once: %q", joined, body)
	}
}

// captureCountingTransport counts the bytes the capture reads from the provider.
type captureCountingTransport struct {
	base http.RoundTripper
	read atomic.Int64
}

type captureCountedBody struct {
	io.ReadCloser
	read *atomic.Int64
}

func (b captureCountedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Add(int64(n))
	return n, err
}

func (c *captureCountingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = captureCountedBody{ReadCloser: resp.Body, read: &c.read}
	return resp, nil
}

func TestCaptureStopsReadingAtItsHoldAndAStopEndsTheProvidersRequest(t *testing.T) {
	// Not parallel: it holds the two seconds in which a Stop must end the provider's request,
	// which the parallel tests' load could make it miss.
	const limit = 64 << 10
	aborted := make(chan time.Time, 1)
	delta := captureEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+strings.Repeat("x", 1000)+`"}}`)
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, err := io.WriteString(w, captureStart+captureEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
		for err == nil && r.Context().Err() == nil {
			_, err = io.WriteString(w, delta)
			flusher.Flush()
		}
		aborted <- time.Now()
	})
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	counting := &captureCountingTransport{base: base}
	rig := newCaptureRig(t, provider, captureRigOptions{holdLimit: limit, transport: counting})
	rig.files.holdSyncs(t)
	client, received := captureClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req := captureRequest(t, ctx, rig.url, true)
	done := make(chan error, 1)
	// The provider's answer never ends, so the client reads at most twice the hold and keeps
	// none of it: a capture with no hold fails below rather than fill the test's memory.
	go func() {
		resp, err := client.Do(req)
		if err == nil {
			_, err = io.CopyN(io.Discard, resp.Body, 2*limit)
			if err == nil {
				<-ctx.Done()
				err = ctx.Err()
			}
			_ = resp.Body.Close()
		}
		done <- err
	}()

	testwait.ReceiveWithin(t, 10*time.Second, "the journal's sync of the first response batch", "the capture forwarded the answer with no record", rig.files.held)
	testwait.Eventually(t, "the capture to fill its hold from the provider", func() bool { return counting.read.Load() >= limit })
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return counting.read.Load() > limit }) {
		t.Fatalf("the capture read %d bytes from the provider while none reached the client, past its hold of %d", counting.read.Load(), limit)
	}
	if n := received.Load(); n != 0 {
		t.Fatalf("%d bytes reached the client while the first batch's record was not durable", n)
	}

	stopped := time.Now()
	cancel()
	at := testwait.ReceiveWithin(t, 2*time.Second, "the end of the provider's request", "a Stop must end the model call within 2 s", aborted)
	t.Logf("the provider's request ended %s after the Stop", at.Sub(stopped))
	if err := testwait.Receive(t, "the cancelled call's answer", done); err == nil {
		t.Fatal("the cancelled call got an answer")
	}
}

func TestCapturePassesClaudeCodesCredentialAndAddsNone(t *testing.T) {
	t.Parallel()
	type call struct {
		uri            string
		authorization  []string
		apiKey         []string
		authSet, keSet bool
	}
	calls := make(chan call, 2)
	body := `{"id":"msg_capture_plain","type":"message","role":"assistant","content":[{"type":"text","text":"plain"}],"stop_reason":"end_turn"}`
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, authSet := r.Header["Authorization"]
		_, keySet := r.Header["X-Api-Key"]
		calls <- call{uri: r.URL.RequestURI(), authorization: r.Header.Values("Authorization"), apiKey: r.Header.Values("X-Api-Key"), authSet: authSet, keSet: keySet}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
	rig := newCaptureRig(t, provider, captureRigOptions{})
	client, _ := captureClient(t)

	if got := captureCall(client, captureRequest(t, context.Background(), rig.url, true)); got.err != nil || got.body != body {
		t.Fatalf("the call with a credential got %q (%v), want %q", got.body, got.err, body)
	}
	with := testwait.Receive(t, "the provider's call with a credential", calls)
	if with.uri != "/provider/v1/messages?beta=true" || len(with.authorization) != 1 || with.authorization[0] != "Bearer "+captureFixtureToken ||
		len(with.apiKey) != 1 || with.apiKey[0] != captureFixtureKey {
		t.Fatalf("the provider got %+v, want /provider/v1/messages?beta=true with exactly the client's Authorization and x-api-key", with)
	}
	if got := captureCall(client, captureRequest(t, context.Background(), rig.url, false)); got.err != nil || got.body != body {
		t.Fatalf("the call with no credential got %q (%v), want %q", got.body, got.err, body)
	}
	if without := testwait.Receive(t, "the provider's call with no credential", calls); without.authSet || without.keSet {
		t.Fatalf("a call with no credential reached the provider with one: %+v", without)
	}

	file, err := os.ReadFile(rig.path)
	if err != nil {
		t.Fatal(err)
	}
	responses := captureResponses(journalRead(t, rig.path))
	held := map[string]string{"the journal file": string(file), "the log": rig.log.String(), "the response bytes": captureJoined(responses)}
	for where, text := range held {
		for _, secret := range []string{captureFixtureToken, captureFixtureKey, "authorization", "x-api-key"} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(secret)) {
				t.Fatalf("%s holds %q", where, secret)
			}
		}
	}
	for request := uint64(1); request <= 2; request++ {
		records := captureOfRequest(responses, request)
		if len(records) != 2 || records[0].Bytes != 0 || records[0].Final || !records[1].Final || records[1].ToolUse ||
			records[1].MessageID != "msg_capture_plain" || string(records[1].Data) != body {
			t.Fatalf("request %d's records are %+v, want its head's, then its whole body, final, with its message id and no tool use", request, records)
		}
	}
}

// captureOfRequest are the response records of request n.
func captureOfRequest(responses []JournalRecord, n uint64) []JournalRecord {
	var records []JournalRecord
	for _, r := range responses {
		if r.Request == n {
			records = append(records, r)
		}
	}
	return records
}

// The credentials of a workload identity federation fixture: only these tests issue them, from a
// stand-in token endpoint.
const (
	captureFixtureAssertion = "fixture-identity-assertion-5d1e"
	captureFixtureAccess    = "fixture-federated-access-91c2"
	captureFixtureRefresh   = "fixture-federated-refresh-e08b"
	captureFixtureRefreshed = "fixture-federated-refreshed-access-3a7f"
	captureFixtureRotated   = "fixture-federated-rotated-refresh-64d9"
	captureFederatedMessage = `{"id":"msg_capture_federated","type":"message","role":"assistant","content":[{"type":"text","text":"federated"}],"stop_reason":"end_turn"}`
)

var captureFederationSecrets = []string{captureFixtureAssertion, captureFixtureAccess, captureFixtureRefresh, captureFixtureRefreshed, captureFixtureRotated}

var (
	captureExchange = `{"grant_type":"urn:ietf:params:oauth:grant-type:jwt-bearer","assertion":"` + captureFixtureAssertion +
		`","federation_rule_id":"fdrl_fixture","organization_id":"org_fixture"}`
	captureExchanged = `{"access_token":"` + captureFixtureAccess + `","token_type":"Bearer","expires_in":3600}`
	captureRefresh   = `{"grant_type":"refresh_token","refresh_token":"` + captureFixtureRefresh + `","client_id":"client_fixture"}`
	captureRefreshed = `{"access_token":"` + captureFixtureRefreshed + `","refresh_token":"` + captureFixtureRotated + `","token_type":"Bearer","expires_in":3600}`
)

// captureFederation runs, through a capture whose journal has a store, the calls Claude Code makes
// at ANTHROPIC_BASE_URL under workload identity federation: an OAuth token exchange (request 1)
// and a refresh (2), a hand-over, a model message (3), a second hand-over and a second refresh
// (4). Each answer reaches the client whole. It fails t unless the model message's answer, and
// the second refresh's, count as having reached Claude Code after their hand-over.
func captureFederation(t *testing.T, keepsBody func(method, path string) bool) *captureRig {
	t.Helper()
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/provider/v1/oauth/token":
			var grant struct {
				GrantType string `json:"grant_type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&grant)
			switch grant.GrantType {
			case "urn:ietf:params:oauth:grant-type:jwt-bearer":
				_, _ = io.WriteString(w, captureExchanged)
			case "refresh_token":
				_, _ = io.WriteString(w, captureRefreshed)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/provider/v1/messages":
			_, _ = io.WriteString(w, captureFederatedMessage)
		default:
			http.NotFound(w, r)
		}
	})
	rig := newCaptureRig(t, provider, captureRigOptions{store: true, keepsBody: keepsBody})
	client, _ := captureClient(t)
	call := func(path, body, want string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, rig.url+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if got := captureCall(client, req); got.err != nil || got.status != http.StatusOK || got.body != want {
			t.Fatalf("the call to %s got %d %q (%v), want 200 %q", path, got.status, got.body, got.err, want)
		}
	}
	clock := &atomic.Int64{}
	call("/v1/oauth/token", captureExchange, captureExchanged)
	call("/v1/oauth/token", captureRefresh, captureRefreshed)
	before, _, err := rig.handOver("before-the-model-message", clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	call("/v1/messages?beta=true", `{"model":"claude-standin"}`, captureFederatedMessage)
	if forwarded, _ := rig.journal.ResponseSince(rig.id, before); !forwarded {
		t.Fatal("the model message answered after the hand-over left no response after it in the journal, so a restart would replay the hand-over")
	}
	after, _, err := rig.handOver("before-the-second-refresh", clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	call("/v1/oauth/token", captureRefresh, captureRefreshed)
	if forwarded, _ := rig.journal.ResponseSince(rig.id, after); !forwarded {
		t.Fatal("the refresh answered after the hand-over left no record of its place in the journal")
	}
	return rig
}

// captureCredentialsHeld names each place that holds a credential of the federation fixture: the
// journal file and its records' bytes, the store's appends and rows and their records' bytes,
// and the log.
func captureCredentialsHeld(t *testing.T, rig *captureRig) []string {
	t.Helper()
	file, err := os.ReadFile(rig.path)
	if err != nil {
		t.Fatal(err)
	}
	var appends, appended []byte
	for _, batch := range rig.store.snapshot() {
		appends = append(appends, batch...)
		for _, line := range bytes.SplitAfter(batch, []byte{'\n'}) {
			var record JournalRecord
			if json.Unmarshal(line, &record) == nil {
				appended = append(appended, record.Data...)
			}
		}
	}
	rows, err := rig.store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	places := map[string]string{
		"the journal file":                    string(file),
		"the journal's response bytes":        captureJoined(captureResponses(journalRead(t, rig.path))),
		"the store's appends":                 string(appends),
		"the store's appended response bytes": string(appended),
		"the store's rows":                    string(rows),
		"the store's rows' response bytes":    captureJoined(captureResponses(rig.store.stored(t))),
		"the log":                             rig.log.String(),
	}
	var held []string
	for where, text := range places {
		for _, secret := range captureFederationSecrets {
			if strings.Contains(text, secret) {
				held = append(held, where+" holds "+secret)
			}
		}
	}
	slices.Sort(held)
	return held
}

func TestCaptureKeepsTheBytesOfAModelMessagesAnswerAlone(t *testing.T) {
	t.Parallel()
	rig := captureFederation(t, nil)
	if held := captureCredentialsHeld(t, rig); len(held) > 0 {
		t.Fatalf("a credential the token endpoint issued, or the assertion Claude Code sent it, is kept: %s", strings.Join(held, "; "))
	}
	responses := captureResponses(journalRead(t, rig.path))
	for _, request := range []uint64{1, 2, 4} {
		records := captureOfRequest(responses, request)
		if len(records) != 2 || records[0].Final || !records[1].Final {
			t.Fatalf("token request %d's records are %+v, want its head's, then its body's, final", request, records)
		}
		for _, r := range records {
			if r.Bytes != 0 || len(r.Data) != 0 || r.MessageID != "" || r.ToolUse {
				t.Fatalf("token request %d's record %+v holds more than its place in the order", request, r)
			}
		}
	}
	model := captureOfRequest(responses, 3)
	if len(model) != 2 || model[0].Bytes != 0 || model[0].Final || !model[1].Final || model[1].MessageID != "msg_capture_federated" ||
		string(model[1].Data) != captureFederatedMessage || model[1].Bytes != len(captureFederatedMessage) {
		t.Fatalf("the model message's records are %+v, want its head's, then its whole body, final, with its message id", model)
	}
}

// The control: a capture that kept the bytes of every answer would hold the issued tokens in the
// journal and the store, so the credential check above sees them where they are.
func TestACaptureThatKeptEveryAnswersBytesWouldHoldTheIssuedTokens(t *testing.T) {
	t.Parallel()
	rig := captureFederation(t, func(string, string) bool { return true })
	held := captureCredentialsHeld(t, rig)
	for _, want := range []string{
		"the journal's response bytes holds " + captureFixtureAccess,
		"the journal's response bytes holds " + captureFixtureRotated,
		"the store's rows' response bytes holds " + captureFixtureRefreshed,
	} {
		if !slices.Contains(held, want) {
			t.Fatalf("the credential check found %q, want it to find %q", held, want)
		}
	}
	for _, never := range []string{captureFixtureAssertion, captureFixtureRefresh} {
		for _, place := range held {
			if strings.HasSuffix(place, " holds "+never) {
				t.Fatalf("%s, though the capture keeps no request body", place)
			}
		}
	}
}

func TestCaptureRecordsAnAnswerThatIsNoStreamBeforeClaudeCodeSeesItsStatus(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		status    int
		body      string
		toolUse   bool
		messageID string
	}{
		{"a tool_use message", http.StatusOK, `{"id":"msg_capture_tool","type":"message","role":"assistant","content":[{"type":"text","text":"Reading."},{"type":"tool_use","id":"toolu_capture","name":"Read","input":{"file_path":"/tmp/fixture"}}],"stop_reason":"tool_use"}`, true, "msg_capture_tool"},
		{"an overloaded error", 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, false, ""},
		{"a server error with a body that is no message", http.StatusInternalServerError, "the provider failed", false, ""},
		{"a success with no body", http.StatusOK, "", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			})
			rig := newCaptureRig(t, provider, captureRigOptions{})
			client, received := captureClient(t)
			rig.files.holdSyncs(t)
			answer := make(chan captureAnswer, 1)
			req := captureRequest(t, context.Background(), rig.url, true)
			go func() { answer <- captureCall(client, req) }()
			testwait.ReceiveWithin(t, 10*time.Second, "the journal's sync of the answer's head", "the capture forwarded the answer with no record", rig.files.held)
			if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return received.Load() > 0 }) {
				t.Fatalf("%d bytes of the answer reached the client while the record of its status was not durable", received.Load())
			}
			captureFreeSyncs(rig.files)
			if got := testwait.Receive(t, "the answer", answer); got.err != nil || got.status != c.status || got.body != c.body {
				t.Fatalf("the call got %d %q (%v), want %d %q", got.status, got.body, got.err, c.status, c.body)
			}
			records := captureResponses(rig.journal.Records())
			if c.body == "" {
				if len(records) != 1 || records[0].Bytes != 0 || !records[0].Final {
					t.Fatalf("response records %+v, want the head's alone, final, since no body follows", records)
				}
				return
			}
			if len(records) != 2 || records[0].Bytes != 0 || records[0].Final || records[1].Request != 1 {
				t.Fatalf("response records %+v, want the head's, then the body's", records)
			}
			if r := records[1]; !r.Final || r.ToolUse != c.toolUse || r.MessageID != c.messageID || string(r.Data) != c.body {
				t.Fatalf("the body's record is %+v, want final, tool_use %v, message id %q and the whole body", r, c.toolUse, c.messageID)
			}
		})
	}
}

func TestCaptureRecordsItsOwnBadGatewayBeforeClaudeCodeSeesIt(t *testing.T) {
	t.Parallel()
	rig := newCaptureRig(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }), captureRigOptions{})
	client, received := captureClient(t)
	rig.files.holdSyncs(t)
	answer := make(chan captureAnswer, 1)
	req := captureRequest(t, context.Background(), rig.url, true)
	go func() { answer <- captureCall(client, req) }()
	testwait.ReceiveWithin(t, 10*time.Second, "the journal's sync of the capture's own answer", "the capture answered a provider that did not answer with no record", rig.files.held)
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return received.Load() > 0 }) {
		t.Fatalf("%d bytes of the capture's own answer reached the client while its record was not durable", received.Load())
	}
	captureFreeSyncs(rig.files)
	if got := testwait.Receive(t, "the capture's own answer", answer); got.err != nil || got.status != http.StatusBadGateway || got.body != "" {
		t.Fatalf("the call got %d %q (%v), want 502 and no body", got.status, got.body, got.err)
	}
	if records := captureResponses(rig.journal.Records()); len(records) != 1 || records[0].Request != 1 || records[0].Bytes != 0 || !records[0].Final {
		t.Fatalf("response records %+v, want one final record with no bytes for the 502", records)
	}
}

func TestCaptureListensOnLoopbackAlone(t *testing.T) {
	t.Parallel()
	rig := newCaptureRig(t, http.NotFoundHandler(), captureRigOptions{})
	base, err := url.Parse(rig.url)
	if err != nil {
		t.Fatal(err)
	}
	if base.Hostname() != "127.0.0.1" {
		t.Fatalf("the capture listens at %s, want 127.0.0.1", rig.url)
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range addrs {
		ip, ok := addr.(*net.IPNet)
		if !ok || ip.IP.IsLoopback() {
			continue
		}
		if conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip.IP.String(), base.Port()), time.Second); err == nil {
			_ = conn.Close()
			t.Fatalf("the capture's port answers on %s", ip.IP)
		}
	}
}

func TestCaptureStartIsDurableBeforeItsURL(t *testing.T) {
	t.Parallel()
	files := &journalFiles{}
	j := journalOpen(t, JournalOptions{Path: claudelaunch.JournalPath(t.TempDir(), "session"), openFile: files.open})
	upstream, err := url.Parse("http://127.0.0.1:9/provider")
	if err != nil {
		t.Fatal(err)
	}
	gate := &CaptureGate{}
	for name, bad := range map[string]CaptureConfig{
		"no id":                    {Journal: j, Gate: gate, Upstream: upstream},
		"no journal":               {ID: "capture", Gate: gate, Upstream: upstream},
		"no gate":                  {ID: "capture", Journal: j, Upstream: upstream},
		"no provider":              {ID: "capture", Journal: j, Gate: gate},
		"a relative provider":      {ID: "capture", Journal: j, Gate: gate, Upstream: &url.URL{Path: "/v1"}},
		"a provider with userinfo": {ID: "capture", Journal: j, Gate: gate, Upstream: &url.URL{Scheme: "http", Host: "127.0.0.1:9", User: url.UserPassword("fixture", captureFixtureKey)}},
		"a hold below the least":   {ID: "capture", Journal: j, Gate: gate, Upstream: upstream, HoldLimit: 1024},
	} {
		if base, stop, err := StartCapture(context.Background(), bad); err == nil {
			_ = stop()
			t.Fatalf("a capture with %s started at %s", name, base)
		}
	}
	files.mu.Lock()
	files.failSync = errors.New("the disk refused the sync")
	files.mu.Unlock()
	if base, stop, err := StartCapture(context.Background(), CaptureConfig{ID: "unrecorded", Journal: j, Gate: gate, Upstream: upstream}); err == nil {
		_ = stop()
		t.Fatalf("a capture whose start the journal did not record started at %s", base)
	}
	if got := j.Records(); len(got) != 0 {
		t.Fatalf("refused captures wrote %+v", got)
	}

	files.holdSyncs(t)
	type started struct {
		base string
		stop func() error
		err  error
	}
	answer := make(chan started, 1)
	go func() {
		base, stop, err := StartCapture(context.Background(), CaptureConfig{ID: "capture-durable", Journal: j, Gate: gate, Upstream: upstream})
		answer <- started{base, stop, err}
	}()
	testwait.ReceiveWithin(t, 10*time.Second, "the sync of the capture's start", "StartCapture recorded no start", files.held)
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return len(answer) > 0 }) {
		t.Fatal("StartCapture answered before its start record was durable")
	}
	captureFreeSyncs(files)
	got := testwait.Receive(t, "StartCapture's answer", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	t.Cleanup(func() {
		if err := got.stop(); err != nil {
			t.Error(err)
		}
	})
	if records := j.Records(); len(records) != 1 || records[0].Kind != JournalCaptureStart || records[0].CaptureID != "capture-durable" {
		t.Fatalf("the journal holds %+v, want the one capture_start of capture-durable", records)
	}
}

// captureHeldWrites is the capture's listener under a test: it can hold each write to Claude
// Code, and stamps each write's end on the test's clock.
type captureHeldWrites struct {
	net.Listener
	clock   *atomic.Int64
	mu      sync.Mutex
	hold    bool
	held    chan chan struct{}
	waiting []chan struct{}
	last    int64
	after   func(stamp int64)
}

func newCaptureHeldWrites(clock *atomic.Int64) *captureHeldWrites {
	return &captureHeldWrites{clock: clock, held: make(chan chan struct{}, 8)}
}

func (w *captureHeldWrites) wrap(l net.Listener) net.Listener {
	w.Listener = l
	return w
}

func (w *captureHeldWrites) Accept() (net.Conn, error) {
	conn, err := w.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &captureHeldConn{Conn: conn, owner: w}, nil
}

func (w *captureHeldWrites) holdWrites() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hold = true
}

// release stops holding writes and lets each held one through.
func (w *captureHeldWrites) release() {
	w.mu.Lock()
	w.hold = false
	waiting := w.waiting
	w.waiting = nil
	w.mu.Unlock()
	for _, gate := range waiting {
		close(gate)
	}
}

func (w *captureHeldWrites) lastWrite() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last
}

type captureHeldConn struct {
	net.Conn
	owner *captureHeldWrites
}

func (c *captureHeldConn) Write(p []byte) (int, error) {
	w := c.owner
	w.mu.Lock()
	var gate chan struct{}
	if w.hold {
		gate = make(chan struct{})
		w.waiting = append(w.waiting, gate)
	}
	w.mu.Unlock()
	if gate != nil {
		w.held <- gate
		<-gate
	}
	n, err := c.Conn.Write(p)
	stamp := w.clock.Add(1)
	w.mu.Lock()
	w.last = max(w.last, stamp)
	after := w.after
	w.mu.Unlock()
	if after != nil {
		after(stamp)
	}
	return n, err
}

// watch has check run as each later write ends, with its stamp. Called once the capture runs, it
// also lets every held write go before the capture's stop waits for its requests.
func (w *captureHeldWrites) watch(t *testing.T, check func(stamp int64)) {
	t.Cleanup(w.release)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.after = check
}

// captureCrossing is a capture whose writes to Claude Code the test can hold, with one answer
// streaming and its first block at the client.
type captureCrossing struct {
	rig    *captureRig
	clock  *atomic.Int64
	writes *captureHeldWrites
	steps  chan string
	first  string
	body   *captureBody
	client *http.Client
	cancel context.CancelFunc
}

// captureCountTokens answers a side call: a call that is no turn's main request.
const captureCountTokens = `{"input_tokens":12}`

func newCaptureCrossing(t *testing.T, holdLimit int) *captureCrossing {
	t.Helper()
	x := &captureCrossing{clock: &atomic.Int64{}, steps: make(chan string, 4), first: captureStart + captureText(0, "Before the hand-over.")}
	x.writes = newCaptureHeldWrites(x.clock)
	stream := captureStepped(x.steps)
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, captureCountTokens)
			return
		}
		stream(w, r)
	})
	x.rig = newCaptureRig(t, provider, captureRigOptions{holdLimit: holdLimit, listener: x.writes.wrap})
	x.writes.watch(t, x.rig.checkWrite)
	x.client, _ = captureClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	x.cancel = cancel
	x.steps <- x.first
	resp, err := x.client.Do(captureRequest(t, ctx, x.rig.url, true))
	if err != nil {
		t.Fatal(err)
	}
	x.body = captureReadAll(resp.Body)
	testwait.Eventually(t, "the first block at the client", func() bool { return x.body.String() == x.first })
	return x
}

type captureHanded struct {
	seq   uint64
	stdin int64
	err   error
}

// cross holds the write of what step has the capture release, hands a frame over meanwhile,
// runs during, then lets the write go and waits for it, and answers the hand-over.
func (x *captureCrossing) cross(t *testing.T, step string, during func()) captureHanded {
	t.Helper()
	x.writes.holdWrites()
	x.steps <- step
	testwait.Receive(t, "the capture's held write", x.writes.held)
	before := x.writes.lastWrite()
	handed := make(chan captureHanded, 1)
	go func() {
		seq, stdin, err := x.rig.handOver("crossing", x.clock, nil)
		handed <- captureHanded{seq, stdin, err}
	}()
	testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return len(handed) > 0 })
	during()
	x.writes.release()
	h := testwait.Receive(t, "the hand-over", handed)
	if h.err != nil {
		t.Fatal(h.err)
	}
	testwait.Eventually(t, "the end of the held write", func() bool { return x.writes.lastWrite() > before })
	return h
}

// requireCovered fails t where a byte went to Claude Code's connection after the hand-over's
// stdin write and the journal holds no response record after the hand-over.
func (x *captureCrossing) requireCovered(t *testing.T, h captureHanded) {
	t.Helper()
	x.rig.requireNoUncoveredWrite(t)
	if wrote := x.writes.lastWrite(); wrote > h.stdin {
		if forwarded, _ := x.rig.journal.ResponseSince(x.rig.id, h.seq); !forwarded {
			t.Fatalf("a byte was written to Claude Code after the hand-over's stdin write (stamp %d after %d), and the journal holds no response after the hand-over's seq %d", wrote, h.stdin, h.seq)
		}
	}
}

func TestCaptureWritesNothingAfterAHandoverThatNoLaterRecordCovers(t *testing.T) {
	t.Parallel()
	t.Run("a whole block whose write crosses the hand-over", func(t *testing.T) {
		t.Parallel()
		x := newCaptureCrossing(t, 0)
		across := captureText(1, "Released across the hand-over.")
		h := x.cross(t, across, func() {})
		testwait.Eventually(t, "the crossing block at the client", func() bool { return x.body.String() == x.first+across })
		x.requireCovered(t, h)
		x.steps <- captureEnd
		close(x.steps)
		x.body.wait(t)
		if forwarded, _ := x.rig.journal.ResponseSince(x.rig.id, h.seq); !forwarded {
			t.Fatalf("the message's end was written after the hand-over, and the journal holds no response after its seq %d", h.seq)
		}
	})
	t.Run("part of one event whose write crosses the hand-over", func(t *testing.T) {
		t.Parallel()
		x := newCaptureCrossing(t, captureHoldLeast)
		partial := `event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + strings.Repeat("p", 100<<10)
		h := x.cross(t, partial, func() {})
		x.requireCovered(t, h)
		testwait.Eventually(t, "a full hold of the unfinished event at the client", func() bool { return len(x.body.String()) == len(x.first)+captureHoldLeast })
	})
	t.Run("a write that fails as it crosses the hand-over", func(t *testing.T) {
		t.Parallel()
		x := newCaptureCrossing(t, 0)
		h := x.cross(t, captureText(1, "Never read: Claude Code left."), x.cancel)
		x.requireCovered(t, h)
	})
	t.Run("a release recorded after the hand-over whose write is held", func(t *testing.T) {
		t.Parallel()
		x := newCaptureCrossing(t, 0)
		seq, stdin, err := x.rig.handOver("before-the-release", x.clock, nil)
		if err != nil {
			t.Fatal(err)
		}
		x.writes.holdWrites()
		later := captureText(1, "Recorded after the hand-over, written later.")
		x.steps <- later
		testwait.Receive(t, "the capture's held write", x.writes.held)
		if wrote := x.writes.lastWrite(); wrote > stdin {
			t.Fatalf("a byte was written after the hand-over though the write is held (stamp %d after %d)", wrote, stdin)
		}
		if forwarded, _ := x.rig.journal.ResponseSince(x.rig.id, seq); !forwarded {
			t.Fatal("a durable release after the hand-over whose write is held does not count as a release")
		}
		x.writes.release()
		testwait.Eventually(t, "the held block at the client", func() bool { return x.body.String() == x.first+later })
		x.rig.requireNoUncoveredWrite(t)
	})
	t.Run("a side call answered after the hand-over", func(t *testing.T) {
		t.Parallel()
		x := newCaptureCrossing(t, 0)
		seq, stdin, err := x.rig.handOver("before-the-side-call", x.clock, nil)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, x.rig.url+"/v1/messages/count_tokens?beta=true", strings.NewReader(`{"model":"claude-standin-small"}`))
		if err != nil {
			t.Fatal(err)
		}
		if got := captureCall(x.client, req); got.err != nil || got.body != captureCountTokens {
			t.Fatalf("the side call got %q (%v), want %q", got.body, got.err, captureCountTokens)
		}
		if forwarded, _ := x.rig.journal.ResponseSince(x.rig.id, seq); !forwarded {
			t.Fatal("a side call answered after the hand-over left no response after it in the journal")
		}
		x.requireCovered(t, captureHanded{seq: seq, stdin: stdin})
		if got := x.body.String(); got != x.first {
			t.Fatalf("the main answer moved on to %q, want it still waiting at its first block", got)
		}
	})
}

func TestCaptureRecordsAReleaseAfterAHandoverThatCameWhileTheStoreHeldItsBatch(t *testing.T) {
	t.Parallel()
	clock := &atomic.Int64{}
	writes := newCaptureHeldWrites(clock)
	steps := make(chan string, 3)
	rig := newCaptureRig(t, captureStepped(steps), captureRigOptions{store: true, listener: writes.wrap})
	writes.watch(t, rig.checkWrite)
	client, _ := captureClient(t)
	first := captureStart + captureText(0, "Before the store failed.")
	steps <- first
	resp, err := client.Do(captureRequest(t, context.Background(), rig.url, true))
	if err != nil {
		t.Fatal(err)
	}
	body := captureReadAll(resp.Body)
	testwait.Eventually(t, "the first block at the client", func() bool { return body.String() == first })

	rig.setStoreFailure(errors.New("the store is unreachable"))
	tried := rig.storeCalls()
	held := captureText(1, "In the file, unconfirmed by the store, across the hand-over.")
	steps <- held
	testwait.Eventually(t, "the capture's refused store appends of the held block", func() bool { return rig.storeCalls() > tried+1 })
	// The store comes back and the hand-over is appended while the capture's forwards wait, so
	// the hand-over's record follows the held block's.
	seq, stdin, err := rig.handOver("behind-the-store", clock, func() { rig.setStoreFailure(nil) })
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the held block at the client", func() bool { return body.String() == first+held })
	rig.requireNoUncoveredWrite(t)
	if wrote := writes.lastWrite(); wrote < stdin {
		t.Fatalf("the held block was written before the hand-over's stdin write (stamp %d before %d), which the gate should have kept it from", wrote, stdin)
	}
	if forwarded, _ := rig.journal.ResponseSince(rig.id, seq); !forwarded {
		t.Fatalf("the held block was written after the hand-over, and the journal holds no response after the hand-over's seq %d", seq)
	}
	steps <- captureEnd
	close(steps)
	want := first + held + captureEnd
	if got := body.wait(t); got != want {
		t.Fatalf("the client got %q, want %q", got, want)
	}
	if joined := captureJoined(captureResponses(rig.journal.Records())); joined != want {
		t.Fatalf("the journal's response bytes are %q, want each byte once: %q", joined, want)
	}
}

func TestCaptureRacingHandoversNeverLeaveALaterWriteUncovered(t *testing.T) {
	t.Parallel()
	clock := &atomic.Int64{}
	writes := newCaptureHeldWrites(clock)
	const blocks = 60
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, captureStart)
		flusher.Flush()
		for i := range blocks {
			_, _ = io.WriteString(w, captureText(i, "racing"))
			flusher.Flush()
		}
		_, _ = io.WriteString(w, captureEnd)
	})
	rig := newCaptureRig(t, provider, captureRigOptions{listener: writes.wrap})
	writes.watch(t, rig.checkWrite)
	type handed struct {
		seq   uint64
		stdin int64
	}
	var handovers []handed
	stop := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				ended <- nil
				return
			default:
			}
			seq, stdin, err := rig.handOver(fmt.Sprintf("race-%d", i), clock, nil)
			if err != nil {
				ended <- err
				return
			}
			handovers = append(handovers, handed{seq, stdin})
		}
	}()
	client, _ := captureClient(t)
	got := captureCall(client, captureRequest(t, context.Background(), rig.url, true))
	close(stop)
	if err := testwait.Receive(t, "the end of the hand-overs", ended); err != nil {
		t.Fatal(err)
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	rig.requireNoUncoveredWrite(t)
	wrote := writes.lastWrite()
	raced := 0
	for _, h := range handovers {
		if wrote <= h.stdin {
			continue
		}
		raced++
		if forwarded, _ := rig.journal.ResponseSince(rig.id, h.seq); !forwarded {
			t.Fatalf("bytes were written to Claude Code after hand-over seq %d's stdin write, and the journal holds no response after it", h.seq)
		}
	}
	t.Logf("%d hand-overs, %d of them before a later write", len(handovers), raced)
}

func TestCaptureAbandonedWhileHeldAppendsNothingMoreAndEndsTheProvidersRequest(t *testing.T) {
	t.Parallel()
	steps := make(chan string, 2)
	stream := captureStepped(steps)
	aborted := make(chan struct{}, 1)
	reissued := captureStart + captureText(0, "The reissued call's answer.") + captureEnd
	var calls atomic.Int64
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, reissued)
			return
		}
		stream(w, r)
		if r.Context().Err() != nil {
			aborted <- struct{}{}
		}
	})
	syncs := &captureSyncFailures{}
	rig := newCaptureRig(t, provider, captureRigOptions{openFile: syncs.open})
	client, received := captureClient(t)
	ctx, abandon := context.WithCancel(context.Background())
	t.Cleanup(abandon)
	first := captureStart + captureText(0, "Recorded before the journal failed.")
	steps <- first
	resp, err := client.Do(captureRequest(t, ctx, rig.url, true))
	if err != nil {
		t.Fatal(err)
	}
	body := captureReadAll(resp.Body)
	testwait.Eventually(t, "the first block at the client", func() bool { return body.String() == first })

	syncs.failing.Store(true)
	tried := syncs.failed.Load()
	steps <- captureText(1, "Held, then abandoned.")
	testwait.Eventually(t, "the capture's failed attempt to record the held block", func() bool { return syncs.failed.Load() > tried })
	recorded := len(captureResponses(rig.journal.Records()))
	abandon()
	testwait.ReceiveWithin(t, 2*time.Second, "the end of the abandoned call's request to the provider", "an abandoned call must end the model call", aborted)

	// The journal stays unwritable: the reissued call is held the same way.
	before := received.Load()
	answer := make(chan captureAnswer, 1)
	req := captureRequest(t, context.Background(), rig.url, true)
	go func() { answer <- captureCall(client, req) }()
	tried = syncs.failed.Load()
	testwait.Eventually(t, "the capture's failed attempt to record the reissued answer", func() bool { return syncs.failed.Load() > tried })
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return received.Load() != before }) {
		t.Fatal("the reissued call's answer reached the client while the journal could not record it")
	}
	syncs.failing.Store(false)
	if got := testwait.Receive(t, "the reissued call's answer", answer); got.err != nil || got.body != reissued {
		t.Fatalf("the reissued call got %q (%v), want %q", got.body, got.err, reissued)
	}
	responses := captureResponses(rig.journal.Records())
	for i, r := range responses {
		want := uint64(1)
		if i >= recorded {
			want = 2
		}
		if r.Request != want {
			t.Fatalf("response record %d is %+v, want request %d: the abandoned call's records end at %d", i, r, want, recorded)
		}
	}
	if joined := captureJoined(responses[recorded:]); joined != reissued {
		t.Fatalf("after the abandon the journal recorded %q, want only the reissued answer %q", joined, reissued)
	}
}
