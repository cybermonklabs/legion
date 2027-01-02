package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
)

const sourceEnvoy = "envoy"

// quarantineWait is how long a message waits before it goes again to a conversation that the harness set aside.
var quarantineWait = time.Minute

// finalRefusals are the codes of a gateway's refusal after which the same message never goes in.
var finalRefusals = []string{
	legionacp.ErrSessionEnded, legionacp.ErrSessionNotFound, legionacp.ErrInvalidParams, legionacp.ErrPromptTooLarge,
	legionacp.ErrForbidden, legionacp.ErrDeliveryTaken, legionacp.ErrUnsupportedEvent, legionacp.ErrMethodNotFound,
}

// Submitter puts messages into one conversation of Legion's harness, by the submit method of the harness's gateway.
// It logs in with a token, as the relay service that the gateway names for it, and sends one submit for each message,
// with the message's ID as its delivery ID. The gateway answers once the conversation's log has the input, and a
// repeat of the same delivery ID adds nothing, so the answer settles the message. An input that may wake starts a
// turn in an idle conversation, and joins the turn that runs.
type Submitter struct {
	dial    func(context.Context) (io.ReadWriteCloser, error)
	token   string
	session string
	log     *slog.Logger

	mu      sync.Mutex
	open    []*submission
	changed chan struct{}
}

type submission struct {
	Message
	settled []func(string)
	sending bool
	after   time.Time
}

// NewSubmitter returns a Submitter that dials the gateway with dial, logs in with token and submits to session.
func NewSubmitter(dial func(context.Context) (io.ReadWriteCloser, error), token, session string, log *slog.Logger) *Submitter {
	return &Submitter{dial: dial, token: token, session: session, log: log, changed: make(chan struct{}, 1)}
}

// Session answers the conversation's ID, which the Submitter knows from the start.
func (s *Submitter) Session(context.Context) (string, error) { return s.session, nil }

// FirstTurn returns at once: the relay service does not read the conversation.
func (s *Submitter) FirstTurn(context.Context) error { return nil }

// Sources says that the Submitter does not know the conversation's sources.
func (s *Submitter) Sources() json.RawMessage {
	return json.RawMessage(`{"kind":"incomplete","sessions":[]}`)
}

// Put hands over a message and returns at once. settled runs once, when the conversation's log has the message, or
// when the gateway refuses it for good; refused is the gateway's code then.
func (s *Submitter) Put(m Message, settled func(refused string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if one := s.find(m.ID); one != nil {
		one.settled = append(one.settled, settled)
		return
	}
	s.open = append(s.open, &submission{Message: m, settled: []func(string){settled}})
	s.change()
}

// TakeBack takes out a message that is not on its way to the gateway, and answers whether it did.
func (s *Submitter) TakeBack(id string) bool { return s.Forget(id) }

// Forget offers a message no more, and answers whether it did: one that is on its way to the gateway stays.
func (s *Submitter) Forget(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if one := s.find(id); one != nil && one.sending {
		return false
	}
	s.open = slices.DeleteFunc(s.open, func(one *submission) bool { return one.ID == id })
	return true
}

// Run logs in at the gateway, and again after each lost connection, and submits the messages in the order of the
// calls of Put, until ctx ends.
func (s *Submitter) Run(ctx context.Context) error {
	wait := firstWait
	for {
		err := s.serve(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.log.Warn("the harness's gateway takes no message now", "session", s.session, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, longestWait)
	}
}

func (s *Submitter) serve(ctx context.Context) error {
	rw, err := s.dial(ctx)
	if err != nil {
		return err
	}
	var capabilities acp.ClientCapabilities
	if err := capabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		_ = rw.Close()
		return err
	}
	conn, err := acpclient.Connect(ctx, rw, acpclient.Options{
		Client: acp.Implementation{Name: "envoy", Version: "1"}, Capabilities: capabilities, Handler: silent{}, Log: s.log,
	})
	if err != nil {
		_ = rw.Close()
		return err
	}
	defer func() { _ = conn.Close() }()
	login := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
	if err := login.Meta.Set(legionacp.KeyToken, s.token); err != nil {
		return err
	}
	if _, err := conn.Authenticate(ctx, login); err != nil {
		return fmt.Errorf("the gateway refuses the login: %w", err)
	}
	for {
		one, wait := s.next()
		if one != nil {
			if err := s.submit(ctx, conn, one); err != nil {
				return err
			}
			continue
		}
		var again <-chan time.Time
		if wait > 0 {
			again = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-conn.Done():
			return conn.Err()
		case <-s.changed:
		case <-again:
		}
	}
}

func (s *Submitter) submit(ctx context.Context, conn *acpclient.Conn, one *submission) error {
	wake := !one.Quiet
	raw, err := conn.Call(ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
		SessionID: s.session, Prompt: one.Blocks, DeliveryID: one.ID, Wake: &wake, Source: sourceEnvoy,
	})
	if err != nil {
		code, answered := refusalCode(err)
		switch {
		case slices.Contains(finalRefusals, code):
			s.log.Warn("the harness refuses a message for good", "session", s.session, "message", one.ID, "code", code, "error", err)
			s.settle(one, code)
			return nil
		case answered:
			s.later(one, longestWait)
			s.log.Warn("the harness does not take a message now", "session", s.session, "message", one.ID, "code", code, "error", err)
			return nil
		}
		s.later(one, 0)
		return err
	}
	var result legionacp.SubmitResult
	if err := json.Unmarshal(raw, &result); err != nil {
		s.later(one, longestWait)
		return fmt.Errorf("the gateway's answer to a submit: %w", err)
	}
	if result.QuarantineReason != "" {
		s.log.Warn("the harness set the conversation aside, and the message waits", "session", s.session, "message", one.ID, "seq", result.Seq, "reason", result.QuarantineReason)
		s.later(one, quarantineWait)
		return nil
	}
	s.log.Info("the conversation has a message", "session", s.session, "message", one.ID, "seq", result.Seq, "dup", result.Dup, "joinedTurn", result.JoinedTurn)
	s.settle(one, "")
	return nil
}

// refusalCode is the code of the gateway's refusal in err, and whether the gateway answered at all.
func refusalCode(err error) (string, bool) {
	var re *acp.RequestError
	if !errors.As(err, &re) || re == nil {
		return "", false
	}
	var data legionacp.ErrorData
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) == nil {
		return data.Code, true
	}
	return "", true
}

func (s *Submitter) next() (*submission, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, one := range s.open {
		if one.sending {
			continue
		}
		if wait := one.after.Sub(now); wait > 0 {
			return nil, wait
		}
		one.sending = true
		return one, 0
	}
	return nil, 0
}

func (s *Submitter) later(one *submission, wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	one.sending = false
	one.after = time.Now().Add(wait)
}

func (s *Submitter) settle(one *submission, refused string) {
	s.mu.Lock()
	s.open = slices.DeleteFunc(s.open, func(each *submission) bool { return each == one })
	settled := one.settled
	s.mu.Unlock()
	for _, f := range settled {
		f(refused)
	}
}

func (s *Submitter) find(id string) *submission {
	for _, one := range s.open {
		if one.ID == id {
			return one
		}
	}
	return nil
}

func (s *Submitter) change() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

type silent struct{}

func (silent) Update(acpclient.Update) {}

func (silent) Permission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

func (silent) Extension(_ context.Context, method string, _ json.RawMessage) (any, *acp.RequestError) {
	return nil, acp.NewMethodNotFound(method)
}
