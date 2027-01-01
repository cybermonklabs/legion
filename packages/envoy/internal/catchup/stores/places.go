// Package stores reads and writes the read service's durable facts without deciding mail policy.
package stores

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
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
	PrivateRead
	kindCount
)

var readLimits = [...]int{300, 290, 120, 30, 80, 50, 40, 20, 20, 20, 20, 10}

const writePlaces = 512

// ErrNoPlace means that this request kind had no free place within one second.
var ErrNoPlace = errors.New("stores: no request place became free within one second")

// Places belongs to one service replica and is shared by its successive storage connections.
// The presence of a heartbeat keeps its bound outside this type.
type Places struct {
	kinds        [kindCount]chan struct{}
	signInWrites chan struct{}
	otherWrites  chan struct{}
	snapshotMu   sync.Mutex
	snapshots    map[string]*storeSnapshots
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
	}
	return p
}

// Take waits at most one second for this read kind alone.
func (p *Places) Take(ctx context.Context, kind Kind) (Place, error) {
	held, err := p.channel(kind)
	if err != nil {
		return Place{}, err
	}
	return takePlace(ctx, held)
}

// TakeWrite takes a write place for kind without borrowing a read place. Sign-ins have places of their own, so that
// those that write at one time keep no other write out.
func (p *Places) TakeWrite(ctx context.Context, kind Kind) (Place, error) {
	if p == nil || p.otherWrites == nil {
		return Place{}, errors.New("stores: no write places were supplied")
	}
	if kind == SignIn {
		return takePlace(ctx, p.signInWrites)
	}
	return takePlace(ctx, p.otherWrites)
}

func takePlace(ctx context.Context, held chan struct{}) (Place, error) {
	if err := ctx.Err(); err != nil {
		return Place{}, err
	}
	select {
	case held <- struct{}{}:
		return Place{held: held}, nil
	default:
	}
	timer := time.NewTimer(time.Second)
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
