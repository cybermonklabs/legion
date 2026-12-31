package envoytools

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/listenerwire"
)

const duplicateWindowHours = 72

const unresponsiveRule = "An unresponsive session is not dead: it keeps its role claims and its issue claims, and a " +
	"message sent to it is stored until it answers. Start no replacement for it and take no claim " +
	"from it until it is gone, or until 20 minutes have passed since its last_seen, the time of its last registration."

const storedOnce = "an earlier attempt under the same idempotency_key was already stored, so this one stored no second copy"

func secondsText(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05Z") }

func isoText(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z") }

type sent struct {
	Message        string `json:"message"`
	EventID        string `json:"event_id"`
	Recipient      string `json:"recipient"`
	RecipientState string `json:"recipient_state,omitempty"`
	Confirmed      bool   `json:"confirmed"`
	State          string `json:"state"`
	LastSeen       int64  `json:"last_seen,omitempty"`
}

// sentOf is a direct message the listener took: its recipient (the target when the answer names
// none), whether the answer named it, its state and the recipient's state, as the send's
// confirmation text says them.
func sentOf(answer listenerwire.SendResponse, target string) sent {
	out := sent{EventID: answer.EventID, Recipient: answer.Recipient, Confirmed: answer.Recipient != ""}
	if out.Recipient == "" {
		out.Recipient = target
	}
	if answer.LastSeen > 0 {
		out.LastSeen = answer.LastSeen
	}
	switch answer.State {
	case "stopped", "no_receiver":
		out.State = answer.State
	default:
		out.State = "connected"
	}
	if out.State != "no_receiver" {
		out.RecipientState = string(answer.RecipientState)
		if out.RecipientState == "" {
			out.RecipientState = "live"
		}
	}
	out.Message = sendText(out, answer.Duplicate)
	return out
}

func sendText(s sent, duplicate bool) string {
	if s.State == "stopped" || s.State == "no_receiver" {
		var waits string
		if s.State == "stopped" {
			seen := ""
			if s.LastSeen > 0 {
				seen = " (last seen " + secondsText(s.LastSeen) + ")"
			}
			waits = fmt.Sprintf("the session is stopped%s; if it runs again within %d hours, it gets the message", seen, duplicateWindowHours)
		} else {
			waits = fmt.Sprintf("the session runs but takes no message into its conversation now; the message is stored, and if the session takes messages within %d hours, it gets the message", duplicateWindowHours)
		}
		if duplicate {
			return fmt.Sprintf("queued once for %s: %s; %s", s.Recipient, storedOnce, waits)
		}
		return fmt.Sprintf("queued %s for %s: %s", s.EventID, s.Recipient, waits)
	}
	if duplicate {
		return fmt.Sprintf("sent to %s once: %s", s.Recipient, storedOnce)
	}
	state := s.RecipientState
	if state == "unresponsive" {
		since := ""
		if s.LastSeen > 0 {
			since = " since " + isoText(s.LastSeen)
		}
		state = "unresponsive" + since + ", so it is stored until that session answers; " + unresponsiveRule
	}
	unconfirmed := ""
	if !s.Confirmed {
		unconfirmed = " (recipient unconfirmed by listener)"
	}
	return fmt.Sprintf("sent %s to %s (%s)%s", s.EventID, s.Recipient, state, unconfirmed)
}

type kept struct {
	Message   string `json:"message"`
	EventID   string `json:"event_id"`
	Recipient string `json:"recipient"`
	State     string `json:"state"`
	Kept      bool   `json:"kept"`
	KeptUntil int64  `json:"kept_until,omitempty"`
	Holder    string `json:"holder,omitempty"`
}

// keptOf is a direct message the listener answered 202: no live session took it, and the listener
// keeps it until kept_until.
func keptOf(answer listenerwire.KeptSendResponse, target string) kept {
	out := kept{EventID: answer.EventID, Recipient: answer.Recipient, State: "kept", Kept: true, KeptUntil: answer.KeptUntil, Holder: answer.Holder}
	if out.Recipient == "" {
		out.Recipient = target
	}
	until := ""
	if out.KeptUntil > 0 {
		until = " until " + isoText(out.KeptUntil)
	}
	out.Message = fmt.Sprintf("kept %s for %s: no live session took it now, so the listener keeps it%s; the session gets it if it takes messages before then", out.EventID, out.Recipient, until)
	return out
}

type keyTaken struct {
	Message   string `json:"message"`
	EventID   string `json:"event_id"`
	Topic     string `json:"topic"`
	Delivered bool   `json:"delivered"`
	KeyTaken  bool   `json:"key_taken"`
}

var keyTakenAgain = map[string]string{
	"envoy_send":    "send it again without an idempotency_key; Envoy gives it a new one",
	"envoy_publish": "publish it again; Envoy gives every publish a new idempotency_key",
}

// keyTakenOf is a write whose idempotency key another sender's message holds: Envoy stored
// nothing for the caller, and raw is the other message, scrubbed of its sender and body.
func keyTakenOf(raw []byte, tool string) keyTaken {
	var held listenerwire.SendResponse
	_ = json.Unmarshal(raw, &held)
	return keyTaken{
		Message: fmt.Sprintf("not delivered: another sender's message (%s) already holds this idempotency_key, so Envoy stored nothing for you; %s", held.EventID, keyTakenAgain[tool]),
		EventID: held.EventID, Topic: held.Topic, KeyTaken: true,
	}
}

type published struct {
	Message             string `json:"message"`
	EventID             string `json:"event_id"`
	Topic               string `json:"topic"`
	Holder              string `json:"holder,omitempty"`
	HolderState         string `json:"holder_state,omitempty"`
	LastSeen            int64  `json:"last_seen,omitempty"`
	Recipients          *int   `json:"recipients,omitempty"`
	RecipientsConnected *int   `json:"recipients_connected,omitempty"`
	Kept                bool   `json:"kept,omitempty"`
	KeptReason          string `json:"kept_reason,omitempty"`
	KeptUntil           int64  `json:"kept_until,omitempty"`
}

// publishedOf is a publication the listener took, kept for a role included. senderNamed says
// whether it named a sending session, which the expiry notice of a kept message goes to.
func publishedOf(answer listenerwire.PublishResponse, senderNamed bool) published {
	out := published{
		EventID: answer.EventID, Topic: answer.Topic, Holder: answer.Holder, HolderState: string(answer.HolderState),
		Recipients: answer.Recipients, RecipientsConnected: answer.RecipientsConnected,
		Kept: answer.Kept, KeptReason: string(answer.KeptReason), KeptUntil: answer.KeptUntil,
	}
	if answer.LastSeen != nil && *answer.LastSeen > 0 {
		out.LastSeen = *answer.LastSeen
	}
	out.Message = publishText(out, senderNamed)
	return out
}

func publishText(p published, senderNamed bool) string {
	head := "published " + p.EventID
	if p.Recipients != nil && *p.Recipients == 0 {
		return fmt.Sprintf("%s; no other session subscribes to %s, so no other session gets it", head, p.Topic)
	}
	if p.Recipients != nil {
		sessions := fmt.Sprintf("%d other sessions", *p.Recipients)
		if *p.Recipients == 1 {
			sessions = "1 other session"
		}
		running := ""
		if p.RecipientsConnected != nil {
			running = fmt.Sprintf(" (%d running now)", *p.RecipientsConnected)
		}
		return fmt.Sprintf("%s to %s%s", head, sessions, running)
	}
	sentences := []string{head + "."}
	switch {
	case p.Kept:
		lapsed := p.KeptReason == "holder_lapsed"
		why := "no live session holds the role now"
		if lapsed {
			holder := ""
			if p.Holder != "" {
				holder = " " + p.Holder
			}
			state := p.HolderState
			if state == "" {
				state = "not live"
			}
			why = fmt.Sprintf("its holder%s is %s, so no live session holds the role now", holder, state)
		}
		until := ""
		if p.KeptUntil > 0 {
			until = " until " + isoText(p.KeptUntil)
		}
		sentences = append(sentences, fmt.Sprintf("Envoy kept it for the role%s: %s.", until, why))
		if p.KeptUntil > 0 {
			sentences = append(sentences, "The next session to hold the role before then gets it.")
			if senderNamed {
				sentences = append(sentences, "If none does, Envoy drops it and sends you a message that names it, unless it drops it more than an hour late.")
			}
		} else {
			sentences = append(sentences, "Envoy did not say until when it keeps it.")
		}
		if lapsed && p.HolderState == "unresponsive" {
			sentences = append(sentences, unresponsiveRule)
		}
	case p.Holder != "":
		state := ""
		if p.HolderState != "" {
			state = " (" + p.HolderState + ")"
		}
		sentences = append(sentences, fmt.Sprintf("Its role holder is %s%s.", p.Holder, state))
	}
	return strings.Join(sentences, " ")
}

type interestRow struct {
	SessionID string   `json:"session_id"`
	MachineID string   `json:"machine_id"`
	Dir       string   `json:"dir"`
	Topics    []string `json:"topics"`
}

// rowOf is the calling session's row as the agent socket names it, with extra topics added after
// its own.
func rowOf(session *agentsocket.Session, extra ...string) interestRow {
	row := interestRow{Topics: []string{}}
	if session == nil {
		return row
	}
	row.SessionID, row.MachineID, row.Dir = session.Session, session.MachineID, session.Dir
	seen := map[string]bool{}
	for _, t := range session.Topics {
		if !seen[t.Topic] {
			seen[t.Topic] = true
			row.Topics = append(row.Topics, t.Topic)
		}
	}
	for _, t := range extra {
		if !seen[t] {
			seen[t] = true
			row.Topics = append(row.Topics, t)
		}
	}
	return row
}

type subscribed struct {
	interestRow
	Warnings []string                   `json:"warnings,omitempty"`
	Refused  []agentsocket.TopicRefusal `json:"refused,omitempty"`
}

type registrationFailed struct {
	Added             []string `json:"added"`
	RegistrationError string   `json:"registrationError"`
}

type unsubscribed struct {
	Removed           []string `json:"removed"`
	Kept              []string `json:"kept"`
	RegistrationError string   `json:"registrationError,omitempty"`
}

type listed struct {
	interestRow
	Interests         []agentsocket.Topic        `json:"interests"`
	Refused           []agentsocket.TopicRefusal `json:"refused,omitempty"`
	RegistrationError string                     `json:"registrationError,omitempty"`
}

type claimed struct {
	interestRow
	Role     string   `json:"role"`
	Released string   `json:"released,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

type whoami struct {
	SessionID string `json:"session_id"`
	MachineID string `json:"machine_id"`
	Dir       string `json:"dir"`
}

type delivery struct {
	EventID string `json:"event_id"`
	At      string `json:"at"`
	From    string `json:"from"`
	Summary string `json:"summary"`
	Topic   string `json:"topic"`
	State   string `json:"state"`
}

// roleHolder is a role's holder with today's members; holder_state is the listener's state of the
// holder when the listener names none.
type roleHolder struct {
	Role             string `json:"role"`
	Holder           string `json:"holder"`
	Host             string `json:"host,omitempty"`
	LastSeen         int64  `json:"last_seen"`
	State            string `json:"state"`
	HolderState      string `json:"holder_state,omitempty"`
	ClientInstanceID string `json:"client_instance_id,omitempty"`
	HandedBack       *bool  `json:"handed_back,omitempty"`
}

type todaysDelivery struct {
	EventID string `json:"event_id"`
	At      string `json:"at"`
	From    string `json:"from"`
	Summary string `json:"summary"`
}

type sessionItem struct {
	SessionID      string   `json:"session_id"`
	MachineID      string   `json:"machine_id"`
	Host           string   `json:"host,omitempty"`
	MachineLabel   string   `json:"machine_label,omitempty"`
	Dir            string   `json:"dir"`
	Port           int      `json:"port"`
	Title          string   `json:"title"`
	Topics         []string `json:"topics"`
	Roles          []string `json:"roles"`
	Capabilities   []string `json:"capabilities"`
	SelfSubscribed bool     `json:"self_subscribed"`
	LastSeen       int64    `json:"last_seen,omitempty"`
	State          string   `json:"state"`
	Plugin         string   `json:"plugin,omitempty"`
	PluginVersion  string   `json:"plugin_version,omitempty"`
	Delivery       string   `json:"delivery,omitempty"`
}

func sessionItemOf(s listenerwire.SessionInfo) sessionItem {
	return sessionItem{
		SessionID: s.SessionID, MachineID: s.MachineID, Host: s.Host, MachineLabel: s.MachineLabel, Dir: s.Dir, Port: s.Port,
		Title: s.Title, Topics: list(s.Topics), Roles: list(s.Roles), Capabilities: list(s.Capabilities), SelfSubscribed: s.SelfSubscribed,
		LastSeen: max(s.LastSeen, 0), State: string(s.State), Plugin: s.Plugin, PluginVersion: s.PluginVersion, Delivery: s.Delivery,
	}
}

type slackPosted struct {
	Channel string `json:"channel"`
	Thread  string `json:"thread_ts,omitempty"`
	TS      string `json:"ts"`
}

func list[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
