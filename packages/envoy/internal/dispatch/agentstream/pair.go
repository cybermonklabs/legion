package agentstream

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

// otherSetWait is how long an interrupt that one set's agent answered without a stop waits for the other set.
// While an agent moves, the link that it left still takes orders and says nothing, so the wait has to end.
const otherSetWait = time.Second

const noSet = -1

// Pair is the Source of agents that connect to either of two sets of NATS servers.
//
// nats.go holds a connection's lock while it dials, so a call on a set whose server is silent waits for the
// whole connect timeout. So each call on a set has a goroutine of its own, and no caller waits for a set
// whose answer it does not need.
type Pair struct {
	clock clock.Clock
	sets  [2]*NATS

	mu    sync.Mutex
	up    [2]bool
	views map[string]*sessionViews
}

type sessionViews struct {
	open       int
	life       chan struct{}
	restsOn    int
	missed     [2]bool
	subscribed [2]<-chan struct{}
}

func NewPair(clk clock.Clock, first, second *NATS) *Pair {
	p := &Pair{clock: clk, sets: [2]*NATS{first, second}, views: map[string]*sessionViews{}}
	for set := range p.sets {
		go p.follow(set)
	}
	return p
}

func (p *Pair) follow(set int) {
	conn := p.sets[set].conn
	for stoodBefore := true; ; stoodBefore = false {
		changed := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
		if !conn.IsConnected() && !conn.IsClosed() {
			stoodBefore = false
			<-changed
		}
		conn.RemoveStatusListener(changed)
		life := bus.CurrentLife(conn)
		if conn.IsClosed() {
			return
		}
		if !conn.IsConnected() {
			continue
		}
		p.noteUp(set, stoodBefore)
		<-life
		p.noteLoss(set)
	}
}

// Until follow first runs, the views take a connection that stands for one that is down, so stoodBefore
// takes that back.
func (p *Pair) noteUp(set int, stoodBefore bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.up[set] = true
	for _, views := range p.views {
		if stoodBefore {
			views.missed[set] = false
		} else if views.restsOn == noSet {
			p.endLife(views)
		}
	}
}

func (p *Pair) noteLoss(set int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.up[set] = false
	for _, views := range p.views {
		views.missed[set] = true
		if views.restsOn == noSet || views.restsOn == set {
			p.endLife(views)
		}
	}
}

func (p *Pair) endLife(views *sessionViews) {
	close(views.life)
	views.life, views.restsOn = make(chan struct{}), noSet
	views.missed = [2]bool{!p.up[0], !p.up[1]}
}

// heard notes that the session spoke over set. Frames that it sent there while the set was down are lost, so
// its views end, and their pages take a new replay.
func (p *Pair) heard(sessionID string, set int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	views := p.views[sessionID]
	if views == nil || views.restsOn == set {
		return
	}
	if views.restsOn != noSet && views.missed[set] {
		p.endLife(views)
	}
	views.restsOn, views.missed[set] = set, false
}

// Disconnected closes when the views of the session lose the set they rest on: the one that the session spoke
// over last. Views of a session that has not spoken rest on both, and end as well when a set returns.
func (p *Pair) Disconnected(sessionID string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if views := p.views[sessionID]; views != nil {
		return views.life
	}
	return nil
}

// Subscribe returns no error: nats.go refuses a subscription only on a connection that the process closed.
func (p *Pair) Subscribe(sessionID string, deliver func(Frame)) (func(), error) {
	p.mu.Lock()
	views := p.views[sessionID]
	if views == nil {
		subscribed := make(chan struct{})
		close(subscribed)
		views = &sessionViews{
			life: make(chan struct{}), restsOn: noSet,
			missed: [2]bool{!p.up[0], !p.up[1]}, subscribed: [2]<-chan struct{}{subscribed, subscribed},
		}
		p.views[sessionID] = views
	}
	views.open++
	var stops [2]func()
	var done [2]<-chan struct{}
	for set, source := range p.sets {
		before, subscribed := views.subscribed[set], make(chan struct{})
		views.subscribed[set], done[set] = subscribed, subscribed
		go func() {
			defer close(subscribed)
			<-before
			stops[set], _ = source.Subscribe(sessionID, func(frame Frame) {
				p.heard(sessionID, set)
				deliver(frame)
			})
		}()
	}
	p.mu.Unlock()
	return sync.OnceFunc(func() {
		p.mu.Lock()
		if views.open--; views.open == 0 {
			delete(p.views, sessionID)
		}
		p.mu.Unlock()
		for set := range p.sets {
			go func() {
				<-done[set]
				if stop := stops[set]; stop != nil {
					stop()
				}
			}()
		}
	}), nil
}

// A session's subscriptions on a set stand before the set gets an order, so that no frame which follows a
// replay is missed.
func (p *Pair) afterSubscribe(sessionID string, do func(set int, source *NATS)) {
	p.mu.Lock()
	var subscribed [2]<-chan struct{}
	if views := p.views[sessionID]; views != nil {
		subscribed = views.subscribed
	}
	p.mu.Unlock()
	for set, source := range p.sets {
		go func() {
			if subscribed[set] != nil {
				<-subscribed[set]
			}
			do(set, source)
		}()
	}
}

// Watch returns no error: a set that cannot take it is down, which the views learn from Disconnected.
func (p *Pair) Watch(sessionID string) error {
	p.afterSubscribe(sessionID, func(_ int, source *NATS) { _ = source.Watch(sessionID) })
	return nil
}

func (p *Pair) Replay(ctx context.Context, sessionID string) (Frame, error) {
	frame, err := p.ask(ctx, ctx, sessionID, []byte(controlReplay), anyAnswer)
	if err != nil {
		return nil, fmt.Errorf("request agent stream replay: %w", err)
	}
	return frame, nil
}

func (p *Pair) History(ctx context.Context, sessionID, before string) (Frame, error) {
	body, err := historyOrder(before)
	if err != nil {
		return nil, err
	}
	frame, err := p.ask(ctx, ctx, sessionID, body, anyAnswer)
	if err != nil {
		return nil, fmt.Errorf("request agent stream history: %w", err)
	}
	return frame, nil
}

func (p *Pair) Interrupt(send, reply context.Context, sessionID, turnID string) (Frame, error) {
	body, err := interruptOrder(turnID)
	if err != nil {
		return nil, err
	}
	frame, err := p.ask(send, reply, sessionID, body, func(frame Frame) bool {
		answer, valid := ParseInterruptAnswer(frame)
		return valid && answer.Outcome == Stopped
	})
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, ErrNoAnswer
	}
	if err != nil {
		return nil, fmt.Errorf("request agent stream interrupt: %w", err)
	}
	return frame, nil
}

func anyAnswer(Frame) bool { return true }

type setAnswer struct {
	set   int
	frame Frame
	err   error
}

// The order names one reply subject, open on both sets until ask returns: an agent that moves before it
// answers does so over the other set.
func (p *Pair) ask(send, receive context.Context, sessionID string, body []byte, settles func(Frame) bool) (Frame, error) {
	send, stopSending := context.WithCancel(send)
	defer stopSending()
	receive, stopReceiving := context.WithCancel(receive)
	defer stopReceiving()
	reply := bus.SessionReplySubject(nats.NewInbox(), sessionID)
	answers := make(chan setAnswer)
	p.afterSubscribe(sessionID, func(set int, source *NATS) {
		messages, stop, err := source.sendOrder(send, sessionID, reply, body, true)
		if err != nil {
			select {
			case answers <- setAnswer{set: set, err: err}:
			case <-receive.Done():
			}
			return
		}
		defer stop()
		for {
			select {
			case message := <-messages:
				frame, err := readAnswer(message)
				select {
				case answers <- setAnswer{set, frame, err}:
				case <-receive.Done():
					return
				}
			case <-receive.Done():
				return
			}
		}
	})

	var failed [2]error
	var unsettled Frame
	var waited <-chan time.Time
	for {
		select {
		case answer := <-answers:
			other := 1 - answer.set
			if answer.err != nil {
				if errors.Is(answer.err, ErrNoResponder) {
					return nil, answer.err
				}
				failed[answer.set] = answer.err
				if unsettled != nil {
					return unsettled, nil
				}
				if failed[other] != nil {
					return nil, notAnswered(failed)
				}
				continue
			}
			p.heard(sessionID, answer.set)
			if settles(answer.frame) {
				return answer.frame, nil
			}
			if unsettled != nil {
				return unsettled, nil
			}
			if failed[other] != nil || !p.isUp(other) {
				return answer.frame, nil
			}
			unsettled, waited = answer.frame, p.clock.After(otherSetWait)
		case <-waited:
			return unsettled, nil
		case <-receive.Done():
			return nil, receive.Err()
		}
	}
}

func (p *Pair) isUp(set int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.up[set]
}

// A set that did not answer in time comes before one that was not reached: it may have got the order.
func notAnswered(failed [2]error) error {
	for _, err := range failed {
		if errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}
	for _, err := range failed {
		if !errors.Is(err, ErrNoResponder) {
			return err
		}
	}
	return ErrNoResponder
}
