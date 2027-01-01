package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const (
	barrierRelayBeforeRestart                    = "relay-before-restart"
	barrierRelayAfterRestartBeforePull           = "relay-after-restart-before-pull"
	barrierRelayBeforePull                       = "relay-before-pull"
	barrierRelayBeforeMoveHeard                  = "relay-before-move-heard"
	barrierListenerBeforeBind                    = "listener-before-bind"
	barrierListenerBeforeHealthCheck             = "listener-before-health-check"
	barrierListenerBeforeOwnershipDrain          = "listener-before-ownership-drain"
	barrierRelayStartAfterJudgmentBeforeRecord   = "relay-start-after-judgment-before-record"
	barrierRegistrationAfterMarkBeforeEntryWrite = "registration-after-mark-before-entry-write"
	barrierPresenceObserverBeforeExit            = "presence-observer-before-exit"
	barrierListenerBeforeDrain                   = "listener-before-drain"
)

var observationBarrierNames = []string{
	barrierRelayBeforeRestart,
	barrierRelayAfterRestartBeforePull,
	barrierRelayBeforePull,
	barrierRelayBeforeMoveHeard,
	barrierListenerBeforeBind,
	barrierListenerBeforeHealthCheck,
	barrierListenerBeforeOwnershipDrain,
	barrierRelayStartAfterJudgmentBeforeRecord,
	barrierRegistrationAfterMarkBeforeEntryWrite,
	barrierPresenceObserverBeforeExit,
	barrierListenerBeforeDrain,
}

func processBarrier(barrier string) bool {
	switch barrier {
	case barrierListenerBeforeBind, barrierListenerBeforeHealthCheck, barrierListenerBeforeOwnershipDrain:
		return true
	}
	return false
}

// outlivesStop names the barriers that only a stopping listener reaches, so the stop does not release their holds.
func outlivesStop(barrier string) bool {
	return barrier == barrierPresenceObserverBeforeExit || barrier == barrierListenerBeforeDrain
}

const (
	observationAddrSetting       = "ENVOY_OBSERVATION_ADDR"
	observationHoldSetting       = "ENVOY_OBSERVATION_HOLD"
	observationClockStartSetting = "ENVOY_OBSERVATION_CLOCK_START"
	observationKeptWalksSetting  = "ENVOY_OBSERVATION_KEPT_WALKS_CLOCK"
)

const observationKeptWalksClockName = "kept-walks"

const (
	observationReached              = "reached"
	observationReleased             = "released"
	observationCanceled             = "canceled"
	observationLoopPass             = "loop-pass"
	observationStopAll              = "stop-all"
	observationGainStart            = "gain-start"
	observationPullRequest          = "pull-request"
	observationRunExit              = "run-exit"
	observationBindHolderRead       = "bind-holder-read"
	observationSocketCheckArmed     = "relay-socket-check-armed"
	observationSocketCheckCompleted = "relay-socket-check-completed"
	observationSocketWatchExited    = "relay-socket-watch-exited"
	observationKVLoopsWait          = "kv-loops-wait"
)

type observationPoint struct {
	SessionID   string `json:"session_id,omitempty"`
	RelayID     string `json:"relay_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	BindID      string `json:"bind_id,omitempty"`
	Acquisition uint64 `json:"acquisition,omitempty"`
	SocketID    uint64 `json:"socket_id,omitempty"`
}

func (s observationPoint) selects(point observationPoint) bool {
	return (s.SessionID == "" || s.SessionID == point.SessionID) &&
		(s.RelayID == "" || s.RelayID == point.RelayID) &&
		(s.RunID == "" || s.RunID == point.RunID) &&
		(s.BindID == "" || s.BindID == point.BindID) &&
		(s.Acquisition == 0 || s.Acquisition == point.Acquisition) &&
		(s.SocketID == 0 || s.SocketID == point.SocketID)
}

type observedBoundary struct {
	LastSeq  uint64 `json:"last_seq"`
	StartSeq uint64 `json:"start_seq"`
	AckFloor uint64 `json:"ack_floor"`
	Created  bool   `json:"created"`
	Kept     bool   `json:"kept"`
	StreamID string `json:"stream_id,omitempty"`
}

func observedBoundaryOf(start bus.SessionConsumerStart, kept bool) observedBoundary {
	return observedBoundary{LastSeq: start.LastSeq, StartSeq: start.StartSeq, AckFloor: start.AckFloor, Created: start.Created, Kept: kept, StreamID: start.StreamID}
}

type observedPullRequest struct {
	Consumer string `json:"consumer"`
	Inbox    string `json:"inbox"`
	Ordinal  uint64 `json:"ordinal"`
	Kind     string `json:"kind"`
	Error    string `json:"error,omitempty"`
}

type observedSocketCheck struct {
	Ordinal    uint64    `json:"ordinal"`
	At         time.Time `json:"at"`
	NextWatch  time.Time `json:"next_watch,omitempty"`
	NextExpiry time.Time `json:"next_expiry,omitempty"`
	Outcome    string    `json:"outcome,omitempty"`
	Code       int       `json:"code,omitempty"`
	Reason     string    `json:"reason,omitempty"`
}

type observationEvent struct {
	Seq     uint64 `json:"seq"`
	Kind    string `json:"kind"`
	Barrier string `json:"barrier,omitempty"`
	Hold    string `json:"hold,omitempty"`
	observationPoint
	Boundary *observedBoundary    `json:"boundary,omitempty"`
	Request  *observedPullRequest `json:"request,omitempty"`
	Owned    *bool                `json:"owned,omitempty"`
	Reason   string               `json:"reason,omitempty"`
	Sessions *int                 `json:"sessions,omitempty"`
	Socket   *observedSocketCheck `json:"socket,omitempty"`
}

type observationHold struct {
	ID       string             `json:"id"`
	Barrier  string             `json:"barrier"`
	Selector observationPoint   `json:"selector"`
	Reached  []observationPoint `json:"reached"`

	released chan struct{}
}

type observation struct {
	mu       sync.Mutex
	holds    []*observationHold
	nextHold uint64
	events   []observationEvent
	appended chan struct{}
	stopped  chan struct{}
}

func newObservation() *observation {
	return &observation{appended: make(chan struct{}), stopped: make(chan struct{})}
}

var errObservationStopped = errors.New("the listener is stopping, so it holds no barrier")

func (o *observation) arm(barrier string, selector observationPoint) (observationHold, error) {
	if !slices.Contains(observationBarrierNames, barrier) {
		return observationHold{}, fmt.Errorf("no barrier is named %q; the barriers are %v", barrier, observationBarrierNames)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	select {
	case <-o.stopped:
		return observationHold{}, errObservationStopped
	default:
	}
	o.nextHold++
	hold := &observationHold{ID: "h" + strconv.FormatUint(o.nextHold, 10), Barrier: barrier, Selector: selector, released: make(chan struct{})}
	o.holds = append(o.holds, hold)
	return hold.view(), nil
}

func (h *observationHold) view() observationHold {
	return observationHold{ID: h.ID, Barrier: h.Barrier, Selector: h.Selector, Reached: append([]observationPoint{}, h.Reached...)}
}

var errNoSuchHold = errors.New("no such hold is armed")

func (o *observation) release(id string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	i := slices.IndexFunc(o.holds, func(h *observationHold) bool { return h.ID == id })
	if i < 0 {
		return fmt.Errorf("%w: %s", errNoSuchHold, id)
	}
	close(o.holds[i].released)
	o.holds = slices.Delete(o.holds, i, i+1)
	return nil
}

func (o *observation) list() []observationHold {
	o.mu.Lock()
	defer o.mu.Unlock()
	holds := make([]observationHold, 0, len(o.holds))
	for _, hold := range o.holds {
		holds = append(holds, hold.view())
	}
	return holds
}

func (o *observation) stop() {
	o.mu.Lock()
	defer o.mu.Unlock()
	select {
	case <-o.stopped:
		return
	default:
	}
	close(o.stopped)
	o.holds = slices.DeleteFunc(o.holds, func(hold *observationHold) bool {
		if outlivesStop(hold.Barrier) {
			return false
		}
		close(hold.released)
		return true
	})
}

func (o *observation) record(event observationEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.recordLocked(event)
}

func (o *observation) recordLocked(event observationEvent) {
	event.Seq = uint64(len(o.events)) + 1
	o.events = append(o.events, event)
	close(o.appended)
	o.appended = make(chan struct{})
}

func (o *observation) eventsAfter(seq uint64) ([]observationEvent, <-chan struct{}) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if seq >= uint64(len(o.events)) {
		return nil, o.appended
	}
	return slices.Clone(o.events[seq:]), o.appended
}

type observationReach struct {
	o        *observation
	hold     *observationHold
	barrier  string
	point    observationPoint
	describe func(*observationEvent)
}

func (o *observation) reach(barrier string, point observationPoint, describe func(*observationEvent)) *observationReach {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, hold := range o.holds {
		if hold.Barrier != barrier || !hold.Selector.selects(point) {
			continue
		}
		hold.Reached = append(hold.Reached, point)
		r := &observationReach{o: o, hold: hold, barrier: barrier, point: point, describe: describe}
		o.recordLocked(r.event(observationReached))
		return r
	}
	return nil
}

func (r *observationReach) event(kind string) observationEvent {
	event := observationEvent{Kind: kind, Barrier: r.barrier, Hold: r.hold.ID, observationPoint: r.point}
	if r.describe != nil {
		r.describe(&event)
	}
	return event
}

func (r *observationReach) released() <-chan struct{} { return r.hold.released }

func (r *observationReach) end(released bool) {
	r.o.mu.Lock()
	defer r.o.mu.Unlock()
	if i := slices.Index(r.hold.Reached, r.point); i >= 0 {
		r.hold.Reached = slices.Delete(r.hold.Reached, i, i+1)
	}
	kind := observationCanceled
	if released {
		kind = observationReleased
	}
	r.o.recordLocked(r.event(kind))
}

func (r *observationReach) await(ctx context.Context) bool {
	select {
	case <-r.released():
		r.end(true)
		return true
	case <-ctx.Done():
		r.end(false)
		return false
	}
}

func (o *observation) wait(ctx context.Context, barrier string, point observationPoint, describe func(*observationEvent)) bool {
	r := o.reach(barrier, point, describe)
	if r == nil {
		return false
	}
	r.await(ctx)
	return true
}
