package stores

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// FanoutSessions names each session that has a row, from the leader's index.
func (s *Store) FanoutSessions(ctx context.Context) ([]string, error) {
	return s.indexedSessions(ctx, "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+".newest.*.*")
}

// ListedSessions names each session with an entry on its list subject, from the leader's index.
func (s *Store) ListedSessions(ctx context.Context) ([]string, error) {
	return s.indexedSessions(ctx, bus.Stream, native.SessionListPrefix+"*")
}

// indexedSessions passes over a name that no session of this service can have, since no record can
// stand under it and one such name would otherwise stop the reader of all the others.
func (s *Store) indexedSessions(ctx context.Context, stream, filter string) ([]string, error) {
	subjects, _, err := settledRead(ctx, s, stream, func(api bus.JetStreamAPI, _ bus.StreamInfo) (readFacts[[]string], error) {
		subjects, indexed, err := bus.ListSubjectsInfo(ctx, api, stream, filter)
		return readFacts[[]string]{value: subjects, index: indexed}, err
	})
	if err != nil {
		return nil, err
	}
	sessions := subjects[:0]
	for _, subject := range subjects {
		if session := subject[strings.LastIndexByte(subject, '.')+1:]; validSession(session) {
			sessions = append(sessions, session)
		}
	}
	slices.Sort(sessions)
	return slices.Compact(sessions), nil
}
