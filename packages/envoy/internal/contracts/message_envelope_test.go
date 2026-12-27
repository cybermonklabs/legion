package contracts

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAgentSendEnvelopeIsTheSessionsSendUnderItsKey(t *testing.T) {
	t.Parallel()
	frame := `{"delivery":{"id":"att-1"}}`
	send := Message{
		Source:       "dispatch",
		Text:         "Please look at the failing check",
		Payload:      &frame,
		Urgency:      "high",
		ExpectsReply: ExpectsReplyRequired,
	}
	first := AgentSendEnvelope("ses_a", "msg-1:send", send)
	again := AgentSendEnvelope("ses_a", "msg-1:send", send)

	if first.Topic != "notifications.agent.ses_a" {
		t.Errorf("topic = %q, want the session's agent subject notifications.agent.ses_a", first.Topic)
	}
	if first.DedupeKey != "agent.ses_a.msg-1:send" {
		t.Errorf("dedupe key = %q, want agent.ses_a.msg-1:send", first.DedupeKey)
	}
	if again.Topic != first.Topic || again.DedupeKey != first.DedupeKey {
		t.Errorf("a second build of one delivery = %q under %q, want %q under %q", again.Topic, again.DedupeKey, first.Topic, first.DedupeKey)
	}
	if again.EventID == first.EventID || again.SourceEventID == first.SourceEventID || again.TraceID == first.TraceID {
		t.Errorf("a second build of one delivery reuses an id of the first (event %q, source event %q, trace %q)", again.EventID, again.SourceEventID, again.TraceID)
	}
	if !DedupeKeyNamesTheUpstreamEvent(first) {
		t.Errorf("the stream would not take dedupe key %q from %q as naming its event, so it would store both copies", first.DedupeKey, first.Source)
	}
	if err := first.Validate(); err != nil {
		t.Errorf("Validate() = %v, want the envelope accepted", err)
	}
	if first.Source != "dispatch" || first.PayloadSummary != send.Text || first.Payload != frame ||
		first.Urgency != "high" || first.ExpectsReply != ExpectsReplyRequired {
		t.Errorf("envelope = source %q, summary %q, payload %q, urgency %q, expects_reply %q; want what the sender gave",
			first.Source, first.PayloadSummary, first.Payload, first.Urgency, first.ExpectsReply)
	}
}

func TestAgentSendEnvelopeMintsAKeyForASendThatNamesNone(t *testing.T) {
	t.Parallel()
	first := AgentSendEnvelope("ses_a", "", Message{Text: "hi"})
	second := AgentSendEnvelope("ses_a", "", Message{Text: "hi"})
	if !strings.HasPrefix(first.DedupeKey, "agent.ses_a.") || !mintedDedupeKey.MatchString(first.DedupeKey) {
		t.Errorf("dedupe key = %q, want agent.ses_a. and a minted key", first.DedupeKey)
	}
	if !DedupeKeyNamesTheUpstreamEvent(first) {
		t.Errorf("the stream would not take minted dedupe key %q as naming its event", first.DedupeKey)
	}
	if first.DedupeKey == second.DedupeKey {
		t.Errorf("two sends that name no key share dedupe key %q, so the second would be dropped", first.DedupeKey)
	}
}

func TestMessageEnvelopeLeavesOutWhatTheSenderDidNotName(t *testing.T) {
	t.Parallel()
	item := AgentSendEnvelope("ses_a", "k", Message{Text: "hi"})
	if item.Source != "agent" {
		t.Errorf("source = %q, want agent", item.Source)
	}
	if err := item.Validate(); err != nil {
		t.Errorf("Validate() = %v, want the envelope accepted", err)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal the envelope: %v", err)
	}
	if err := ValidateWire(raw); err != nil {
		t.Errorf("ValidateWire(%s) = %v, want it accepted", raw, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode the envelope: %v", err)
	}
	for _, name := range []string{"urgency", "expects_reply", "payload", "in_reply_to", "supersedes", "expires_at", "source_session"} {
		if value, present := fields[name]; present {
			t.Errorf("the envelope carries %s = %s, want it absent", name, value)
		}
	}
}

func TestMessageEnvelopeReadsTheSummaryAndPayloadFromTheText(t *testing.T) {
	t.Parallel()
	empty, frame := "", `{"delivery":{"id":"att-1"}}`
	long := strings.Repeat("x", 200)
	for _, test := range []struct {
		name        string
		text        string
		payload     *string
		wantSummary string
		wantPayload string
	}{
		{name: "one short line", text: "one short line", wantSummary: "one short line", wantPayload: ""},
		{name: "many lines", text: "first line\nsecond line", wantSummary: "first line", wantPayload: "first line\nsecond line"},
		{name: "a line past 160 runes", text: long, wantSummary: strings.Repeat("x", 159) + "…", wantPayload: long},
		{name: "a payload given", text: "first line\nsecond line", payload: &frame, wantSummary: "first line", wantPayload: frame},
		{name: "an empty payload given", text: "first line\nsecond line", payload: &empty, wantSummary: "first line", wantPayload: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := MessageEnvelope(Message{Text: test.text, Payload: test.payload}, "notifications.agent.ses_a", "agent.ses_a.k")
			if item.PayloadSummary != test.wantSummary || item.Payload != test.wantPayload {
				t.Errorf("summary %q, payload %q; want summary %q, payload %q", item.PayloadSummary, item.Payload, test.wantSummary, test.wantPayload)
			}
		})
	}
}

func TestDispatchInReplyToNamesWhatTheEventsPayloadNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind string
		payload    map[string]string
		want       string
	}{
		{"an answered question", "ask.answered", map[string]string{"id": "ask"}, "ask"},
		{"a resolved question", "ask.resolved", map[string]string{"id": "ask"}, "ask"},
		{"a reply in a question's thread", "comment.created", map[string]string{"id": "own", "reply_to": "root", "ask_id": "ask"}, "ask"},
		{"a reply to a comment", "comment.answered", map[string]string{"id": "own", "reply_to": "root"}, "root"},
		{"a comment that replies to nothing", "comment.created", map[string]string{"id": "own"}, ""},
		{"a reply to a message", "message.created", map[string]string{"id": "own", "in_reply_to": "parent"}, "parent"},
		{"an answer to a message", "message.answered", map[string]string{"id": "own", "in_reply_to": "parent"}, "parent"},
		{"a message that replies to nothing", "message.created", map[string]string{"id": "own"}, ""},
		{"an event that answers nothing", "comment.edited", map[string]string{"id": "own", "reply_to": "root"}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := DispatchInReplyTo(row.kind, func(name string) string { return row.payload[name] }); got != row.want {
				t.Errorf("the envelope of %s with %v answers %q, want %q", row.kind, row.payload, got, row.want)
			}
		})
	}
}
