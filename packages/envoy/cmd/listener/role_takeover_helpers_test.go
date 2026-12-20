package main

// The test helpers the takeover copy's rows share: a role claim and a role's release through the
// listener's own routes, what the stream holds on a subject, each message with its envelope, and
// the clocks a rig's routes and its delivery configuration hold their bounds on.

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// postRoleClaim is handler's answer to POST /v1/roles/set of role by sessionID, outright or soft,
// naming instance as its process when it is not empty. It touches no testing.T, so a row may make
// it on a goroutine of its own.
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

// grantRoleClaim is postRoleClaim, and fails t unless the claim is granted.
func grantRoleClaim(t testing.TB, handler http.Handler, sessionID, role, instance string, soft bool) {
	t.Helper()
	if recorder := postRoleClaim(handler, sessionID, role, instance, soft); recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s (process %q, soft %v): status %d %s; want 200", sessionID, role, instance, soft, recorder.Code, recorder.Body.String())
	}
}

// releaseRoleThrough has sessionID's process instance hand role back through handler's POST
// /v1/interests/unsubscribe, naming the role's lane topic, which frees a claim naming that
// process, and fails t unless the route answers 200 and no claim of role stands after it, as
// registry reads it.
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

// storedEnvelope is one message the stream holds on a subject: its stream sequence, when the
// stream stored it, and its envelope.
type storedEnvelope struct {
	seq  uint64
	at   time.Time
	item contracts.Envelope
}

// storedEnvelopes is every message the stream holds on subject, in stream order
// (storedEnvelopesFrom), read under testwait.Context(t).
func storedEnvelopes(t testing.TB, client *bus.Client, subject string) []storedEnvelope {
	t.Helper()
	return storedEnvelopesFrom(t, testwait.Context(t), client, subject, 1)
}

// storedEnvelopesFrom is every message the stream holds on subject at sequence from or later, in
// stream order (readStoredFrom), with its envelope, read under ctx. A read that fails, and a
// message no envelope decodes, fail t.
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

// copiesOf is how many messages of held carry eventID.
func copiesOf(held []storedEnvelope, eventID string) int {
	copies := 0
	for _, message := range held {
		if message.item.EventID == eventID {
			copies++
		}
	}
	return copies
}

// markedFrame is a message's bytes as a row stores them on a subject, the shape it has, and its
// mark: a token of letters, digits and hyphens in its payload summary, or in its text where it is
// no JSON object, which every JSON writer leaves as it is, so a row finds the message by it in the
// raw bytes of what a session received (hearMarks) and of a role's kept lane (keptMarks), however
// little of the message a reader of JSON takes. For a role message it also holds the issued_at its
// sender wrote, which every copy of it must carry.
type markedFrame struct {
	shape    string
	mark     string
	data     []byte
	issuedAt int64
}

// String names the frame in a row's lines by its shape and its mark.
func (f markedFrame) String() string {
	return f.shape + " " + f.mark
}

// frameMark is a new mark (markedFrame).
func frameMark() string {
	return "mark-" + id.New()
}

// nestedDeepDepth is one more level of nesting than encoding/json reads; JSON.parse has no such
// limit.
const nestedDeepDepth = 10_001

// nestedDeep is data, a JSON object, with one more field, "nested": an array nested
// nestedDeepDepth deep around a string that holds an escaped quote and more closing brackets than
// opening ones, so a reader that counts brackets inside strings ends the field two levels early,
// and one that ends a string at an escaped quote finds no end to the string after it.
func nestedDeep(data []byte) []byte {
	value := strings.Repeat("[", nestedDeepDepth) + `"]]}\"{"` + strings.Repeat("]", nestedDeepDepth)
	deep := append([]byte{}, bytes.TrimSuffix(data, []byte("}"))...)
	return append(deep, `,"nested":`+value+"}"...)
}

// roleFramesOfEveryShape is a role message of role, as the role lane stores a forward to the
// role's holder, for each shape a reader of JSON can read wrongly. Four the listener's envelope
// decode refuses (decodeStoredEnvelope) although JSON holds them: a newer build's urgency, source
// and expects_reply words, and an issued_at written with a fraction of zero. Four that a read of
// the envelope into a struct refuses or reads as no role message: an event id written as a number,
// a UTF-8 byte order mark before the JSON, a "TOPIC" key after "topic", which a read that matches
// keys without case takes as the topic, and a value nested nestedDeepDepth deep, which
// encoding/json refuses outright. And two that every reader reads alike, a repeated "topic" key
// whose last value is the role's and a key written top\u0069c, which hold a reader to the plugins'
// rules: the last value of a repeated key wins, and a key is read with its escapes. The plugins'
// transport reads each of them as that role message. Each one's topic, read by its exact key past
// the byte order mark, is role's topic, and t fails for a shape that does not hold so.
func roleFramesOfEveryShape(t testing.TB, role string) []markedFrame {
	t.Helper()
	topic := contracts.RoleTopicPrefix + role
	shapes := []struct {
		shape string
		edit  func(item *contracts.Envelope, fields map[string]json.RawMessage)
		bytes func(data []byte) []byte
		// deep marks the shape encoding/json refuses: its topic is checked before nestedDeep.
		deep bool
		// alike marks a shape every reader of JSON reads as role's message; the plain read of
		// its topic by exact key below holds it to that.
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

// framesNoReadCanTellTheRoleOf is a message for each way a stored one can be one whose role no
// read can tell (readRoleFrame): one that is not a JSON object, one whose topic is a number with
// no role mark, one whose topic is a JSON object with no role mark, and one whose role mark is a
// number under a topic that names no role. None of them is a role message to that read, so the
// relay sends each to the session whose subject holds it. t fails for a shape that does not hold
// so.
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

// laterRoleMessage is a role message of role the listener's rules take, for a row to store after
// the frames it judges on the same subject, so it takes their path behind them: the relay judges a
// session's frames, and a takeover pass copies them, in stream order; the kept lane's walk forwards
// its copies in the lane's order; and a session's relay sends the frames of its subject in stream
// order. A holder that received it has received every copy of those frames that path sent before
// it, a second copy among them, so a row counts what the holder received once it has.
func laterRoleMessage(t *testing.T, role string) markedFrame {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+"later-"+id.New())
	later := markedFrame{shape: "a role message stored after the row's frames", mark: frameMark(), issuedAt: item.IssuedAt}
	item.PayloadSummary = later.String()
	later.data = marshalListenerEnvelope(t, item)
	return later
}

// withFields is item's JSON with each of fields set to its raw value.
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

// exactField is the value data's field key holds, read by its exact key past a leading UTF-8 byte
// order mark: the string it is, or its raw JSON when it is not a string. t fails unless data is a
// JSON object.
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

// eventIDOf is the event id of a message's bytes, read by its exact key, empty where it is not a
// JSON object or its event id is not a string.
func eventIDOf(data []byte) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &fields) != nil {
		return ""
	}
	var eventID string
	_ = json.Unmarshal(fields["event_id"], &eventID)
	return eventID
}

// issuedAtOf is the issued_at of a message's bytes, read by its exact key as a JSON number, and -1
// where it is not a JSON object or its issued_at is no number.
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

// heardFrame is one frame a session stand-in received: its event id, the text it was read from -
// the payload summary a stand-in decoded, or the raw frame a process read as bytes (hearMarks) -
// which holds its mark (markedFrame), and the issued_at it carried (issuedAtOf).
type heardFrame struct {
	eventID  string
	text     string
	issuedAt int64
}

// heardFrames is every frame a session stand-in received, in the order it received them, drained
// from the stand-in as they arrive so a row reads what the session received at any point.
type heardFrames struct {
	mu     sync.Mutex
	frames []heardFrame
}

// add records frame as the last one the session received.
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

// countMark is how many frames holding mark the session received.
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

// allMarks is the start of the text of every frame the session received, enough to show its mark.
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

// requireIssuedAt fails the test unless every frame holding frame's mark the session received
// carries frame's issued_at: the sender's own time, which a copy must keep however the sender wrote
// it.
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

// awaitEachMark waits until the session has received a frame of each of frames, by its mark, with
// the test binary's deadline as its only bound (testwait.Until); its failure names what it waited
// for (what), the frames it still missed and the start of every frame it received.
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

// count is how many frames of eventID the session received.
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

// all is every event the session received.
func (h *heardFrames) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	events := make([]string, len(h.frames))
	for i, frame := range h.frames {
		events[i] = frame.eventID
	}
	return events
}

// await waits up to within for the session to have received a frame of each of eventIDs, and
// reports whether it did. It is the old form, whose bound is its caller's; awaitEach has none of
// its own. Callers not yet moved to awaitEach still use this; it goes with its last caller.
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

// awaitEach waits until the session has received a frame of each of eventIDs, with the test
// binary's deadline as its only bound (testwait.Until); its failure names what it waited for
// (what), the events it still missed and every event it received.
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

// requireNoneHeard fails the test for each of eventIDs the session received.
func requireNoneHeard(t *testing.T, heard *heardFrames, who string, eventIDs ...string) {
	t.Helper()
	for _, eventID := range eventIDs {
		if n := heard.count(eventID); n != 0 {
			t.Errorf("%s received event %s %d times, want none: it received %v", who, eventID, n, heard.all())
		}
	}
}

// hearMarks is sessionID's process on a connection of its own: it takes each relay frame as bytes,
// records its event id and its raw text, which holds its mark (markedFrame) however little of it a
// read of JSON would take, and answers it received and done, as a session that wrote it does; it
// answers the connection probe (bus.ConnectionProbeHeader) done, as the plugins do. It answers
// nothing more, and its connection drains, once t ends.
func hearMarks(t testing.TB, url, sessionID string) *heardFrames {
	t.Helper()
	conn := testnats.Connect(t, url)
	heard := &heardFrames{}
	var silent atomic.Bool
	if _, err := conn.Subscribe(bus.DeliverSubject(sessionID), func(msg *natsgo.Msg) {
		if silent.Load() {
			return
		}
		replies := []string{relayReplyReceived, relayReplyDone}
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			replies = []string{relayReplyDone}
		} else {
			heard.add(heardFrame{eventID: eventIDOf(msg.Data), text: string(msg.Data), issuedAt: issuedAtOf(msg.Data)})
		}
		// A reply that does not reach the relay leaves the frame to the relay's receipt wait,
		// which a row's own waits see; nothing here reports to t, which may have ended.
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

// storeFrames stores each of frames on sessionID's own subject, in order, as its bytes, and
// returns each one's stream sequence: a row stores this way a message no envelope of the
// listener's would marshal to (roleFramesOfEveryShape, framesNoReadCanTellTheRoleOf).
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

// keptMarks is how many messages role's kept lane holds whose raw bytes hold mark (markedFrame),
// and how many it holds in all.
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

// holdRouteBounds puts every bound d's /v1 routes arm (listenerDeps.clock), and the session
// delivery's consumer calls' (sessionDelivery.clock), on a fake that nothing moves, as
// knownSessionRig.stillClock does, so none of them ends by itself: a row's request is answered by
// the bus and the code under test, never by a bound a loaded machine outlasted. That holds for a
// bound armed at a moment counted from the request's arrival as well as for one armed for a span:
// the registration's confirm and settle are armed again at its budget's end (withoutCancel), and
// on a fake whose moment is the wall clock (clocktest.Held) such a deadline ends at once once the
// machine has passed it. The fake's moment stays still and Now reads the wall clock
// (clocktest.WithNow), so the moments the routes stamp (a warning's minute) and the moments they
// count a deadline from are the machine's, as on the real clock. None of the routes waits on that
// clock for anything but a bound - no pause, retry or liveness reads it. A row that asserts one of
// the bounds puts a fake of its own there and moves it. It is called before the rig's first
// request, and returns d.
func holdRouteBounds(d *listenerDeps) *listenerDeps {
	held := clocktest.WithNow(clocktest.New(time.Unix(0, 0)), time.Now)
	d.clock = held
	if d.consumers != nil {
		d.consumers.clock = held
	}
	return d
}

// heldBounds is the clock a rig gives a listener's delivery configuration
// (listenerDeliveryHandlerConfig.clock, holdDeliveryBounds), its session relays
// (sessionRelays.clock, newRelayBounds) and a bus client whose own bounds it holds (heldClient,
// heldBoundsToTheGiveUp). It is two clocks in one.
//
// Its deadline contexts (WithTimeout, WithTimeoutCause, WithDeadline) and its Now are those of the
// fake it embeds: a clocktest.Held fake (newHeldBounds, heldBoundsToTheGiveUp), whose Now reads
// the wall clock as the real clock does, or a clocktest.New fake (newRelayBounds), whose Now stands
// where the rig started it. Nothing moves the fake of a delivery configuration (newHeldBounds) or
// of the relays (newRelayBounds). heldClient's (heldBoundsToTheGiveUp) is moved only at the shared
// give-up, once the test has failed naming the move, past every bound armed on it
// (heldToTheGiveUpOn). So no bound the configuration's work arms on it ends by itself: the
// write window of a takeover or a handover record (takeoverRecordWindow), the read bound of a
// role's claim and of a session's record (roleHolderReadTimeout), a pass's read of a known-session
// record (handoverReadBound), the relay's copy of a frame to the kept lane and a keep
// (roleKeepPublishWindow), the withdrawal of a late forward (roleForwardTimeout), the agent
// delivery's session read (deliverySessionReadTimeout), the kept lane's holder resolutions and
// handovers (roleKeepHolderWindow, roleKeepHandoverWindow), each role forward's window
// (roleForwardTimeout, the forward holdDeliveryBounds builds on this clock), and the stop's
// deadline for a parked message's end and its forward once more's share of it (keepHeld,
// reforwardShare). A takeover pass, a handover's resolution, a keep and a forward are answered by
// the bus and the code under test, however long a loaded machine takes over them, and never by one
// of those bounds that machine outlasted: each product timer a row depends on reads the row's
// clock. Other bounds read no clock
// of the configuration. A kept-lane walk's and lane-head read's window (roleKeepDrainWindow) runs
// on the machine's clock, as its claim's hold does (its doc says why). The one use of that window
// on the configuration's clock is lane discovery (keptRoleLanes), which claims nothing. The
// session relays' own bounds - a frame's receipt wait (relayReceiptWait), the budget of each
// consumer call (sessionConsumerCallTimeout) and of each gap-mark write
// (repositoryGapWriteTimeout) - read the relays' clock (sessionRelays.clock), which the crash,
// copies, deliverer and lost-lane rigs and the relay bench set to a newRelayBounds. A delivery
// configuration takes newHeldBounds (holdDeliveryBounds), so every moment its work stamps or
// judges from Now is the machine's. The one exception is a crash rig given crashDeliveryClock:
// its configuration takes a heldBounds over the row's own clocktest.New fake
// (holdDeliveryBoundsOn), so there its work stamps and judges on the row's clock, which moves
// only when the row moves it.
//
// Its pauses (Sleep) and its timers (After, NewTimer, NewTimerAt, AfterFunc) are clock.Real's, the
// end of the handler's keeps at the stop's deadline among them (roleForwarder.keepHeldNow). A
// pause of the configuration's work delays a row and never decides it: a publish's wait while the
// stream holds an earlier send of it in process (inProcessPause), a handover's backoff after a
// walk that failed (roleKeepDrainBackoff), and its wait while another walk has the lane
// (bus.KeptRoleClaimWindow). On the fake such a pause would end only when a row moved it, so a
// row that reaches one only on a loaded machine would wait until the test binary's deadline.
//
// No row of these files moves the fake, and of these clocks only heldClient's is moved at all, at
// the give-up, with one exception: a crash rig given crashDeliveryClock puts a heldBounds over the
// row's own clocktest.New fake in its configuration, and the row moves that fake past a bound
// while the step the bound ends is in flight
// (TestARetryWhoseWithdrawalCannotBeReadIsAnsweredAnError). Any other row whose verdict needs a
// bound to end puts a clocktest.Fake of its own in the configuration and moves that
// (TestATakeoverRecordWriteTheBusDidNotAnswerIsAnsweredAsTheBusUnanswered).
type heldBounds struct {
	*clocktest.Fake
}

var _ clock.Clock = (*heldBounds)(nil)

// newHeldBounds is a heldBounds whose fake nothing moves, for a delivery configuration
// (holdDeliveryBounds); heldClient's bus client takes heldBoundsToTheGiveUp, moved at the give-up.
func newHeldBounds() *heldBounds {
	return &heldBounds{Fake: clocktest.Held()}
}

// heldBoundsToTheGiveUp is heldClient's heldBounds: its clocktest.Held fake nothing moves before
// the shared give-up, where heldToTheGiveUpOn fails the test naming the move and the deadlines
// armed on the fake, and then moves the fake past every one of them, so a call of the client that
// the server never answers ends there with its bound's error.
func heldBoundsToTheGiveUp(t testing.TB) *heldBounds {
	return &heldBounds{Fake: heldToTheGiveUpOn(t, clocktest.Held())}
}

func (c *heldBounds) Sleep(ctx context.Context, d time.Duration) error {
	return clock.Real().Sleep(ctx, d)
}

func (c *heldBounds) After(d time.Duration) <-chan time.Time { return clock.Real().After(d) }

func (c *heldBounds) NewTimer(d time.Duration) clock.Timer { return clock.Real().NewTimer(d) }

// NewTimerAt is a real timer, as NewTimer is, for the wait from heldBounds' Now to at: the instant
// is a moment as heldBounds' Now reads it, which is the fake's, not the real clock's.
func (c *heldBounds) NewTimerAt(at time.Time) clock.Timer {
	return clock.Real().NewTimer(at.Sub(c.Now()))
}

func (c *heldBounds) AfterFunc(d time.Duration, f func()) clock.Timer {
	return clock.Real().AfterFunc(d, f)
}

// newRelayBounds is the clock a rig gives its session relays (sessionRelays.clock): a heldBounds
// over a clocktest.New fake that nothing moves, so its Now stands where the rig started it. A
// relay judges a frame's receipt wait against its own Now (receiptDeadline), so on a clock whose
// Now follows the machine's a loaded machine would pause the relay and send its frames again;
// here no receipt wait, consumer-call budget or gap-mark write ends by itself. The relay's pause
// and retry waits are heldBounds' timers, on the real clock: a wait delays a row and decides
// nothing. It is set before the relays gain the binding, which starts the first relay.
func newRelayBounds() *heldBounds {
	return &heldBounds{Fake: clocktest.New(time.Now())}
}

// answeredClient is options with answeredRequests' capped request wait put first, for a bus client
// whose requests a row needs answered: the stream ensure at each connect and the requests of the
// client's own JetStream context (bus.Client.JS). The bus's own ten seconds are a margin a loaded
// runner can pass, and a request answered after them would end as one nobody answered and fail the
// row; answeredRequests lets it wait to the shared give-up, at most roleKeepWindow/2.
// An option in options wins over it, as each option applies over the ones before it.
func answeredClient(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	t.Helper()
	return append([]bus.ConnectOption{answeredRequests(t)}, options...)
}

// heldClient is answeredClient with the client's own bounds held to the give-up as well, for a bus
// client whose calls a row needs answered: each runs on a clock nothing moves before the shared
// give-up, where on the machine's clock a loaded runner could pass it and fail a correct row.
// bus.WithClock on a heldBounds of its own (heldBoundsToTheGiveUp) holds the client's own timers:
// the bound Publish arms, a core publish's bound, its KV requests' bound, the start's hang guard
// over its ensure of the stream and over each bucket it opens, the limit of each read of a start's
// run of reads and the deadline of a recovery arm. Its start's hang guard is the time left to the
// give-up (startGuardAtGiveUp) in place of the bus's 36 s.
// bus.WithPublishAcknowledgementClock on a clocktest.New fake, whose timers never fire, holds a
// stored publish's bound (bus.Client.PublishStoredAck, and the second bound Publish takes on the
// stream's path) and a publish window's wait for the stream's acknowledgement; on a clock other
// than the bus's wall clock, nats.go's own timeout of that wait is off too. Its pauses, and the
// wait between two tries, are heldBounds' timers on the real clock: a wait delays a row and
// decides nothing. A JetStream request nobody answers still ends at the capped request wait
// answeredRequests sets, and a stored publish also ends when its caller's context does. A start the
// server never answers, and any call bounded only by the client's own bounds, such as Publish, ends
// at the give-up, where the test fails by name: there heldToTheGiveUpOn fails the test naming the move
// and the deadlines armed on the client's clock, and then moves that clock past every one of them,
// so the call ends with its bound's error, a start with its hang guard's, and not at the binary's
// -timeout.
//
// For a session-consumer connection it also holds each pull's stall (bus.WithPullClock on a
// clocktest.New fake nothing moves, whose Now stands still and whose timers never fire): a pull
// whose server stays live never calls itself stalled because a loaded machine delayed the
// server's heartbeats, since a restart at the ack floor sends a session its unanswered frames again
// and a row that counts each frame once would fail.
//
// options apply after these, and an option replaces an earlier one of its kind: a row that needs
// one of these bounds to end, as one that freezes the server does, passes the real clock there,
// bus.WithClock(clock.Real()) for the client's own bounds and
// bus.WithPublishAcknowledgementClock(clock.Real()) for a stored publish's bound and a publish
// window's acknowledgement wait. A row that puts back the real clock and needs the bus's own 36 s
// start's hang guard on it passes bus.WithStartHangGuard(0) too, in place of startGuardAtGiveUp,
// as stored_copy_answer_test.go's frozen row does.
func heldClient(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	t.Helper()
	return answeredClient(t, append([]bus.ConnectOption{
		startGuardAtGiveUp(t),
		bus.WithClock(heldBoundsToTheGiveUp(t)),
		bus.WithPublishAcknowledgementClock(clocktest.New(time.Now())),
		bus.WithPullClock(clocktest.New(time.Now())),
	}, options...)...)
}

// holdDeliveryBounds puts cfg's own bounds on a heldBounds of its own (newHeldBounds) and
// returns it. It builds cfg's role forward again over cfg's client on that clock
// (startRoleForward), so each forward's window is held too; a configuration with no client keeps
// the forward it has, and a rig that wraps the forward wraps it after this call. A configuration
// is copied by value - by the role forwarder (wireRoleForwarder), the session relays
// (startSessionRelays), a delivery handler (coreNATSDeliveryHandler) and every sweep, pass and
// handover handed one - so it is called before each of those copies is taken, or the copy is
// built again after it (holdHarnessDeliveryBounds).
func holdDeliveryBounds(cfg *listenerDeliveryHandlerConfig) *heldBounds {
	return holdDeliveryBoundsOn(cfg, newHeldBounds())
}

// holdDeliveryBoundsOn is holdDeliveryBounds on held, a heldBounds its caller chose: a crash rig
// given crashDeliveryClock passes one over the row's own fake, which the row moves.
func holdDeliveryBoundsOn(cfg *listenerDeliveryHandlerConfig, held *heldBounds) *heldBounds {
	cfg.clock = held
	if cfg.client != nil {
		cfg.forwardRole = startRoleForward(cfg.client, held)
	}
	return held
}

// holdHarnessDeliveryBounds is holdDeliveryBounds for the configuration of a delivery harness
// (newListenerDeliveryHarnessOn), which copied it three times before it returned: into its role
// forwarder and into its two handlers. Each is built again here from the configuration that
// carries the clock, the forwarder first (wireTestRoleForwarder), so the handlers and every later
// copy of harness.config hand their forwards to it. It is called before the harness runs any
// work, and before a rig takes its own copies of harness.config.
func holdHarnessDeliveryBounds(t *testing.T, harness *listenerDeliveryHarness) *heldBounds {
	t.Helper()
	held := holdDeliveryBounds(&harness.config)
	harness.config = wireTestRoleForwarder(t, harness.config)
	harness.handler = durableTestHandler(t, harness.config)
	harness.coreHandler = coreNATSDeliveryHandler(harness.config)
	return held
}

// holdRigDeliveryBounds is holdHarnessDeliveryBounds for a session-consumer rig
// (newSessionConsumerRigOn), which keeps its configuration twice: the harness's (harness.config),
// which a row copies for a sweep, a pass or the session relays, and the one its routes read at
// each request (deps.delivery). Both get the one clock, the forward held on it and the forwarder
// wired with it. It is called before the rig's first request and before its relays start.
func holdRigDeliveryBounds(t *testing.T, rig *sessionConsumerRig) *heldBounds {
	t.Helper()
	held := holdHarnessDeliveryBounds(t, &rig.harness)
	rig.deps.delivery.clock = held
	rig.deps.delivery.forwardRole = rig.harness.config.forwardRole
	rig.deps.delivery.roleForwards = rig.harness.config.roleForwards
	return held
}
