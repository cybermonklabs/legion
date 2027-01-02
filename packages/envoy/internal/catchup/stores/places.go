// Package stores reads and writes the read service's durable facts without deciding mail policy.
package stores

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// Kind identifies API reads with their own fixed capacity.
type Kind uint8

// The API read kinds have disjoint places; writes use bounds of their own.
const (
	HeartbeatMail Kind = iota
	Mail
	SignIn
	Change
	Receipt
	Duties
	TopicRead
	Refuse
	Tool
	Backlog
	Readiness
	kindCount
)

var readLimits = [...]int{300, 300, 120, 30, 80, 50, 40, 20, 20, 20, 20}

const (
	writePlaces = 512
	placeWithin = time.Second
	endsEarly   = 100 * time.Millisecond
)

// ErrNoPlace means that this request kind had no free place in time.
var ErrNoPlace = errors.New("stores: no request place became free in time")

// Places belongs to one service replica and is shared by its successive storage connections.
// The presence of a heartbeat keeps its bound outside this type.
//
// A question for a stored value that has no answer after a second gives its place back and stays open. Each kind has as
// many such open questions as places, and a question beyond them is given up. So a kind has at most two open questions
// for each of its places, and lost ones never keep the others out. The questions for a stream's state that calls share
// need no place: each kind has one for each stream at a time, which is sent again each second until its answer. Those for
// fan-out's loss values and the places of its slices are shared as well, each in one place for all calls of its kind.
type Places struct {
	// Log hears once when a store has fallen silent and once when its leader answers again. It can be nil.
	Log *slog.Logger

	kinds        [kindCount]chan struct{}
	late         [kindCount]chan struct{}
	signInWrites chan struct{}
	otherWrites  chan struct{}
	snapshotMu   sync.Mutex
	snapshots    map[string]*storeSnapshots
	values       map[valueQuestion]*flights[*nats.Msg]
}

// Place is held until the request ends. Release must be called exactly once.
type Place struct {
	held chan struct{}
}

// ReadShares returns the fixed API read shares, indexed by Kind.
func ReadShares() [kindCount]int { return readLimits }

// NewPlaces reserves each read kind's fixed capacity, 512 places for the writes of sign-ins and 512 for all other writes.
func NewPlaces() *Places {
	p := &Places{signInWrites: make(chan struct{}, writePlaces), otherWrites: make(chan struct{}, writePlaces)}
	for kind, limit := range readLimits {
		p.kinds[kind] = make(chan struct{}, limit)
		p.late[kind] = make(chan struct{}, limit)
	}
	return p
}

// Take waits for this read kind alone: for Mail until just before ctx ends, where it has an end, so that its caller still
// hears ErrNoPlace, and for each other kind at most one second.
func (p *Places) Take(ctx context.Context, kind Kind) (Place, error) {
	return p.take(ctx, kind, kind == Mail)
}

func (p *Places) take(ctx context.Context, kind Kind, patient bool) (Place, error) {
	held, err := p.channel(kind)
	if err != nil {
		return Place{}, err
	}
	within := placeWithin
	if ends, limited := ctx.Deadline(); patient && limited {
		within = time.Until(ends) - endsEarly
	}
	return takePlace(ctx, held, within)
}

type heldPlace struct {
	mu   sync.Mutex
	in   chan struct{}
	late chan struct{}
}

func (p *Places) hold(ctx context.Context, kind Kind, patient bool) (*heldPlace, error) {
	place, err := p.take(ctx, kind, patient)
	if err != nil {
		return nil, err
	}
	return &heldPlace{in: place.held, late: p.late[kind]}, nil
}

func (h *heldPlace) leave(giveUp func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.in == nil {
		return
	}
	next := h.late
	select {
	case h.late <- struct{}{}:
	default:
		giveUp()
		next = nil
	}
	<-h.in
	h.in = next
}

func (h *heldPlace) release() (held bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.in == nil {
		return false
	}
	<-h.in
	h.in = nil
	return true
}

// TakeWrite takes a write place for kind without borrowing a read place. Sign-ins have places of their own, so that
// those that write at one time keep no other write out.
func (p *Places) TakeWrite(ctx context.Context, kind Kind) (Place, error) {
	if p == nil || p.otherWrites == nil {
		return Place{}, errors.New("stores: no write places were supplied")
	}
	if kind == SignIn {
		return takePlace(ctx, p.signInWrites, placeWithin)
	}
	return takePlace(ctx, p.otherWrites, placeWithin)
}

func takePlace(ctx context.Context, held chan struct{}, within time.Duration) (Place, error) {
	if err := ctx.Err(); err != nil {
		return Place{}, err
	}
	select {
	case held <- struct{}{}:
		return Place{held: held}, nil
	default:
	}
	timer := time.NewTimer(within)
	defer timer.Stop()
	select {
	case held <- struct{}{}:
		return Place{held: held}, nil
	case <-ctx.Done():
		return Place{}, ctx.Err()
	case <-timer.C:
		return Place{}, ErrNoPlace
	}
}

func (p *Places) channel(kind Kind) (chan struct{}, error) {
	if p == nil || kind >= kindCount || p.kinds[kind] == nil {
		return nil, fmt.Errorf("stores: request kind %d has no places", kind)
	}
	return p.kinds[kind], nil
}

// Release returns the place after its request has ended.
func (p Place) Release() { <-p.held }
