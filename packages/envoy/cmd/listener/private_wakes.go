package main

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	privateWakesUnsentMetric = "envoy_listener_private_wakes_unsent_total"
	privateWakesUnsentLine   = "listener reports no wake for the events of a private project: every wake subject is public"

	privateWakeStopped = "stopped"
	privateWakeGone    = "gone"
)

func newPrivateWakesUnsentCounter(met *metrics.Registry) *metrics.FixedCounter {
	return met.NewFixedCounter(privateWakesUnsentMetric,
		"Followed-topic wakes this listener did not report because the event is a private project's and every wake subject is public, at most one for each session, subject and five-minute interval, by reason: stopped, the session's row keeps its topics for its return; gone, this listener's row names a session whose record is past the gone horizon",
		metrics.Label{Name: "reason", Values: []string{privateWakeStopped, privateWakeGone}})
}

func endPrivateEvent(cfg listenerDeliveryHandlerConfig, message deliveryMessage, subject string) {
	if cfg.edge == nil {
		countPrivateWakes(cfg, message, subject)
	}
	message.finalize(false)
}

func countPrivateWakes(cfg listenerDeliveryHandlerConfig, message deliveryMessage, subject string) {
	project, public, private := contracts.SplitPrivate(subject)
	if !private || bus.IsLegionWakeSubject(public) {
		return
	}
	unsent := map[string]string{}
	for _, spelling := range contracts.PublicSpellings(subject) {
		for _, follower := range cfg.registry.MatchStopped(spelling) {
			unsent[follower.SessionID] = privateWakeStopped
		}
		for _, follower := range cfg.registry.Match(cfg.machineID, spelling) {
			if _, state := cfg.sessions.Lookup(follower.SessionID); state == session.Gone {
				unsent[follower.SessionID] = privateWakeGone
			}
		}
	}
	if len(unsent) == 0 {
		return
	}
	var item contracts.Envelope
	if err := decodeStoredEnvelope(message.data, &item); err == nil {
		delete(unsent, item.SourceSession)
	}
	interval := cfg.now().Truncate(followedWakeInterval)
	for sessionID, reason := range unsent {
		if err := decodeStoredEnvelope(message.data, &item); err == nil && item.SourceSession == sessionID || !cfg.followedWakes.first(interval, followedWakeKey{session: sessionID, subject: subject}) {
			continue
		}
		cfg.privateWakesUnsent.Inc(reason)
		if cfg.followedWakes.first(interval, followedWakeKey{subject: contracts.PrivatePrefix + project}) {
			cfg.logger.Warn(privateWakesUnsentLine, slog.String("project", project))
		}
	}
}

func (m *followedWakeMemo) first(interval time.Time, key followedWakeKey) bool {
	pending, first := m.begin(interval, key)
	if first {
		m.finish(key, pending, nil)
	}
	return first
}
