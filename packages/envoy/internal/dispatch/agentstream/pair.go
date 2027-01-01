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
	work  admittedWork

	followed [2]chan struct{}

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
		p.followed[set] = make(chan struct{})
		p.work.start(func() { p.follow(set) })
	}
	return p
}

// ArmExit arms the exit of both connections.
func (p *Pair) ArmExit(by time.Time) {
	for _, source := range p.sets {
		source.ArmExit(by)
	}
}

// CloseTransport stops new work and closes both connections side by side, so a stalled one holds the other open
// no longer.
func (p *Pair) CloseTransport() {
	p.work.stop()
	p.onBoth((*NATS).CloseTransport)
}

// Close closes both connections and joins the work on them.
func (p *Pair) Close() {
	p.CloseTransport()
	p.onBoth((*NATS).Close)
	p.work.wait()
}

func (p *Pair) onBoth(end func(*NATS)) {
	var ended sync.WaitGroup
	for _, source := range p.sets {
		ended.Go(func() { end(source) })
	}
	ended.Wait()
}

func (p *Pair) follow(set int) {
	conn := p.sets[set].conn
	followed := sync.OnceFunc(func() { close(p.followed[set]) })
	for stoodBefore := true; ; stoodBefore = false {
		changed := conn.StatusChanged(nats.CONNECTED, nats.CLOSED)
		life := bus.CurrentLife(conn)
		if conn.IsConnected() {
			p.noteUp(set, stoodBefore)
			followed()
			<-life
			p.noteLoss(set)
		} else {
			followed()
			if !conn.IsClosed() {
				<-changed
			}
		}
		conn.RemoveStatusListener(changed)
		if conn.IsClosed() {
			return
		}
	}
}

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

// Subscribe returns an error only once the process closes the connections.
func (p *Pair) Subscribe(sessionID string, deliver func(Frame)) (func(), error) {
	if !p.work.begin() {
		return nil, nats.ErrConnectionClosed
	}
	defer p.work.running.Done()
	p.mu.Lock()
	views := p.views[sessionID]
	if views == nil {
		views = &sessionViews{
			life: make(chan struct{}), restsOn: noSet,
			missed: [2]bool{!p.up[0], !p.up[1]}, subscribed: [2]<-chan struct{}{p.followed[0], p.followed[1]},
		}
		p.views[sessionID] = views
	}
	views.open++
	var stops [2]func()
	var done [2]<-chan struct{}
	for set, source := range p.sets {
		before, subscribed := views.subscribed[set], make(chan struct{})
		views.subscribed[set], done[set] = subscribed, subscribed
		p.work.running.Go(func() {
			defer close(subscribed)
			<-before
			stops[set], _ = source.Subscribe(sessionID, func(frame Frame) {
				p.heard(sessionID, set)
				deliver(frame)
			})
		})
	}
	p.mu.Unlock()
	return sync.OnceFunc(func() {
		p.mu.Lock()
		if views.open--; views.open == 0 {
			delete(p.views, sessionID)
		}
		p.mu.Unlock()
		for set := range p.sets {
			p.work.start(func() {
				<-done[set]
				if stop := stops[set]; stop != nil {
					stop()
				}
			})
		}
	}), nil
}

func (p *Pair) subscribed(sessionID string) [2]<-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if views := p.views[sessionID]; views != nil {
		return views.subscribed
	}
	return [2]<-chan struct{}{p.followed[0], p.followed[1]}
}

// Watch returns an error only once the process closes the connections: a set that cannot take it is down, which the
// views learn from Disconnected.
func (p *Pair) Watch(sessionID string) error {
	if !p.work.begin() {
		return nats.ErrConnectionClosed
	}
	defer p.work.running.Done()
	subscribed := p.subscribed(sessionID)
	for set, source := range p.sets {
		p.work.running.Go(func() {
			<-subscribed[set]
			_ = source.Watch(sessionID)
		})
	}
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

func (p *Pair) ask(send, receive context.Context, sessionID string, body []byte, settles func(Frame) bool) (Frame, error) {
	if !p.work.begin() {
		return nil, nats.ErrConnectionClosed
	}
	defer p.work.running.Done()
	send, stopSending := context.WithCancel(send)
	defer stopSending()
	receive, stopReceiving := context.WithCancel(receive)
	defer stopReceiving()
	reply := bus.SessionReplySubject(nats.NewInbox(), sessionID)
	answers := make(chan setAnswer)
	subscribed := p.subscribed(sessionID)
	for set, source := range p.sets {
		p.work.running.Go(func() {
			messages, stop, err := p.sendOrder(send, set, subscribed[set], sessionID, reply, body)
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
				case <-source.closed:
					select {
					case answers <- setAnswer{set: set, err: nats.ErrConnectionClosed}:
					case <-receive.Done():
					}
					return
				case <-receive.Done():
					return
				}
			}
		})
	}

	var failed [2]error
	var unsettled Frame
	var waited <-chan time.Time
	for {
		select {
		case answer := <-answers:
			other := 1 - answer.set
			if answer.err != nil {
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

func (p *Pair) sendOrder(send context.Context, set int, subscribed <-chan struct{}, sessionID, reply string, body []byte) (<-chan *nats.Msg, func(), error) {
	<-p.followed[set]
	if !p.isUp(set) {
		return nil, nil, nats.ErrDisconnected
	}
	<-subscribed
	source := p.sets[set]
	if !source.work.begin() {
		return nil, nil, nats.ErrConnectionClosed
	}
	messages, stop, err := source.sendOrder(send, sessionID, reply, body, true)
	if err != nil {
		source.work.running.Done()
		return nil, nil, err
	}
	return messages, func() {
		stop()
		source.work.running.Done()
	}, nil
}

func (p *Pair) isUp(set int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.up[set]
}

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
