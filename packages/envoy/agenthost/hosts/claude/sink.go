package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

const (
	showTimeout      = 30 * time.Second
	firstRetry       = time.Second
	lastRetry        = 30 * time.Second
	modErrorsMax     = 5
	rememberedMax    = 4096
	cardKind         = "card"
	takeBackTimeout  = 5 * time.Second
	takeBackWithdrew = "withdrawn"
	takeBackSeen     = "seen"
)

// Sink is the abi.Sink of one terminal session of Claude Code; it also serves the mod-link server on the session's socket.
type Sink struct {
	link    *link
	timeout time.Duration
	ctx     context.Context
	cancel  context.CancelFunc

	mu         sync.Mutex
	open       map[string]*delivery
	remembered map[string]bool
	order      []string
	rowEnds    map[string]mod.EventKind
	rowOrder   []string
	closed     bool
	running    sync.WaitGroup
	sources    transcriptSearch
}

type delivery struct {
	message   abi.Message
	settled   func(abi.Evidence)
	over      bool
	withdrawn bool
	current   *request
	row       string
	taker     *holder
	wake      chan struct{}
}

var _ abi.Sink = (*Sink)(nil)

// Start binds the session's socket and serves the mod link until Close or the end of ctx.
// A session with no usable socket still starts: the link warns and tries again at each look.
func Start(ctx context.Context, options Options) (*Sink, error) {
	if options.SessionID == "" {
		return nil, errors.New("the Claude Code sink needs the session id the terminal started with")
	}
	s := &Sink{
		link:       startLink(options),
		timeout:    showTimeout,
		open:       map[string]*delivery{},
		remembered: map[string]bool{},
		rowEnds:    map[string]mod.EventKind{},
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.link.observe(s.observe)
	s.link.onGivenUp(s.givenUp)
	context.AfterFunc(ctx, func() { _ = s.Close() })
	return s, nil
}

// SocketPath returns the socket the link serves the mod on, or "" while it serves none.
func (s *Sink) SocketPath() string { return s.link.socketPath() }

// Connected reports whether a mod holds the link and polled it within two poll holds.
func (s *Sink) Connected() bool { return s.link.connected() }

// SessionID returns the session the mod named last, or "" before a mod named one.
func (s *Sink) SessionID() string { return s.link.sessionID() }

// Close ends every delivery without settling it, closes the sockets and fails the requests still open.
func (s *Sink) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	for _, d := range s.open {
		poke(d)
	}
	s.mu.Unlock()
	s.cancel()
	s.link.close()
	s.running.Wait()
	return nil
}

// Call sends one request to the mod and waits up to timeout for its result.
func Call[P, R any](ctx context.Context, s *Sink, call mod.Call[P, R], params P, timeout time.Duration) (R, error) {
	var result R
	args, err := json.Marshal(params)
	if err != nil {
		return result, err
	}
	sent, err := s.link.send(string(call), args)
	if err != nil {
		return result, err
	}
	raw, err := s.link.wait(ctx, sent, timeout)
	if err != nil {
		return result, err
	}
	if len(raw) != 0 {
		err = json.Unmarshal(raw, &result)
	}
	return result, err
}

// Deliver hands m to the mod as a card and returns at once; settled gets the one evidence of m.
// A Deliver of an id this Sink still delivers replaces its settled, and one it settled already settles at once as already applied.
func (s *Sink) Deliver(_ context.Context, m abi.Message, settled func(abi.Evidence)) error {
	if m.ID == "" {
		return errors.New("the Claude Code sink delivers only a message with an id")
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return fmt.Errorf("%w: the Claude Code sink is closed", ErrRequestNotSent)
	}
	if d, open := s.open[m.ID]; open {
		d.settled = settled
		s.mu.Unlock()
		return nil
	}
	if s.remembered[m.ID] {
		s.mu.Unlock()
		settled(abi.Evidence{Status: abi.AlreadyApplied})
		return nil
	}
	d := &delivery{message: m, settled: settled, wake: make(chan struct{}, 1)}
	s.open[m.ID] = d
	s.running.Add(1)
	s.mu.Unlock()
	go s.deliver(d)
	return nil
}

// Withdraw stops the delivery of id: a card the mod has not taken goes nowhere, and one it took is taken back where the model has not seen it.
func (s *Sink) Withdraw(id string, _ string) {
	s.mu.Lock()
	d, open := s.open[id]
	if !open || d.over {
		s.mu.Unlock()
		return
	}
	d.withdrawn = true
	current, row := d.current, d.row
	s.mu.Unlock()
	if current != nil && s.link.cancel(current) {
		return
	}
	if current == nil && row == "" {
		poke(d)
		return
	}
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		end, err := Call(s.ctx, s, mod.CallSessionTakeBack, mod.TakeBackParams{EventID: id}, takeBackTimeout)
		switch {
		case err != nil:
			return
		case end.End == takeBackWithdrew:
			s.end(d, "")
		case end.End == takeBackSeen:
			s.end(d, abi.Applied)
		}
	}()
}

func poke(d *delivery) {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (s *Sink) end(d *delivery, status string) {
	s.mu.Lock()
	if d.over {
		s.mu.Unlock()
		return
	}
	d.over = true
	delete(s.open, d.message.ID)
	settled := d.settled
	if status != "" {
		s.remembered[d.message.ID] = true
		s.order = append(s.order, d.message.ID)
		if len(s.order) > rememberedMax {
			delete(s.remembered, s.order[0])
			s.order = s.order[1:]
		}
	}
	s.mu.Unlock()
	poke(d)
	if status != "" {
		settled(abi.Evidence{Status: status})
	}
}

type outcome int

const (
	ended outcome = iota
	notSent
	again
	waiting
	refused
)

func (s *Sink) isOver(d *delivery) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !d.over && (s.closed || d.withdrawn) {
		d.over = true
		delete(s.open, d.message.ID)
	}
	return d.over
}

func (s *Sink) pause(d *delivery, wait time.Duration) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-d.wake:
	case <-s.ctx.Done():
	}
}

func (s *Sink) deliver(d *delivery) {
	defer s.running.Done()
	retry, modErrors := firstRetry, 0
	for !s.isOver(d) {
		switch s.attempt(d) {
		case ended:
			return
		case notSent:
			s.pause(d, retry)
			retry = min(2*retry, lastRetry)
		case refused:
			if modErrors++; modErrors == modErrorsMax {
				s.link.warn(fmt.Sprintf("the mod refused message %s %d times, so it is not delivered", d.message.ID, modErrors))
				s.end(d, "")
				return
			}
			s.pause(d, retry)
			retry = min(2*retry, lastRetry)
		case waiting:
			s.waitForRow(d)
		}
	}
}

func (s *Sink) call(d *delivery, call string, params any) (json.RawMessage, *holder, error) {
	args, err := json.Marshal(params)
	if err != nil {
		return nil, nil, err
	}
	sent, err := s.link.send(call, args)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	d.current = sent
	withdrawn := d.withdrawn
	s.mu.Unlock()
	if withdrawn {
		s.link.cancel(sent)
	}
	raw, err := s.link.wait(s.ctx, sent, s.timeout)
	taker := s.link.takerOf(sent)
	s.mu.Lock()
	d.current = nil
	s.mu.Unlock()
	return raw, taker, err
}

func failed(err error) outcome {
	var refusal *ModError
	switch {
	case errors.Is(err, ErrRequestNotSent):
		return notSent
	case errors.As(err, &refusal):
		return refused
	}
	return again
}

func (s *Sink) attempt(d *delivery) outcome {
	raw, _, err := s.call(d, string(mod.CallSessionRecorded), mod.EventParams{EventID: d.message.ID})
	var recorded mod.RecordedResult
	if err == nil && json.Unmarshal(raw, &recorded) == nil && recorded.UUID != "" {
		s.end(d, abi.AlreadyApplied)
		return ended
	}
	if err != nil {
		if outcome := failed(err); outcome != refused {
			return outcome
		}
	}
	text := card(d.message)
	quoted, _ := json.Marshal(text)
	params := mod.SessionMessageParams{
		EventID: d.message.ID,
		Content: []mod.ContentBlock{{"type": json.RawMessage(`"text"`), "text": quoted}},
		Message: mod.Message{Kind: cardKind, Text: text},
	}
	raw, taker, err := s.call(d, string(mod.CallSessionMessage), params)
	if err != nil {
		return failed(err)
	}
	var result mod.SessionMessageResult
	if err := json.Unmarshal(raw, &result); err != nil {
		s.link.warn(fmt.Sprintf("the mod answered message %s with %s, which names no outcome", d.message.ID, raw))
		return refused
	}
	switch {
	case result.Deny != "" && bool(result.Withdrawn):
		s.end(d, "")
		return ended
	case result.Deny != "":
		s.link.warn(fmt.Sprintf("the session refused message %s: %s", d.message.ID, result.Deny))
		s.end(d, "")
		return ended
	case result.As == "prompt" && bool(result.MayBeSeen):
		return again
	case !bool(result.Waits):
		s.end(d, abi.Applied)
		return ended
	}
	s.mu.Lock()
	if d.over {
		s.mu.Unlock()
		return ended
	}
	switch s.rowEnds[result.UUID] {
	case mod.EventRowsRead:
		s.mu.Unlock()
		s.end(d, abi.Applied)
		return ended
	case mod.EventRowsLetGo, mod.EventRowsGivenBack:
		delete(s.rowEnds, result.UUID)
		s.mu.Unlock()
		return again
	}
	d.row, d.taker = result.UUID, taker
	s.mu.Unlock()
	return waiting
}

func (s *Sink) waitForRow(d *delivery) {
	for {
		select {
		case <-d.wake:
		case <-s.ctx.Done():
			return
		}
		s.mu.Lock()
		still := d.row != "" && !d.over && !d.withdrawn && !s.closed
		s.mu.Unlock()
		if !still {
			return
		}
	}
}

func (s *Sink) rowsEnd(kind mod.EventKind, rows []string) {
	for _, row := range rows {
		if _, known := s.rowEnds[row]; !known {
			s.rowOrder = append(s.rowOrder, row)
		}
		s.rowEnds[row] = kind
	}
	for len(s.rowOrder) > rememberedMax {
		delete(s.rowEnds, s.rowOrder[0])
		s.rowOrder = s.rowOrder[1:]
	}
}

func (s *Sink) observe(event mod.Event) {
	switch event.Kind {
	case mod.EventRowsRead:
		s.mu.Lock()
		s.rowsEnd(event.Kind, event.UUIDs)
		s.mu.Unlock()
		for _, d := range s.waitingOn(event.UUIDs) {
			s.end(d, abi.Applied)
		}
	case mod.EventRowsLetGo, mod.EventRowsGivenBack:
		s.mu.Lock()
		defer s.mu.Unlock()
		s.rowsEnd(event.Kind, event.UUIDs)
		for _, d := range s.open {
			if d.row != "" && slices.Contains(event.UUIDs, d.row) {
				d.row, d.taker = "", nil
				poke(d)
			}
		}
	}
}

func (s *Sink) waitingOn(rows []string) []*delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	var read []*delivery
	for _, d := range s.open {
		if d.row != "" && slices.Contains(rows, d.row) {
			read = append(read, d)
		}
	}
	return read
}

func (s *Sink) givenUp(gone *holder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.open {
		if d.row != "" && d.taker == gone {
			d.row, d.taker = "", nil
			poke(d)
		}
	}
}
