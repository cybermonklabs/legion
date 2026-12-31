package beside

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const sourceDispatch = "dispatch"

const notConfirmed = "Dispatch does not confirm that a person wrote this."

// StoredMessage is what Dispatch says of a message (GET /api/v1/messages/{id}).
type StoredMessage struct {
	ID     string `json:"id"`
	Author struct {
		Kind string           `json:"kind"`
		ID   string           `json:"id"`
		Act  *json.RawMessage `json:"act"`
	} `json:"author"`
	Body        string           `json:"body"`
	IssueKey    *string          `json:"issue_key"`
	Target      *string          `json:"target"`
	BroadcastID *string          `json:"broadcast_id"`
	EditedAt    *time.Time       `json:"edited_at"`
	DeletedAt   *time.Time       `json:"deleted_at"`
	Deliveries  []StoredDelivery `json:"deliveries"`
	// Replaced is the session that this one took over from, where the message went to that one.
	Replaced string             `json:"-"`
	Pictures []acp.ContentBlock `json:"-"`
}

type StoredDelivery struct {
	Attempt     int        `json:"attempt"`
	WithdrawnAt *time.Time `json:"withdrawn_at"`
}

// version is the ID of the message with this text: the message's own for its first words, and with the
// time of the edit for corrected ones. So a repeat of the same words is a repeat after a restart too,
// and corrected words go in.
func (m *StoredMessage) version() string {
	if m == nil || m.EditedAt == nil {
		return ""
	}
	return m.ID + "@" + m.EditedAt.UTC().Format(time.RFC3339Nano)
}

// gone reports whether the message was deleted or its newest delivery was taken back.
func (m *StoredMessage) gone() bool {
	if m == nil {
		return false
	}
	var newest StoredDelivery
	for _, d := range m.Deliveries {
		if d.Attempt >= newest.Attempt {
			newest = d
		}
	}
	return m.DeletedAt != nil || newest.WithdrawnAt != nil
}

// byPersonFor reports whether a person wrote the message to this session alone, and not a program
// with the person's login.
func (m *StoredMessage) byPersonFor(session string) bool {
	if m == nil || m.Target == nil || m.IssueKey != nil || m.BroadcastID != nil {
		return false
	}
	to := *m.Target == "session:"+session || m.Replaced != "" && *m.Target == "session:"+m.Replaced
	return to && m.Author.Kind == "user" && m.Author.ID != "" && m.Author.Act == nil
}

// dispatchEvent is what this program reads of an event in Dispatch's envelopes.
type dispatchEvent struct {
	Type     string  `json:"type"`
	IssueKey *string `json:"issue_key"`
	Actor    struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
	Notify *bool `json:"notify"`
	Quiet  *bool `json:"quiet"`
	// Delivery is there when Dispatch aimed the event at one session.
	Delivery *json.RawMessage `json:"-"`
	Payload  struct {
		ID          string   `json:"id"`
		SessionID   string   `json:"session_id"`
		Topics      []string `json:"topics"`
		Body        string   `json:"body"`
		Truncated   bool     `json:"body_truncated"`
		Omitted     bool     `json:"payload_omitted"`
		AskID       *string  `json:"ask_id"`
		AskQuestion string   `json:"ask_question"`
		Question    string   `json:"question"`
		Answer      *struct {
			Selected []string `json:"selected"`
			Text     string   `json:"text"`
		} `json:"answer"`
		Author struct {
			Kind string `json:"kind"`
		} `json:"author"`
	} `json:"-"`
	Raw json.RawMessage `json:"payload"`
}

// readDispatchEvent reads what it can: an event of another shape is shown as it came. Dispatch sends an
// event that it aims at one session inside {"event": ..., "delivery": ...}, and one of a topic alone.
func readDispatchEvent(payload string) dispatchEvent {
	var aimed struct {
		Event    json.RawMessage  `json:"event"`
		Delivery *json.RawMessage `json:"delivery"`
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
	case "subscription.removed", "ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed":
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
func cardText(e listenerwire.Envelope, topic, note string) string {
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
		if note == "" && event.Actor.ID != "" {
			what += " by " + event.Actor.ID
		}
		line("dispatch", what)
		read := ""
		p := event.Payload
		body = p.Body
		switch {
		case event.Type == "comment.created":
			reply, read = "dispatch comment --reply-to "+p.ID+" --body-file <file>", "dispatch read --comment "+p.ID
			if p.AskID != nil {
				line("question", p.AskQuestion)
				reply = "dispatch comment --reply-to-ask " + *p.AskID + " --body-file <file>"
			}
		case event.Type == "message.created":
			reply, read = "dispatch message"+issue+" --in-reply-to "+p.ID+" --body-file <file>", "dispatch read --message "+p.ID
		case strings.HasPrefix(event.Type, "ask.") && p.ID != "":
			reply = "dispatch comment --reply-to-ask " + p.ID + " --body-file <file>"
			if event.IssueKey != nil {
				read = "dispatch read --ref dispatch://" + *event.IssueKey + "/ask/" + p.ID
			}
			if event.Type == "ask.answered" && p.Answer != nil {
				line("question", p.Question)
				body = strings.Trim(strings.Join(p.Answer.Selected, ", ")+"\n\n"+p.Answer.Text, "\n")
			}
		}
		if p.Truncated || p.Omitted {
			line("cut", "this is not all of it; read it with: "+firstOf(read, "dispatch read"+issue))
		}
		if body == "" && note == "" {
			body = withoutEmpty(event.Raw)
		}
	}
	if e.ExpectsReply != listenerwire.ExpectsReplyNone {
		line("reply_with", reply)
	}
	line("note", note)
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
