package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
)

type relaySentFrom struct {
	topics []string
	lowest map[string]uint64
}

func (s *relaySentFrom) follows(topics []string) {
	lowest := map[string]uint64{}
	for noted, seq := range s.lowest {
		followed := slices.Contains(s.topics, noted)
		for _, topic := range topics {
			if !bus.SubjectContains(noted, topic) && (followed || !bus.SubjectContains(topic, noted)) {
				continue
			}
			if held, ok := lowest[topic]; !ok || seq < held {
				lowest[topic] = seq
			}
		}
	}
	s.topics, s.lowest = topics, lowest
}

func (s *relaySentFrom) note(subject string, seq uint64) {
	topic := subject
	if i := slices.IndexFunc(s.topics, func(topic string) bool { return bus.SubjectContains(topic, subject) }); i >= 0 {
		topic = s.topics[i]
	}
	if held, ok := s.lowest[topic]; ok && held <= seq {
		return
	}
	if s.lowest == nil {
		s.lowest = map[string]uint64{}
	}
	s.lowest[topic] = seq
}

func (s *relaySentFrom) covers(subject string, seq uint64) bool {
	for topic, lowest := range s.lowest {
		if lowest <= seq && bus.SubjectContains(topic, subject) {
			return true
		}
	}
	return false
}

func (r *relayRecord) notePassedLocked(key relayIdentityKey, subject string) {
	if key.streamID == r.floorStream && key.seq > r.floor {
		r.sentFrom.note(subject, key.seq)
	}
}

func (r *relayRecord) passedBeforeLocked(key relayIdentityKey, subject string) bool {
	return key.streamID == r.floorStream && key.seq <= r.floor && r.sentFrom.covers(subject, key.seq)
}

func (r *relayRecord) settledBeforeLocked(key relayIdentityKey) bool {
	done := r.done[key.streamID]
	return done != nil && done.all.contains(key.seq) || r.receipting[key] != nil
}

func (r *relayRecord) endLostLocked(start bus.SessionConsumerStart) {
	if start.StreamID == r.floorStream && start.LastSeq < r.floor && !start.Unsettled {
		r.floor, r.sentFrom.lowest = 0, nil
	}
}

func (r *relayRecord) takeNakLocked(key relayIdentityKey, identity *relayIdentity) bool {
	pending := r.unacked[key]
	if pending {
		r.unacked[key] = false
	}
	if identity != nil {
		pending, identity.nakPending = pending || identity.nakPending, false
	}
	return pending
}
