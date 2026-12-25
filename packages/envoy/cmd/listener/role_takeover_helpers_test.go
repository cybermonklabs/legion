package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func postRoleClaim(handler http.Handler, sessionID, role, instance string, soft bool) *httptest.ResponseRecorder {
	fields := map[string]any{"session_id": sessionID, "role": role}
	if soft {
		fields["soft"] = true
	}
	if instance != "" {
		fields["client_instance_id"] = instance
	}
	body, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, postJSON("/v1/roles/set", string(body)))
	return recorder
}

func grantRoleClaim(t testing.TB, handler http.Handler, sessionID, role, instance string, soft bool) {
	t.Helper()
	if recorder := postRoleClaim(handler, sessionID, role, instance, soft); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s (process %q, soft %v): status %d %s; want 200", sessionID, role, instance, soft, recorder.Code, recorder.Body.String())
	}
}

func releaseRoleThrough(t testing.TB, handler http.Handler, registry *store.Registry, sessionID, role, instance string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id":         sessionID,
		"topics":             []string{contracts.RoleTopicPrefix + role},
		"client_instance_id": instance,
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, postJSON("/v1/interests/unsubscribe", string(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s releases %s: status %d %s; want 200", sessionID, role, recorder.Code, recorder.Body.String())
	}
	claim, err := registry.RoleClaim(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's claim after %s released it: %v", role, sessionID, err)
	}
	if claim.HolderSessionID != "" {
		t.Fatalf("role %s's claim names %s after %s released it; want none", role, claim.HolderSessionID, sessionID)
	}
}

type storedEnvelope struct {
	seq  uint64
	at   time.Time
	item contracts.Envelope
}

func storedEnvelopes(t testing.TB, client *bus.Client, subject string) []storedEnvelope {
	t.Helper()
	return storedEnvelopesFrom(t, testwait.Context(t), client, subject, 1)
}

func storedEnvelopesFrom(t testing.TB, ctx context.Context, client *bus.Client, subject string, from uint64) []storedEnvelope {
	t.Helper()
	messages, err := readStoredFrom(ctx, client, subject, from)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	held := make([]storedEnvelope, 0, len(messages))
	for _, message := range messages {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the message at %d on %s: %v", message.Sequence, subject, err)
		}
		held = append(held, storedEnvelope{seq: message.Sequence, at: message.Time, item: item})
	}
	return held
}

func copiesOf(held []storedEnvelope, eventID string) int {
	copies := 0
	for _, message := range held {
		if message.item.EventID == eventID {
			copies++
		}
	}
	return copies
}

type markedFrame struct {
	shape    string
	mark     string
	data     []byte
	issuedAt int64
}

func (f markedFrame) String() string {
	return f.shape + " " + f.mark
}

func frameMark() string {
	return "mark-" + id.New()
}

const nestedDeepDepth = 10_001

func nestedDeep(data []byte) []byte {
	value := strings.Repeat("[", nestedDeepDepth) + `"]]}\"{"` + strings.Repeat("]", nestedDeepDepth)
	deep := append([]byte{}, bytes.TrimSuffix(data, []byte("}"))...)
	return append(deep, `,"nested":`+value+"}"...)
}

func roleFramesOfEveryShape(t testing.TB, role string) []markedFrame {
	t.Helper()
	topic := contracts.RoleTopicPrefix + role
	shapes := []struct {
		shape string
		edit  func(item *contracts.Envelope, fields map[string]json.RawMessage)
		bytes func(data []byte) []byte
		deep  bool
		alike bool
	}{
		{shape: "a newer build's urgency", edit: func(item *contracts.Envelope, _ map[string]json.RawMessage) { item.Urgency = "critical" }},
		{shape: "a newer build's source", edit: func(item *contracts.Envelope, _ map[string]json.RawMessage) { item.Source = "linear" }},
		{shape: "a newer build's expects_reply word", edit: func(_ *contracts.Envelope, fields map[string]json.RawMessage) {
			fields["expects_reply"] = json.RawMessage(`"maybe"`)
		}},
		{shape: "an issued_at written with a fraction of zero", edit: func(item *contracts.Envelope, fields map[string]json.RawMessage) {
			fields["issued_at"] = json.RawMessage(strconv.FormatInt(item.IssuedAt, 10) + ".0")
		}},
		{shape: "an event id written as a number", edit: func(_ *contracts.Envelope, fields map[string]json.RawMessage) {
			fields["event_id"] = json.RawMessage(`4626`)
		}},
		{shape: "a byte order mark before the JSON", bytes: func(data []byte) []byte { return append([]byte("\xef\xbb\xbf"), data...) }},
		{shape: `a "TOPIC" key after "topic"`, bytes: func(data []byte) []byte {
			shadow := `,"TOPIC":"` + contracts.AgentTopicPrefix + `ses_topic_shadow"}`
			return append(append([]byte{}, bytes.TrimSuffix(data, []byte("}"))...), shadow...)
		}},
		{shape: "a value nested 10,001 deep", bytes: nestedDeep, deep: true},
		{shape: `a repeated "topic" key whose last value is the role's`, alike: true, bytes: func(data []byte) []byte {
			first := `{"topic":"` + contracts.AgentTopicPrefix + `ses_topic_first",`
			return append([]byte(first), bytes.TrimPrefix(data, []byte("{"))...)
		}},
		{shape: `a topic key written top\u0069c`, alike: true, bytes: func(data []byte) []byte {
			return bytes.Replace(data, []byte(`"topic":`), []byte(`"top\u0069c":`), 1)
		}},
	}
	frames := make([]markedFrame, 0, len(shapes))
	for _, shape := range shapes {
		item := listenerTestEnvelope(topic, roleForwardDedupePrefix+"every-shape-"+id.New())
		mark := frameMark()
		item.PayloadSummary = shape.shape + " " + mark
		fields := map[string]json.RawMessage{}
		if shape.edit != nil {
			shape.edit(&item, fields)
		}
		plain := withFields(t, item, fields)
		data := plain
		if shape.bytes != nil {
			data = shape.bytes(plain)
		}
		checked := data
		if shape.deep {
			var all map[string]json.RawMessage
			if err := json.Unmarshal(data, &all); err == nil {
				t.Fatalf("encoding/json reads the %s frame; want it to refuse it", shape.shape)
			}
			checked = plain
		}
		if got, isString := exactField(t, checked, "topic"); !isString || got != topic {
			t.Fatalf("the %s frame %s has the topic %q by its exact key; want %s", shape.shape, checked, got, topic)
		}
		var strict contracts.Envelope
		if !shape.alike && decodeStoredEnvelope(data, &strict) == nil && strict.Topic == topic {
			t.Fatalf("the listener's envelope decode reads the %s frame %s as role %s's message; want it to refuse or misread it", shape.shape, data, role)
		}
		if !strings.Contains(string(data), mark) {
			t.Fatalf("the %s frame does not hold its mark %s as it is", shape.shape, mark)
		}
		frames = append(frames, markedFrame{shape: shape.shape, mark: mark, data: data, issuedAt: item.IssuedAt})
	}
	return frames
}

func framesNoReadCanTellTheRoleOf(t testing.TB) []markedFrame {
	t.Helper()
	marks := []string{frameMark(), frameMark(), frameMark(), frameMark()}
	notAnObject := "not a JSON object " + marks[0]
	topicItem := listenerTestEnvelope("", roleForwardDedupePrefix+"topic-a-number-"+id.New())
	topicItem.PayloadSummary = "a topic that is a number " + marks[1]
	numberTopic := withFields(t, topicItem, map[string]json.RawMessage{"topic": json.RawMessage(`5`)})
	objectItem := listenerTestEnvelope("", "topic-an-object-"+id.New())
	objectItem.PayloadSummary = "a topic that is a JSON object " + marks[2]
	objectTopic := withFields(t, objectItem, map[string]json.RawMessage{"topic": json.RawMessage(`{"name":"notifications.role.deliverer"}`)})
	markItem := listenerTestEnvelope(contracts.AgentTopicPrefix+"ses_role_mark_a_number", "role-mark-a-number-"+id.New())
	markItem.PayloadSummary = "a role mark that is a number " + marks[3]
	numberMark := withFields(t, markItem, map[string]json.RawMessage{"role": json.RawMessage(`7`)})
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(notAnObject), &fields) == nil {
		t.Fatalf("%q reads as a JSON object; want it not to", notAnObject)
	}
	if got, isString := exactField(t, numberTopic, "topic"); isString || got != "5" {
		t.Fatalf("the frame %s has the topic %q (a string: %t); want the number 5", numberTopic, got, isString)
	}
	if _, isString := exactField(t, objectTopic, "topic"); isString {
		t.Fatalf("the frame %s has a string topic; want a JSON object", objectTopic)
	}
	if got, isString := exactField(t, numberMark, "role"); isString || got != "7" {
		t.Fatalf("the frame %s has the role mark %q (a string: %t); want the number 7", numberMark, got, isString)
	}
	frames := []markedFrame{
		{shape: "a message that is not a JSON object", mark: marks[0], data: []byte(notAnObject)},
		{shape: "a topic that is a number, with no role mark", mark: marks[1], data: numberTopic},
		{shape: "a topic that is a JSON object, with no role mark", mark: marks[2], data: objectTopic},
		{shape: "a role mark that is a number, under a topic that names no role", mark: marks[3], data: numberMark},
	}
	for _, frame := range frames {
		if _, err := readRoleFrame(frame.data); !errors.Is(err, errRoleFrameUnreadable) {
			t.Fatalf("readRoleFrame answers %v for %s; want errRoleFrameUnreadable", err, frame.shape)
		}
	}
	return frames
}

func laterRoleMessage(t *testing.T, role string) markedFrame {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+"later-"+id.New())
	later := markedFrame{shape: "a role message stored after the row's frames", mark: frameMark(), issuedAt: item.IssuedAt}
	item.PayloadSummary = later.String()
	later.data = marshalListenerEnvelope(t, item)
	return later
}

func withFields(t testing.TB, item contracts.Envelope, fields map[string]json.RawMessage) []byte {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) == 0 {
		return encoded
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &all); err != nil {
		t.Fatal(err)
	}
	for key, value := range fields {
		all[key] = value
	}
	data, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func exactField(t testing.TB, data []byte, key string) (string, bool) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &fields); err != nil {
		t.Fatalf("read %s as a JSON object: %v", data, err)
	}
	var value string
	if err := json.Unmarshal(fields[key], &value); err != nil {
		return string(fields[key]), false
	}
	return value, true
}

func eventIDOf(data []byte) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &fields) != nil {
		return ""
	}
	var eventID string
	_ = json.Unmarshal(fields["event_id"], &eventID)
	return eventID
}

func issuedAtOf(data []byte) int64 {
	var fields map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &fields) != nil {
		return -1
	}
	var number json.Number
	if json.Unmarshal(fields["issued_at"], &number) != nil {
		return -1
	}
	value, err := strconv.ParseFloat(number.String(), 64)
	if err != nil {
		return -1
	}
	return int64(value)
}

type heardFrame struct {
	eventID  string
	text     string
	issuedAt int64
}

type heardFrames struct {
	mu     sync.Mutex
	frames []heardFrame
}

func (h *heardFrames) add(frame heardFrame) {
	h.mu.Lock()
	h.frames = append(h.frames, frame)
	h.mu.Unlock()
}

func hear(t *testing.T, standIn *sessionStandIn) *heardFrames {
	t.Helper()
	heard := &heardFrames{}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case frame := <-standIn.frames:
				heard.add(heardFrame{eventID: frame.item.EventID, text: frame.item.PayloadSummary, issuedAt: frame.item.IssuedAt})
			case <-done:
				return
			}
		}
	}()
	return heard
}

func (h *heardFrames) countMark(mark string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, frame := range h.frames {
		if strings.Contains(frame.text, mark) {
			n++
		}
	}
	return n
}

func (h *heardFrames) allMarks() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	shown := make([]string, len(h.frames))
	for i, frame := range h.frames {
		text := frame.text
		if len(text) > 160 {
			text = text[:160] + "..."
		}
		shown[i] = text
	}
	return shown
}

func (h *heardFrames) requireIssuedAt(t *testing.T, who string, frame markedFrame) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, heard := range h.frames {
		if strings.Contains(heard.text, frame.mark) && heard.issuedAt != frame.issuedAt {
			t.Errorf("%s received %q with issued_at %d, want %d, the issued_at its sender wrote", who, frame, heard.issuedAt, frame.issuedAt)
		}
	}
}

func (h *heardFrames) awaitEachMark(t testing.TB, what string, frames ...markedFrame) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		var missing []string
		for _, frame := range frames {
			if h.countMark(frame.mark) == 0 {
				missing = append(missing, frame.String())
			}
		}
		if len(missing) == 0 {
			return "", true
		}
		return fmt.Sprintf("missing %v; received %v", missing, h.allMarks()), false
	})
}

func (h *heardFrames) count(eventID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, frame := range h.frames {
		if frame.eventID == eventID {
			n++
		}
	}
	return n
}

func (h *heardFrames) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	events := make([]string, len(h.frames))
	for i, frame := range h.frames {
		events[i] = frame.eventID
	}
	return events
}

func (h *heardFrames) await(within time.Duration, eventIDs ...string) bool {
	return testwait.Holds(within, 20*time.Millisecond, func() bool {
		for _, eventID := range eventIDs {
			if h.count(eventID) == 0 {
				return false
			}
		}
		return true
	})
}

func (h *heardFrames) awaitEach(t testing.TB, what string, eventIDs ...string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		var missing []string
		for _, eventID := range eventIDs {
			if h.count(eventID) == 0 {
				missing = append(missing, eventID)
			}
		}
		if len(missing) == 0 {
			return "", true
		}
		return fmt.Sprintf("missing %v; received %v", missing, h.all()), false
	})
}

func requireNoneHeard(t *testing.T, heard *heardFrames, who string, eventIDs ...string) {
	t.Helper()
	for _, eventID := range eventIDs {
		if n := heard.count(eventID); n != 0 {
			t.Errorf("%s received event %s %d times, want none: it received %v", who, eventID, n, heard.all())
		}
	}
}

func hearMarks(t testing.TB, url, sessionID string) *heardFrames {
	t.Helper()
	conn := testnats.Connect(t, url)
	heard := &heardFrames{}
	var silent atomic.Bool
	if _, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		if silent.Load() {
			return
		}
		replies := []string{bus.RelayReplyReceived, bus.RelayReplyDone}
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			replies = []string{bus.RelayReplyDone}
		} else {
			heard.add(heardFrame{eventID: eventIDOf(msg.Data), text: string(msg.Data), issuedAt: issuedAtOf(msg.Data)})
		}
		for _, reply := range replies {
			_ = conn.Publish(msg.Reply, []byte(reply))
		}
	}); err != nil {
		t.Fatalf("subscribe %s's process to its relay subject: %v", sessionID, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush %s's subscription: %v", sessionID, err)
	}
	t.Cleanup(func() {
		silent.Store(true)
		if err := conn.Drain(); err == nil {
			testwait.Eventually(t, "the connection of "+sessionID+"'s process to close once drained", conn.IsClosed)
		}
	})
	return heard
}

func (rig *relayRig) storeFrames(t *testing.T, sessionID string, frames []markedFrame) []uint64 {
	t.Helper()
	seqs := make([]uint64, len(frames))
	for i, frame := range frames {
		ack, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(sessionID), frame.data)
		if err != nil {
			t.Fatalf("store %s on %s's own subject: %v", frame.shape, sessionID, err)
		}
		seqs[i] = ack.Sequence
	}
	return seqs
}

func keptMarks(t testing.TB, client *bus.Client, role, mark string) (int, int) {
	t.Helper()
	messages, err := readStored(testwait.Context(t), client, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's kept lane: %v", role, err)
	}
	marked := 0
	for _, message := range messages {
		if bytes.Contains(message.Data, []byte(mark)) {
			marked++
		}
	}
	return marked, len(messages)
}

func holdRouteBounds(d *listenerDeps) *listenerDeps {
	held := clocktest.WithNow(clocktest.New(time.Unix(0, 0)), time.Now)
	d.clock = held
	if d.consumers != nil {
		d.consumers.clock = held
	}
	return d
}

type heldBounds struct {
	*clocktest.Fake
}

var _ clock.Clock = (*heldBounds)(nil)

func newHeldBounds() *heldBounds {
	return &heldBounds{Fake: clocktest.Held()}
}

// The fake's moment stays at Unix 0 while Now reads the wall clock: a registration arms its
// confirm again at its budget's end (withoutCancel), and a fake whose moment is the wall clock
// ends that deadline at once when a loaded machine has already passed it.
func heldBoundsToTheGiveUp(t testing.TB) clock.Clock {
	return wallHeldBounds{heldBounds: &heldBounds{Fake: heldToTheGiveUp(t)}}
}

// Not clocktest.WithNow: heldBounds.NewTimerAt measures from its fake's Now, which here stays at Unix 0.
type wallHeldBounds struct {
	*heldBounds
}

func (c wallHeldBounds) Now() time.Time { return time.Now() }

func (c wallHeldBounds) NewTimerAt(at time.Time) clock.Timer { return clock.Real().NewTimerAt(at) }

func (c *heldBounds) Sleep(ctx context.Context, d time.Duration) error {
	return clock.Real().Sleep(ctx, d)
}

func (c *heldBounds) After(d time.Duration) <-chan time.Time { return clock.Real().After(d) }

func (c *heldBounds) NewTimer(d time.Duration) clock.Timer { return clock.Real().NewTimer(d) }

func (c *heldBounds) NewTimerAt(at time.Time) clock.Timer {
	return clock.Real().NewTimer(at.Sub(c.Now()))
}

func (c *heldBounds) AfterFunc(d time.Duration, f func()) clock.Timer {
	return clock.Real().AfterFunc(d, f)
}

func newRelayBounds() *heldBounds {
	return &heldBounds{Fake: clocktest.New(time.Now())}
}

func answeredClient(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	t.Helper()
	return append([]bus.ConnectOption{answeredRequests(t)}, options...)
}

func heldClient(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	t.Helper()
	return answeredClient(t, append([]bus.ConnectOption{
		startGuardAtGiveUp(t),
		bus.WithClock(heldBoundsToTheGiveUp(t)),
		bus.WithPublishAcknowledgementClock(clocktest.New(time.Now())),
		bus.WithPullClock(clocktest.New(time.Now())),
	}, options...)...)
}

func holdDeliveryBounds(cfg *listenerDeliveryHandlerConfig) *heldBounds {
	held := newHeldBounds()
	cfg.clock = held
	if cfg.client != nil {
		cfg.forwardRole = startRoleForward(cfg.client, held)
	}
	return held
}

func holdHarnessDeliveryBounds(t *testing.T, harness *listenerDeliveryHarness) *heldBounds {
	t.Helper()
	held := holdDeliveryBounds(&harness.config)
	harness.config = wireTestRoleForwarder(t, harness.config)
	harness.handler = durableTestHandler(t, harness.config)
	harness.coreHandler = coreNATSDeliveryHandler(harness.config)
	return held
}

func holdRigDeliveryBounds(t *testing.T, rig *sessionConsumerRig) *heldBounds {
	t.Helper()
	held := holdHarnessDeliveryBounds(t, &rig.harness)
	rig.deps.delivery.clock = held
	rig.deps.delivery.forwardRole = rig.harness.config.forwardRole
	rig.deps.delivery.roleForwards = rig.harness.config.roleForwards
	return held
}
