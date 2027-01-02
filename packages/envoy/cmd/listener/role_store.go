package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

const unansweredRoleStoreKept = 2 * time.Minute

type heardCutoff struct {
	roleCutoff
	over rolePassLifetime
}

type unansweredStore struct {
	on   bus.LastOn
	at   time.Time
	send conditionedStore
}

type roleStores struct {
	mu         sync.Mutex
	cutoffs    map[string]heardCutoff
	unanswered map[string]unansweredStore
}

func (r *roleStores) heard(subject string, over rolePassLifetime) (roleCutoff, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cutoff, is := r.cutoffs[subject]
	return cutoff.roleCutoff, is && cutoff.over == over
}

func (r *roleStores) hear(cutoff roleCutoff, over rolePassLifetime) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cutoffs == nil {
		r.cutoffs = map[string]heardCutoff{}
	}
	r.cutoffs[cutoff.on.Subject] = heardCutoff{cutoff, over}
}

func (r *roleStores) forget(on bus.LastOn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cutoffs[on.Subject].on == on {
		delete(r.cutoffs, on.Subject)
	}
}

func (r *roleStores) lost(msgID string, lost unansweredStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unanswered == nil {
		r.unanswered = map[string]unansweredStore{}
	}
	for other, store := range r.unanswered {
		if lost.at.Sub(store.at) >= unansweredRoleStoreKept {
			delete(r.unanswered, other)
		}
	}
	r.unanswered[msgID] = lost
}

func (r *roleStores) settled(msgID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.unanswered, msgID)
}

func (r *roleStores) unansweredOf(msgID string) (unansweredStore, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	store, lost := r.unanswered[msgID]
	return store, lost
}

func (s *roleSides) logCutoff(ctx context.Context, subject string) (roleCutoff, error) {
	over := s.link()
	if cutoff, heard := s.stores.heard(subject, over); heard {
		return cutoff, nil
	}
	cutoff, err := s.cutoff(ctx, bus.Stream, subject)
	if err == nil {
		s.stores.hear(cutoff, over)
	}
	return cutoff, err
}

func (s *roleSides) storeCondition(ctx context.Context, role string) (bus.LastOn, error) {
	var cutoff roleCutoff
	_, err := s.mayGoOn(ctx, rolelease.ActMessage, role, func(ctx context.Context, group contracts.CutoffGroup) (number uint64, err error) {
		cutoff, err = s.logCutoff(ctx, contracts.KeptCutoffSubject(group, contracts.RoleCutoffNumber(role)))
		return cutoff.Number, err
	})
	return cutoff.on, err
}

func (s *roleSides) widestCondition() *bus.LastOn {
	if s == nil {
		return nil
	}
	return &bus.LastOn{Subject: contracts.KeptCutoffSubject(contracts.CutoffSmall, contracts.RoleCutoffs-1), Sequence: ^uint64(0)}
}

type conditionedStore func(ctx context.Context, on *bus.LastOn) (bus.StoredAck, error)

func (s *roleSides) store(ctx context.Context, role, msgID string, send conditionedStore) (bus.StoredAck, error) {
	if s == nil || role == "" {
		return send(ctx, nil)
	}
	for tries := 0; ; tries++ {
		changed := s.waiting()
		on, err := s.storeCondition(ctx, role)
		if err != nil {
			if !movedMeanwhile(err) {
				return bus.StoredAck{}, err
			}
			if ack, stored, unsure := s.settleStore(ctx, msgID); stored || unsure != nil {
				return ack, unsure
			}
			if !inAStop(err) {
				return bus.StoredAck{}, err
			}
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return bus.StoredAck{}, err
			}
		}
		ack, err := send(ctx, &on)
		switch {
		case err == nil:
			s.stores.settled(msgID)
			return ack, nil
		case bus.LastOnMoved(err):
			s.stores.forget(on)
		case bus.LastOnBusy(err):
		default:
			if forwardMayHaveStored(err) {
				s.stores.lost(msgID, unansweredStore{on: on, at: s.clk.Now(), send: send})
			}
			return ack, err
		}
		if !pauseForCondition(ctx, tries) {
			return ack, err
		}
	}
}

func (s *roleSides) settleStore(ctx context.Context, msgID string) (ack bus.StoredAck, stored bool, unsure error) {
	earlier, lost := s.stores.unansweredOf(msgID)
	if !lost {
		return bus.StoredAck{}, false, nil
	}
	for tries := 0; ; tries++ {
		ack, err := earlier.send(ctx, &earlier.on)
		switch {
		case err == nil:
			s.stores.settled(msgID)
			return ack, true, nil
		case bus.LastOnMoved(err):
			s.stores.settled(msgID)
			return bus.StoredAck{}, false, nil
		}
		if !pauseForCondition(ctx, tries) {
			if !errors.Is(err, bus.ErrUnacknowledged) {
				err = fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
			}
			return bus.StoredAck{}, false, err
		}
	}
}

func pauseForCondition(ctx context.Context, tries int) bool {
	pause := time.Millisecond + rand.N(4*time.Millisecond)
	return clock.Real().Sleep(ctx, pause<<min(tries, 5)) == nil && ctx.Err() == nil
}

func (cfg listenerDeliveryHandlerConfig) keepInLog(ctx context.Context, role, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
	return cfg.sides.store(ctx, role, msgID, func(ctx context.Context, on *bus.LastOn) (bus.StoredAck, error) {
		keep.On = on
		return cfg.keepPublish(ctx, subject, item, msgID, keep)
	})
}
