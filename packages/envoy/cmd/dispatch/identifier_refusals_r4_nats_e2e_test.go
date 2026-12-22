//go:build e2e

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

type identifierNATSProxy struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	// clients are the open connections of clients; cutClients are those a cut closed since the
	// last Restore, each a client that reconnects once the proxy is restored.
	clients    map[net.Conn]struct{}
	cutClients map[net.Conn]struct{}
	pending    map[*sync.Map]struct{}
	closed     bool
	cut        bool
	rule       *r4NativeNATSCutRule
	// cutting is the fired rule's channel, closed once the relay that fired it has closed every
	// connection (relay); Restore waits for it, so a cut that fired never closes the proxy again
	// after a restore.
	cutting <-chan struct{}
	landing *r4NativeNATSCutLanding
	replied []string
	// wakes is each wake report publish a client sent through the proxy, in order, with the reply
	// that answered it once one came (identifierWakePublish); wakeChange is closed and replaced at
	// each change, so a wait for one wakes on the change itself.
	wakes      []identifierWakePublish
	wakeChange chan struct{}
}

type r4NativeNATSCutRule struct {
	match func(subject string, payload []byte) bool
	left  int
	fired chan struct{}
}

type r4NativeNATSRequest struct {
	subject string
	body    []byte
	rule    *r4NativeNATSCutRule
	matched bool
	// wake is the request's place in wakes plus one, zero for a request of no wake subject.
	wake int
}

// r4NativeNATSCutLanding is the proxy's record of where an armed cut fell among the client's
// requests: each request whose answer it relayed after the arm, in order, the last being the one
// the cut follows, and each request the client had sent and not yet had answered when the cut
// closed the connections. A request the client writes after the cut never reaches the proxy, so it
// is in neither list.
type r4NativeNATSCutLanding struct {
	Fired    bool
	Answered []r4NativeNATSSeen
	InFlight []r4NativeNATSSeen
}

// r4NativeNATSSeen is one request the proxy relayed: its subject and its body.
type r4NativeNATSSeen struct {
	Subject string
	Body    []byte
}

type r4NativeNATSFrame struct {
	line    []byte
	payload []byte
	fields  []string
}

func newIdentifierNATSProxy(t testing.TB, target string) *identifierNATSProxy {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "nats" || u.Host == "" {
		t.Fatalf("NATS proxy requires a nats:// target")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for NATS cut proxy: %v", err)
	}
	p := &identifierNATSProxy{listener: ln, target: u.Host, conns: make(map[net.Conn]struct{}), clients: make(map[net.Conn]struct{}), cutClients: make(map[net.Conn]struct{}),
		pending: make(map[*sync.Map]struct{}), wakeChange: make(chan struct{})}
	t.Cleanup(p.Close)
	go p.serve()
	return p
}

func (p *identifierNATSProxy) URL() string { return "nats://" + p.listener.Addr().String() }

func (p *identifierNATSProxy) ArmCutAfter(match func(subject string, payload []byte) bool, afterCount int) <-chan struct{} {
	if match == nil || afterCount < 1 {
		panic("NATS cut requires a request matcher and positive reply count")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rule = &r4NativeNATSCutRule{match: match, left: afterCount, fired: make(chan struct{})}
	p.landing = &r4NativeNATSCutLanding{}
	return p.rule.fired
}

// CutLanding is the record of where the last armed cut fell (r4NativeNATSCutLanding), the zero
// record where no cut was armed.
func (p *identifierNATSProxy) CutLanding() r4NativeNATSCutLanding {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.landing == nil {
		return r4NativeNATSCutLanding{}
	}
	return r4NativeNATSCutLanding{Fired: p.landing.Fired, Answered: slices.Clone(p.landing.Answered), InFlight: slices.Clone(p.landing.InFlight)}
}

func (p *identifierNATSProxy) RepliedSubjects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.replied...)
}

// WakeMark is how many wake report publishes the proxy has relayed.
func (p *identifierNATSProxy) WakeMark() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.wakes)
}

// WakePublishes is each wake report publish the proxy relayed from the mark'th on, as it stands,
// and a channel closed at the next publish or reply.
func (p *identifierNATSProxy) WakePublishes(mark int) ([]identifierWakePublish, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.wakes[min(mark, len(p.wakes)):]), p.wakeChange
}

func (p *identifierNATSProxy) wakeChangedLocked() {
	close(p.wakeChange)
	p.wakeChange = make(chan struct{})
}

// identifierWakePublishOf is a wake report publish on subject as its PUB or HPUB frame carries it:
// the Nats-Msg-Id of its header block, and the kind and session of the report its envelope's
// payload holds as JSON text (wakeReport, cmd/listener/wake.go:174-181 at B).
func identifierWakePublishOf(subject string, header, body []byte) identifierWakePublish {
	out := identifierWakePublish{Subject: subject, MsgID: identifierNATSHeaderValue(header, "Nats-Msg-Id")}
	var envelope struct {
		Payload string `json:"payload"`
	}
	var report struct {
		Kind    string `json:"kind"`
		Session string `json:"session"`
	}
	if json.Unmarshal(body, &envelope) == nil && json.Unmarshal([]byte(envelope.Payload), &report) == nil {
		out.Kind, out.Session = report.Kind, report.Session
	}
	return out
}

// identifierWakeReplied records on publish the stream's reply to it: the acknowledgement's stream,
// sequence and duplicate verdict, or the error or status the reply carries instead.
func identifierWakeReplied(publish *identifierWakePublish, frame r4NativeNATSFrame) {
	publish.Replied = true
	body := frame.payload[:len(frame.payload)-2]
	if frame.fields[0] == "HMSG" {
		headerBytes, err := strconv.Atoi(frame.fields[len(frame.fields)-2])
		if err != nil || headerBytes < 0 || headerBytes > len(body) {
			publish.Error = "unreadable reply header"
			return
		}
		status, _, _ := strings.Cut(string(body[:headerBytes]), "\r\n")
		if fields := strings.Fields(status); len(fields) > 1 {
			publish.Error = "status " + strings.Join(fields[1:], " ")
			return
		}
		body = body[headerBytes:]
	}
	var ack struct {
		Stream    string `json:"stream"`
		Seq       uint64 `json:"seq"`
		Duplicate bool   `json:"duplicate"`
		Error     *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	switch {
	case json.Unmarshal(body, &ack) != nil:
		publish.Error = "unreadable reply"
	case ack.Error != nil:
		publish.Error = cmp.Or(ack.Error.Description, "refused")
	default:
		publish.Stream, publish.Seq, publish.Duplicate = ack.Stream, ack.Seq, ack.Duplicate
	}
}

// identifierNATSHeaderValue is the first value of name in a NATS header block (a status line, then
// one "Name: value" line each, CRLF-ended), "" where the block holds none.
func identifierNATSHeaderValue(block []byte, name string) string {
	lines := strings.Split(string(block), "\r\n")
	for _, line := range lines[min(1, len(lines)):] {
		key, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// Restore lets clients connect again, once a cut that fired has closed every connection (cutting),
// and answers how many client connections a cut closed since the last Restore: each is a client
// that reconnects now.
func (p *identifierNATSProxy) Restore() int {
	p.mu.Lock()
	cutting := p.cutting
	p.mu.Unlock()
	if cutting != nil {
		<-cutting
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut, p.rule, p.cutting = false, nil, nil
	closed := len(p.cutClients)
	clear(p.cutClients)
	return closed
}

func (p *identifierNATSProxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutLocked()
}

func (p *identifierNATSProxy) cutLocked() {
	p.cut = true
	for conn := range p.clients {
		p.cutClients[conn] = struct{}{}
	}
	for conn := range p.conns {
		_ = conn.Close()
	}
}

func (p *identifierNATSProxy) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.cutLocked()
	_ = p.listener.Close()
}

func (p *identifierNATSProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		cut := p.cut || p.closed
		p.mu.Unlock()
		if cut {
			_ = client.Close()
			continue
		}
		upstream, err := net.DialTimeout("tcp", p.target, 5*time.Second)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		if p.cut || p.closed {
			p.mu.Unlock()
			_ = client.Close()
			_ = upstream.Close()
			continue
		}
		requests := &sync.Map{}
		p.conns[client], p.conns[upstream] = struct{}{}, struct{}{}
		p.clients[client] = struct{}{}
		p.pending[requests] = struct{}{}
		p.mu.Unlock()
		go p.relay(client, upstream, true, requests)
		go p.relay(upstream, client, false, requests)
	}
}

func r4NativeReadNATSFrame(reader *bufio.Reader) (r4NativeNATSFrame, error) {
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return r4NativeNATSFrame{}, err
	}
	if !bytes.HasSuffix(line, []byte("\r\n")) {
		return r4NativeNATSFrame{}, errors.New("NATS control line lacks CRLF")
	}
	fields := strings.Fields(string(line))
	if len(fields) == 0 {
		return r4NativeNATSFrame{}, errors.New("empty NATS control line")
	}
	frame := r4NativeNATSFrame{line: line, fields: fields}
	var minFields, maxFields int
	switch fields[0] {
	case "PUB", "MSG":
		minFields, maxFields = 3, 5
		if fields[0] == "PUB" {
			maxFields = 4
		} else {
			minFields = 4
		}
	case "HPUB", "HMSG":
		minFields, maxFields = 4, 6
		if fields[0] == "HPUB" {
			maxFields = 5
		} else {
			minFields = 5
		}
	default:
		return frame, nil
	}
	if len(fields) < minFields || len(fields) > maxFields {
		return r4NativeNATSFrame{}, errors.New("invalid NATS payload frame field count")
	}
	n, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil || n < 0 || n > 64<<20 {
		return r4NativeNATSFrame{}, errors.New("invalid NATS payload length")
	}
	frame.payload = make([]byte, n+2)
	if _, err := io.ReadFull(reader, frame.payload); err != nil {
		return r4NativeNATSFrame{}, err
	}
	if !bytes.HasSuffix(frame.payload, []byte("\r\n")) {
		return r4NativeNATSFrame{}, errors.New("NATS payload lacks CRLF")
	}
	return frame, nil
}

func (p *identifierNATSProxy) relay(src, dst net.Conn, clientToServer bool, requests *sync.Map) {
	defer func() {
		_ = src.Close()
		_ = dst.Close()
		p.mu.Lock()
		delete(p.conns, src)
		delete(p.conns, dst)
		delete(p.clients, src)
		delete(p.clients, dst)
		p.mu.Unlock()
	}()
	reader := bufio.NewReader(src)
	for {
		frame, err := r4NativeReadNATSFrame(reader)
		if err != nil {
			return
		}
		fields := frame.fields
		if clientToServer && ((fields[0] == "PUB" && len(fields) == 4) || (fields[0] == "HPUB" && len(fields) == 5)) {
			body := frame.payload[:len(frame.payload)-2]
			var header []byte
			if fields[0] == "HPUB" {
				headerBytes, err := strconv.Atoi(fields[3])
				if err != nil || headerBytes < 0 || headerBytes > len(body) {
					return
				}
				header, body = body[:headerBytes], body[headerBytes:]
			}
			// Stored under the lock the cut takes, so a request the proxy read before the cut is
			// in the landing's InFlight and none read after it is.
			p.mu.Lock()
			rule := p.rule
			wake := 0
			if bus.IsLegionWakeSubject(fields[1]) {
				p.wakes = append(p.wakes, identifierWakePublishOf(fields[1], header, body))
				wake = len(p.wakes)
				p.wakeChangedLocked()
			}
			requests.Store(fields[2], r4NativeNATSRequest{subject: fields[1], body: body, rule: rule, matched: rule != nil && rule.match(fields[1], body), wake: wake})
			p.mu.Unlock()
		}
		var cutRule *r4NativeNATSCutRule
		if !clientToServer && (fields[0] == "MSG" || fields[0] == "HMSG") {
			if stored, ok := requests.LoadAndDelete(fields[1]); ok {
				req := stored.(r4NativeNATSRequest)
				p.mu.Lock()
				p.replied = append(p.replied, req.subject)
				if req.wake > 0 {
					identifierWakeReplied(&p.wakes[req.wake-1], frame)
					p.wakeChangedLocked()
				}
				rule := p.rule
				if rule != nil && p.landing != nil {
					p.landing.Answered = append(p.landing.Answered, r4NativeNATSSeen{Subject: req.subject, Body: req.body})
				}
				if rule != nil && rule == req.rule && req.matched {
					rule.left--
					if rule.left == 0 {
						p.cut = true
						p.rule = nil
						cutRule = rule
						p.cutting = rule.fired
						p.landing.Fired = true
						// Recorded before the close below, whose read error lets the other relay
						// drop its client from clients before cutLocked runs.
						for conn := range p.clients {
							p.cutClients[conn] = struct{}{}
						}
						for pending := range p.pending {
							pending.Range(func(_, v any) bool {
								open := v.(r4NativeNATSRequest)
								p.landing.InFlight = append(p.landing.InFlight, r4NativeNATSSeen{Subject: open.subject, Body: open.body})
								return true
							})
						}
					}
				}
				p.mu.Unlock()
			}
		}
		if cutRule != nil {
			combined := make([]byte, len(frame.line)+len(frame.payload))
			copy(combined, frame.line)
			copy(combined[len(frame.line):], frame.payload)
			_, _ = dst.Write(combined)
			_ = dst.Close()
			p.mu.Lock()
			p.cutLocked()
			p.mu.Unlock()
			close(cutRule.fired)
			return
		}
		if _, err := io.Copy(dst, bytes.NewReader(frame.line)); err != nil {
			return
		}
		if _, err := io.Copy(dst, bytes.NewReader(frame.payload)); err != nil {
			return
		}
	}
}

func TestR4NativeNATSFrames(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"PUB key inbox", "HPUB key inbox 0", "MSG inbox 1", "HMSG inbox 1 0"} {
		t.Run(strings.Fields(op)[0], func(t *testing.T) {
			payload := "first\r\nMSG fake 1 999\r\nlast"
			wire := fmt.Sprintf("%s %d\r\n%s\r\nPING\r\n", op, len(payload), payload)
			reader := bufio.NewReaderSize(strings.NewReader(wire), 16)
			frame, err := r4NativeReadNATSFrame(reader)
			if err != nil {
				t.Fatal(err)
			}
			if string(frame.payload) != payload+"\r\n" {
				t.Fatal("frame boundary did not follow declared payload length")
			}
			next, err := r4NativeReadNATSFrame(reader)
			if err != nil || string(next.line) != "PING\r\n" {
				t.Fatal("payload consumed the following control frame")
			}
		})
	}
	t.Run("truncated", func(t *testing.T) {
		_, err := r4NativeReadNATSFrame(bufio.NewReader(strings.NewReader("MSG inbox 1 8\r\nshort")))
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated payload error=%v, want unexpected EOF", err)
		}
	})
}

// TestR4NativeNATSProxy holds the cut to two complete answers of matching requests, after which no
// connection opens, its landing record to the requests the proxy answered after the arm, in order,
// and the one it read and had not answered when the cut fell, and Restore to the client connection
// the cut closed alone, not the dial it refused, once.
func TestR4NativeNATSProxy(t *testing.T) {
	t.Parallel()
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })
	p := newIdentifierNATSProxy(t, "nats://"+upstream.Addr().String())
	if landing := p.CutLanding(); landing.Fired || len(landing.Answered) != 0 || len(landing.InFlight) != 0 {
		t.Fatalf("landing before any arm=%+v, want the zero record", landing)
	}
	fired := p.ArmCutAfter(func(subject string, payload []byte) bool {
		return subject == "$JS.API.STREAM.MSG.GET.KV_envoy" && bytes.Equal(payload, []byte(`{"key":"role"}`))
	}, 2)
	serverErr := make(chan error, 1)
	replyPayload := "before\r\nMSG forged 1 999\r\nafter"
	go func() {
		conn, err := upstream.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for range 4 {
			req, err := r4NativeReadNATSFrame(reader)
			if err != nil {
				serverErr <- err
				return
			}
			if req.fields[2] == "pending" {
				continue
			}
			wire := fmt.Sprintf("MSG %s 1 %d\r\n%s\r\n", req.fields[2], len(replyPayload), replyPayload)
			for _, chunk := range []string{wire[:7], wire[7 : len(wire)-1], wire[len(wire)-1:]} {
				if _, err := io.WriteString(conn, chunk); err != nil {
					serverErr <- err
					return
				}
			}
		}
		serverErr <- nil
	}()
	client, err := net.DialTimeout("tcp", strings.TrimPrefix(p.URL(), "nats://"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(client)
	for i, request := range []string{
		"PUB $JS.API.STREAM.MSG.GET.KV_envoy reply0 15\r\n{\"key\":\"other\"}\r\n",
		"HPUB $JS.API.STREAM.MSG.GET.KV_envoy reply1 12 26\r\nNATS/1.0\r\n\r\n{\"key\":\"role\"}\r\n",
		"PUB $JS.API.STREAM.MSG.GET.KV_envoy reply2 14\r\n{\"key\":\"role\"}\r\n",
	} {
		if _, err := io.WriteString(client, request); err != nil {
			t.Fatal(err)
		}
		reply, err := r4NativeReadNATSFrame(reader)
		if err != nil {
			t.Fatalf("reply %d was cut before its full frame: %v", i, err)
		}
		if string(reply.payload) != replyPayload+"\r\n" {
			t.Fatalf("reply %d payload changed", i)
		}
		if i < 2 {
			select {
			case <-fired:
				t.Fatalf("cut fired after reply %d, before two matching requests", i)
			default:
			}
		}
		if i == 0 {
			// A request the upstream never answers, read by the proxy before the cut.
			if _, err := io.WriteString(client, "PUB $JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.held pending 0\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("cut did not fire after two complete matching replies")
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("read after cut=%v, want EOF", err)
	}
	reconn, err := net.DialTimeout("tcp", strings.TrimPrefix(p.URL(), "nats://"), 5*time.Second)
	if err == nil {
		_ = reconn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var one [1]byte
		if n, rerr := reconn.Read(one[:]); n != 0 || rerr == nil {
			t.Fatalf("reconnect while cut remained open: n=%d err=%v", n, rerr)
		}
		_ = reconn.Close()
	}
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	if got := len(p.RepliedSubjects()); got != 3 {
		t.Fatalf("recorded replies=%d, want 3", got)
	}
	landing := p.CutLanding()
	var answered []string
	for _, seen := range landing.Answered {
		answered = append(answered, seen.Subject+" "+string(seen.Body))
	}
	wantAnswered := []string{`$JS.API.STREAM.MSG.GET.KV_envoy {"key":"other"}`, `$JS.API.STREAM.MSG.GET.KV_envoy {"key":"role"}`, `$JS.API.STREAM.MSG.GET.KV_envoy {"key":"role"}`}
	if !landing.Fired || !slices.Equal(answered, wantAnswered) {
		t.Fatalf("landing fired=%t answered=%q, want fired with %q", landing.Fired, answered, wantAnswered)
	}
	if len(landing.InFlight) != 1 || landing.InFlight[0].Subject != "$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.held" || len(landing.InFlight[0].Body) != 0 {
		t.Fatalf("in flight at the cut=%+v, want the one unanswered sessions read", landing.InFlight)
	}
	if closed := p.Restore(); closed != 1 {
		t.Fatalf("Restore after the cut answered %d client connections closed, want the one client the cut closed", closed)
	}
	if closed := p.Restore(); closed != 0 {
		t.Fatalf("a second Restore answered %d client connections closed, want 0", closed)
	}
}

// TestR4NativeNATSProxyRestoreWaitsForAFiredCut holds Restore to a cut whose relay is still
// closing connections: it returns only once that relay has closed them, so a restore made as soon
// as the listener answered is never undone by the cut it follows. Before, B's listener in
// reply-role-holder/lf of run 20261221T134838Z-5aa6d6b2ba06-7a3d answered its lapsed holder at once,
// the case restored the proxy, the relay's close then cut it again, and no client reconnected.
func TestR4NativeNATSProxyRestoreWaitsForAFiredCut(t *testing.T) {
	t.Parallel()
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })
	p := newIdentifierNATSProxy(t, "nats://"+upstream.Addr().String())
	cutting := make(chan struct{})
	p.mu.Lock()
	p.cut, p.cutting = true, cutting
	p.mu.Unlock()
	restored := make(chan int, 1)
	go func() { restored <- p.Restore() }()
	select {
	case <-restored:
		t.Fatal("Restore returned while the fired cut's relay was still closing connections")
	case <-time.After(200 * time.Millisecond):
	}
	p.mu.Lock()
	p.cutLocked()
	p.mu.Unlock()
	close(cutting)
	select {
	case <-restored:
	case <-time.After(5 * time.Second):
		t.Fatal("Restore did not return once the fired cut had closed its connections")
	}
	p.mu.Lock()
	cut := p.cut
	p.mu.Unlock()
	if cut {
		t.Fatal("the proxy stayed cut after a restore that followed the fired cut's close")
	}
}
