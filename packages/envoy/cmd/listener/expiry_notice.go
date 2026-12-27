package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func (m *sessionRelays) expiryWalkOf(streamID string) (session.ExpiryWalk, bool) {
	walk, placed := m.cfg.known.CachedExpiryWalk()
	return walk, placed && walk.StreamID == streamID
}

// frontGap reports whether a session that has read the stream at streamID through position is told a gap because the
// next message lies before first, the stream's first sequence. The front says only that mail left the stream, not
// whose it was, so it says nothing where the expiry walk has seen each message after position: what the walk recorded
// for the session speaks instead.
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

// expiryNoticeHolds reports whether the session is still owed the notice under key, which its access can have ended
// since the notice was judged.
func (m *sessionRelays) expiryNoticeHolds(sessionID string, key session.ExpiryKey) bool {
	record, held := m.cfg.known.Get(sessionID)
	return held && record.Expiry != nil && record.Expiry.Report != nil && record.Expiry.Report.Key == key && m.reportStands(sessionID, record.Expiry)
}

// expiryNotice is one notice of missing mail. front says that the stream's front tells the session a gap besides.
type expiryNotice struct {
	key      session.ExpiryKey
	confirms bool
	front    bool
}

func expiryPending(expiry *session.KnownExpiry) bool {
	return expiry != nil && (expiry.Report != nil || len(expiry.Owed)+len(expiry.Lost)+len(expiry.Notices)+len(expiry.Refill) > 0)
}

// expiryNotice records what the session has confirmed and lost, and returns the notice that it is owed. gone is the
// front's key where the front itself tells the session a gap: the last sequence before it, under
// session.FrontKeyStream. Only a host that confirms its gaps has that notice kept until it does.
func (m *sessionRelays) expiryNotice(ctx context.Context, sessionID, streamID string, confirmed, gone *session.ExpiryKey) (*expiryNotice, error) {
	if m.cfg.known == nil {
		return nil, nil
	}
	if held, known := m.cfg.known.Get(sessionID); !known || (confirmed == nil && gone == nil && !expiryPending(held.Expiry)) {
		return nil, nil
	}
	var notice *expiryNotice
	fresh := false
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
		notice, fresh = nil, false
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		expiry := record.Expiry
		if confirmed != nil {
			expiry.Confirm(*confirmed)
		}
		if gone != nil && expiry.ConfirmsGap {
			expiry.Notice(*gone)
		}
		if err := m.reconcileExpiry(ctx, record, streamID, nil); err != nil {
			return err
		}
		if expiry.Report == nil {
			report := session.ExpiryReport{Notices: slices.Clone(expiry.Notices)}
			for _, lost := range expiry.Lost {
				if m.expiryVerdict(sessionID, lost.AccessFacts).action == framePass {
					report.Losses = append(report.Losses, lost.Key())
				}
			}
			keys := slices.Concat(report.Losses, report.Notices)
			if len(keys) == 0 {
				return nil
			}
			report.Key = slices.MinFunc(keys, func(a, b session.ExpiryKey) int {
				return cmp.Or(cmp.Compare(a.Sequence, b.Sequence), cmp.Compare(a.StreamID, b.StreamID))
			})
			expiry.Report, fresh = &report, true
		}
		// A report whose losses the session may not read now stays as it is, and is silent. Dropped, a later loss of
		// the same set would join the old one under a key that the host has already saved.
		if m.reportStands(sessionID, expiry) {
			notice = &expiryNotice{key: expiry.Report.Key, confirms: expiry.ConfirmsGap}
		} else if gone != nil {
			// The front's gap goes out now with no key, so it must not wait behind that report to be told again.
			expiry.Notices = slices.DeleteFunc(expiry.Notices, func(waiting session.ExpiryKey) bool { return waiting.StreamID == gone.StreamID })
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if fresh && gone == nil {
		m.gaps.count()
	}
	return notice, nil
}

func (m *sessionRelays) reportStands(sessionID string, expiry *session.KnownExpiry) bool {
	return len(expiry.Report.Notices) > 0 || slices.ContainsFunc(expiry.Lost, func(lost session.ExpiryCandidate) bool {
		return slices.Contains(expiry.Report.Losses, lost.Key()) && m.expiryVerdict(sessionID, lost.AccessFacts).action == framePass
	})
}

func (m *sessionRelays) expiryTold(ctx context.Context, sessionID string, key session.ExpiryKey) {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
		if record.Expiry != nil && !record.Expiry.ConfirmsGap {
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
	owesSettled := false
	if err == nil && found {
		err = relays.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
			if record.Expiry == nil {
				record.Expiry = &session.KnownExpiry{StreamID: streamID}
			}
			record.Expiry.KeepSettled(session.ExpirySettled{StreamID: streamID, FirstSequence: first, Sequence: floor})
			owesSettled = record.Expiry.OwesSettled() || len(record.Expiry.Refill) > 0
			return nil
		})
	}
	if err != nil {
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return
	}
	if !owesSettled {
		return
	}
	// The consumer's delete shares ctx's budget, and a refill can read hundreds of messages.
	refill, cancel := clock.WithShownTimeout(m.clk(), ctx, sessionConsumerCallTimeout/2)
	defer cancel()
	if err := relays.updateExpiry(refill, sessionID, func(record *session.KnownSession) error {
		return relays.reconcileExpiry(refill, record, streamID, nil)
	}); err != nil {
		m.logger.Warn("listener could not record the next message a stopping session is owed; if it expires before the walk or a registration of the session records it, the session is not told",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionDelivery) registeredExpiry(body listenerwire.SubscribeRequest, outcome sessionDeliveryOutcome) *session.KnownExpiry {
	if m.expiryRelays() == nil || outcome.answer == nil || outcome.answer.StreamID == "" {
		return nil
	}
	return &session.KnownExpiry{
		StreamID: outcome.answer.StreamID, RegisteredAfter: outcome.streamLast, ConfirmsGap: subscribeDelivery(body).ConfirmsGap,
	}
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
	if notice == nil {
		return nil
	}
	delivery := *answer.Delivery
	delivery.Gap = new(true)
	answer.Delivery = &delivery
	if notice.confirms {
		delivery.GapKey = &listenerwire.GapKey{StreamID: notice.key.StreamID, Sequence: notice.key.Sequence}
		return nil
	}
	return func() { relays.expiryTold(context.WithoutCancel(ctx), body.SessionID, notice.key) }
}
