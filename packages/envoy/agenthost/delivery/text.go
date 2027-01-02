package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const sourceDispatch = "dispatch"

type dispatchEvent struct {
	Type     string           `json:"type"`
	IssueKey *string          `json:"issue_key"`
	Actor    dispatchActor    `json:"actor"`
	Notify   *bool            `json:"notify"`
	Quiet    *bool            `json:"quiet"`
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
		Author      dispatchActor `json:"author"`
		Target      string        `json:"target"`
		IssueKey    *string       `json:"issue_key"`
		BroadcastID *string       `json:"broadcast_id"`
		Direct      string        `json:"direct_session_id"`
		EditedAt    string        `json:"edited_at"`
	} `json:"-"`
	Raw json.RawMessage `json:"payload"`
}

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
	p := e.Payload
	direct := e.Type == "message.created" || e.Type == "comment.created" && p.Direct != ""
	return direct && e.Delivery != nil && p.ID != "" && p.Author.Kind == "user"
}

func (e dispatchEvent) byPersonFor(session string, handedOver bool) bool {
	p := e.Payload
	to := p.Direct
	if target, named := strings.CutPrefix(p.Target, "session:"); named {
		to = target
	}
	return (to == session || handedOver && to != "") && p.IssueKey == nil && p.BroadcastID == nil && p.Author.Kind == "user" && p.Author.ID != "" && p.Author.Act == nil
}

func handedOver(e listenerwire.Envelope) bool {
	return strings.HasPrefix(e.DedupeKey, contracts.TakeoverKeyPrefix) || strings.HasPrefix(e.DedupeKey, PublishDedupePrefix+"takeover.")
}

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

func (e dispatchEvent) cut() bool { return e.Payload.Truncated || e.Payload.Omitted }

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

func (e dispatchEvent) text() string {
	if !e.cut() {
		return e.Payload.Body
	}
	return strings.TrimLeft(e.Payload.Body+"\n\n", "\n") + "(This is not all of it. Read it with: " + e.read() + ")"
}

func (e dispatchEvent) notFor(session, topic string) bool {
	quiet := e.Notify != nil && !*e.Notify
	if e.Quiet != nil {
		quiet = *e.Quiet
	}
	own, _ := contracts.PerSessionFormOf(topic)
	switch {
	case e.Actor.Kind == "session" && e.Actor.ID == session:
		return true
	case quiet && strings.HasPrefix(topic, DispatchTopicPrefix) && own.Session != session:
		return true
	}
	switch e.Type {
	case "subscription.removed", "ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed":
		return e.Payload.SessionID != session
	}
	return false
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~=-]*$`)

func fromAgent(e listenerwire.Envelope) bool {
	return e.Source == "agent" && e.SourceSession != "" && !strings.HasPrefix(e.SourceSession, contracts.LegionDaemonSessionPrefix)
}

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
	if fromAgent(e) && plainWord.MatchString(e.SourceSession) {
		reply = "envoy session send " + e.SourceSession + " --in-reply-to " + e.EventID + " --message-file <file>"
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
		what := event.Type
		if event.IssueKey != nil {
			what += " on " + *event.IssueKey
		}
		if event.Actor.ID != "" {
			what += " by " + event.Actor.String()
		}
		line("dispatch", what)
		p := event.Payload
		body = p.Body
		reply = dispatchReply(event)
		switch {
		case event.Type == "comment.created" && p.AskID != nil:
			line("question", p.AskQuestion)
		case event.Type == "ask.answered" && p.ID != "" && p.Answer != nil:
			line("question", p.Question)
			body = strings.Trim(strings.Join(p.Answer.Selected, ", ")+"\n\n"+p.Answer.Text, "\n")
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

func dispatchReply(event dispatchEvent) string {
	p := event.Payload
	switch {
	case event.Type == "comment.created" && p.AskID != nil:
		return "dispatch comment --reply-to-ask " + *p.AskID + " --body-file <file>"
	case event.Type == "comment.created":
		return "dispatch comment --reply-to " + p.ID + " --body-file <file>"
	case event.Type == "message.created":
		issue := ""
		if event.IssueKey != nil {
			issue = " --issue " + *event.IssueKey
		}
		return "dispatch message" + issue + " --in-reply-to " + p.ID + " --body-file <file>"
	case strings.HasPrefix(event.Type, "ask.") && p.ID != "":
		return "dispatch comment --reply-to-ask " + p.ID + " --body-file <file>"
	}
	return ""
}

func replyWith(e listenerwire.Envelope, event dispatchEvent) *abi.ReplyHint {
	if e.ExpectsReply == listenerwire.ExpectsReplyNone {
		return nil
	}
	if command := dispatchReply(event); command != "" {
		return &abi.ReplyHint{Command: command}
	}
	if !fromAgent(e) {
		return nil
	}
	args := []abi.ReplyArg{{Name: "session_id", Value: e.SourceSession}}
	if e.EventID != "" {
		args = append(args, abi.ReplyArg{Name: "in_reply_to", Value: e.EventID})
	}
	return &abi.ReplyHint{Tool: "envoy_send", Args: append(args, abi.ReplyArg{Name: "message", Value: "..."})}
}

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
