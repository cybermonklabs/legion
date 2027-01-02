package abi

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/listenerwire"
)

type Frame struct {
	Subject string
	Reply   string
	Header  map[string][]string
	Data    []byte
}

type Inbound interface {
	Run(ctx context.Context) error
	Subscribe(subject string) error
	Publish(subject string, data []byte) error
	Frames() <-chan Frame
	Connected() bool
	Flush(ctx context.Context) error
}

type Registrar interface {
	Register(ctx context.Context, r Registration) (Answer, error)
	Follow(ctx context.Context, topics []string) (FollowAnswer, error)
	Unfollow(ctx context.Context, topics []string) (FollowAnswer, error)
	Role(ctx context.Context, want string) (RoleAnswer, error)
	End(ctx context.Context) error
	Describe(ctx context.Context) (SessionView, error)
}

// Sink shows the messages of a session to its agent. Deliver returns once the message is queued for
// display and never waits for the display itself. The delivery engine calls it from one worker, in
// the order of the messages and never on the goroutine that reads the frames, so a slow Deliver holds
// up only the messages behind it. An error from Deliver means that the host did not take the message,
// and the listener sends it again. settled may be called from any goroutine, also before Deliver
// returns, and the engine confirms the frame only
// on Applied or AlreadyApplied. Withdraw asks the host to take back a delivered message that it has
// not settled yet, and says why; it comes after the Deliver of that message. A host that has shown
// the message, or that cannot take it back, still settles it.
type Sink interface {
	Deliver(ctx context.Context, m Message, settled func(Evidence)) error
	Withdraw(id string, why string)
	Sources(ctx context.Context) ([]Source, error)
}

type Store interface {
	Append(ctx context.Context, rec Record) error
	Load(ctx context.Context) ([]Record, error)
	FlushState(ctx context.Context) error
}

type Registration listenerwire.SubscribeRequest

type Answer listenerwire.SubscribeResponse

type Topic = agentsocket.Topic

type TopicRefusal = agentsocket.TopicRefusal

// FollowAnswer represents either socket response. A non-nil empty slice writes [] for a member of that response.
type FollowAnswer struct {
	Added             []string       `json:"added,omitzero"`
	Already           []string       `json:"already,omitzero"`
	Refused           []TopicRefusal `json:"refused,omitzero"`
	Warnings          []string       `json:"warnings,omitzero"`
	Removed           []string       `json:"removed,omitzero"`
	Kept              []string       `json:"kept,omitzero"`
	RegistrationError string         `json:"registration_error,omitempty"`
}

type RoleAnswer agentsocket.RoleAnswer

type SessionView struct {
	Session           string         `json:"session"`
	Title             string         `json:"title"`
	MachineID         string         `json:"machine_id"`
	Dir               string         `json:"dir"`
	Role              string         `json:"role,omitempty"`
	Connected         bool           `json:"connected"`
	Topics            []Topic        `json:"topics"`
	Refused           []TopicRefusal `json:"refused"`
	RegistrationError string         `json:"registration_error,omitempty"`
	ReplyAddress      ReplyAddress   `json:"reply_address,omitzero"`
	Transport         string         `json:"transport,omitempty"`
	Build             string         `json:"build,omitempty"`
}

// ReplyAddress preserves whether a direct message uses the session, no address, or an alias.
type ReplyAddress agentsocket.ReplyAddress

func (a ReplyAddress) IsZero() bool { return !a.Present }

func (a ReplyAddress) MarshalJSON() ([]byte, error) { return json.Marshal(a.Value) }

func (a *ReplyAddress) UnmarshalJSON(data []byte) error {
	var address agentsocket.ReplyAddress
	if err := address.UnmarshalJSON(data); err != nil {
		return err
	}
	*a = ReplyAddress(address)
	return nil
}

// Message is one message for the host and one row of the session's inbox. Its JSON is that of
// agentsocket.Message. Quiet marks a message that starts no turn of the agent: the host puts it into
// the turn that runs, or else into the next one. Urgency (low, med, high or blocking), ExpectsReply
// and ReplyWith are the card fields of the envelope: ReplyWith is nil where nobody can be answered.
// None of Quiet, Urgency, ExpectsReply and ReplyWith is in the JSON.
type Message struct {
	ID           string                    `json:"id"`
	At           string                    `json:"at"`
	From         string                    `json:"from"`
	Topic        string                    `json:"topic"`
	Text         string                    `json:"text"`
	State        string                    `json:"state"`
	Quiet        bool                      `json:"-"`
	Urgency      string                    `json:"-"`
	ExpectsReply listenerwire.ExpectsReply `json:"-"`
	ReplyWith    *ReplyHint                `json:"-"`
}

// ReplyHint is the reply_with block of a card: the tool call that answers the message, with its
// arguments in their order, or else the command that answers it.
type ReplyHint struct {
	Tool    string
	Args    []ReplyArg
	Command string
}

// ReplyArg is one named argument of the tool call of a ReplyHint.
type ReplyArg struct {
	Name  string
	Value string
}

const (
	Applied        = "applied"
	AlreadyApplied = "already-applied"
	Waiting        = "waiting"
)

type Evidence struct {
	Status string `json:"status"`
}

type Source struct {
	Kind     string   `json:"kind"`
	Sessions []string `json:"sessions,omitzero"`
}

type Record struct {
	Format     int             `json:"format"`
	Required   bool            `json:"required"`
	SessionID  string          `json:"sessionId"`
	JournalID  string          `json:"journalId"`
	ID         string          `json:"id"`
	RecordedAt int64           `json:"recordedAt"`
	Kind       string          `json:"kind"`
	Payload    json.RawMessage `json:"payload"`
}
