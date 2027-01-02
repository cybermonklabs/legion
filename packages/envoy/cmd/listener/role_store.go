package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const unansweredRoleStoreKept = 2 * time.Minute

type heardCutoff struct {
	roleCutoff
	over rolePassLifetime
}

type unansweredStore struct {
	storeTerms
	at    time.Time
	place rolelease.Place
	send  conditionedStore
}

type storeTerms struct {
	on     bus.LastOn
	beside string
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

func (r *roleStores) forget(subject string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.cutoffs, subject)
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

func roleCutoffSubject(group contracts.CutoffGroup, role string) string {
	project, name := contracts.ParseRoleClaimKey(role)
	return contracts.KeptCutoffSubject(group, uint64(topology.RoleMailStreamOf(project, name)))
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

func (s *roleSides) storeCondition(ctx context.Context, role string) (storeTerms, error) {
	read := map[contracts.CutoffGroup]bus.LastOn{}
	sight, err := s.mayGoOn(ctx, rolelease.ActMessage, role, func(ctx context.Context, group contracts.CutoffGroup) (uint64, error) {
		cutoff, err := s.logCutoff(ctx, roleCutoffSubject(group, role))
		read[group] = cutoff.on
		return cutoff.Number, err
	})
	if err != nil {
		return storeTerms{}, err
	}
	terms := storeTerms{on: read[sight.CutoffOf[0]]}
	if len(sight.CutoffOf) > 1 {
		terms.beside = read[sight.CutoffOf[1]].Subject
	}
	return terms, nil
}

func (s *roleSides) storedInTime(ctx context.Context, terms storeTerms, ack bus.StoredAck) (bool, error) {
	if terms.beside == "" {
		return true, nil
	}
	cutoff, err := s.cutoff(ctx, bus.Stream, terms.beside)
	if err != nil {
		return false, fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
	}
	return !cutoff.Ours || ack.Sequence < cutoff.on.Sequence, nil
}

func (s *roleSides) widestCondition() *bus.LastOn {
	if s == nil {
		return nil
	}
	return &bus.LastOn{Subject: contracts.KeptCutoffSubject(contracts.CutoffSmall, uint64(topology.RoleMailStreams-1)), Sequence: ^uint64(0)}
}

type conditionedStore func(ctx context.Context, on *bus.LastOn) (bus.StoredAck, error)

type earlierStoreSettled struct{ error }

func (e earlierStoreSettled) Unwrap() error { return e.error }

type namedStore func(ctx context.Context, on *bus.LastOn, msgID string) (bus.StoredAck, error)

func (s *roleSides) storeAnew(ctx context.Context, role, msgID string, send namedStore) (bus.StoredAck, error) {
	for as, next := msgID, ""; ; as = next {
		ack, settled, err := s.storeOnce(ctx, role, as, func(ctx context.Context, on *bus.LastOn) (bus.StoredAck, error) { return send(ctx, on, as) })
		if err != nil && settled {
			err = earlierStoreSettled{err}
		}
		if s == nil || role == "" || err != nil || !ack.Duplicate || settled {
			return ack, err
		}
		place := s.place(role)
		done, err := s.doneInLog(ctx, place, ack.Sequence)
		if err != nil {
			return bus.StoredAck{}, err
		}
		if next = pastPlaceMsgID(msgID, place); !done || next == as {
			return ack, nil
		}
	}
}

func pastPlaceMsgID(msgID string, place rolelease.Place) string {
	return fmt.Sprintf("%s:past-place:%d-%d", msgID, place.Number, place.At.UnixMilli())
}

func (s *roleSides) doneInLog(ctx context.Context, place rolelease.Place, sequence uint64) (bool, error) {
	if sequence == 0 || sequence > place.Number {
		return false, nil
	}
	stored, err := s.logged(ctx, sequence)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("%w: read the message at %d that a role message repeats: %w", bus.ErrUnacknowledged, sequence, err)
	}
	return place.Done(sequence, stored.Time, stored.MsgID), nil
}

func (s *roleSides) store(ctx context.Context, role, msgID string, send conditionedStore) (bus.StoredAck, error) {
	ack, _, err := s.storeOnce(ctx, role, msgID, send)
	return ack, err
}

func (s *roleSides) storeOnce(ctx context.Context, role, msgID string, send conditionedStore) (ack bus.StoredAck, settled bool, err error) {
	if s == nil || role == "" {
		ack, err = send(ctx, nil)
		return ack, false, err
	}
	type afterTheAnswer struct{}
	if ctx.Value(afterTheAnswer{}) == nil {
		go func() {
			ctx, end := context.WithTimeout(context.WithValue(context.WithoutCancel(ctx), afterTheAnswer{}, true), 5*time.Second)
			defer end()
			_, _, _ = s.storeOnce(ctx, role, msgID, send)
		}()
		return bus.StoredAck{Sequence: 1}, false, nil
	}
	earlierSettled := false
	for tries := 0; ; tries++ {
		changed := s.waiting()
		terms, err := s.storeCondition(ctx, role)
		if err != nil {
			if !movedMeanwhile(err) {
				return bus.StoredAck{}, false, err
			}
			_, earlier := s.stores.unansweredOf(msgID)
			if ack, stored, unsure := s.settleStore(ctx, msgID); stored || unsure != nil {
				return ack, stored, unsure
			}
			earlierSettled = earlierSettled || earlier
			if !inAStop(err) {
				return bus.StoredAck{}, earlierSettled, err
			}
			ends := s.keeps()
			select {
			case <-changed:
				ends()
				continue
			case <-ctx.Done():
				ends()
				return bus.StoredAck{}, earlierSettled, err
			}
		}
		place := s.place(role)
		ack, err := send(ctx, &terms.on)
		inTime := false
		if err == nil {
			inTime, err = s.storedInTime(ctx, terms, ack)
		}
		switch {
		case inTime:
			s.stores.settled(msgID)
			return ack, false, nil
		case err == nil:
			s.stores.settled(msgID)
			s.stores.forget(terms.beside)
		case bus.LastOnMoved(err):
			s.stores.forget(terms.on.Subject)
		case bus.LastOnBusy(err):
		default:
			if forwardMayHaveStored(err) {
				s.stores.lost(msgID, unansweredStore{storeTerms: terms, at: s.clk.Now(), place: place, send: send})
			}
			return ack, false, err
		}
		if !pauseForCondition(ctx, tries) {
			if err == nil {
				err = s.away(role, roleCutOff)
			}
			return bus.StoredAck{}, earlierSettled, err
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
		inTime := false
		if err == nil {
			inTime, err = s.storedInTime(ctx, earlier.storeTerms, ack)
		}
		if inTime && ack.Duplicate {
			var before bool
			before, err = s.doneInLog(ctx, earlier.place, ack.Sequence)
			inTime = err == nil && !before
		}
		switch {
		case inTime:
			s.stores.settled(msgID)
			return ack, true, nil
		case err == nil || bus.LastOnMoved(err):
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
