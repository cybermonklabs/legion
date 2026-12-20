package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// forcedPointModeEnv names what forcedProxy does at its armed point: "" passes the operation on (the
// control); "drop" closes the connection without writing it; "stall" writes nothing more on that
// connection - the operation and every byte after it are swallowed - until the client gives the
// connection up, as a listener whose pings go unanswered does (bus.WithSilentCutDetection);
// "late" holds the operation, and every byte after it, for lateHold and then writes them all, so
// the server stores a forward whose window ended before its flush was answered; and "lose" writes
// that one operation nowhere and passes every byte after it, so the connection stays up, the
// client's flush is answered, and the server never sees that publish: a forward lost on its way
// with no fault the client can see but the acknowledgement that does not come. "lose" is the
// forced point of TestRoleLaneForwardsOneRoleWithoutDelayingAnother; the other three are
// TestRoleLaneForcedPointDeliversEveryRoleMessage's.
const forcedPointModeEnv = "ROLE_LANE_FORCED_MODE"

// lateHold is how long the "late" forced point holds a forward: past its 2 s window
// (roleForwardTimeout), and inside the 3 s after which the listener calls a connection with two
// pings unanswered stale (bus.WithSilentCutDetection), so the connection stays up.
const lateHold = roleForwardTimeout + 200*time.Millisecond

// forcedProxy relays NATS client connections to one server and acts once, at the first PUB or HPUB
// to the subject it was armed with, on whichever connection sends it. A proxy a row about the stop
// starts (startStallProxy) instead judges every publish by its stall policy (stallWith), and reads
// the server's side operation by operation, so that it can withhold the server's answer to a
// publish it passed.
type forcedProxy struct {
	listener net.Listener
	target   string
	url      string
	mode     string
	// answers is whether the proxy reads the server's side one operation at a time
	// (startStallProxy), which withholding an answer takes.
	answers bool

	mu               sync.Mutex
	subject          string
	armed            bool
	fired            int
	droppedEventID   string
	conns            map[net.Conn]struct{}
	ctx              context.Context
	cancel           context.CancelFunc
	closed           bool
	work             sync.WaitGroup
	roleSIDs         map[net.Conn]string
	roleUnsubscribed func()
	// stall is the stall policy (stallWith), nil for none; withheld holds the reply subject of each
	// publish it passed with its answer withheld, and stalled counts the publishes it acted on.
	stall    func(natsClientOp) stallAct
	withheld map[string]bool
	stalled  int
}

// stallAct is what a stall policy does with one publish: passes it as it is, swallows it - writes
// it nowhere, so nothing answers it and the client's wait for its answer runs out, as a server
// that does not answer leaves it - or passes it to the server and withholds the server's answer to
// its reply subject, so the server acts on it and the client never learns what it did.
type stallAct int

const (
	stallPass stallAct = iota
	stallSwallow
	stallWithholdAnswer
)

// startStallProxy is startForcedProxy for a row that sets a stall policy (stallWith), with no
// forced point.
func startStallProxy(t *testing.T, uri string) *forcedProxy {
	t.Helper()
	return startProxyOf(t, uri, "", true)
}

// stallWith makes decide the policy every publish a client sends from now on is judged by.
func (p *forcedProxy) stallWith(decide func(natsClientOp) stallAct) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stall = decide
}

// stallOf is what the stall policy does with op, a publish, and records the reply subject of one
// whose answer it withholds.
func (p *forcedProxy) stallOf(op natsClientOp) stallAct {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stall == nil {
		return stallPass
	}
	act := p.stall(op)
	if act == stallWithholdAnswer && op.reply() != "" {
		if p.withheld == nil {
			p.withheld = map[string]bool{}
		}
		p.withheld[op.reply()] = true
	}
	if act != stallPass {
		p.stalled++
	}
	return act
}

// answerWithheld reports whether op, an operation of the server's, is the answer to a publish
// whose answer the stall policy withholds.
func (p *forcedProxy) answerWithheld(op natsClientOp) bool {
	if !op.delivers() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.withheld[op.subject()]
}

// stalledCount is how many publishes the stall policy swallowed or withheld the answer to.
func (p *forcedProxy) stalledCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stalled
}

func startForcedProxy(t *testing.T, uri, mode string) *forcedProxy {
	t.Helper()
	return startProxyOf(t, uri, mode, false)
}

// startProxyOf starts a forcedProxy to the server at uri with mode, which reads the server's side
// one operation at a time when answers says so.
func startProxyOf(t *testing.T, uri, mode string, answers bool) *forcedProxy {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q: %v", uri, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the forced-point proxy: %v", err)
	}
	proxied := *server
	proxied.Host = listener.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	p := &forcedProxy{listener: listener, target: server.Host, url: proxied.String(), mode: mode, answers: answers, conns: map[net.Conn]struct{}{}, roleSIDs: map[net.Conn]string{}, ctx: ctx, cancel: cancel}
	p.work.Add(1)
	go p.serve()
	t.Cleanup(func() {
		p.mu.Lock()
		p.closed = true
		conns := make([]net.Conn, 0, len(p.conns))
		for conn := range p.conns {
			conns = append(conns, conn)
		}
		p.mu.Unlock()
		cancel()
		_ = listener.Close()
		for _, conn := range conns {
			_ = conn.Close()
		}
		p.work.Wait()
	})
	return p
}

// arm makes the next PUB or HPUB to subject the forced point.
func (p *forcedProxy) arm(subject string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subject, p.armed = subject, true
}

// take records the armed publish and disarms the proxy. In lose mode its decoded
// event id witnesses the operation join drops, not merely the configured fault.
func (p *forcedProxy) take(op natsClientOp) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed || op.subject() != p.subject {
		return false
	}
	p.armed = false
	p.fired++
	if p.mode == "lose" {
		var item contracts.Envelope
		if json.Unmarshal(op.body(), &item) == nil {
			p.droppedEventID = item.EventID
		}
	}
	return true
}

func (p *forcedProxy) firedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fired
}

// lossWitness reads the count and dropped event together under the proxy's lock.
func (p *forcedProxy) lossWitness() (int, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fired, p.droppedEventID
}

func (p *forcedProxy) track(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = conn.Close()
		return false
	}
	p.conns[conn] = struct{}{}
	return true
}

func (p *forcedProxy) onRoleUnsubscribe(done func()) {
	p.mu.Lock()
	p.roleUnsubscribed = sync.OnceFunc(done)
	p.mu.Unlock()
}

func (p *forcedProxy) observeRoleOperation(client net.Conn, op natsClientOp) {
	p.mu.Lock()
	var done func()
	if len(op.fields) >= 3 && op.fields[0] == "SUB" && op.fields[1] == contracts.RoleTopicPrefix+">" {
		p.roleSIDs[client] = op.fields[len(op.fields)-1]
	}
	if len(op.fields) >= 2 && op.fields[0] == "UNSUB" && p.roleSIDs[client] == op.fields[1] {
		done = p.roleUnsubscribed
		delete(p.roleSIDs, client)
	}
	p.mu.Unlock()
	if done != nil {
		done()
	}
}

func (p *forcedProxy) serve() {
	defer p.work.Done()
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			_ = client.Close()
			return
		}
		p.conns[client] = struct{}{}
		p.work.Add(1)
		p.mu.Unlock()
		go func() { defer p.work.Done(); p.join(client) }()
	}
}

// join relays one client connection. The server's bytes are copied as they come, or, on a proxy
// that withholds answers, read one operation at a time (readNATSServerOp), each answer the stall
// policy withholds dropped; the client's are read one protocol operation at a time
// (readNATSClientOp), so the armed publish is found whole, and this proxy's fault, its mode, is
// applied to that one publish, and its stall policy to every one.
func (p *forcedProxy) join(client net.Conn) {
	defer func() {
		_ = client.Close()
		p.mu.Lock()
		delete(p.conns, client)
		delete(p.roleSIDs, client)
		p.mu.Unlock()
	}()
	upstream, err := (&net.Dialer{}).DialContext(p.ctx, "tcp", p.target)
	if err != nil {
		_ = client.Close()
		return
	}
	if !p.track(upstream) {
		return
	}
	closeBoth := func() {
		_ = client.Close()
		_ = upstream.Close()
	}
	copied := make(chan struct{})
	defer func() { closeBoth(); <-copied; p.mu.Lock(); delete(p.conns, upstream); p.mu.Unlock() }()
	go func() {
		defer close(copied)
		defer closeBoth()
		if !p.answers {
			_, _ = io.Copy(client, upstream)
			return
		}
		server := bufio.NewReaderSize(upstream, 64<<10)
		for {
			op, err := readNATSServerOp(server)
			if err != nil {
				return
			}
			if p.answerWithheld(op) {
				continue
			}
			if _, err := client.Write(op.bytes()); err != nil {
				return
			}
		}
	}()
	reader := bufio.NewReaderSize(client, 64<<10)
	for {
		op, err := readNATSClientOp(reader)
		if err != nil {
			return
		}
		p.observeRoleOperation(client, op)
		if op.publishes() && p.stallOf(op) == stallSwallow {
			continue
		}
		if op.publishes() && p.take(op) {
			switch p.mode {
			case "drop":
				return
			case "stall":
				// Nothing more reaches the server on this connection: the client's pings go
				// unanswered until it declares the connection stale and closes it.
				_, _ = io.Copy(io.Discard, reader)
				return
			case "lose":
				continue
			case "late":
				// The hold is the fault itself, a forward that reaches the server after its window:
				// its span, lateHold, is what the "late" row is about, and no wait of the test's.
				select {
				case <-time.After(lateHold):
				case <-p.ctx.Done():
					return
				}
			}
		}
		if _, err := upstream.Write(op.bytes()); err != nil {
			return
		}
	}
}

// roleOutcomeLines are the lines that end the role lane's handling of one message.
var roleOutcomeLines = map[string]bool{
	hourForwardLine:                    true,
	"listener role forward failed":     true,
	keptLine:                           true,
	"listener role has no holder":      true,
	"listener role holder is not live": true,
	"listener role dedupe skip":        true,
	"listener skip role echo":          true,
}

// listenerEventRecords returns the listener's JSON records that name eventID.
func listenerEventRecords(listener *listenerProcess, eventID string) []map[string]any {
	var out []map[string]any
	for line := range strings.SplitSeq(listener.Output.String(), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["event_id"] != eventID {
			continue
		}
		out = append(out, record)
	}
	return out
}

// awaitRoleOutcome waits, through the shared wait, for the listener to log how it ended eventID,
// and returns that line's msg (and error, if any). Its failure prints the listener's lines for
// eventID as it last read them.
func awaitRoleOutcome(t *testing.T, listener *listenerProcess, eventID string) string {
	t.Helper()
	return testwait.Until(t, "the listener to log an outcome for "+eventID, func() (string, bool) {
		lines := listenerEventRecords(listener, eventID)
		for _, record := range lines {
			if msg, _ := record["msg"].(string); roleOutcomeLines[msg] {
				if errText, ok := record["error"].(string); ok {
					return msg + ": " + errText, true
				}
				return msg, true
			}
		}
		return fmt.Sprintf("no outcome; its lines for it: %v", lines), false
	})
}

// awaitOutput waits, through the shared wait, for pattern to match the listener's output past
// offset. Its failure prints how much output past offset it last read.
func awaitOutput(t *testing.T, listener *listenerProcess, offset int, pattern *regexp.Regexp, what string) {
	t.Helper()
	testwait.Until(t, what+" in the listener's output", func() (string, bool) {
		output := listener.Output.String()
		if len(output) > offset && pattern.MatchString(output[offset:]) {
			return "", true
		}
		return fmt.Sprintf("%d bytes past offset %d, none matching %s", max(len(output)-offset, 0), offset, pattern), false
	})
}

// storedOnSubjects sums the messages the notification stream holds on the subjects filter matches
// whose name contains part.
func storedOnSubjects(t *testing.T, client *bus.Client, filter, part string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: filter})
	if err != nil {
		t.Fatalf("read the stream's messages on %s: %v", filter, err)
	}
	var total uint64
	for subject, count := range info.State.Subjects {
		if strings.Contains(subject, part) {
			total += count
		}
	}
	return total
}

// A role message the listener's role lane took reaches its holder once, through the copy the
// stream stores on the holder's agent subject and the holder's session consumer relays, even when
// the listener's NATS connection fails under the forward of that one message and comes back.
//
// ROLE_LANE_FORCED_MODE picks the forced point at message forcedAt's forward: "" is the control,
// which passes the forward on; "drop" closes the listener's connection as it sends the forward;
// "stall" swallows the forward and everything after it on that connection until the listener calls
// the connection stale; "late" holds the forward past its window and then lets it reach the
// server. The messages are published one at a time, each after the listener logged how it ended
// the one before, and after a drop or a stall the next waits for the listener's reconnect, so
// every message after it is handled on the recovered connection.
//
// A listener that reports a message delivery_failed tells its sender the message is lost, so the
// test also fails on a delivery exception for a message the holder was handed.
//
// Delivery is counted once every message is settled: the listener logged it forwarded, or it
// logged the forward failed, kept no copy of it and holds no forward
// (envoy_role_forwards_outstanding 0), so nothing it took can still be stored. The stream's count
// on the holder's agent subject is then final, and the test waits for the relay to hand the holder
// that many messages, so no count is read before delivery ends.
func TestRoleLaneForcedPointDeliversEveryRoleMessage(t *testing.T) {
	t.Parallel()
	mode := os.Getenv(forcedPointModeEnv)
	switch mode {
	case "", "drop", "stall", "late":
	default:
		t.Fatalf("%s=%q: want empty, drop, stall or late (lose is TestRoleLaneForwardsOneRoleWithoutDelayingAnother's)", forcedPointModeEnv, mode)
	}
	const (
		messages = 12
		forcedAt = 6
	)
	uri := testnats.URL(t)
	proxy := startForcedProxy(t, uri, mode)
	standIn := startBurstStandIn(t, uri, 8*messages)
	listener := startRoleLaneListeners(t, proxy.url, nil, "role-lane-forced")[0]
	role := "role-lane-forced-" + id.New()
	holderID := claimRoleThrough(t, listener, role)
	keepRegistered(t, listener, holderID)
	holders := connectPublisher(t, uri)
	liveFrames := observeRoleForwardPublishes(t, holders.Conn, holderID)
	exceptions := make(chan string, 8*messages)
	exceptionBarriers := make(chan string, 1)
	exceptionSub, err := holders.Conn.Subscribe(bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+">", func(msg *natsgo.Msg) {
		if marker := msg.Header.Get("X-Test-Exception-Barrier"); marker != "" {
			exceptionBarriers <- marker
			return
		}
		var item contracts.Envelope
		if json.Unmarshal(msg.Data, &item) == nil {
			exceptions <- item.SourceEventID
		}
	})
	if err != nil {
		t.Fatalf("subscribe to the role lanes' delivery exceptions: %v", err)
	}
	t.Cleanup(func() { _ = exceptionSub.Unsubscribe() })
	if err := holders.Conn.Flush(); err != nil {
		t.Fatalf("flush the exception subscription: %v", err)
	}
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	agentSubject := contracts.LegacyAgentSubject(holderID)
	// The main client's reconnect, under its whole name, envoy-listener <instance>, which slog's text
	// handler quotes for its space; the role lane's and the relay's clients have names of their own.
	reconnected := regexp.MustCompile(`envoy nats reconnected name="envoy-listener [^"]*"`)

	// A message is settled once the listener forwarded it, or gave it up: a failed forward with no
	// kept copy, while it holds no forward at all. A message given up is dropped: nothing the
	// listener holds can still bring it to the holder.
	settle := func(eventID string) (settled, dropped bool) {
		forwarded, kept, failed := false, false, false
		for _, record := range listenerEventRecords(listener, eventID) {
			switch record["msg"] {
			case hourForwardLine:
				forwarded = true
			case keptLine:
				kept = true
			case "listener role forward failed":
				failed = true
			}
		}
		if forwarded {
			return true, false
		}
		given := failed && !kept && metricValue(t.Context(), t, listener, "envoy_role_forwards_outstanding") == 0
		return given, given
	}
	// awaitSettled waits, through the shared wait, for eventID to be settled, and reports whether
	// the listener gave it up; its failure prints the listener's lines for eventID as it last read
	// them.
	awaitSettled := func(eventID string) (dropped bool) {
		type settling struct {
			dropped bool
			lines   []map[string]any
		}
		return testwait.Until(t, eventID+" to be settled", func() (settling, bool) {
			if settled, givenUp := settle(eventID); settled {
				return settling{dropped: givenUp}, true
			}
			return settling{lines: listenerEventRecords(listener, eventID)}, false
		}).dropped
	}

	published := make([]contracts.Envelope, 0, messages)
	for i := range messages {
		if i == forcedAt {
			proxy.arm(agentSubject)
		}
		before := len(listener.Output.String())
		item := publishRoleMessage(t, publisher, role, "forced point message "+strconv.Itoa(i))
		if err := publisher.Flush(); err != nil {
			t.Fatalf("flush role message %d: %v", i, err)
		}
		published = append(published, item)
		t.Logf("message %d %s: %s", i, item.EventID, awaitRoleOutcome(t, listener, item.EventID))
		if i == forcedAt && (mode == "drop" || mode == "stall") {
			awaitOutput(t, listener, before, reconnected, "the listener's main connection reconnected after the forced point")
			t.Logf("the listener's main connection reconnected after message %d", i)
		}
		if i == forcedAt {
			if awaitSettled(item.EventID) {
				t.Errorf("message %d %s: the listener gave it up - its forward failed, it kept no copy and holds no forward (envoy_role_forwards_outstanding 0)", i, item.EventID)
			}
		}
	}
	for _, item := range published {
		awaitSettled(item.EventID)
	}
	stored := storedOnSubjects(t, holders, agentSubject, holderID)
	keptLane := storedOnSubjects(t, holders, bus.KeptRoleSubject(">"), role)

	// Count relays up to the consumer's acknowledgement floor and a stored marker,
	// and exceptions up to a barrier published on the same callback subscription.
	marker := newEnvelope("agent", agentSubject, "forced point delivery barrier")
	markerAck, err := holders.PublishStoredAck(testwait.Context(t), agentSubject, marker, marker.EventID)
	if err != nil {
		t.Fatalf("store the relay delivery barrier: %v", err)
	}
	relayed := map[string]int{}
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the relay to hand the holder its delivery barrier after %d messages", len(relayed)), standIn.frames)
		if frame.sessionID != holderID {
			continue
		}
		if frame.eventID == marker.EventID {
			break
		}
		relayed[frame.eventID]++
	}
	awaitAcked(t, observeConsumers(t, uri), holderID, markerAck.Sequence)
	live := map[string]int{}
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the live frame barrier after %d frames", len(live)), liveFrames)
		if frame.item.EventID == marker.EventID {
			break
		}
		live[frame.item.EventID]++
	}
	excMarker := id.New()
	excMsg := &natsgo.Msg{
		Subject: bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + role,
		Data:    []byte(excMarker),
		Header:  natsgo.Header{"X-Test-Exception-Barrier": {excMarker}},
	}
	if err := holders.Conn.PublishMsg(excMsg); err != nil {
		t.Fatalf("publish the exception barrier: %v", err)
	}
	if err := holders.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the exception barrier: %v", err)
	}
	if got := testwait.Receive(t, "the exception callback to read its barrier", exceptionBarriers); got != excMarker {
		t.Fatalf("exception barrier = %q, want %q", got, excMarker)
	}
	excepted := map[string]bool{}
	for drained := false; !drained; {
		select {
		case eventID := <-exceptions:
			excepted[eventID] = true
		default:
			drained = true
		}
	}
	topic := contracts.RoleTopicPrefix + role
	onRole := func(record map[string]any) bool { return record["topic"] == topic }
	received := countRecords(listener, "listener received", onRole)
	forwarded := countRecords(listener, hourForwardLine, onRole)
	failed := countRecords(listener, "listener role forward failed", onRole)
	kept := countRecords(listener, keptLine, onRole)
	t.Logf("mode %q, forced point reached %d time(s): published %d; listener received %d, forwarded %d, forward failed %d, kept %d; stream stores %d on the holder's agent subject and %d on the role's kept lane; relay delivered %d, live frames %d, delivery exceptions %d; envoy_role_forwards_outstanding %d",
		mode, proxy.firedCount(), messages, received, forwarded, failed, kept, stored, keptLane, len(relayed), len(live), len(excepted), metricValue(t.Context(), t, listener, "envoy_role_forwards_outstanding"))
	for i, item := range published {
		if relayed[item.EventID] == 1 && !excepted[item.EventID] {
			continue
		}
		var lines []string
		for _, record := range listenerEventRecords(listener, item.EventID) {
			lines = append(lines, fmt.Sprint(record["msg"], " ", record["error"]))
		}
		t.Errorf("message %d %s: relayed %d time(s), live %d, delivery exception %v; the listener's lines for it: %q", i, item.EventID, relayed[item.EventID], live[item.EventID], excepted[item.EventID], lines)
	}
	if proxy.firedCount() != 1 {
		t.Fatalf("the forced point was reached %d times, want 1: the proxy did not see the forward of message %d", proxy.firedCount(), forcedAt)
	}
	if received != messages || stored != messages || len(relayed) != messages {
		t.Fatalf("the holder was delivered %d of %d role messages (listener received %d, the stream stores %d)", len(relayed), messages, received, stored)
	}
}
