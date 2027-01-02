package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	wire "github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// SessionAnswer is the receiver's local session view.
type SessionAnswer = sessionAnswer

// FollowAnswer reports the result of a local subscription request.
type FollowAnswer struct {
	Added             []string       `json:"added"`
	Already           []string       `json:"already"`
	Refused           []TopicRefusal `json:"refused"`
	Warnings          []string       `json:"warnings"`
	RegistrationError string         `json:"registration_error,omitempty"`
}

// UnfollowAnswer reports the result of a local removal request.
type UnfollowAnswer struct {
	Removed           []string `json:"removed"`
	Kept              []string `json:"kept"`
	RegistrationError string   `json:"registration_error,omitempty"`
}

// RoleChange reports the result of claiming a role.
type RoleChange struct {
	Role     string   `json:"role"`
	Released string   `json:"released,omitempty"`
	Warnings []string `json:"warnings"`
}

// NativeTerminalConfig supplies the terminal-owned state and delivery callbacks to the native receiver.
type NativeTerminalConfig struct {
	Registration listenerwire.SubscribeRequest
	Build        string
	Servers      []string
	Broker       *cipherclient.Client
	Lookup       func(string) (string, bool)
	Sources      json.RawMessage
	Replaced     []string
	FixedRole    string
	State        json.RawMessage
	Handled      []HandledRecord
	SaveState    func(json.RawMessage) error
	SaveHandled  func(HandledRecord) error
	Deliver      func(Received, func(error))
	Withdraw     func(string) bool
}

// NativeTerminal is one terminal's native receiver. The terminal owns transport selection.
type NativeTerminal struct {
	cfg  NativeTerminalConfig
	link *link
	side *nativeSide
	end  sync.Once

	mu           sync.Mutex
	registration listenerwire.SubscribeRequest
}

// StartNativeTerminal joins the native path without starting beside's listener receiver.
func StartNativeTerminal(ctx context.Context, cfg NativeTerminalConfig, token *cipherclient.Token) (*NativeTerminal, error) {
	switch path := pathOf(token); {
	case path == "":
		return nil, &nativeclient.PathUnknownError{Reason: token.PathProblem}
	case path != pathNative:
		return nil, nativeclient.ErrOldPath
	}
	var role string
	if cfg.FixedRole != "" {
		name, err := contracts.RoleClaimOf(cfg.FixedRole)
		if err != nil || !wire.ValidRole(name.Role) {
			return nil, errors.New("Legion's fixed role has an invalid name")
		}
		role = name.Key
	}
	r := cfg.Registration
	t := &NativeTerminal{cfg: cfg, registration: r}
	l := &link{
		Settings: Settings{NativeNATSURLs: cfg.Servers, Role: role, Log: slog.Default()},
		session:  r.SessionID, terminal: t, changed: make(chan struct{}, 1),
		sources: func() json.RawMessage { return cfg.Sources },
		put:     t.tell, takeBack: cfg.Withdraw, withdraw: cfg.Withdraw, forget: cfg.Withdraw,
	}
	t.link = l
	if len(cfg.State) != 0 {
		if err := json.Unmarshal(cfg.State, &l.asked); err != nil {
			return nil, fmt.Errorf("read native records: %w", err)
		}
	}
	l.isNew = !slices.Contains(l.asked.Conversations, l.session)
	if l.asked.Instance == "" {
		l.asked.Instance = firstOf(r.ClientInstanceID, id.New())
	}
	for i := len(cfg.Replaced) - 1; i >= 0; i-- {
		if earlier := cfg.Replaced[i]; wire.ValidNativeSessionID(earlier) && earlier != l.session && !slices.Contains(l.asked.Conversations, earlier) {
			l.asked.Conversations = append(l.asked.Conversations, earlier)
		}
	}
	l.asked.Conversations = append(without(l.asked.Conversations, []string{l.session}), l.session)
	if l.isNew {
		for _, topic := range r.Topics {
			if topic = fullTopic(topic); !slices.Contains(l.asked.Topics, topic) {
				l.asked.Topics = append(l.asked.Topics, topic)
			}
		}
	}
	records := &handled{log: l.Log, known: map[string]HandledRecord{}, save: cfg.SaveHandled}
	for _, record := range cfg.Handled {
		if record.Never || time.Since(record.At) <= handledKept {
			records.known[record.ID] = record
		}
	}
	l.mail = NewMail(MailConfig{
		Session: l.session, Unfollowed: l.unfollowed, Log: l.Log, handled: records, terminal: cfg.Deliver,
		Pictures: func(string) []acp.ContentBlock { return nil },
	})
	p := newPaths(l, NativeLogin{Client: cfg.Broker, Credential: func() (nats.Option, natscred.Keeper) { return natscred.Session(cfg.Broker) }})
	l.paths = p
	if err := p.take(token); err != nil {
		return nil, err
	}
	side, err := p.joinNative(ctx, p.rights)
	if err != nil {
		return nil, err
	}
	t.side = side
	for _, word := range l.wants().News {
		l.say(word)
	}
	return t, nil
}

func (t *NativeTerminal) presence() wire.Presence {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.registration
	return wire.FitPresence(wire.Presence{
		Plugin: firstOf(r.Plugin, "agent-host"), PluginVersion: firstOf(r.PluginVersion, t.cfg.Build, "local"),
		MachineID: machine(), Host: firstOf(r.Host, machine()), MachineLabel: r.MachineLabel,
		Dir: r.Dir, Title: r.Title, Capabilities: slices.Clone(r.Capabilities),
	})
}

func terminalText(m Message) string {
	var parts []string
	for _, block := range m.Blocks {
		if block.Text != nil {
			parts = append(parts, block.Text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (t *NativeTerminal) tell(m Message, settle func(string)) {
	t.cfg.Deliver(Received{ID: m.ID, At: time.Now().UTC().Format(time.RFC3339), From: "envoy", Topic: "envoy", Text: terminalText(m), State: "waiting"}, func(err error) {
		go func() {
			if err != nil {
				settle(err.Error())
				return
			}
			settle("")
		}()
	})
}

// UpdateToken refreshes the receiver's rights under the broker's current answer.
func (t *NativeTerminal) UpdateToken(token *cipherclient.Token) error {
	return t.link.paths.take(token)
}

// Stop gives this process's presence back and leaves its list and mail for its next start.
func (t *NativeTerminal) Stop(ctx context.Context) {
	wait := stopWait
	if deadline, has := ctx.Deadline(); has {
		wait = max(0, min(wait, time.Until(deadline)))
	}
	t.end.Do(func() { t.side.finish(wait, true, false) })
}

// Connected reports whether the native receiver can receive mail.
func (t *NativeTerminal) Connected() bool { return t.side.fault() == "" }

// Recent returns the newest messages the terminal receiver received.
func (t *NativeTerminal) Recent(limit int) []Received {
	return t.link.mail.Recent(max(0, limit))
}

// Register updates the terminal presence used in the next native heartbeat.
func (t *NativeTerminal) Register(r listenerwire.SubscribeRequest) listenerwire.SubscribeResponse {
	t.mu.Lock()
	t.registration = r
	t.mu.Unlock()
	return listenerwire.SubscribeResponse{Interest: listenerwire.Interest{
		SessionID: t.link.session, MachineID: machine(), Dir: r.Dir, Topics: slices.Clone(t.link.wants().Mail[t.link.session].topics()),
	}}
}

// Describe reports the native receiver's local view of the registration.
func (t *NativeTerminal) Describe(ctx context.Context) SessionAnswer {
	answer := t.link.describe(ctx)
	p := t.presence()
	answer.Title, answer.Dir = p.Title, p.Dir
	return answer
}

func terminalTopics(topics []string) ([]string, error) {
	named := make([]string, 0, len(topics))
	for _, topic := range topics {
		if !wellFormed(topic) {
			return nil, &fault{http.StatusBadRequest, "invalid", fmt.Sprintf("%q is not a topic", topic)}
		}
		if topic = fullTopic(topic); !slices.Contains(named, topic) {
			named = append(named, topic)
		}
	}
	return named, nil
}

// Follow passes a terminal subscription request to beside's native list handling.
func (t *NativeTerminal) Follow(ctx context.Context, topics []string) (FollowAnswer, error) {
	topics, err := terminalTopics(topics)
	if err != nil {
		return FollowAnswer{}, err
	}
	answer, err := t.link.subscribe(ctx, topics)
	if err != nil {
		return FollowAnswer{}, err
	}
	return answer.(FollowAnswer), nil
}

// Unfollow passes a terminal removal request to beside's native list handling.
func (t *NativeTerminal) Unfollow(ctx context.Context, topics []string) (UnfollowAnswer, error) {
	topics, err := terminalTopics(topics)
	if err != nil {
		return UnfollowAnswer{}, err
	}
	answer, err := t.link.unsubscribe(ctx, topics)
	if err != nil {
		return UnfollowAnswer{}, err
	}
	return answer.(UnfollowAnswer), nil
}

// Role passes a terminal claim to beside's native role handling.
func (t *NativeTerminal) Role(ctx context.Context, role string) (RoleChange, error) {
	answer, err := t.link.takeRole(ctx, role)
	if err != nil {
		return RoleChange{}, err
	}
	return answer.(RoleChange), nil
}

// TerminalFault returns the local socket status of a refusal from the native receiver.
func TerminalFault(err error) (status int, code, detail string, ok bool) {
	if f, found := errors.AsType[*fault](err); found {
		return f.status, f.Code, f.Text, true
	}
	return 0, "", "", false
}
