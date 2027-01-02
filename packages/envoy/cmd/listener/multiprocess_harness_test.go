//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const (
	mpMachine       = "box-a"
	mpToken         = "multiprocess-listener-token"
	mpPoll          = 250 * time.Millisecond
	mpGracefulBound = 10 * time.Second
	mpHardBound     = 15 * time.Second
	mpQuiet         = 8 * time.Second
)

var mpHTTP = &http.Client{Timeout: 10 * time.Second}

type mpPod struct {
	*cmdtest.Process
	instance string
	port     int
	relay    *listenerRelay
}

func mpStartPod(t *testing.T, binary, natsURL, instance string, env ...string) *mpPod {
	t.Helper()
	relay := startListenerRelay(t, mpServerURL(t, natsURL))
	pod := mpStartPodAt(t, binary, natsURL, relay.relayed, instance, env...)
	pod.relay = relay
	return pod
}

func mpServerURL(t *testing.T, natsURL string) string {
	t.Helper()
	server, err := url.Parse(natsURL)
	if err != nil {
		t.Fatalf("parse %s: %v", natsURL, err)
	}
	server.User = nil
	return server.String()
}

func mpStartPodAt(t *testing.T, binary, natsURL, dial, instance string, env ...string) *mpPod {
	t.Helper()
	seed, granted := mpSeeds.Load(natsURL)
	if !granted {
		t.Fatalf("%s is no NATS server mpStartNATS started: every pod connects as its machine's granted user", natsURL)
	}
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + mpMachine,
		"ENVOY_INSTANCE_ID=" + instance,
		"NATS_URLS=" + dial,
		"NATS_NKEY_SEED=" + seed.(string),
		"ENVOY_API_TOKEN=" + mpToken,
	}, env...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	pod := &mpPod{Process: cmdtest.Start(t, "the listener "+instance, cmd), instance: instance, port: held.Port}
	mpJournalOf(t).pod(pod)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s's output, but for each delivery's lines (last 150 lines):\n%s", instance, mpTail(mpLinesWithout(pod.Output.String()), 150))
		}
	})
	return pod
}

func mpReceiveConnection(instance string) string { return listenerConnectionName(instance, noSettings) }

const mpSessionConsumerConnection = "envoy-session-consumers"

var mpSeeds sync.Map

func mpNATS(t *testing.T) string {
	t.Helper()
	_, uri := mpStartNATS(t, testnats.ListenerGrant)
	return uri
}

func mpStartNATS(t *testing.T, grant func(testing.TB, string) testnats.Grant) (*testnats.Server, string) {
	t.Helper()
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant(t, mpMachine)})
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	makeLastSeenBucket(t, granted.AdminURL, lastSeenMaxAge)
	mpSeeds.Store(granted.AdminURL, seed)
	t.Cleanup(func() { mpSeeds.Delete(granted.AdminURL) })
	return granted.Server, granted.AdminURL
}

func lineWith(output string, parts ...string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if lineHasAll(line, parts) {
			return line
		}
	}
	return ""
}

func linesWith(output string, parts ...string) int {
	n := 0
	for line := range strings.SplitSeq(output, "\n") {
		if lineHasAll(line, parts) {
			n++
		}
	}
	return n
}

func lineHasAll(line string, parts []string) bool {
	return !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) })
}

func mpLinesWithout(output string) string {
	var kept []string
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.Contains(line, `"msg":"listener received"`) && !strings.Contains(line, `"msg":"listener agent delivered"`) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func mpStartPair(t *testing.T, binary, natsURL string, env ...string) (a, b *mpPod) {
	t.Helper()
	a = mpStartPod(t, binary, natsURL, "pod-a", env...)
	mpWaitActive(t, a, 30*time.Second)
	b = mpStartPod(t, binary, natsURL, "pod-b", env...)
	mpWaitStandby(t, b, 30*time.Second)
	return a, b
}

type mpAnswer struct {
	status int
	header http.Header
	body   string
	err    error
	took   time.Duration
}

func (p *mpPod) call(method, path, body string) mpAnswer {
	return p.callWithin(context.Background(), method, path, body)
}

func (p *mpPod) callWithin(ctx context.Context, method, path, body string) mpAnswer {
	start := time.Now()
	request, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(p.port)+path, strings.NewReader(body))
	if err != nil {
		return mpAnswer{err: err}
	}
	request.Header.Set("Authorization", "Bearer "+mpToken)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := mpHTTP.Do(request)
	if err != nil {
		return mpAnswer{err: err, took: time.Since(start)}
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	return mpAnswer{status: response.StatusCode, header: response.Header, body: string(data), err: err, took: time.Since(start)}
}

func (p *mpPod) health() (int, listenerwire.Health) {
	return p.healthWithin(context.Background())
}

func (p *mpPod) healthWithin(ctx context.Context) (int, listenerwire.Health) {
	answer := p.callWithin(ctx, http.MethodGet, "/healthz", "")
	if answer.err != nil {
		return 0, listenerwire.Health{}
	}
	var body listenerwire.Health
	_ = json.Unmarshal([]byte(answer.body), &body)
	return answer.status, body
}

func (p *mpPod) active() bool {
	return p.activeWithin(context.Background())
}

func (p *mpPod) activeWithin(ctx context.Context) bool {
	status, body := p.healthWithin(ctx)
	return status == http.StatusOK && body.Status == listenerwire.HealthHealthy && (body.Role == listenerwire.RoleActive || body.Role == "")
}

func (p *mpPod) standby() bool {
	status, body := p.health()
	if status != http.StatusOK {
		return false
	}
	if body.Role == listenerwire.RoleStandby {
		return body.Receive == ""
	}
	return body.Role == "" && body.Status == listenerwire.HealthStarting && p.call(http.MethodGet, "/v1/sessions", "").status == http.StatusOK
}

func mpWaitActive(t *testing.T, p *mpPod, within time.Duration) {
	t.Helper()
	mpEventually(t, within, p.instance+" to be the machine's active pod", p.active)
}

func mpWaitStandby(t *testing.T, p *mpPod, within time.Duration) {
	t.Helper()
	mpEventually(t, within, p.instance+" to be the machine's standby", p.standby)
}

func mpEventually(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	testwait.WithinPolling(t, within, 100*time.Millisecond, what, cond)
}

func (p *mpPod) kill(t *testing.T) time.Time {
	t.Helper()
	killed := time.Now()
	if err := p.Cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL %s: %v", p.instance, err)
	}
	return killed
}

func (p *mpPod) stall(t *testing.T, d time.Duration) {
	if err := p.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Errorf("SIGSTOP %s: %v", p.instance, err)
		return
	}
	t.Logf("stopped %s for %s", p.instance, d)
	continued := time.AfterFunc(d, func() { _ = p.Cmd.Process.Signal(syscall.SIGCONT) })
	t.Cleanup(func() {
		continued.Stop()
		_ = p.Cmd.Process.Signal(syscall.SIGCONT)
	})
}

func (p *mpPod) registerNATS(t *testing.T, serving *mpNATSSession, sessionID string, topics ...string) {
	t.Helper()
	p.subscribe(t, mpNATSRegistration(t, serving, sessionID, topics...))
}

func mpNATSRegistration(t *testing.T, _ *mpNATSSession, sessionID string, topics ...string) string {
	t.Helper()
	return mpNATSRegistrationFrom(t, nil, sessionID, topics...)
}

func mpNATSRegistrationFrom(t *testing.T, resume *listenerwire.SubscribeResume, sessionID string, topics ...string) string {
	t.Helper()
	topicsJSON, err := json.Marshal(append([]string{}, topics...))
	if err != nil {
		t.Fatalf("encode %s's topics: %v", sessionID, err)
	}
	resumeJSON := ""
	if resume != nil {
		point, err := json.Marshal(resume)
		if err != nil {
			t.Fatalf("encode %s's resume point: %v", sessionID, err)
		}
		resumeJSON = `,"resume":` + string(point)
	}
	return fmt.Sprintf(`{"session_id":%q,"topics":%s,"self_subscribed":true,"host":"127.0.0.1","delivery":{"consumer":true,"epoch":%q%s}}`,
		sessionID, topicsJSON, "mp-"+sessionID, resumeJSON)
}

func mpOnConsumer(t *testing.T, body string) string {
	t.Helper()
	var registration map[string]any
	if err := json.Unmarshal([]byte(body), &registration); err != nil {
		t.Fatalf("decode the registration %s: %v", body, err)
	}
	sessionID, _ := registration["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("the registration %s names no session_id", body)
	}
	if _, ok := registration["delivery"]; ok {
		t.Fatalf("the registration %s already carries a delivery field", body)
	}
	registration["delivery"] = map[string]any{"consumer": true, "epoch": "mp-" + sessionID}
	encoded, err := json.Marshal(registration)
	if err != nil {
		t.Fatalf("encode %s's registration: %v", sessionID, err)
	}
	return string(encoded)
}

func (p *mpPod) subscribe(t *testing.T, body string) mpAnswer {
	t.Helper()
	answer := p.call(http.MethodPost, "/v1/interests/subscribe", body)
	if answer.status != http.StatusOK {
		t.Fatalf("subscribe %s through %s: status %d %s %v", body, p.instance, answer.status, answer.body, answer.err)
	}
	return answer
}

type mpNATSSession struct {
	mpFrameLog
	conn    *natsgo.Conn
	journal *mpJournal

	mu            sync.Mutex
	holds         map[string]chan struct{}
	gates         map[string]mpFrameGate
	receipts      map[string]mpFrameGate
	failing       map[string]bool
	failed        map[string]int
	firstRelay    map[string]string
	refusingFirst map[string]bool
	splits        map[string]*mpFrameSplit
	before        map[string]func()
	resumes       map[string]listenerwire.SubscribeResume
	gaps          map[string][]listenerwire.GapKey
	unexpected    []string
	withheld      map[string]chan struct{}
	stopping      chan struct{}
}

type mpFrameSplit struct {
	seen     int
	first    chan struct{}
	released chan struct{}
}

func mpStartNATSSessions(t *testing.T, uri string) *mpNATSSession {
	t.Helper()
	serving := &mpNATSSession{journal: mpJournalOf(t), holds: map[string]chan struct{}{}, gates: map[string]mpFrameGate{}, receipts: map[string]mpFrameGate{}, failing: map[string]bool{}, failed: map[string]int{},
		firstRelay: map[string]string{}, refusingFirst: map[string]bool{}, splits: map[string]*mpFrameSplit{}, before: map[string]func(){},
		resumes: map[string]listenerwire.SubscribeResume{}, gaps: map[string][]listenerwire.GapKey{}, withheld: map[string]chan struct{}{}, stopping: make(chan struct{})}
	conn, err := natsgo.Connect(uri, natsgo.Name("mp-sessions"))
	if err != nil {
		t.Fatalf("connect the row's sessions to NATS: %v", err)
	}
	serving.conn = conn
	t.Cleanup(conn.Close)
	t.Cleanup(func() { close(serving.stopping) })
	if _, err := conn.Subscribe(bus.DeliverSubject("*"), serving.receive); err != nil {
		t.Fatalf("subscribe the row's sessions to their relay subjects: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the sessions' subscription: %v", err)
	}
	t.Cleanup(func() {
		serving.mu.Lock()
		defer serving.mu.Unlock()
		if len(serving.unexpected) > 0 {
			t.Errorf("a session was sent what none expects: %q", serving.unexpected)
		}
	})
	return serving
}

func (s *mpNATSSession) receive(msg *natsgo.Msg) {
	sessionID, ok := strings.CutPrefix(msg.Subject, bus.DeliverSubject(""))
	event, refused := s.identify(msg.Data)
	if !ok || msg.Reply == "" || refused != nil {
		s.mu.Lock()
		s.unexpected = append(s.unexpected, fmt.Sprintf("%s %s (%v)", msg.Subject, msg.Data, refused))
		s.mu.Unlock()
		s.journal.receipt(mpReceipt{session: sessionID, at: time.Now(), answer: mpFrameUnexpected})
		return
	}
	relay := mpRelayOf(msg.Reply, sessionID)
	s.mu.Lock()
	first, known := s.firstRelay[sessionID]
	if !known {
		first = relay
		s.firstRelay[sessionID] = relay
	}
	var split *mpFrameSplit
	var nth int
	if relay != first {
		split = s.splits[sessionID]
		if split != nil {
			split.seen++
			nth = split.seen
			if nth >= 2 {
				delete(s.splits, sessionID)
			}
		}
	}
	s.mu.Unlock()
	if nth >= 2 {
		<-split.released
	}
	s.mu.Lock()
	held, hold := s.holds[sessionID]
	delete(s.holds, sessionID)
	gate, gated := s.gates[sessionID]
	delete(s.gates, sessionID)
	receipt, received := s.receipts[sessionID]
	delete(s.receipts, sessionID)
	withheld, withholding := s.withheld[sessionID]
	delete(s.withheld, sessionID)
	failing := s.failing[sessionID] || (s.refusingFirst[sessionID] && relay == first)
	if failing && !hold {
		s.failed[sessionID]++
	}
	before := s.before[sessionID]
	if hold || failing {
		before = nil
	} else {
		delete(s.before, sessionID)
	}
	s.mu.Unlock()
	if withholding {
		s.reply(msg, bus.RelayReplyReceived)
		s.journal.receipt(mpReceipt{session: sessionID, event: event, at: time.Now(), answer: mpFrameHeld})
		close(withheld)
		return
	}
	if received {
		s.reply(msg, bus.RelayReplyReceived)
		close(receipt.arrived)
		select {
		case <-receipt.release:
		case <-s.stopping:
			return
		}
		s.reply(msg, bus.RelayReplyDone)
		seq := s.answeredDone(sessionID, msg.Header)
		taken := time.Now()
		s.took(sessionID, event, seq, taken)
		s.journal.receipt(mpReceipt{session: sessionID, event: event, at: taken, answer: mpFrameTaken})
		return
	}
	if gated {
		close(gate.arrived)
		select {
		case <-gate.release:
		case <-s.stopping:
			return
		}
	}
	if hold {
		s.journal.receipt(mpReceipt{session: sessionID, event: event, at: time.Now(), answer: mpFrameHeld})
		close(held)
		return
	}
	if failing {
		s.journal.receipt(mpReceipt{session: sessionID, event: event, at: time.Now(), answer: mpFrameRefused})
		s.reply(msg, bus.RelayReplyNak)
	} else {
		if before != nil {
			before()
		}
		s.reply(msg, bus.RelayReplyReceived)
		s.reply(msg, bus.RelayReplyDone)
		seq := s.answeredDone(sessionID, msg.Header)
		if key, told := mpFrameGap(msg.Header); told {
			s.hearGap(sessionID, key)
		}
		taken := time.Now()
		s.took(sessionID, event, seq, taken)
		s.journal.receipt(mpReceipt{session: sessionID, event: event, at: taken, answer: mpFrameTaken, relay: relay})
	}
	if nth == 1 {
		close(split.first)
	}
}

func (s *mpNATSSession) answeredDone(sessionID string, header natsgo.Header) uint64 {
	streamID := header.Get(bus.RelayHeaderStreamID)
	seq, err := strconv.ParseUint(header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || streamID == "" {
		s.unexpected = append(s.unexpected, fmt.Sprintf("a frame to %s that names no stream position: %v", sessionID, header))
		return 0
	}
	if last, known := s.resumes[sessionID]; known && last.StreamID == streamID && *last.Seq > seq {
		return seq
	}
	s.resumes[sessionID] = listenerwire.SubscribeResume{StreamID: streamID, Seq: &seq}
	return seq
}

func (s *mpNATSSession) resumePoint(sessionID string) (listenerwire.SubscribeResume, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	point, known := s.resumes[sessionID]
	return point, known
}

func mpFrameGap(header natsgo.Header) (key *listenerwire.GapKey, told bool) {
	if header.Get(bus.RelayHeaderGap) != "true" {
		return nil, false
	}
	sequence, err := strconv.ParseUint(header.Get(bus.RelayHeaderGapStreamSeq), 10, 64)
	if err != nil {
		return nil, true
	}
	return &listenerwire.GapKey{StreamID: header.Get(bus.RelayHeaderGapStreamID), Sequence: sequence}, true
}

func (s *mpNATSSession) hearGap(sessionID string, key *listenerwire.GapKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	heard := listenerwire.GapKey{StreamID: "a notice with no key", Sequence: uint64(len(s.gaps[sessionID]))}
	if key != nil {
		heard = *key
	}
	if !slices.Contains(s.gaps[sessionID], heard) {
		s.gaps[sessionID] = append(s.gaps[sessionID], heard)
	}
}

func (s *mpNATSSession) gapsHeard(sessionID string) []listenerwire.GapKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.gaps[sessionID])
}

func mpRelayOf(reply, sessionID string) string {
	if index := strings.LastIndex(reply, "."+sessionID+"."); index >= 0 {
		return reply[:index]
	}
	return reply
}

func (s *mpNATSSession) beforeAnswer(sessionID string, f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before[sessionID] = f
}

func (s *mpNATSSession) withhold(sessionID string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	arrived := make(chan struct{})
	s.withheld[sessionID] = arrived
	return arrived
}

func (s *mpNATSSession) reply(msg *natsgo.Msg, word string) {
	if err := s.conn.Publish(msg.Reply, []byte(word)); err == nil {
		_ = s.conn.Flush()
	}
}

type mpFrameGate struct {
	arrived chan struct{}
	release chan struct{}
}

func (s *mpNATSSession) gate(sessionID string) (arrived <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := mpFrameGate{arrived: make(chan struct{}), release: make(chan struct{})}
	s.gates[sessionID] = g
	return g.arrived, sync.OnceFunc(func() { close(g.release) })
}

func (s *mpNATSSession) receiveThenGate(sessionID string) (arrived <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := mpFrameGate{arrived: make(chan struct{}), release: make(chan struct{})}
	s.receipts[sessionID] = g
	return g.arrived, sync.OnceFunc(func() { close(g.release) })
}

func (s *mpNATSSession) hold(sessionID string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	arrived := make(chan struct{})
	s.holds[sessionID] = arrived
	return arrived
}

func (s *mpNATSSession) fail(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing[sessionID] = true
}

func (s *mpNATSSession) accept(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failing, sessionID)
}

func (s *mpNATSSession) refuseRelayOf(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusingFirst[sessionID] = true
}

func (s *mpNATSSession) splitFrames(sessionID string) (first <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	split := &mpFrameSplit{first: make(chan struct{}), released: make(chan struct{})}
	s.splits[sessionID] = split
	var once sync.Once
	return split.first, func() { once.Do(func() { close(split.released) }) }
}

func (s *mpNATSSession) failures(sessionID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed[sessionID]
}

func (s *mpNATSSession) tookAll(messages []mpMessage) bool {
	counts := s.counts()
	for _, m := range messages {
		if counts[m.event] == 0 {
			return false
		}
	}
	return true
}

func (s *mpNATSSession) awaitAll(t *testing.T, messages []mpMessage, within time.Duration) {
	t.Helper()
	var missing []string
	if !testwait.Holds(within, 100*time.Millisecond, func() bool {
		counts := s.counts()
		missing = missing[:0]
		for _, m := range messages {
			if counts[m.event] == 0 {
				missing = append(missing, m.event+" to "+m.session)
			}
		}
		return len(missing) == 0
	}) {
		t.Fatalf("%d of %d messages never reached their session within %s: %v", len(missing), len(messages), within, missing)
	}
}

func (s *mpNATSSession) requireOnce(t *testing.T, messages []mpMessage) {
	t.Helper()
	if wrong := s.notOnce(messages); len(wrong) > 0 {
		t.Fatalf("%d of %d messages were not delivered exactly once: %v", len(wrong), len(messages), wrong)
	}
}

func (s *mpNATSSession) requireOnceFor(t *testing.T, messages []mpMessage, window time.Duration) {
	t.Helper()
	var wrong []string
	if testwait.Holds(window, 100*time.Millisecond, func() bool {
		wrong = s.notOnce(messages)
		return len(wrong) != 0
	}) {
		t.Fatalf("%d of %d messages were not delivered exactly once during the %s observation: %v", len(wrong), len(messages), window, wrong)
	}
}
func (s *mpNATSSession) requireAtMostTwice(t *testing.T, m mpMessage, why string) int {
	t.Helper()
	took := s.counts()[m.event]
	if took < 1 || took > 2 {
		t.Fatalf("%s to %s reached it %d times, want once, or twice as %s", m.event, m.session, took, why)
	}
	return took
}

func (s *mpNATSSession) requireKnown(t *testing.T, messages []mpMessage) {
	t.Helper()
	if wrong := s.unknown(messages); len(wrong) > 0 {
		t.Fatalf("a session was given an event id no message carried: %v", wrong)
	}
}

func (s *mpNATSSession) requireOrder(t *testing.T, messages []mpMessage) {
	t.Helper()
	want := map[string][]mpMessage{}
	for _, m := range messages {
		want[m.session] = append(want[m.session], m)
	}
	for sessionID, sent := range want {
		events := make([]string, len(sent))
		published := map[string]time.Time{}
		for index, m := range sent {
			events[index] = m.event
			published[m.event] = m.published
		}
		var got []string
		for _, event := range s.order(sessionID) {
			if slices.Contains(events, event) {
				got = append(got, event)
			}
		}
		if slices.Equal(got, events) {
			continue
		}
		describe := func(event string) string {
			at, _ := s.first(sessionID, event)
			return fmt.Sprintf("%s (published %s, taken %s after the session's first publish)", event,
				published[event].Sub(sent[0].published).Round(time.Millisecond), at.Sub(sent[0].published).Round(time.Millisecond))
		}
		for index := range min(len(got), len(events)) {
			if got[index] != events[index] {
				t.Fatalf("%s took %s before %s, out of the publish order; it took %v, want %v",
					sessionID, describe(got[index]), describe(events[index]), got, events)
			}
		}
		t.Fatalf("%s took its messages in the order %v, want the publish order %v", sessionID, got, events)
	}
}

func (s *mpNATSSession) requireWithin(t *testing.T, messages []mpMessage, bound time.Duration, since time.Time) {
	t.Helper()
	var late []string
	var slowest time.Duration
	for _, m := range messages {
		from := m.published
		if since.After(from) {
			from = since
		}
		at, ok := s.first(m.session, m.event)
		if !ok || at.Sub(from) > bound {
			late = append(late, fmt.Sprintf("%s to %s after %s", m.event, m.session, at.Sub(from).Round(time.Millisecond)))
		}
		slowest = max(slowest, at.Sub(from))
	}
	if len(late) > 0 {
		t.Fatalf("%d of %d messages reached their session later than %s: %v", len(late), len(messages), bound, late)
	}
	t.Logf("all %d messages reached their session within %s, the slowest after %s", len(messages), bound, slowest.Round(time.Millisecond))
}

type mpPublisher struct {
	t        *testing.T
	client   *bus.Client
	consumer string
	mark     string

	mu   sync.Mutex
	sent []mpMessage
}

func mpConnectPublisher(t *testing.T, natsURL string) *mpPublisher {
	t.Helper()
	client, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(client.Close)
	mpJournalOf(t).readsFrom(natsURL)
	return &mpPublisher{t: t, client: client, consumer: bus.ListenerDurable(mpMachine)}
}

type mpTarget struct {
	topic   string
	session string
}

func mpInbox(sessionID string) mpTarget {
	return mpTarget{topic: contracts.LegacyAgentSubject(sessionID), session: sessionID}
}

func (p *mpPublisher) publish(sessionID string) (mpMessage, error) {
	return p.publishOn(mpInbox(sessionID))
}

func (p *mpPublisher) publishOn(target mpTarget) (mpMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	event := fmt.Sprintf("evt-mp-%s%04d", p.mark, len(p.sent)+1)
	item := contracts.Envelope{
		EventID:        event,
		Source:         "agent",
		SourceEventID:  event,
		Topic:          target.topic,
		DedupeKey:      "multiprocess." + event,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "multiprocess message mp-event=" + event,
		TraceID:        "trace-" + event,
	}
	if err := p.client.Publish(item); err != nil {
		return mpMessage{}, fmt.Errorf("publish %s on %s for %s: %w", event, target.topic, target.session, err)
	}
	m := mpMessage{event: event, session: target.session, published: time.Now()}
	p.sent = append(p.sent, m)
	mpJournalOf(p.t).publish(m, target.topic)
	return m, nil
}

func (p *mpPublisher) mustPublish(t *testing.T, sessionID string) mpMessage {
	t.Helper()
	m, err := p.publish(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (p *mpPublisher) every(interval time.Duration, sessions ...string) (stop func()) {
	targets := make([]mpTarget, len(sessions))
	for index, sessionID := range sessions {
		targets[index] = mpInbox(sessionID)
	}
	return p.everyOn(interval, targets...)
}

func (p *mpPublisher) everyOn(interval time.Duration, targets ...mpTarget) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for index := 0; ; index++ {
			if _, err := p.publishOn(targets[index%len(targets)]); err != nil {
				p.t.Error(err)
				return
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	stop = sync.OnceFunc(func() {
		close(done)
		<-stopped
	})
	p.t.Cleanup(stop)
	return stop
}

func (p *mpPublisher) since(from time.Time) []mpMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	var messages []mpMessage
	for _, m := range p.sent {
		if !m.published.Before(from) {
			messages = append(messages, m)
		}
	}
	return messages
}

func (p *mpPublisher) all() []mpMessage {
	return p.since(time.Time{})
}

func (p *mpPublisher) awaitPublishedThrough(t *testing.T, end time.Time) {
	t.Helper()
	mpEventually(t, max(0, time.Until(end))+5*time.Second, "the publisher to keep sending through the fault window", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.sent) != 0 && !p.sent[len(p.sent)-1].published.Before(end)
	})
}

func (p *mpPublisher) quiesce(t *testing.T, serving *mpNATSSession, fault func()) time.Time {
	t.Helper()
	return p.pause(t, "every message published so far delivered and acknowledged, by the durable and by each session's own consumer", func(sent []mpMessage) bool {
		return serving.tookAll(sent) && p.ackPending() == 0 && p.sessionsSettled(sent)
	}, fault)
}

func (p *mpPublisher) betweenMessages(t *testing.T, serving *mpNATSSession, fault func()) time.Time {
	t.Helper()
	return p.pause(t, "every message published so far delivered, and acknowledged by each session's own consumer", func(sent []mpMessage) bool {
		return serving.tookAll(sent) && p.sessionsSettled(sent)
	}, fault)
}

func (p *mpPublisher) pause(t *testing.T, what string, settled func(sent []mpMessage) bool, fault func()) time.Time {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	sent := slices.Clone(p.sent)
	mpEventually(t, 30*time.Second, what, func() bool { return settled(sent) })
	at := time.Now()
	fault()
	return at
}

func (p *mpPublisher) sessionsSettled(sent []mpMessage) bool {
	return !slices.ContainsFunc(mpSessionsOf(sent), func(sessionID string) bool { return p.sessionAckPending(sessionID) != 0 })
}

func mpSessionsOf(messages []mpMessage) []string {
	var sessions []string
	for _, m := range messages {
		if m.session != "" && !slices.Contains(sessions, m.session) {
			sessions = append(sessions, m.session)
		}
	}
	return sessions
}

func (p *mpPublisher) ackPending() int {
	info, err := p.client.JS().ConsumerInfo(bus.Stream, p.consumer)
	if err != nil {
		return -1
	}
	return info.NumAckPending
}

func (p *mpPublisher) sessionAckPending(sessionID string) int {
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		return -1
	}
	info, err := p.client.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		return -1
	}
	return info.NumAckPending
}

type mpSessionsWatch struct {
	pod  *mpPod
	want []string
	halt func()

	mu    sync.Mutex
	polls []mpSessionsPoll
}

type mpSessionsPoll struct {
	at     time.Time
	ok     bool
	answer string
}

func mpWatchSessions(t *testing.T, pod *mpPod, want ...string) *mpSessionsWatch {
	t.Helper()
	w := &mpSessionsWatch{pod: pod, want: want}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(mpPoll)
		defer ticker.Stop()
		for {
			w.poll()
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	w.halt = sync.OnceFunc(func() {
		close(done)
		<-stopped
	})
	t.Cleanup(w.halt)
	return w
}

func (w *mpSessionsWatch) poll() {
	at := time.Now()
	answer := w.pod.call(http.MethodGet, "/v1/sessions", "")
	ok := answer.err == nil && answer.status == http.StatusOK
	if ok {
		var listed []struct {
			SessionID string `json:"session_id"`
		}
		ok = json.Unmarshal([]byte(answer.body), &listed) == nil
		for _, sessionID := range w.want {
			ok = ok && slices.ContainsFunc(listed, func(s struct {
				SessionID string `json:"session_id"`
			}) bool {
				return s.SessionID == sessionID
			})
		}
	}
	summary := fmt.Sprintf("%d %s", answer.status, mpTail(answer.body, 1))
	if answer.err != nil {
		summary = answer.err.Error()
	}
	w.mu.Lock()
	w.polls = append(w.polls, mpSessionsPoll{at: at, ok: ok, answer: summary})
	w.mu.Unlock()
}

func (w *mpSessionsWatch) requireServed(t *testing.T, takeover time.Time) {
	t.Helper()
	served := takeover.Add(10 * time.Second)
	mpEventually(t, time.Until(served)+15*time.Second, "GET /v1/sessions polls past 10 s after the take-over", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.polls) > 0 && w.polls[len(w.polls)-1].at.After(served.Add(time.Second))
	})
	w.halt()
	w.mu.Lock()
	defer w.mu.Unlock()
	firstOK := time.Time{}
	after := 0
	for _, poll := range w.polls {
		if poll.at.Before(takeover) {
			continue
		}
		if poll.ok && firstOK.IsZero() {
			firstOK = poll.at
		}
		if !poll.at.Before(served) {
			after++
			if !poll.ok {
				t.Fatalf("GET /v1/sessions on %s %s after the take-over: %s, want 200 listing %v", w.pod.instance, poll.at.Sub(takeover).Round(time.Millisecond), poll.answer, w.want)
			}
		}
	}
	if firstOK.IsZero() || firstOK.After(served) {
		t.Fatalf("GET /v1/sessions on %s listed %v first at %v after the take-over, want within 10 s", w.pod.instance, w.want, firstOK.Sub(takeover))
	}
	if after == 0 {
		t.Fatalf("GET /v1/sessions on %s was not polled past 10 s after the take-over", w.pod.instance)
	}
	t.Logf("GET /v1/sessions on %s: listed %v %s after the take-over, and in all %d polls from 10 s on", w.pod.instance, w.want, firstOK.Sub(takeover).Round(time.Millisecond), after)
}

func mpTail(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

const (
	mpFrameTaken      = "done"
	mpFrameHeld       = "held"
	mpFrameRefused    = "nak"
	mpFrameUnexpected = "unexpected"
)

const mpJournalScanCap = 2000

const (
	mpJournalPodLines    = 20
	mpJournalPodMessages = 10
)

type mpPublication struct {
	message mpMessage
	topic   string
}

type mpReceipt struct {
	session string
	event   string
	at      time.Time
	answer  string
	relay   string
}

type mpJournal struct {
	started time.Time

	mu        sync.Mutex
	published []mpPublication
	receipts  []mpReceipt
	pods      []*mpPod
	natsURL   string
}

var mpJournals sync.Map

func mpJournalOf(t *testing.T) *mpJournal {
	if held, ok := mpJournals.Load(t); ok {
		return held.(*mpJournal)
	}
	held, loaded := mpJournals.LoadOrStore(t, &mpJournal{started: time.Now()})
	journal := held.(*mpJournal)
	if !loaded {
		t.Cleanup(func() { mpJournals.Delete(t) })
		t.Cleanup(func() {
			if t.Failed() {
				journal.dump(t)
			}
		})
	}
	return journal
}

func (j *mpJournal) publish(m mpMessage, topic string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.published = append(j.published, mpPublication{message: m, topic: topic})
}

func (j *mpJournal) receipt(r mpReceipt) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.receipts = append(j.receipts, r)
}

func (j *mpJournal) pod(p *mpPod) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pods = append(j.pods, p)
}

func (j *mpJournal) readsFrom(natsURL string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.natsURL = natsURL
}

func (j *mpJournal) into(at time.Time) string {
	return "+" + at.Sub(j.started).Round(time.Millisecond).String()
}

func (j *mpJournal) dump(t *testing.T) {
	j.mu.Lock()
	published := slices.Clone(j.published)
	receipts := slices.Clone(j.receipts)
	pods := slices.Clone(j.pods)
	natsURL := j.natsURL
	j.mu.Unlock()
	if len(published) == 0 && len(receipts) == 0 {
		return
	}
	took := map[string][]mpReceipt{}
	for _, receipt := range receipts {
		took[receipt.event] = append(took[receipt.event], receipt)
	}
	var inQuestion []mpPublication
	for _, publication := range published {
		taken := 0
		for _, receipt := range took[publication.message.event] {
			if receipt.answer == mpFrameTaken {
				taken++
			}
		}
		if taken != 1 {
			inQuestion = append(inQuestion, publication)
		}
	}
	stored, durable := mpStreamReads(natsURL)
	var report strings.Builder
	fmt.Fprintf(&report, "the row's delivery journal: %d messages published, %d frames at their sessions, %d messages a session did not take exactly once\n  the machine's durable: %s",
		len(published), len(receipts), len(inQuestion), durable)
	for _, publication := range published {
		event := publication.message.event
		fmt.Fprintf(&report, "\n  %s to %s: published %s on %s, %s; %s",
			event, publication.message.session, j.into(publication.message.published), publication.topic,
			mpStoredAs(stored, event), j.answers(took[event]))
	}
	known := map[string]bool{}
	for _, publication := range published {
		known[publication.message.event] = true
	}
	for _, receipt := range receipts {
		if !known[receipt.event] {
			fmt.Fprintf(&report, "\n  a frame to %s for %q, which the row published nothing for: %s (%s)",
				receipt.session, receipt.event, j.into(receipt.at), receipt.answer)
		}
	}
	for index, publication := range inQuestion {
		if index == mpJournalPodMessages {
			fmt.Fprintf(&report, "\n  and %d more messages the port did not take exactly once, whose lines are not quoted", len(inQuestion)-index)
			break
		}
		event := publication.message.event
		fmt.Fprintf(&report, "\n  what the pods logged for %s:", event)
		for _, pod := range pods {
			lines := mpLinesNaming(pod.Output.String(), event)
			if len(lines) == 0 {
				fmt.Fprintf(&report, "\n    %s logged no line that names it", pod.instance)
				continue
			}
			for _, line := range lines {
				fmt.Fprintf(&report, "\n    %s: %s", pod.instance, line)
			}
		}
	}
	t.Log(report.String())
}

func (j *mpJournal) answers(receipts []mpReceipt) string {
	if len(receipts) == 0 {
		return "no session saw a frame for it"
	}
	answers := make([]string, len(receipts))
	for index, receipt := range receipts {
		answers[index] = fmt.Sprintf("answered %s (%s)", j.into(receipt.at), receipt.answer)
	}
	return strings.Join(answers, ", ")
}

func mpStoredAs(stored map[string]uint64, event string) string {
	if seq, ok := stored[event]; ok {
		return fmt.Sprintf("stored at stream sequence %d", seq)
	}
	if stored == nil {
		return "the stream was not read"
	}
	return "no sequence of the stream holds it"
}

func mpLinesNaming(output, event string) []string {
	var named []string
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.Contains(line, event) {
			continue
		}
		if len(named) == mpJournalPodLines {
			named = append(named, "... and more lines name it")
			break
		}
		named = append(named, line)
	}
	return named
}

func mpStreamReads(natsURL string) (map[string]uint64, string) {
	if natsURL == "" {
		return nil, "not read: the row connected no publisher"
	}
	server, err := url.Parse(natsURL)
	if err != nil {
		return nil, fmt.Sprintf("not read: parse %s: %v", natsURL, err)
	}
	probe, err := net.DialTimeout("tcp", server.Host, time.Second)
	if err != nil {
		return nil, fmt.Sprintf("not read: %s did not answer: %v", server.Host, err)
	}
	_ = probe.Close()
	client, err := bus.Connect([]string{natsURL})
	if err != nil {
		return nil, fmt.Sprintf("not read: connect %s: %v", natsURL, err)
	}
	defer client.Close()
	consumer := bus.ListenerDurable(mpMachine)
	state := ""
	if info, err := client.JS().ConsumerInfo(bus.Stream, consumer); err != nil {
		state = fmt.Sprintf("%s: %v", consumer, err)
	} else {
		state = fmt.Sprintf("%s: delivered to stream sequence %d, ack floor %d, %d unacknowledged, %d redelivered, %d waiting",
			consumer, info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.NumRedelivered, info.NumPending)
	}
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		return nil, state + fmt.Sprintf("; the stream was not read: %v", err)
	}
	events := map[string]uint64{}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && seq < info.State.FirstSeq+mpJournalScanCap; seq++ {
		raw, err := client.JS().GetMsg(bus.Stream, seq)
		if err != nil {
			continue
		}
		var item contracts.Envelope
		if json.Unmarshal(raw.Data, &item) == nil && item.EventID != "" {
			events[item.EventID] = seq
		}
	}
	return events, state
}
