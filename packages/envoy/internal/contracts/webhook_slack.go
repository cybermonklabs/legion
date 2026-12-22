package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// SlackBody is the Events API body, including the signed URL verification handshake.
type SlackBody struct {
	Type      string          `json:"type"`
	Challenge json.RawMessage `json:"challenge"`
	TeamID    string          `json:"team_id"`
	EventID   string          `json:"event_id"`
	Event     SlackEvent      `json:"event"`
}

// DecodeSlackBody reads the receiver and mapper fields while tolerating wrong-typed optional fields.
func DecodeSlackBody(raw []byte) (SlackBody, error) {
	var body SlackBody
	err := decodeBody(raw, &body)
	return body, err
}

// SlackEvent is a message or another Events API event. Unread fields are not retained.
type SlackEvent struct {
	SlackMessageFields
	Type       string `json:"type"`
	Subtype    string `json:"subtype"`
	EventTS    string `json:"event_ts"`
	DeletedTS  string `json:"deleted_ts"`
	Username   string `json:"username"`
	BotProfile struct {
		Name string `json:"name"`
	} `json:"bot_profile"`
	Root struct {
		TS string `json:"ts"`
	} `json:"root"`
	Message slackChangedMessage `json:"message"`
}

// SlackMessageFields are the fields an event or its edited message carries.
type SlackMessageFields struct {
	Channel     string `json:"channel"`
	ChannelType string `json:"channel_type"`
	User        string `json:"user"`
	BotID       string `json:"bot_id"`
	Text        string `json:"text"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
	Edited      struct {
		User string `json:"user"`
	} `json:"edited"`
	Files       []slackFile `json:"files"`
	Blocks      []slackNode `json:"blocks"`
	Attachments []slackNode `json:"attachments"`
}
type slackChangedMessage struct {
	SlackMessageFields
	object bool
}

func (m *slackChangedMessage) UnmarshalJSON(raw []byte) error {
	m.object = len(raw) > 0 && raw[0] == '{'
	if !m.object {
		return nil
	}
	return decodeBody(raw, &m.SlackMessageFields)
}

type slackFile struct {
	Name     string `json:"name"`
	Filetype string `json:"filetype"`
	Title    string `json:"title"`
	object   bool
}

func (f *slackFile) UnmarshalJSON(raw []byte) error {
	type fields slackFile
	f.object = len(raw) > 0 && raw[0] == '{'
	if !f.object {
		return nil
	}
	return decodeBody(raw, (*fields)(f))
}
func (e *SlackEvent) message() *SlackMessageFields {
	if e.Subtype == "message_changed" && e.Message.object {
		return &e.Message.SlackMessageFields
	}
	return &e.SlackMessageFields
}
func slackString(message, event string) string {
	if message != "" {
		return message
	}
	return event
}
func (e *SlackEvent) files() []slackFile {
	m := e.message()
	if len(m.Files) > 0 {
		return m.Files
	}
	if e.Subtype == "message_changed" {
		return e.Files
	}
	return nil
}
func (e *SlackEvent) nodes(blocks bool) []slackNode {
	m := e.message()
	items, fallback := m.Attachments, e.Attachments
	if blocks {
		items, fallback = m.Blocks, e.Blocks
	}
	if len(items) > 0 {
		return items
	}
	if e.Subtype == "message_changed" {
		return fallback
	}
	return nil
}
func (e *SlackEvent) kind() string {
	if e.Type == "app_mention" {
		return "mention"
	}
	return "message"
}
func (e *SlackEvent) botName() string {
	if e.Username != "" {
		return e.Username
	}
	if e.BotProfile.Name != "" {
		return e.BotProfile.Name
	}
	return e.BotID
}

type SlackEnvelopeInput struct {
	Body             SlackBody
	EventID, TraceID string
}

func SlackEnvelope(input SlackEnvelopeInput) Envelope {
	b := &input.Body
	e := &b.Event
	team, channel := b.TeamID, e.Channel
	if team == "" {
		team = "unknown"
	}
	if channel == "" {
		channel = "unknown"
	}
	text := slackDeliveredText(b)
	return Envelope{EventID: input.EventID, Source: "slack", SourceEventID: b.EventID, Topic: SlackSubject(team, channel, e.kind()), DedupeKey: "slack." + b.EventID, IssuedAt: NowMillis(), PayloadSummary: slackSummary(b, text), Payload: slackPayload(b, text), TraceID: input.TraceID}
}
func SlackEnvelopes(input SlackEnvelopeInput) []Envelope {
	item := SlackEnvelope(input)
	b := &input.Body
	e := &b.Event
	if e.ThreadTS != "" && b.TeamID != "" && e.Channel != "" {
		copy := item
		copy.Topic = SlackThreadSubject(b.TeamID, e.Channel, e.ThreadTS, e.kind())
		return []Envelope{copy, item}
	}
	return []Envelope{item}
}
func slackSummary(b *SlackBody, text string) string {
	e := &b.Event
	m := e.message()
	channel := slackString(m.Channel, e.Channel)
	if channel == "" {
		channel = "unknown"
	}
	user := slackString(m.User, e.User)
	var summary string
	switch {
	case e.Type == "app_mention":
		summary = fmt.Sprintf("slack mention in %s from %s: %s", channel, user, first(text, 100))
	case e.Subtype == "":
		if thread := slackString(m.ThreadTS, e.ThreadTS); thread != "" {
			summary = fmt.Sprintf("slack thread reply in %s from %s (thread %s): %s", channel, user, thread, first(text, 100))
		} else {
			summary = fmt.Sprintf("slack message in %s from %s: %s", channel, user, first(text, 100))
		}
	case e.Subtype == "bot_message":
		summary = fmt.Sprintf("slack bot message in %s from %s: %s", channel, e.botName(), first(text, 100))
	case e.Subtype == "message_changed":
		summary = fmt.Sprintf("slack message edited in %s by %s at %s: %s", channel, user, slackString(m.TS, e.TS), first(text, 100))
	case e.Subtype == "message_deleted":
		summary = fmt.Sprintf("slack message deleted in %s: %s", channel, e.DeletedTS)
	default:
		summary = fmt.Sprintf("slack %s message in %s: %s", e.Subtype, channel, first(text, 100))
	}
	if files := e.files(); len(files) > 0 {
		label := files[0].Title
		if label == "" {
			label = files[0].Filetype
		}
		summary += fmt.Sprintf(" (%d file(s): %s)", len(files), first(label, 80))
	}
	return OneLineSummary(summary)
}
func slackPayload(b *SlackBody, text string) string {
	e := &b.Event
	m := e.message()
	data := map[string]string{"kind": e.kind(), "event_type": e.Type, "subtype": e.Subtype, "team_id": b.TeamID, "channel_id": slackString(m.Channel, e.Channel), "channel_type": slackString(m.ChannelType, e.ChannelType), "user_id": slackString(m.User, e.User), "bot_id": slackString(m.BotID, e.BotID), "bot_name": e.botName(), "ts": slackString(m.TS, e.TS), "event_ts": e.EventTS, "thread_ts": slackString(m.ThreadTS, e.ThreadTS)}
	if e.Subtype == "thread_broadcast" {
		data["root_ts"] = e.Root.TS
	}
	if text != "" {
		capped, truncated := capBody(text, maxEnvelopeTextRunes)
		data["text"] = capped
		if truncated {
			data["body_truncated"] = "true"
		}
	}
	if e.Subtype == "message_changed" {
		data["edited_by"] = m.Edited.User
	}
	if e.Subtype == "message_deleted" {
		data["deleted_ts"] = e.DeletedTS
	}
	if files := e.files(); len(files) > 0 {
		data["file_count"] = strconv.Itoa(len(files))
		var pairs []string
		for _, f := range files {
			if len(pairs) == 10 {
				break
			}
			if f.object {
				pairs = append(pairs, f.Name+"|"+f.Filetype)
			}
		}
		data["files"] = strings.Join(pairs, ",")
	}
	if a := e.nodes(false); len(a) > 0 {
		data["attachment_count"] = strconv.Itoa(len(a))
	}
	return payloadJSON(data)
}

// slackNode is the recursive Block Kit/attachment union the text walker reads. Objects keep only
// display strings, their type, and nested containers; scalar metadata is discarded. Arrays retain
// index order. A single token pass decodes each tree, including unknown future container names.
type slackNode struct {
	kind   byte
	text   string
	fields []slackField
	items  []slackNode
}
type slackField struct {
	name  string
	value slackNode
}

var slackDisplayFields = []string{"pretext", "author_name", "author_subname", "title", "text", "alt_text", "value", "footer"}

const slackFallbackField = "fallback"

func (n *slackNode) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	value, err := readSlackNode(decoder)
	*n = value
	return err
}
func readSlackNode(d *json.Decoder) (slackNode, error) {
	token, err := d.Token()
	if err != nil {
		return slackNode{}, err
	}
	var node slackNode
	switch t := token.(type) {
	case string:
		node.kind = 's'
		node.text = t
	case json.Delim:
		switch t {
		case '[':
			node.kind = 'a'
			for d.More() {
				item, err := readSlackNode(d)
				if err != nil {
					return node, err
				}
				node.items = append(node.items, item)
			}
			_, err = d.Token()
		case '{':
			node.kind = 'o'
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return node, err
				}
				name := key.(string)
				value, err := readSlackNode(d)
				if err != nil {
					return node, err
				}
				node.fields = append(node.fields, slackField{name, value})
			}
			_, err = d.Token()
			// Stable sorting retains the final occurrence of a duplicate key, as JSON object decoding does.
			slices.SortStableFunc(node.fields, func(a, b slackField) int { return strings.Compare(a.name, b.name) })
			kept := node.fields[:0]
			for i, f := range node.fields {
				if i+1 < len(node.fields) && node.fields[i+1].name == f.name {
					continue
				}
				if f.value.kind == 'o' || f.value.kind == 'a' || slices.Contains(slackDisplayFields, f.name) || f.name == "type" || f.name == slackFallbackField {
					kept = append(kept, f)
				}
			}
			node.fields = kept
		}
	}
	return node, err
}
func (n *slackNode) field(key string) *slackNode {
	for i := range n.fields {
		if n.fields[i].name == key {
			return &n.fields[i].value
		}
	}
	return nil
}
func (n *slackNode) stringField(key string) string {
	if v := n.field(key); v != nil && v.kind == 's' {
		return v.text
	}
	return ""
}

// slackWalkPieces keeps the old display-key ranking, alphabetical container tail, per-object
// duplicate strings, subtree fallback suppression and one measurement of the outer rich_text.
func slackWalkPieces(node *slackNode, measure string, visit func(string) bool) bool {
	switch node.kind {
	case 'a':
		for i := range node.items {
			if !slackWalkPieces(&node.items[i], measure, visit) {
				return false
			}
		}
	case 'o':
		if measure != "" && node.stringField("type") == "rich_text" {
			if slackOwnWordsOnly(node, measure) {
				return true
			}
			measure = ""
		}
		fallback := node.stringField(slackFallbackField)
		if strings.TrimSpace(fallback) != "" {
			said := false
			if !slackWalkObject(node, measure, func(piece string) bool { said = said || piece == fallback; return visit(piece) }) {
				return false
			}
			return said || visit(fallback)
		}
		return slackWalkObject(node, measure, visit)
	}
	return true
}
func slackWalkObject(node *slackNode, measure string, visit func(string) bool) bool {
	var yielded []string
	for _, key := range slackDisplayFields {
		value := node.field(key)
		if value == nil {
			continue
		}
		if value.kind != 's' {
			if !slackWalkPieces(value, measure, visit) {
				return false
			}
		} else if strings.TrimSpace(value.text) != "" && !slices.Contains(yielded, value.text) {
			yielded = append(yielded, value.text)
			if !visit(value.text) {
				return false
			}
		}
	}
	for i := range node.fields {
		f := &node.fields[i]
		if f.value.kind == 's' || slices.Contains(slackDisplayFields, f.name) {
			continue
		}
		if !slackWalkPieces(&f.value, measure, visit) {
			return false
		}
	}
	return true
}
func slackOwnWordsOnly(node *slackNode, own string) bool {
	only := true
	slackWalkPieces(node, "", func(piece string) bool { only = strings.Contains(own, piece); return only })
	return only
}

var slackOwnTextEntities = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")

func slackDeliveredText(b *SlackBody) string {
	e := &b.Event
	if e.Subtype == "message_deleted" {
		return ""
	}
	m := e.message()
	own := slackString(m.Text, e.Text)
	var walk slackTextWalk
	if strings.TrimSpace(own) != "" {
		walk.own = slackOwnTextEntities.Replace(own)
	}
	walk.takeOwn(own)
	for _, blocks := range []bool{true, false} {
		nodes := e.nodes(blocks)
		for i := range nodes {
			walk.walk(&nodes[i])
		}
	}
	return walk.text
}
