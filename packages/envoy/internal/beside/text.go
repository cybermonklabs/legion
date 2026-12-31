package beside

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	sourceDispatch      = "dispatch"
	subscriptionRemoved = "subscription.removed"
)

// dispatchEvent is what this program reads of an event in Dispatch's envelopes.
type dispatchEvent struct {
	Type     string        `json:"type"`
	IssueKey *string       `json:"issue_key"`
	Actor    dispatchActor `json:"actor"`
	Notify   *bool         `json:"notify"`
	Quiet    *bool         `json:"quiet"`
	// Delivery is there when Dispatch aimed the event at one session.
	Delivery *dispatchDelivery `json:"-"`
	Payload  struct {
		ID          string   `json:"id"`
		SessionID   string   `json:"session_id"`
		Topics      []string `json:"topics"`
		Body        string   `json:"body"`
		Truncated   bool     `json:"body_truncated"`
		Omitted     bool     `json:"payload_omitted"`
		AskID       *string  `json:"ask_id"`
		Artifact    *string  `json:"artifact_id"`
		Direct      *string  `json:"direct_session_id"`
		AskQuestion string   `json:"ask_question"`
		Question    string   `json:"question"`
		Answer      *struct {
			Selected []string `json:"selected"`
			Text     string   `json:"text"`
		} `json:"answer"`
		Author      dispatchActor `json:"author"`
		Target      string        `json:"target"`
		IssueKey    *string       `json:"issue_key"`
		BroadcastID *string       `json:"broadcast_id"`
		EditedAt    string        `json:"edited_at"`
	} `json:"-"`
	Raw json.RawMessage `json:"payload"`
}

type dispatchDelivery struct {
	Attempt int    `json:"attempt"`
	Mode    string `json:"mode"`
	Comment string `json:"comment_id"`
	Target  string `json:"target"`
}

// dispatchActor is who did something in Dispatch. Act is there when a program did it with the person's login.
type dispatchActor struct {
	Kind string    `json:"kind"`
	ID   string    `json:"id"`
	Act  *struct{} `json:"act"`
}

func (a dispatchActor) String() string {
	if a.Act == nil || a.ID == "" {
		return a.ID
	}
	return "a program with the login of " + a.ID
}

// readDispatchEvent reads what it can: an event of another shape is shown as it came. Dispatch sends an
// event that it aims at one session inside {"event": ..., "delivery": ...}, and one of a topic alone.
func readDispatchEvent(payload string) dispatchEvent {
	var aimed struct {
		Event    json.RawMessage   `json:"event"`
		Delivery *dispatchDelivery `json:"delivery"`
	}
	if json.Unmarshal([]byte(payload), &aimed) != nil {
		return dispatchEvent{}
	}
	if aimed.Event == nil {
		aimed.Event = json.RawMessage(payload)
	}
	var event dispatchEvent
	if json.Unmarshal(aimed.Event, &event) != nil {
		return dispatchEvent{}
	}
	event.Delivery = aimed.Delivery
	_ = json.Unmarshal(event.Raw, &event.Payload)
	return event
}

func (e dispatchEvent) personsMessage() bool {
	return e.Type == "message.created" && e.Delivery != nil && e.Payload.ID != "" && e.Payload.Author.Kind == "user"
}

// byPersonFor reports whether a person wrote the message to this session alone, and not a program with
// the person's login. The envelope is enough for that: the listener takes one of Dispatch only from
// Dispatch's own login.
func (e dispatchEvent) byPersonFor(session string, handedOver bool) bool {
	p := e.Payload
	to := p.Target == "session:"+session || handedOver && strings.HasPrefix(p.Target, "session:")
	return to && e.toOneSession() && p.Author.Kind == "user" && p.Author.ID != "" && p.Author.Act == nil
}

// toOneSession reports a message that is on no issue and is no copy of a broadcast. Dispatch keeps "saved"
// only for such a message, and refuses it for each other one.
func (e dispatchEvent) toOneSession() bool {
	return e.Payload.IssueKey == nil && e.Payload.BroadcastID == nil
}

// handedOver reports the listener's own copy of a message for the session that takes over from its
// receiver. The listener refuses such a key from everybody else.
func handedOver(e listenerwire.Envelope) bool {
	return strings.HasPrefix(e.DedupeKey, contracts.TakeoverKeyPrefix) || strings.HasPrefix(e.DedupeKey, bus.PublishDedupePrefix+"takeover.")
}

// version is the ID of the message with this text: the message's own for its first words, and with the
// time of the edit for corrected ones. So a repeat of the same words is a repeat after a restart too,
// and corrected words that Dispatch sends go in.
func (e dispatchEvent) version() string {
	edited := e.Payload.EditedAt
	if edited == "" {
		return e.Payload.ID
	}
	if at, err := time.Parse(time.RFC3339, edited); err == nil {
		edited = at.UTC().Format(time.RFC3339Nano)
	}
	return e.Payload.ID + "@" + edited
}

// cut reports a text that Dispatch did not send whole.
func (e dispatchEvent) cut() bool { return e.Payload.Truncated || e.Payload.Omitted }

// read is the command that reads the whole text.
func (e dispatchEvent) read() string {
	switch p := e.Payload; {
	case e.Type == "comment.created":
		return "dispatch read --comment " + p.ID
	case e.Type == "message.created":
		return "dispatch read --message " + p.ID
	case strings.HasPrefix(e.Type, "ask.") && p.ID != "" && e.IssueKey != nil:
		return "dispatch read --ref dispatch://" + *e.IssueKey + "/ask/" + p.ID
	case e.IssueKey != nil:
		return "dispatch read --issue " + *e.IssueKey
	}
	return "dispatch read"
}

// text is the body, and how to read the rest where it was cut.
func (e dispatchEvent) text() string {
	if !e.cut() {
		return e.Payload.Body
	}
	return strings.TrimLeft(e.Payload.Body+"\n\n", "\n") + "(This is not all of it. Read it with: " + e.read() + ")"
}

// notFor reports an event that the agent does not get to see: its own, a quiet one on a topic that it
// follows, and news of what another session follows.
func (e dispatchEvent) notFor(session, topic string) bool {
	quiet := e.Notify != nil && !*e.Notify
	if e.Quiet != nil {
		quiet = *e.Quiet
	}
	own, _ := contracts.PerSessionFormOf(topic)
	switch {
	case e.Actor.Kind == "session" && e.Actor.ID == session:
		return true
	case quiet && strings.HasPrefix(topic, bus.DispatchTopicPrefix) && own.Session != session:
		return true
	}
	switch e.Type {
	case subscriptionRemoved, "ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed":
		return e.Payload.SessionID != session
	}
	return false
}

// fromAgent reports a message of a session that can be answered.
func fromAgent(e listenerwire.Envelope) bool {
	return e.Source == "agent" && e.SourceSession != "" && !strings.HasPrefix(e.SourceSession, contracts.LegionDaemonSessionPrefix)
}

// cardText is the text of a message that is not a person's own: a head with one field on each line, an
// empty line, and the body.
func cardText(e listenerwire.Envelope, topic string) string {
	var head strings.Builder
	line := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&head, "%s: %s\n", name, strings.Join(strings.Fields(value), " "))
		}
	}
	at := func(millis *int64) string {
		if millis == nil {
			return ""
		}
		return time.UnixMilli(*millis).UTC().Format(time.RFC3339)
	}
	head.WriteString("Envoy message\n")
	from := firstOf(e.SourceSession, e.Source, "unknown")
	if e.Sender != nil && e.Sender.Title != "" {
		from += " (" + e.Sender.Title + ")"
	}
	line("from", from)
	line("at", at(&e.IssuedAt))
	line("id", e.EventID)
	line("kept_at", at(e.KeptAt))
	line("by", at(e.ExpiresAt))
	line("urgency", e.Urgency)
	expects := string(e.ExpectsReply)
	if e.ExpectsReply == listenerwire.ExpectsReplyNone {
		expects = "false"
	}
	line("expects_reply", expects)
	line("re", e.InReplyTo)
	line("supersedes", e.Supersedes)
	line("topic", topic)
	line("payload_ref", e.PayloadRef)

	body, reply := firstOf(e.Payload, e.PayloadSummary), ""
	if fromAgent(e) {
		reply = "envoy send --message-file <file> " + e.SourceSession
	}
	event := dispatchEvent{}
	if e.Source == sourceDispatch {
		event = readDispatchEvent(e.Payload)
	}
	if event.Type == "" {
		if !strings.HasPrefix(body, strings.TrimSuffix(e.PayloadSummary, "…")) {
			line("summary", e.PayloadSummary)
		}
	} else {
		what, issue := event.Type, ""
		if event.IssueKey != nil {
			what, issue = what+" on "+*event.IssueKey, " --issue "+*event.IssueKey
		}
		if event.Actor.ID != "" {
			what += " by " + event.Actor.String()
		}
		line("dispatch", what)
		p := event.Payload
		body = p.Body
		switch {
		case event.Type == "comment.created":
			reply = "dispatch comment --reply-to " + p.ID + " --body-file <file>"
			if p.AskID != nil {
				line("question", p.AskQuestion)
				reply = "dispatch comment --reply-to-ask " + *p.AskID + " --body-file <file>"
			}
		case event.Type == "message.created":
			reply = "dispatch message" + issue + " --in-reply-to " + p.ID + " --body-file <file>"
		case strings.HasPrefix(event.Type, "ask.") && p.ID != "":
			reply = "dispatch comment --reply-to-ask " + p.ID + " --body-file <file>"
			if event.Type == "ask.answered" && p.Answer != nil {
				line("question", p.Question)
				body = strings.Trim(strings.Join(p.Answer.Selected, ", ")+"\n\n"+p.Answer.Text, "\n")
			}
		}
		if event.cut() {
			line("cut", "this is not all of it; read it with: "+event.read())
		}
		if body == "" {
			body = withoutEmpty(event.Raw)
		}
	}
	if e.ExpectsReply != listenerwire.ExpectsReplyNone {
		line("reply_with", reply)
	}
	return head.String() + "\n" + body
}

// withoutEmpty is raw without the fields that say nothing.
func withoutEmpty(raw json.RawMessage) string {
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return string(raw)
	}
	empty(fields)
	shown, err := json.Marshal(fields)
	if err != nil {
		return string(raw)
	}
	return string(shown)
}

// empty takes the empty fields out of v and reports whether nothing is left.
func empty(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		maps.DeleteFunc(v, func(_ string, field any) bool { return empty(field) })
		return len(v) == 0
	case []any:
		for _, item := range v {
			empty(item)
		}
		return len(v) == 0
	}
	return v == nil || v == "" || v == false
}
