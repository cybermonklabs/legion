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

var quarantineWait = time.Minute

var finalRefusals = []string{
	legionacp.ErrInvalidParams, legionacp.ErrPromptTooLarge, legionacp.ErrDeliveryTaken, legionacp.ErrUnsupportedEvent,
}

// Submitter puts messages into one conversation of Legion's harness, by the submit method of the harness's gateway.
// It logs in with a token, as the relay service that the gateway names for it, and sends one submit for each message,
// with the message's ID as its delivery ID. The gateway answers once the conversation's log has the input, and a
// repeat of the same delivery ID adds nothing, so the answer settles the message. An input that may wake starts a
// turn in an idle conversation, and goes into the turn that runs while that turn still takes input.
//
// A message that the gateway does not take now waits and goes again, without holding up the later ones: a
// conversation set aside, a refusal that the gateway does not call final, a call that gets no answer in time, a
// gateway with no submit method, and forbidden, which the gateway also answers while the conversation's tree has no
// free slot for a waking input. A message that stalls the gateway, or whose submit loses the connection a second
// time, goes behind the others and waits some seconds. A message whose pictures the gateway refuses, as invalid or
// too large, goes again once with a line of text for each.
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
	settled  []func(string)
	sending  bool
	sent     bool
	failures int
	after    time.Time
}

// NewSubmitter returns a Submitter that dials the gateway with dial, logs in with token and submits to session.
func NewSubmitter(dial func(context.Context) (io.ReadWriteCloser, error), token, session string, log *slog.Logger) *Submitter {
	return &Submitter{dial: dial, token: token, session: session, log: log, changed: make(chan struct{}, 1)}
}

// Session answers the conversation's ID, which the Submitter knows from the start.
func (s *Submitter) Session(context.Context) (string, error) { return s.session, nil }

// Sources says that the Submitter does not know the conversation's sources.
func (s *Submitter) Sources() json.RawMessage {
	return json.RawMessage(`{"kind":"` + legionacp.SourcesIncomplete + `","sessions":[]}`)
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

// TakeBack takes out a message that never went to the gateway, and answers whether it did: the gateway can have one
// whose answer was lost.
func (s *Submitter) TakeBack(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.index(id)
	if i < 0 || s.open[i].sending || s.open[i].sent {
		return false
	}
	s.open = slices.Delete(s.open, i, i+1)
	s.change()
	return true
}

// Withdraw is TakeBack for a message that came by one Put alone. It answers false for one that came by more, since each
// of those callers waits for its own word.
func (s *Submitter) Withdraw(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.index(id)
	if i < 0 || s.open[i].sending || s.open[i].sent || len(s.open[i].settled) > 1 {
		return false
	}
	s.open = slices.Delete(s.open, i, i+1)
	s.change()
	return true
}

// Forget offers a message no more, and answers whether it did: one that is on its way to the gateway stays.
func (s *Submitter) Forget(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.index(id); i >= 0 {
		if s.open[i].sending {
			return false
		}
		s.open = slices.Delete(s.open, i, i+1)
	}
	s.change()
	return true
}

// Run logs in at the gateway, and again after each lost connection, and submits the messages in the order of the
// calls of Put, until ctx ends; a message that waits or goes behind the others, as the Submitter's comment says, goes
// after later ones. It ends with ErrSessionEnded when the gateway says that the conversation has ended or that it
// holds no such conversation, and settles no message then, so Envoy keeps them.
func (s *Submitter) Run(ctx context.Context) error {
	wait := firstWait
	for {
		served, err := s.serve(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, ErrSessionEnded):
			return err
		case served:
			wait = firstWait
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

func (s *Submitter) serve(ctx context.Context) (served bool, err error) {
	rw, err := s.dial(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = rw.Close() }()
	var capabilities acp.ClientCapabilities
	if err := capabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		return false, err
	}
	var conn *acpclient.Conn
	if err := bounded(ctx, rw, func(ctx context.Context) (err error) {
		conn, err = acpclient.Connect(ctx, rw, acpclient.Options{
			Client: acp.Implementation{Name: "envoy", Version: "1"}, Capabilities: capabilities, Handler: silent{}, Log: s.log,
		})
		return err
	}); err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()
	login := acp.AuthenticateRequest{MethodId: legionacp.AuthMethodToken}
	if err := login.Meta.Set(legionacp.KeyToken, s.token); err != nil {
		return false, err
	}
	if err := bounded(ctx, rw, func(ctx context.Context) error {
		_, err := conn.Authenticate(ctx, login)
		return err
	}); err != nil {
		return false, fmt.Errorf("the gateway refuses the login: %w", err)
	}
	for {
		one, wait := s.next()
		if one != nil {
			if err := s.submit(ctx, conn, rw, one); err != nil {
				return true, err
			}
			continue
		}
		var again <-chan time.Time
		if wait > 0 {
			again = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-conn.Done():
			return true, conn.Err()
		case <-s.changed:
		case <-again:
		}
	}
}

var gatewayCallWait = 30 * time.Second

var errGatewayStalled = errors.New("the gateway did not answer in time")

var failedWait = longestWait

func bounded(ctx context.Context, rw io.Closer, call func(context.Context) error) error {
	ctx, stop := context.WithTimeout(ctx, gatewayCallWait)
	defer stop()
	cut := context.AfterFunc(ctx, func() { _ = rw.Close() })
	defer cut()
	err := call(ctx)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", errGatewayStalled, err)
	}
	return err
}

func (s *Submitter) submit(ctx context.Context, conn *acpclient.Conn, rw io.Closer, one *submission) error {
	wake := !one.Quiet
	var raw json.RawMessage
	err := bounded(ctx, rw, func(ctx context.Context) (err error) {
		raw, err = conn.Call(ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
			SessionID: s.session, Prompt: one.Blocks, DeliveryID: one.ID, Wake: &wake, Source: sourceEnvoy,
		})
		return err
	})
	if !errors.Is(err, acpclient.ErrNotSent) {
		s.tried(one)
	}
	if err != nil {
		return s.notTaken(one, err)
	}
	var result legionacp.SubmitResult
	if err := json.Unmarshal(raw, &result); err != nil || result.Seq <= 0 {
		s.later(one, longestWait)
		return fmt.Errorf("the gateway's answer to a submit names no input of the log: %s", raw)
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

func (s *Submitter) notTaken(one *submission, err error) error {
	code, answered := refusalCode(err)
	switch {
	case (code == legionacp.ErrInvalidParams || code == legionacp.ErrPromptTooLarge) && s.leavePicturesOut(one):
		s.log.Warn("the harness refuses a message's pictures, and the message goes again without them", "session", s.session, "message", one.ID, "error", err)
		s.later(one, 0)
		return nil
	case code == legionacp.ErrSessionEnded || code == legionacp.ErrSessionNotFound:
		s.later(one, 0)
		return fmt.Errorf("%w: the gateway says %s", ErrSessionEnded, code)
	case slices.Contains(finalRefusals, code):
		s.log.Warn("the harness refuses a message for good", "session", s.session, "message", one.ID, "code", code, "error", err)
		s.settle(one, code)
		return nil
	case code == legionacp.ErrForbidden:
		s.later(one, quarantineWait)
		s.log.Warn("the harness forbids a message now, and it waits", "session", s.session, "message", one.ID, "error", err)
		return nil
	case code == legionacp.ErrMethodNotFound:
		s.later(one, quarantineWait)
		s.log.Error("the harness's gateway has no submit method, and the message waits", "session", s.session, "message", one.ID, "error", err)
		return nil
	case answered:
		s.later(one, longestWait)
		s.log.Warn("the harness does not take a message now", "session", s.session, "message", one.ID, "code", code, "error", err)
		return nil
	case errors.Is(err, errGatewayStalled):
		s.failed(one, true)
		return err
	}
	s.failed(one, false)
	return err
}

func (s *Submitter) leavePicturesOut(one *submission) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := slices.IndexFunc(one.Blocks, func(block acp.ContentBlock) bool { return block.Image != nil })
	if first < 0 {
		return false
	}
	blocks := slices.Clone(one.Blocks)
	for i := first; i < len(blocks); i++ {
		if blocks[i].Image != nil {
			blocks[i] = acp.TextBlock("(The harness could not take a picture of this message. Its link is in the text.)")
		}
	}
	one.Blocks = blocks
	return true
}

func refusalCode(err error) (string, bool) {
	re, ok := errors.AsType[*acp.RequestError](err)
	if !ok || re == nil {
		return "", false
	}
	var data legionacp.ErrorData
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) == nil && data.Code != "" {
		return data.Code, true
	}
	switch re.Code {
	case codeMethodNotFound:
		return legionacp.ErrMethodNotFound, true
	case codeInvalidParams:
		return legionacp.ErrInvalidParams, true
	}
	return "", true
}

const (
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

func (s *Submitter) next() (*submission, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var soonest time.Duration
	for _, one := range s.open {
		if one.sending {
			continue
		}
		if wait := one.after.Sub(now); wait > 0 {
			if soonest == 0 || wait < soonest {
				soonest = wait
			}
			continue
		}
		one.sending = true
		return one, 0
	}
	return nil, soonest
}

func (s *Submitter) failed(one *submission, stalled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	one.sending = false
	one.failures++
	if !stalled && one.failures < 2 {
		one.after = time.Now()
		return
	}
	one.after = time.Now().Add(failedWait)
	s.open = slices.DeleteFunc(s.open, func(each *submission) bool { return each == one })
	s.open = append(s.open, one)
}

func (s *Submitter) tried(one *submission) {
	s.mu.Lock()
	defer s.mu.Unlock()
	one.sent = true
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

func (s *Submitter) index(id string) int {
	return slices.IndexFunc(s.open, func(one *submission) bool { return one.ID == id })
}

func (s *Submitter) find(id string) *submission {
	if i := s.index(id); i >= 0 {
		return s.open[i]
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
