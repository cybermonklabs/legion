// Package native adapts Envoy's native receiver to an agent host.
package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/transport"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/beside"
	"github.com/sjawhar/envoy/listenerwire"
	wire "github.com/sjawhar/envoy/listenerwire/native"
)

const stateRecord = "envoy-native-state"
const handledRecord = "envoy-native-handled"

var errWaiting = errors.New("the terminal did not confirm durable display")

type host struct {
	cfg    transport.Config
	frames chan abi.Frame
	ready  chan struct{}
	wake   chan struct{}

	mu       sync.Mutex
	started  bool
	ended    bool
	startErr error
	side     *beside.NativeTerminal
	current  *cipherclient.Token
	waiting  map[string]*display
	queue    []*display
}

type display struct {
	message abi.Message
	answers []func(error)
	cancel  context.CancelFunc
}

var _ abi.Inbound = (*host)(nil)
var _ abi.Registrar = (*host)(nil)

// New prepares the native receiver for a terminal session.
func New(cfg transport.Config) (abi.Inbound, error) {
	if !wire.ValidNativeSessionID(cfg.Session) || cfg.Broker == nil || cfg.Sink == nil || cfg.Store == nil || len(cfg.Settings.NativeNatsURLs) == 0 {
		return nil, errors.New("native delivery requires a session, broker, sink, durable store and native servers")
	}
	cfg.Registration.SessionID = cfg.Session
	return &host{
		cfg: cfg, frames: make(chan abi.Frame), ready: make(chan struct{}), wake: make(chan struct{}, 1), waiting: map[string]*display{},
	}, nil
}

func (h *host) Run(ctx context.Context) error {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		return errors.New("the native receiver has already run")
	}
	h.started = true
	h.mu.Unlock()
	defer close(h.frames)

	workers, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); h.drain(workers) }()
	defer func() { cancel(); <-done }()
	life, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	side, err := h.open(ctx, life)
	h.mu.Lock()
	if err == nil && h.current != nil {
		err = side.UpdateToken(h.current)
	}
	h.side, h.startErr = side, err
	close(h.ready)
	h.mu.Unlock()
	if side != nil {
		defer func() {
			h.mu.Lock()
			h.ended = true
			h.mu.Unlock()
			cleanup, cancel := context.WithTimeout(life, 2*time.Second)
			defer cancel()
			cancelStore := context.AfterFunc(cleanup, stop)
			defer cancelStore()
			side.Stop(cleanup)
		}()
	}
	if err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func (h *host) open(ctx, life context.Context) (*beside.NativeTerminal, error) {
	records, err := h.cfg.Store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load native records: %w", err)
	}
	var state json.RawMessage
	var handled []beside.HandledRecord
	for _, record := range records {
		if record.SessionID != h.cfg.Session {
			continue
		}
		switch record.Kind {
		case stateRecord:
			state = record.Payload
		case handledRecord:
			var one beside.HandledRecord
			if err := json.Unmarshal(record.Payload, &one); err != nil || one.ID == "" || one.At.IsZero() {
				return nil, errors.New("a native handled record cannot be read")
			}
			handled = append(handled, one)
		}
	}
	sources, err := h.cfg.Sink.Sources(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the terminal sources: %w", err)
	}
	replaced := slices.Clone(h.cfg.Replaces)
	source := abi.Source{Kind: "unknown"}
	if len(sources) != 0 {
		source = sources[0]
	}
	for _, one := range sources {
		if one.Kind == "sessions" {
			replaced = append(replaced, one.Sessions...)
		}
	}
	sourceJSON, err := json.Marshal(source)
	if err != nil {
		return nil, err
	}
	token, err := h.cfg.Broker.Token(ctx)
	if err != nil {
		return nil, err
	}
	return beside.StartNativeTerminal(life, beside.NativeTerminalConfig{
		Registration: listenerwire.SubscribeRequest(h.cfg.Registration), Build: h.cfg.Build, Servers: h.cfg.Settings.NativeNatsURLs,
		Broker: h.cfg.Broker, Lookup: h.cfg.Lookup, Sources: sourceJSON, Replaced: replaced, State: state, Handled: handled,
		FixedRole: h.cfg.FixedRole,
		SaveState: func(state json.RawMessage) error { return h.save(life, stateRecord, state) },
		SaveHandled: func(record beside.HandledRecord) error {
			encoded, err := json.Marshal(record)
			if err != nil {
				return err
			}
			return h.save(life, handledRecord, encoded)
		},
		Deliver: h.put, Withdraw: h.withdraw,
	}, token)
}

func (h *host) save(ctx context.Context, kind string, payload json.RawMessage) error {
	record := abi.Record{
		Format: 1, Required: true, SessionID: h.cfg.Session, JournalID: h.cfg.Session, ID: uuid.NewString(),
		RecordedAt: time.Now().UnixMilli(), Kind: kind, Payload: payload,
	}
	if err := h.cfg.Store.Append(ctx, record); err != nil {
		return err
	}
	return h.cfg.Store.FlushState(ctx)
}

func (h *host) UpdateToken(token *cipherclient.Token) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.current = token
	if h.side != nil && !h.ended {
		return h.side.UpdateToken(token)
	}
	return nil
}

func (h *host) put(message beside.Received, answer func(error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if found := h.waiting[message.ID]; found != nil {
		found.answers = append(found.answers, answer)
		return
	}
	entry := &display{message: abi.Message(message), answers: []func(error){answer}}
	h.waiting[message.ID] = entry
	h.queue = append(h.queue, entry)
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *host) drain(ctx context.Context) {
	for ctx.Err() == nil {
		h.mu.Lock()
		if len(h.queue) == 0 {
			h.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-h.wake:
			}
			continue
		}
		next := h.queue[0]
		h.queue[0] = nil
		h.queue = h.queue[1:]
		if h.waiting[next.message.ID] != next {
			h.mu.Unlock()
			continue
		}
		delivery, cancel := context.WithCancel(ctx)
		next.cancel = cancel
		h.mu.Unlock()
		err := h.cfg.Sink.Deliver(delivery, next.message, func(e abi.Evidence) {
			switch e.Status {
			case abi.Applied, abi.AlreadyApplied:
				h.settle(next, nil)
			default:
				h.settle(next, errWaiting)
			}
		})
		if err != nil {
			h.settle(next, err)
		}
	}
}

func (h *host) settle(entry *display, err error) {
	h.mu.Lock()
	if h.waiting[entry.message.ID] != entry {
		h.mu.Unlock()
		return
	}
	delete(h.waiting, entry.message.ID)
	h.mu.Unlock()
	defer entry.cancel()
	for _, settle := range entry.answers {
		settle(err)
	}
}

func (h *host) withdraw(id string) bool {
	h.mu.Lock()
	entry := h.waiting[id]
	delete(h.waiting, id)
	h.mu.Unlock()
	if entry == nil {
		return false
	}
	if entry.cancel != nil {
		entry.cancel()
		h.cfg.Sink.Withdraw(id, "Envoy took back this message")
	}
	return true
}

func (h *host) live(ctx context.Context) (*beside.NativeTerminal, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.ready:
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.ended {
			return nil, &agentsocket.Error{Code: "no_session", Detail: "the native registration has ended"}
		}
		return h.side, h.startErr
	}
}

func (h *host) End(ctx context.Context) error {
	side, err := h.live(ctx)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.ended = true
	h.mu.Unlock()
	side.Stop(ctx)
	return ctx.Err()
}

func (h *host) Subscribe(string) error { return nil }

func (h *host) Publish(string, []byte) error {
	return errors.New("the native receiver sends its own mailbox receipts")
}

func (h *host) Frames() <-chan abi.Frame { return h.frames }

func (h *host) Connected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.side != nil && !h.ended && h.side.Connected()
}

func (h *host) Flush(ctx context.Context) error { return h.cfg.Store.FlushState(ctx) }

func (h *host) Recent(limit int) []abi.Message {
	h.mu.Lock()
	side := h.side
	h.mu.Unlock()
	out := []abi.Message{}
	if side != nil {
		for _, message := range side.Recent(limit) {
			out = append(out, abi.Message(message))
		}
	}
	return out
}

func (h *host) Register(ctx context.Context, r abi.Registration) (abi.Answer, error) {
	if r.SessionID != h.cfg.Session {
		return abi.Answer{}, errors.New("the native registrar belongs to another session")
	}
	side, err := h.live(ctx)
	if err != nil {
		return abi.Answer{}, err
	}
	return abi.Answer(side.Register(listenerwire.SubscribeRequest(r))), nil
}

func (h *host) Follow(ctx context.Context, topics []string) (abi.FollowAnswer, error) {
	side, err := h.live(ctx)
	if err != nil {
		return abi.FollowAnswer{}, err
	}
	answer, err := side.Follow(ctx, topics)
	return abi.FollowAnswer{Added: answer.Added, Already: answer.Already, Refused: refusals(answer.Refused),
		Warnings: answer.Warnings, RegistrationError: answer.RegistrationError}, socketError(err)
}

func (h *host) Unfollow(ctx context.Context, topics []string) (abi.FollowAnswer, error) {
	side, err := h.live(ctx)
	if err != nil {
		return abi.FollowAnswer{}, err
	}
	answer, err := side.Unfollow(ctx, topics)
	return abi.FollowAnswer{Removed: answer.Removed, Kept: answer.Kept, RegistrationError: answer.RegistrationError}, socketError(err)
}

func (h *host) Role(ctx context.Context, want string) (abi.RoleAnswer, error) {
	side, err := h.live(ctx)
	if err != nil {
		return abi.RoleAnswer{}, err
	}
	answer, err := side.Role(ctx, want)
	return abi.RoleAnswer(answer), socketError(err)
}

func (h *host) Describe(ctx context.Context) (abi.SessionView, error) {
	side, err := h.live(ctx)
	if err != nil {
		return abi.SessionView{}, err
	}
	view := side.Describe(ctx)
	topics := make([]abi.Topic, 0, len(view.Topics))
	for _, topic := range view.Topics {
		topics = append(topics, abi.Topic{Topic: topic.Topic, Source: topic.Source})
	}
	return abi.SessionView{
		Session: view.Session, Title: view.Title, MachineID: view.MachineID, Dir: view.Dir, Role: view.Role,
		Connected: view.Connected, Topics: topics, Refused: refusals(view.Refused), RegistrationError: view.RegistrationError,
		Transport: string(transport.Native), Build: h.cfg.Build,
	}, nil
}

func refusals(values []beside.TopicRefusal) []abi.TopicRefusal {
	out := make([]abi.TopicRefusal, len(values))
	for i, value := range values {
		out[i] = abi.TopicRefusal(value)
	}
	return out
}

func socketError(err error) error {
	if status, code, detail, ok := beside.TerminalFault(err); ok {
		return &agentsocket.Error{Status: status, Code: code, Detail: detail, Applied: "no", Retryable: code == "not_connected"}
	}
	return err
}
