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

// The API read kinds have disjoint places; writes use a separate bound.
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

// ErrNoPlace means that this request kind had no free place within one second.
var ErrNoPlace = errors.New("stores: no request place became free within one second")

// Places belongs to one service replica and is shared by its successive storage connections.
// Presence writes keep their existing bound outside this type.
type Places struct {
	kinds      [kindCount]chan struct{}
	writes     chan struct{}
	snapshotMu sync.Mutex
	snapshots  map[string]*storeSnapshots
}

// Place is held until the request ends. Release must be called exactly once.
type Place struct {
	held chan struct{}
}

// ReadShares returns the fixed API read shares, indexed by Kind.
func ReadShares() [kindCount]int { return readLimits }

// NewPlaces reserves each read kind's fixed capacity and 512 independent write places.
func NewPlaces() *Places {
	p := &Places{writes: make(chan struct{}, 512)}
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

// TakeWrite takes one of the non-presence write places without borrowing a read place.
func (p *Places) TakeWrite(ctx context.Context) (Place, error) {
	if p == nil || p.writes == nil {
		return Place{}, errors.New("stores: no write places were supplied")
	}
	return takePlace(ctx, p.writes)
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
