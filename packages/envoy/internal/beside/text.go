package beside

import (
	"encoding/json"
	"fmt"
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
	Notify   *bool            `json:"notify"`
	Quiet    *bool            `json:"quiet"`
	Delivery *json.RawMessage `json:"delivery"`
	Payload  struct {
		ID        string `json:"id"`
		SessionID string `json:"session_id"`
		Body      string `json:"body"`
		Truncated bool   `json:"body_truncated"`
		Omitted   bool   `json:"payload_omitted"`
		Author    struct {
			Kind string `json:"kind"`
		} `json:"author"`
	} `json:"-"`
	Raw json.RawMessage `json:"payload"`
}

// readDispatchEvent reads what it can: an event of another shape is shown as it came.
func readDispatchEvent(payload string) dispatchEvent {
	var event dispatchEvent
	if json.Unmarshal([]byte(payload), &event) != nil {
		return dispatchEvent{}
	}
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
	if e.Source == "agent" && e.SourceSession != "" && !strings.HasPrefix(e.SourceSession, contracts.LegionDaemonSessionPrefix) {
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
		switch event.Type {
		case "comment.created":
			reply, read = "dispatch comment --reply-to "+event.Payload.ID+" --body-file <file>", "dispatch read --comment "+event.Payload.ID
		case "message.created":
			reply, read = "dispatch message"+issue+" --in-reply-to "+event.Payload.ID+" --body-file <file>", "dispatch read --message "+event.Payload.ID
		}
		if event.Payload.Truncated || event.Payload.Omitted {
			line("cut", "this is not all of it; read it with: "+firstOf(read, "dispatch read"+issue))
		}
		body = event.Payload.Body
		if body == "" && note == "" {
			body = string(event.Raw)
		}
	}
	if e.ExpectsReply != listenerwire.ExpectsReplyNone {
		line("reply_with", reply)
	}
	line("note", note)
	return head.String() + "\n" + body
}
