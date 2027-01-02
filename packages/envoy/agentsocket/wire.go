// Package agentsocket calls Envoy's local Unix socket and checks a Go harness's write grant.
package agentsocket

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Error describes a refused socket call or a local write with an unknown outcome. Retryable says
// whether a second try of the same command can help: true for not_connected, the socket's 503 and
// a socket that does not answer; false for every other refusal, for an unknown outcome and for
// CANCELLED, a call whose context ended first. The text says whether a second try can help for
// not_connected and for refused (403).
type Error struct {
	Code      string
	Detail    string
	Applied   string
	Status    int
	Retryable bool
	cause     error
}

func (e *Error) Error() string {
	text := fmt.Sprintf("envoy socket: %s: %s", e.Code, e.Detail)
	switch {
	case e.Retryable:
		text += " (a second try can help)"
	case e.Code == "refused":
		text += " (a second try does not help)"
	}
	return text
}

// Unwrap gives the context's error of a CANCELLED call, and nil for any other code.
func (e *Error) Unwrap() error { return e.cause }

// ReplyAddress distinguishes an absent member, a JSON null and an explicit address.
type ReplyAddress struct {
	Present bool
	Value   *string
}

// UnmarshalJSON retains explicit null as a present member.
func (a *ReplyAddress) UnmarshalJSON(data []byte) error {
	a.Present = true
	return json.Unmarshal(data, &a.Value)
}

// Topic is a followed topic and whether the local program, the registry or both list it.
type Topic struct {
	Topic  string `json:"topic"`
	Source string `json:"source"`
}

// TopicRefusal gives the topic and Envoy's reason.
type TopicRefusal struct {
	Topic  string `json:"topic"`
	Reason string `json:"reason"`
}

// Session is the socket conversation, with presence, topic and turn information.
type Session struct {
	Session           string         `json:"session"`
	Title             string         `json:"title"`
	MachineID         string         `json:"machine_id"`
	Dir               string         `json:"dir"`
	Role              string         `json:"role,omitempty"`
	Connected         bool           `json:"connected"`
	Topics            []Topic        `json:"topics"`
	Refused           []TopicRefusal `json:"refused"`
	RegistrationError string         `json:"registration_error,omitempty"`
	TurnMode          string         `json:"turn_mode,omitempty"`
	ReplyGrant        *ReplyGrant    `json:"reply_grant,omitempty"`
	ReplyAddress      ReplyAddress   `json:"reply_address"`
	Transport         string         `json:"transport,omitempty"`
	Build             string         `json:"build,omitempty"`
}

// UnmarshalJSON decodes a GET /session answer. A session member that is no JSON string keeps its
// JSON text, which is no session id, so the answer is an invalid session and not an unreadable
// answer; an absent or null member is the empty session.
func (s *Session) UnmarshalJSON(data []byte) error {
	type plain Session
	var decoded struct {
		plain
		Session json.RawMessage `json:"session"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*s = Session(decoded.plain)
	raw := bytes.TrimSpace(decoded.Session)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		s.Session = ""
		return nil
	}
	if json.Unmarshal(raw, &s.Session) != nil {
		s.Session = string(raw)
	}
	return nil
}

// DirectSource is the reply address for a direct message. Publish and broker trade use Session.
func (s Session) DirectSource() string {
	if !s.ReplyAddress.Present {
		return s.Session
	}
	if s.ReplyAddress.Value == nil {
		return ""
	}
	return *s.ReplyAddress.Value
}

// SubscribeAnswer reports the added, known and refused topics and the registration status.
type SubscribeAnswer struct {
	Added             []string       `json:"added"`
	Already           []string       `json:"already"`
	Refused           []TopicRefusal `json:"refused"`
	Warnings          []string       `json:"warnings"`
	RegistrationError string         `json:"registration_error,omitempty"`
}

// UnsubscribeAnswer reports removed topics, topics kept and the registration status.
type UnsubscribeAnswer struct {
	Removed           []string `json:"removed"`
	Kept              []string `json:"kept"`
	RegistrationError string   `json:"registration_error,omitempty"`
}

// RoleAnswer reports the new role, any released role and Envoy's warnings.
type RoleAnswer struct {
	Role     string   `json:"role"`
	Released string   `json:"released,omitempty"`
	Warnings []string `json:"warnings"`
}

// InboxAnswer contains the newest messages the program received since it started.
type InboxAnswer struct {
	Messages []Message `json:"messages"`
}

// Message is an inbox entry with the sender that Envoy proved.
type Message struct {
	ID    string `json:"id"`
	At    string `json:"at"`
	From  string `json:"from"`
	Topic string `json:"topic"`
	Text  string `json:"text"`
	State string `json:"state"`
}

// ReplyGrant is the one route and destination a message turn may use.
type ReplyGrant struct {
	Recipient   string `json:"recipient"`
	Delivery    string `json:"delivery"`
	Route       string `json:"route"`
	Destination string `json:"destination"`
}

// Write names the pending operation and any key supplied by the caller.
type Write struct {
	Route       string
	Destination string
	Key         string
}

// PreparedWrite combines a permitted write's key and the session that permitted it.
type PreparedWrite struct {
	Key     string
	Session Session
}

// CheckWrite applies the Go harness policy to one observed session answer.
func CheckWrite(session Session, write Write) (PreparedWrite, error) {
	prepared := PreparedWrite{Key: write.Key, Session: session}
	switch session.TurnMode {
	case "assigned":
		return prepared, nil
	case "message":
		grant := session.ReplyGrant
		if grant == nil || grant.Recipient == "" || grant.Delivery == "" || grant.Destination == "" {
			return PreparedWrite{}, refusedWrite("the message turn has no complete reply grant")
		}
		if (grant.Route != "envoy.send" && grant.Route != "envoy.publish") || write.Route != grant.Route || write.Destination != grant.Destination {
			return PreparedWrite{}, refusedWrite("the reply grant does not permit this operation and destination")
		}
		prepared.Key = GrantIdempotencyKey(*grant)
		if write.Key != "" && write.Key != prepared.Key {
			return PreparedWrite{}, refusedWrite("the supplied key differs from the reply grant's key")
		}
		return prepared, nil
	default:
		return PreparedWrite{}, refusedWrite("the socket did not give a supported turn mode")
	}
}

func refusedWrite(detail string) *Error {
	return &Error{Code: "refused", Detail: detail, Applied: "no"}
}

// GrantIdempotencyKey hashes the compact UTF-8 JSON array used by the Go harness contract.
func GrantIdempotencyKey(grant ReplyGrant) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, v := range [...]string{"answer/v1", grant.Recipient, grant.Delivery, grant.Route, grant.Destination} {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for _, r := range strings.ToValidUTF8(v, string(utf8.RuneError)) {
			switch r {
			case '"', '\\':
				b.WriteByte('\\')
				b.WriteRune(r)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if r < 16 {
					b.WriteString(`\u000`)
					b.WriteString(strconv.FormatInt(int64(r), 16))
				} else if r < 32 {
					b.WriteString(`\u00`)
					b.WriteString(strconv.FormatInt(int64(r), 16))
				} else {
					b.WriteRune(r)
				}
			}
		}
		b.WriteByte('"')
	}
	b.WriteByte(']')
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:16])
}
