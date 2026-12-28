package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func (m *sessionRelays) expiryWalkOf(streamID string) (session.ExpiryWalk, bool) {
	walk, placed := m.cfg.known.CachedExpiryWalk()
	return walk, placed && walk.StreamID == streamID
}

func (m *sessionRelays) frontGap(sessionID, streamID string, position, first uint64, confirming *session.ExpiryKey) bool {
	var record session.KnownSession
	held := false
	if m != nil && m.cfg.known != nil {
		record, held = m.cfg.known.Get(sessionID)
	}
	position = record.Expiry.EffectivePosition(streamID, position, confirming)
	if first == 0 || position >= first-1 {
		return false
	}
	if !held {
		return true
	}
	walk, placed := m.expiryWalkOf(streamID)
	registered := record.Expiry == nil || record.Expiry.StreamID != streamID || position >= record.Expiry.RegisteredAfter
	return !placed || walk.EarlyDrop || !registered || position+1 < walk.KnownFrom || first > walk.Through+1
}

func (m *sessionRelays) frontTold(body listenerwire.SubscribeRequest, point session.ToldResumePoint, told *session.ToldResumePoint) bool {
	if told == nil || *told != point {
		return false
	}
	if m == nil || m.cfg.known == nil || !subscribeDelivery(body).ConfirmsGap {
		return true
	}
	record, held := m.cfg.known.Get(body.SessionID)
	return !held || record.Expiry.FrontNoticed(point.StreamID, point.Seq)
}

func (m *sessionRelays) expiryFrameCarries(sessionID string, key session.ExpiryKey) bool {
	record, held := m.cfg.known.Get(sessionID)
	return held && record.Expiry.Carries(key, m.permitsExpiry(sessionID))
}

func (m *sessionRelays) permitsExpiry(sessionID string) func(session.ExpiryAccessFacts) bool {
	return func(facts session.ExpiryAccessFacts) bool {
		return m.expiryVerdict(sessionID, facts).action == framePass
	}
}

type expiryNotice struct {
	key      session.ExpiryKey
	confirms bool
	front    bool
}

func gapWithoutNotice(front bool, owed string) (bool, bus.RelayGapReason) {
	if !front && owed != "" {
		return true, bus.RelayGapRepositoryWithheld
	}
	return front, bus.RelayGapRetention
}

func expiryPending(expiry *session.KnownExpiry) bool {
	return expiry != nil && len(expiry.Reports)+len(expiry.Owed)+len(expiry.Lost)+len(expiry.Notices) > 0
}

func (m *sessionRelays) expiryNotice(ctx context.Context, sessionID, streamID string, confirmed, gone *session.ExpiryKey) (*expiryNotice, error) {
	if m.cfg.known == nil {
		return nil, nil
	}
	if held, known := m.cfg.known.Get(sessionID); !known || (confirmed == nil && gone == nil && !expiryPending(held.Expiry)) {
		return nil, nil
	}
	var notice *expiryNotice
	var told *session.ExpiryReport
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, revision uint64) error {
		notice, told = nil, nil
		entry, _ := m.sessions.Get(sessionID)
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		expiry := record.Expiry
		if confirmed != nil {
			expiry.Confirm(*confirmed)
		}
		if gone != nil && entry.ConfirmsGap {
			expiry.Notice(*gone)
		}
		if err := m.reconcileExpiry(ctx, record, streamID); err != nil {
			return err
		}
		report, fresh := expiry.Report(m.permitsExpiry(sessionID), session.ExpiryReportKey(revision))
		if report == nil {
			return nil
		}
		notice = &expiryNotice{key: report.Key, confirms: entry.ConfirmsGap}
		if fresh {
			told = report
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.searchBeside(sessionID)
	if told != nil {
		m.noteExpiryTold(sessionID, streamID, *told, gone != nil)
	}
	return notice, nil
}

func (m *sessionRelays) noteExpiryTold(sessionID, streamID string, report session.ExpiryReport, front bool) {
	if !front {
		m.gaps.count()
	}
	knownBy := "front"
	if report.NamesMessage() {
		knownBy = "message"
	}
	m.logger.Info("listener tells a session of missing messages",
		slog.String("session_id", sessionID), slog.String("stream_id", streamID), slog.String("known_by", knownBy))
}

func (m *sessionRelays) expiryTold(ctx context.Context, sessionID string, key session.ExpiryKey) {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		entry, err := m.sessions.RefreshFromLeader(ctx, sessionID)
		if errors.Is(err, nats.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !entry.ConfirmsGap && record.Expiry != nil {
			record.Expiry.Confirm(key)
		}
		return nil
	}); err != nil {
		m.logger.Warn("listener could not record that a session was told of missing messages; it can be told again",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionDelivery) expiryRelays() *sessionRelays {
	if m == nil {
		return nil
	}
	relays, ok := m.relay.(*sessionRelays)
	if !ok || relays == nil || relays.cfg.known == nil {
		return nil
	}
	return relays
}

func (m *sessionDelivery) keepSettledPosition(ctx context.Context, sessionID string) {
	relays := m.expiryRelays()
	if relays == nil {
		return
	}
	streamID, first, floor, found, err := m.consumers.SettledPosition(ctx, sessionID)
	if err == nil && found {
		err = relays.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
			if record.Expiry == nil {
				record.Expiry = &session.KnownExpiry{StreamID: streamID}
			}
			record.Expiry.KeepSettled(session.ExpirySettled{StreamID: streamID, FirstSequence: first, Sequence: floor})
			return nil
		})
	}
	if err != nil {
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return
	}
	relays.searchBeside(sessionID)
}

func (m *sessionDelivery) registeredExpiry(outcome sessionDeliveryOutcome) *session.KnownExpiry {
	if m.expiryRelays() == nil || outcome.answer == nil || outcome.answer.StreamID == "" {
		return nil
	}
	return &session.KnownExpiry{StreamID: outcome.answer.StreamID, RegisteredAfter: outcome.streamLast}
}

func confirmedGap(body listenerwire.SubscribeRequest) *session.ExpiryKey {
	key := subscribeDelivery(body).ConfirmedGap
	if key == nil {
		return nil
	}
	return &session.ExpiryKey{StreamID: key.StreamID, Sequence: key.Sequence}
}

func (d *listenerDeps) tellExpiry(ctx context.Context, ends time.Time, body listenerwire.SubscribeRequest, streamFirst uint64, answer *listenerwire.SubscribeResponse, logger *logging.Logger) (told func()) {
	relays := d.consumers.expiryRelays()
	if relays == nil || answer.Delivery == nil || answer.Delivery.StreamID == "" {
		return nil
	}
	var gone *session.ExpiryKey
	if answer.Delivery.Gap != nil && *answer.Delivery.Gap {
		gone = &session.ExpiryKey{StreamID: session.FrontKeyStream(answer.Delivery.StreamID), Sequence: max(streamFirst, 2) - 1}
	}
	noticeCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, min(ends.Sub(d.clk().Now()), knownRecordWriteBound()))
	defer cancel()
	notice, err := relays.expiryNotice(noticeCtx, body.SessionID, answer.Delivery.StreamID, confirmedGap(body), gone)
	if err != nil {
		logger.Warn("listener could not judge a session's expired mail; its next registration asks again",
			slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
	}
	delivery := *answer.Delivery
	if err != nil && gone != nil && subscribeDelivery(body).ConfirmsGap {
		delivery.Gap = new(false)
		answer.Delivery = &delivery
	}
	if notice == nil {
		return nil
	}
	delivery.Gap = new(true)
	answer.Delivery = &delivery
	if notice.confirms {
		delivery.GapKey = &listenerwire.GapKey{StreamID: notice.key.StreamID, Sequence: notice.key.Sequence}
		return nil
	}
	return func() { relays.expiryTold(context.WithoutCancel(ctx), body.SessionID, notice.key) }
}
