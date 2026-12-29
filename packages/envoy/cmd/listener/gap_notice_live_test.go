package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type pacedBeat struct {
	t             *testing.T
	ctx           context.Context
	mu            sync.Mutex
	beats         map[string]pacedRegistration
	noGap         map[string]bool
	registrations chan pacedRegistrationRequest
	done          chan struct{}
	end           func()
}

type pacedRegistration struct {
	port int
	body string
}

type pacedRegistrationRequest struct {
	sessionID    string
	registration pacedRegistration
	result       chan pacedRegistrationResult
}

type pacedRegistrationResult struct {
	answer subscribeAnswer
	err    error
}

func startPacedBeat(t *testing.T, period time.Duration) *pacedBeat {
	t.Helper()
	ctx, stop := context.WithCancel(testwait.Context(t))
	b := &pacedBeat{
		t: t, ctx: ctx, beats: map[string]pacedRegistration{}, noGap: map[string]bool{},
		registrations: make(chan pacedRegistrationRequest), done: make(chan struct{}),
	}
	var endOnce sync.Once
	b.end = func() {
		endOnce.Do(func() {
			stop()
			testwait.Receive(t, "the paced heartbeats to end", b.done)
		})
	}
	client := newListenerTestHTTPClient(t)
	go func() {
		defer close(b.done)
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case request := <-b.registrations:
				b.mu.Lock()
				response, err := beatRegistration(ctx, client, request.registration.port, request.registration.body)
				var answer subscribeAnswer
				var status int
				var raw []byte
				if err == nil {
					status = response.StatusCode
					raw, err = io.ReadAll(response.Body)
					closeErr := response.Body.Close()
					if err == nil {
						err = closeErr
					}
				}
				if err == nil {
					answer, err = decodeRegistrationAnswer(status, raw)
				}
				if err == nil {
					err = ctx.Err()
				}
				if err == nil {
					b.beats[request.sessionID] = request.registration
				}
				b.mu.Unlock()
				request.result <- pacedRegistrationResult{answer: answer, err: err}
				continue
			case <-ticker.C:
			}
			b.mu.Lock()
			for sessionID, beat := range b.beats {
				answer, err := beatRegistration(ctx, client, beat.port, beat.body)
				var status int
				var raw []byte
				if err == nil {
					status = answer.StatusCode
					raw, err = io.ReadAll(answer.Body)
					_ = answer.Body.Close()
				}
				if ctx.Err() != nil {
					continue
				}
				if err != nil || status != http.StatusOK {
					t.Errorf("a heartbeat of %s to port %d answered %d: %v", sessionID, beat.port, status, err)
					continue
				}
				if b.noGap[sessionID] {
					checkBeatNoGap(t, sessionID, beat.port, raw)
				}
			}
			b.mu.Unlock()
		}
	}()
	t.Cleanup(b.end)
	return b
}

func (b *pacedBeat) endFirst() {
	b.t.Cleanup(b.end)
}

func (b *pacedBeat) submit(t *testing.T, sessionID string, port int, body string) <-chan pacedRegistrationResult {
	t.Helper()
	b.endFirst()
	result := make(chan pacedRegistrationResult, 1)
	request := pacedRegistrationRequest{sessionID: sessionID, registration: pacedRegistration{port: port, body: body}, result: result}
	select {
	case b.registrations <- request:
	case <-b.ctx.Done():
		result <- pacedRegistrationResult{err: b.ctx.Err()}
	}
	return result
}

func (b *pacedBeat) register(t *testing.T, sessionID string, port int, body string) subscribeAnswer {
	t.Helper()
	result := b.submit(t, sessionID, port, body)
	var got pacedRegistrationResult
	select {
	case got = <-result:
	case <-b.ctx.Done():
		got.err = b.ctx.Err()
	}
	if got.err != nil {
		t.Fatalf("the registration %s to port %d failed: %v", body, port, got.err)
	}
	return got.answer
}

func TestAPacedBeatRefreshesBeforeItsRegistrationAnswerIsConsumed(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_paced_enrollment"
	body := consumerResumeRegistration(sessionID, "epoch-1", "paced-stream", 7)
	first := fmt.Sprintf(`{"session_id":%q,"machine_id":"paced-listener","dir":"","topics":[%q],"updated_at":1766707200000,"delivery":{"mode":"consumer","subject":%q,"stream_id":"paced-stream","gap":true,"consumer_start":8},"subagent_direct":true}`,
		sessionID, contracts.LegacyAgentSubject(sessionID), bus.DeliverSubject(sessionID))
	refreshed := make(chan struct{})
	var requests atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil || string(raw) != body {
			t.Errorf("registration body = %s, error = %v, want %s", raw, err, body)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/interests/subscribe" {
			t.Errorf("registration route = %s %s, want POST /v1/interests/subscribe", r.Method, r.URL.Path)
		}
		answer := first
		count := requests.Add(1)
		if count > 1 {
			answer = strings.Replace(first, `"gap":true`, `"gap":false`, 1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
		if count == 3 {
			close(refreshed)
		}
	}))
	t.Cleanup(listener.Close)
	beat := startPacedBeat(t, 10*time.Millisecond)
	beat.expectNoGap(sessionID)
	result := beat.submit(t, sessionID, listener.Listener.Addr().(*net.TCPAddr).Port, body)
	testwait.Receive(t, "two heartbeats before the explicit registration answer is consumed", refreshed)
	beat.drop(sessionID)
	got := testwait.Receive(t, "the original explicit registration answer", result)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.answer.raw != first || got.answer.Delivery == nil || got.answer.Delivery.Gap == nil || !*got.answer.Delivery.Gap {
		t.Fatalf("explicit registration answer = %+v, want the original gap response %s", got.answer, first)
	}
}

func TestAPacedBeatDoesNotEnrollARejectedOrMalformedRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"rejected", http.StatusServiceUnavailable, `{"error":"session consumer unavailable","reason":"consumer_error"}`},
		{"invalid JSON", http.StatusOK, `{"delivery":`},
		{"missing delivery", http.StatusOK, `{"session_id":"ses_paced_refused","topics":[]}`},
		{"missing gap", http.StatusOK, `{"delivery":{"mode":"consumer","stream_id":"paced-stream"}}`},
		{"invalid gap", http.StatusOK, `{"delivery":{"mode":"consumer","gap":"true"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(listener.Close)
			beat := startPacedBeat(t, 10*time.Millisecond)
			const sessionID = "ses_paced_refused"
			result := beat.submit(t, sessionID, listener.Listener.Addr().(*net.TCPAddr).Port, consumerRegistration(sessionID, "epoch-1"))
			if got := testwait.Receive(t, "the failed registration observation", result); got.err == nil {
				t.Fatalf("registration answered %+v without an error, want refusal of %s", got.answer, tc.body)
			}
			beat.mu.Lock()
			_, enrolled := beat.beats[sessionID]
			beat.mu.Unlock()
			if enrolled {
				t.Fatal("the failed registration was enrolled for heartbeats")
			}
		})
	}
}

func TestAPacedBeatCancelsAnActiveRegistrationAndRejectsSubmissionAfterItEnds(t *testing.T) {
	t.Parallel()
	started, canceled := make(chan struct{}), make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"delivery":`)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	t.Cleanup(listener.Close)
	beat := startPacedBeat(t, 10*time.Millisecond)
	const sessionID = "ses_paced_canceled"
	port := listener.Listener.Addr().(*net.TCPAddr).Port
	body := consumerRegistration(sessionID, "epoch-1")
	result := beat.submit(t, sessionID, port, body)
	testwait.Receive(t, "the explicit registration response body to start", started)
	beat.end()
	testwait.Receive(t, "the active registration request to be canceled", canceled)
	if got := testwait.Receive(t, "the canceled registration observation", result); got.err == nil {
		t.Fatalf("canceled registration answered %+v without an error", got.answer)
	}
	result = beat.submit(t, sessionID, port, body)
	if got := testwait.Receive(t, "a submission after the worker ends to fail", result); got.err == nil {
		t.Fatalf("registration submitted after shutdown answered %+v without an error", got.answer)
	}
}

func TestAPacedBeatEndsBeforeTheStopOfAListenerStartedAfterIt(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_paced_beat"
	registration := consumerRegistration(sessionID, "epoch-1")
	for _, tc := range []struct {
		name string
		turn func(beat *pacedBeat, earlier, later int)
	}{
		{"a session set to it", func(beat *pacedBeat, _, later int) { beat.set(sessionID, later, registration) }},
		{"a session registered with it", func(beat *pacedBeat, _, later int) { beat.register(beat.t, sessionID, later, registration) }},
		{"a session moved to it", func(beat *pacedBeat, earlier, later int) { beat.move(earlier, later) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			earlier := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			t.Cleanup(earlier.Close)
			beat := startPacedBeat(t, 10*time.Millisecond)
			beat.set(sessionID, earlier.Listener.Addr().(*net.TCPAddr).Port, registration)
			stopping, secondRefused := make(chan struct{}), make(chan struct{})
			answered := make(chan struct{}, 1)
			var refusals atomic.Int32
			later := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-stopping:
					if refusals.Add(1) == 2 {
						close(secondRefused)
					}
					http.Error(w, "the listener is stopping", http.StatusServiceUnavailable)
				default:
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"session_id":%q,"machine_id":"paced-listener","dir":"","topics":[%q],"updated_at":1766707200000,"delivery":{"mode":"consumer","subject":%q,"stream_id":"paced-stream","gap":false,"consumer_start":1},"subagent_direct":true}`,
						sessionID, contracts.LegacyAgentSubject(sessionID), bus.DeliverSubject(sessionID))
					select {
					case answered <- struct{}{}:
					default:
					}
				}
			}))
			t.Cleanup(func() {
				close(stopping)
				select {
				case <-secondRefused:
				case <-beat.done:
				}
				later.Close()
			})
			tc.turn(beat, earlier.Listener.Addr().(*net.TCPAddr).Port, later.Listener.Addr().(*net.TCPAddr).Port)
			testwait.Receive(t, "the paced beat's first answered post to the later listener", answered)
		})
	}
}

func (b *pacedBeat) set(sessionID string, port int, body string) {
	b.endFirst()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.beats[sessionID] = pacedRegistration{port: port, body: body}
}

func (b *pacedBeat) move(from, to int) {
	b.endFirst()
	b.mu.Lock()
	defer b.mu.Unlock()
	for sessionID, beat := range b.beats {
		if beat.port == from {
			b.beats[sessionID] = pacedRegistration{port: to, body: beat.body}
		}
	}
}

func (b *pacedBeat) expectNoGap(sessionID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noGap[sessionID] = true
}

func (b *pacedBeat) drop(sessionIDs ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, sessionID := range sessionIDs {
		delete(b.beats, sessionID)
		delete(b.noGap, sessionID)
	}
}

func checkBeatNoGap(t *testing.T, sessionID string, port int, raw []byte) {
	t.Helper()
	answer, err := decodeRegistrationAnswer(http.StatusOK, raw)
	if err != nil {
		t.Errorf("a heartbeat of %s to port %d %v", sessionID, port, err)
		return
	}
	if *answer.Delivery.Gap {
		t.Errorf("a heartbeat of %s to port %d answered delivery.gap true, want false: %s", sessionID, port, raw)
	}
}

func registerAnswer(t *testing.T, port int, body string) subscribeAnswer {
	t.Helper()
	status, raw := callListener(t, port, http.MethodPost, "/v1/interests/subscribe", body)
	answer, err := decodeRegistrationAnswer(status, []byte(raw))
	if err != nil {
		t.Fatalf("the registration %s %v", body, err)
	}
	return answer
}

func decodeRegistrationAnswer(status int, raw []byte) (subscribeAnswer, error) {
	answer := subscribeAnswer{raw: string(raw)}
	if status != http.StatusOK {
		return answer, fmt.Errorf("answered HTTP %d: %s", status, raw)
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return answer, fmt.Errorf("answered invalid JSON %s: %w", raw, err)
	}
	if answer.Delivery == nil || answer.Delivery.Gap == nil {
		return answer, fmt.Errorf("answered %s with no delivery gap", raw)
	}
	return answer, nil
}

func storeFor(t *testing.T, publisher *bus.Client, subject, text string) uint64 {
	t.Helper()
	ack, err := publisher.JS().Publish(subject, marshalListenerEnvelope(t, newEnvelope("agent", subject, text)), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store %q on %s: %v", text, subject, err)
	}
	return ack.Sequence
}

func streamFirstSeq(t *testing.T, publisher *bus.Client) uint64 {
	t.Helper()
	info, err := publisher.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.FirstSeq
}

func stepPresence(t *testing.T, control *listenertest.Control) {
	t.Helper()
	clock := control.Clock(t)
	if len(clock.Armed) == 0 {
		t.Fatalf("the listener's controlled clock has no timer armed for the presence observer: %+v", clock)
	}
	due := slices.MinFunc(clock.Armed, func(a, b time.Time) int { return a.Compare(b) })
	control.SetClock(t, due)
	next := due.Add(presenceInterval)
	testwait.Until(t, "the presence observer to finish the cycle due at "+due.String(), func() ([]time.Time, bool) {
		armed := control.Clock(t).Armed
		return armed, slices.ContainsFunc(armed, next.Equal)
	})
}

const gapRecordAge = 15 * time.Second

func provisionRecordAge(t *testing.T, uri string, age time.Duration) {
	t.Helper()
	listenertest.Provision(t, uri, nil)
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_" + bus.SessionBucket)
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	info.Config.MaxAge, info.Config.Duplicates = age, min(info.Config.Duplicates, age)
	testnats.UpdateStream(t, js, info.Config)
}

const gapCompleted = 2

const gapBystander = "ses_gap_bystander"

type gapCase struct {
	name          string
	id            string
	resume        bool
	answer, frame bool
	count         float64

	standIn       *listenertest.StandIn
	wrote, setup  uint64
	kept, removed []string
}

func (c *gapCase) body(streamID string) string {
	if c.resume {
		return consumerResumeRegistration(c.id, "epoch-1", streamID, c.wrote)
	}
	return consumerRegistration(c.id, "epoch-1")
}

func (c *gapCase) owe(t *testing.T, publisher *bus.Client, label string, kept bool) uint64 {
	t.Helper()
	text := label + " owed to " + c.id
	if kept {
		c.kept = append(c.kept, text)
	} else {
		c.removed = append(c.removed, text)
	}
	return storeFor(t, publisher, contracts.LegacyAgentSubject(c.id), text)
}

func (c *gapCase) next(t *testing.T) listenertest.Frame {
	t.Helper()
	frame := c.standIn.Next(t)
	for _, text := range c.removed {
		if strings.Contains(string(frame.Msg.Data), text) {
			t.Errorf("%s: the session was sent %q, which the row removed from the stream", c.name, text)
		}
	}
	return frame
}

func (c *gapCase) comesBack(t *testing.T, listener *listenertest.Listener, uri, streamID string, beat *pacedBeat) {
	t.Helper()
	c.standIn.Close()
	c.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), c.id, listenertest.Done)
	gaps := processSeries(t, listener, outcomeSeries(outcomeGap))
	sent := processSeries(t, listener, outcomeSeries(outcomeSent))
	body := c.body(streamID)
	answer := beat.register(t, c.id, listener.Port, body)
	if *answer.Delivery.Gap != c.answer {
		t.Errorf("%s: the answer to %s's registration carries delivery.gap %t, want %t: %s", c.name, c.id, *answer.Delivery.Gap, c.answer, answer.raw)
	}
	for i, text := range c.kept {
		frame := c.next(t)
		if !strings.Contains(string(frame.Msg.Data), text) {
			t.Errorf("%s: frame %d of %s carries %s, want %q", c.name, i+1, c.id, frame.Msg.Data, text)
		}
		if mark := frame.Msg.Header.Get(bus.RelayHeaderGap) == "true"; i == 0 && mark != c.frame {
			t.Errorf("%s: the first frame %s's relay sent after the registration carries Envoy-Gap %q, want a gap %t", c.name, c.id, frame.Msg.Header.Get(bus.RelayHeaderGap), c.frame)
		}
	}
	waitProcessSeries(t, listener, outcomeSeries(outcomeSent), sent+float64(len(c.kept)))
	if got := processSeries(t, listener, outcomeSeries(outcomeGap)) - gaps; got != c.count {
		t.Errorf("%s: %s's registration and its first frame counted %g gaps, want %g", c.name, c.id, got, c.count)
	}
}

func (c *gapCase) awaitFloor(t *testing.T, publisher *bus.Client, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s's consumer to report its floor at %d", c.id, floor), func() (uint64, bool) {
		got := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream
		return got, got == floor
	})
}

func gapSetUp(t *testing.T, listener *listenertest.Listener, uri string, publisher *bus.Client, beat *pacedBeat, cases ...*gapCase) string {
	t.Helper()
	var streamID string
	for _, c := range cases {
		c.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), c.id, listenertest.Done)
		body := consumerRegistration(c.id, "epoch-1")
		streamID = beat.register(t, c.id, listener.Port, body).Delivery.StreamID
	}
	for _, c := range cases {
		for i := range gapCompleted {
			text := fmt.Sprintf("completed %d of %s", i+1, c.id)
			seq := storeFor(t, publisher, contracts.LegacyAgentSubject(c.id), text)
			if c.setup == 0 {
				c.setup = seq
			}
			c.wrote = seq
			if frame := c.standIn.Next(t); !strings.Contains(string(frame.Msg.Data), text) {
				t.Fatalf("UNKNOWN: %s was sent %s, want %q", c.id, frame.Msg.Data, text)
			}
		}
	}
	for _, c := range cases {
		testwait.Until(t, c.id+"'s consumer to acknowledge what it completed", func() (uint64, bool) {
			floor := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream
			return floor, floor >= c.wrote
		})
	}
	return streamID
}

func gapAway(t *testing.T, control *listenertest.Control, publisher *bus.Client, beat *pacedBeat, cases ...*gapCase) {
	t.Helper()
	away := control.Seq(t)
	for _, c := range cases {
		beat.drop(c.id)
		c.standIn.Close()
	}
	for _, c := range cases {
		control.Await(t, away, c.id+"'s relay to end as its record lapses", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventRunExit && event.SessionID == c.id && event.Reason == relayCancelSessionGone.String()
		})
		sessionConsumerInfo(t, publisher, c.id)
	}
}

func startGapListener(t *testing.T) (string, *listenertest.Listener, *bus.Client, *pacedBeat) {
	t.Helper()
	_, uri := testnats.Start(t)
	provisionRecordAge(t, uri, gapRecordAge)
	listener := startMoveListener(t, uri, "gap-notices", false,
		bus.SessionMaxAgeEnvVar+"="+gapRecordAge.String(),
		"ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL="+reapWiringSweepInterval(t).String())
	return uri, listener, connectPublisher(t, uri), startPacedBeat(t, gapRecordAge/5)
}

func gapPresenceCycle(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	stepPresence(t, listener.Control)
	if removed := processSeries(t, listener, expirySeries(expiryStreamRemoved)); removed != 0 {
		t.Errorf("the removed messages counted %g stream_removed expiries, want none", removed)
	}
}

// G1, G2, G4 and G6 run on one listener of the observation build and one NATS server, each case
// with a session of its own. Each session completes two messages, so its consumer's floor is above
// 0, then its heartbeats stop and its record lapses out of the short-lived bucket while the
// listener runs: the relay ends (session_gone) and the consumer stays. The messages then owed are
// stored among messages on another subject, laid out so:
//
//	G1 a1, G2 b1, G6 f1, f2 | G1 a2, G2 b2, G4 d1, d2, d3
//	purged up to P          | kept, but G4's d2, deleted alone
//
// G4 deletes d2 and comes back first, while the stream still holds its resume point. A purge up
// to P then stores every consumer's floor at the stream's first sequence less 1, and G1, G2 and
// G6 come back. A session that comes back beats again, so its record, and the resume point that
// the record says it was told, outlive the reads of its case. G4 beats no more once its case is
// read, since the purge puts the resume point its heartbeats carry behind the stream's first
// sequence.
//
// Each case records its answer's delivery.gap, its first frame's Envoy-Gap and the gap count's
// growth apart; then one presence cycle runs on the controlled clock, and no removed message
// counts a stream_removed expiry.
func TestEachGapNoticeIsCountedFromTheEvidenceTheListenerHasForAPurgeAndAnInteriorDeletion(t *testing.T) {
	t.Parallel()
	uri, listener, publisher, beat := startGapListener(t)
	g1 := &gapCase{name: "G1, a purged prefix and a resume point", id: "ses_gap_g1", resume: true, answer: true, count: 1}
	g2 := &gapCase{name: "G2, a purged prefix and no resume point", id: "ses_gap_g2"}
	g4 := &gapCase{name: "G4, an unframed interior deletion", id: "ses_gap_g4", resume: true}
	g6 := &gapCase{name: "G6, one notice for one resume point", id: "ses_gap_g6", resume: true, answer: true, count: 1}
	bystander := contracts.LegacyAgentSubject(gapBystander)

	streamID := gapSetUp(t, listener, uri, publisher, beat, g1, g2, g4, g6)
	gapAway(t, listener.Control, publisher, beat, g1, g2, g4, g6)
	g1.owe(t, publisher, "a1", false)
	storeFor(t, publisher, bystander, "bystander 1")
	g2.owe(t, publisher, "b1", false)
	g6.owe(t, publisher, "f1", false)
	storeFor(t, publisher, bystander, "bystander 2")
	g6.owe(t, publisher, "f2", false)
	purgeTo := g1.owe(t, publisher, "a2", true)
	storeFor(t, publisher, bystander, "bystander 3")
	g2.owe(t, publisher, "b2", true)
	g4.owe(t, publisher, "d1", true)
	interior := g4.owe(t, publisher, "d2", false)
	g4.owe(t, publisher, "d3", true)
	storeFor(t, publisher, bystander, "bystander 4")

	if err := publisher.JS().DeleteMsg(bus.Stream, interior, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete d2 at %d: %v", interior, err)
	}
	if first := streamFirstSeq(t, publisher); g4.wrote+1 < first {
		t.Fatalf("UNKNOWN: the stream's first sequence is %d, past G4's resume point %d", first, g4.wrote)
	}
	g4.comesBack(t, listener, uri, streamID, beat)
	beat.drop(g4.id)

	js, err := jetstream.New(publisher.Conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSequence(purgeTo)); err != nil {
		t.Fatalf("purge the stream up to %d: %v", purgeTo, err)
	}
	if first := streamFirstSeq(t, publisher); first != purgeTo {
		t.Fatalf("UNKNOWN: after the purge up to %d the stream's first sequence is %d", purgeTo, first)
	}
	for _, c := range []*gapCase{g1, g2, g6} {
		c.awaitFloor(t, publisher, purgeTo-1)
	}
	g1.comesBack(t, listener, uri, streamID, beat)
	g2.comesBack(t, listener, uri, streamID, beat)
	g6Gaps := processSeries(t, listener, outcomeSeries(outcomeGap))
	beat.expectNoGap(g6.id)
	g6.comesBack(t, listener, uri, streamID, beat)
	g6.answer, g6.count = false, 0
	g6.comesBack(t, listener, uri, streamID, beat)

	gapPresenceCycle(t, listener)
	beat.drop(g6.id)
	if got := processSeries(t, listener, outcomeSeries(outcomeGap)) - g6Gaps; got != 1 {
		t.Errorf("%s: %s's registrations counted %g gaps in total, want 1", g6.name, g6.id, got)
	}
	if frames := g6.standIn.Frames(); frames != 0 {
		t.Errorf("G6's session was sent %d frames, want none: the purge removed every message owed to it", frames)
	}
}

// G3 and G5 run on one listener of the observation build and one NATS server that no purge
// reaches, each case with a session of its own. Each session completes two messages, so its
// consumer's floor is above 0, then its heartbeats stop and its record lapses out of the
// short-lived bucket while the listener runs: the relay ends (session_gone) and the consumer
// stays. Then c1 and e1 are stored among messages on another subject, then c2 and e2.
// DeleteMsg removes every sequence from the stream's first through e1, their completed messages
// among them, fewer than 50 beyond the floor each consumer reports (so the server's own
// correction of a floor 50 behind does not apply), which leaves each floor below the stream's
// first sequence less 1; then G3 and G5 come back and beat again.
//
// Each case records its answer's delivery.gap, its first frame's Envoy-Gap and the gap count's
// growth apart; then one presence cycle runs on the controlled clock, and no removed message
// counts a stream_removed expiry.
func TestEachGapNoticeIsCountedFromTheEvidenceTheListenerHasForDeletesPastTheFloor(t *testing.T) {
	t.Parallel()
	uri, listener, publisher, beat := startGapListener(t)
	g3 := &gapCase{name: "G3, deletes and no resume point", id: "ses_gap_g3", frame: true, count: 1}
	g5 := &gapCase{name: "G5, deletes and a resume point", id: "ses_gap_g5", resume: true, answer: true, frame: true, count: 1}
	bystander := contracts.LegacyAgentSubject(gapBystander)

	streamID := gapSetUp(t, listener, uri, publisher, beat, g3, g5)
	gapAway(t, listener.Control, publisher, beat, g3, g5)
	g3.owe(t, publisher, "c1", false)
	storeFor(t, publisher, bystander, "bystander 5")
	deleteThrough := g5.owe(t, publisher, "e1", false)
	g3.owe(t, publisher, "c2", true)
	g5.owe(t, publisher, "e2", true)
	storeFor(t, publisher, bystander, "bystander 6")

	from := streamFirstSeq(t, publisher)
	for _, c := range []*gapCase{g3, g5} {
		floor := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream
		if from > c.setup || floor < c.wrote || deleteThrough-floor >= 50 {
			t.Fatalf("UNKNOWN: the deletes from %d through %d must take %s's completed messages from %d and stay fewer than 50 beyond its floor %d", from, deleteThrough, c.id, c.setup, floor)
		}
	}
	for seq := from; seq <= deleteThrough; seq++ {
		if err := publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete the message at %d: %v", seq, err)
		}
	}
	first := streamFirstSeq(t, publisher)
	for _, c := range []*gapCase{g3, g5} {
		if floor := sessionConsumerInfo(t, publisher, c.id).AckFloor.Stream; floor+1 >= first {
			t.Fatalf("UNKNOWN: after the deletes %s's consumer reports its floor at %d, not below the stream's first sequence %d less 1", c.id, floor, first)
		}
	}
	g3.comesBack(t, listener, uri, streamID, beat)
	g5.comesBack(t, listener, uri, streamID, beat)

	gapPresenceCycle(t, listener)
}
