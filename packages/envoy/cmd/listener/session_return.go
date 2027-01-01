package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errReturnChanged = errors.New("the record of the session's moves has changed since it was read")

func (m *sessionDelivery) followRecords(ctx context.Context, paths *sessionpath.Records) {
	m.paths, m.handedOver.ctx, m.returned.ctx = paths, ctx, ctx
	m.consumers.SetReturns(m.returnOf)
}

func (m *sessionDelivery) returnOf(sessionID string) bus.SessionReturn {
	if m == nil || m.paths == nil {
		return bus.SessionReturn{}
	}
	return bus.SessionReturn(m.paths.Returned(sessionID))
}

func tookReturn(d *listenerDeps, sessionID string, stay uint64) bool {
	if stay == 0 {
		return true
	}
	row, held := d.registry.Cached(sessionID)
	return held && row.Stay == stay
}

func (m *sessionDelivery) readReturn(ctx context.Context, sessionID string, stay uint64) (native.TransferChange, error) {
	change, err := m.paths.ReadReturn(ctx, sessionID)
	if errors.Is(err, sessionpath.ErrNotReturned) || err == nil && change.Stay() != stay {
		err = errReturnChanged
	}
	return change, err
}

func (m *sessionDelivery) takeReturn(ctx context.Context, registry *store.Registry, sessionID string, stay uint64) error {
	if stay == 0 {
		return nil
	}
	if row, held := registry.Cached(sessionID); held && row.Stay == stay {
		return nil
	}
	change, err := m.readReturn(ctx, sessionID, stay)
	if err != nil {
		return err
	}
	_, err = registry.TakeReturn(ctx, sessionID, stay, change.Start.Topics, nil)
	return err
}

func (m *sessionDelivery) takeReturnAtRegistration(ctx context.Context, registry *store.Registry, sessionID string, asked sessionAsked) error {
	if m == nil || m.paths == nil {
		return nil
	}
	if moved := asked.told.Moved; moved != nil && *moved > 0 || m.lastSide(sessionID, nil).Side == sessionpath.NotOld {
		m.askSide(ctx, sessionID, &asked.told)
	}
	return m.takeReturn(ctx, registry, sessionID, m.returnOf(sessionID).Stay)
}

func (m *sessionDelivery) settleReturn(sessionID string) {
	if m != nil && m.relay != nil {
		m.relay.cameBack(sessionID, false)
	}
}

// cameBack starts what is still to do for a session that has come back. Where its record has not changed, that is
// nothing once this listener's copy of the session's note says that all is done.
func (m *sessionRelays) cameBack(sessionID string, changed bool) {
	stay := m.delivery.returnOf(sessionID).Stay
	if stay == 0 || m.delivery.configuredNoGrant() {
		return
	}
	if known, held := m.cfg.known.Get(sessionID); !changed && held && known.Expiry != nil {
		if done := known.Expiry.Returned; done != nil && done.Stay == stay && done.Ready && done.Told {
			return
		}
	}
	m.delivery.returned.begin(sessionID, m.finishReturn)
}

func (m *sessionRelays) finishReturn(ctx context.Context, sessionID string) (again bool) {
	waits, err := m.finishReturnOnce(ctx, sessionID)
	if ctx.Err() != nil || err == nil && !waits {
		return false
	}
	if err != nil {
		m.logger.Warn("the listener could not finish with a session that came back from another path; it tries again",
			slog.String("session_id", sessionID), slog.String("retry", handedOverRetry.String()), slog.String("error", err.Error()))
	}
	return m.delivery.waitToRetry(ctx)
}

// finishReturnOnce does what the return of a session leaves, each part once for the stay: it takes the record's
// topics and place over into the listener's stores, and once a consumer serves the session it tells the session's
// project and the session. Without a consumer the rest waits for the session's next registration.
func (m *sessionRelays) finishReturnOnce(ctx context.Context, sessionID string) (waits bool, err error) {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, handedOverCallBudget)
	defer cancel()
	m.delivery.paths.Ask(ctx, sessionID, nil)
	back := m.delivery.returnOf(sessionID)
	if back.Stay == 0 {
		return false, nil
	}
	change, err := m.delivery.readReturn(ctx, sessionID, back.Stay)
	if err != nil {
		return false, err
	}
	if _, err := m.cfg.registry.TakeReturn(ctx, sessionID, back.Stay, change.Start.Topics, nil); err != nil {
		return false, err
	}
	done, err := m.accountForReturn(ctx, sessionID, back, change)
	if err != nil {
		return false, err
	}
	entry, state := m.cfg.sessions.Lookup(sessionID)
	registered := state == session.Live && entry.Delivery == session.DeliveryConsumer
	info, err := m.delivery.consumers.Info(ctx, sessionID)
	switch {
	case errors.Is(err, bus.ErrSessionConsumerNotFound):
		return registered, nil
	case err != nil:
		return false, err
	case done == nil || bus.ConsumerStay(info) != back.Stay:
		return registered, nil
	}
	if !done.Ready {
		if err := m.tellProjectOfReturn(ctx, sessionID, back.Stay, change); err != nil {
			return false, err
		}
	}
	return m.tellSessionOfReturn(ctx, sessionID, change, *done)
}

func (m *sessionRelays) accountForReturn(ctx context.Context, sessionID string, back bus.SessionReturn, change native.TransferChange) (done *session.KnownReturn, err error) {
	err = m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{}
		}
		if returned := record.Expiry.Returned; returned == nil || returned.Stay != back.Stay {
			row, _, err := m.cfg.registry.RefreshAtLeader(ctx, sessionID)
			if err != nil {
				return err
			}
			record.Topics = row.Topics
			record.Expiry.Return(back.Stay, back.Log, back.Start, change.Start.Topics)
		}
		done = record.Expiry.Returned
		return nil
	})
	return done, err
}

func (m *sessionRelays) noteReturn(ctx context.Context, sessionID string, stay uint64, change func(*session.KnownReturn)) error {
	return m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil || record.Expiry.Returned == nil || record.Expiry.Returned.Stay != stay {
			return errReturnChanged
		}
		next := *record.Expiry.Returned
		change(&next)
		record.Expiry.Returned = &next
		return nil
	})
}

func (m *sessionRelays) tellProjectOfReturn(ctx context.Context, sessionID string, stay uint64, change native.TransferChange) error {
	var agents *legionAgentRegistry
	if m.cfg.handoff != nil {
		agents = m.cfg.handoff.agents
	}
	entry := readLegionEntry(ctx, m.clk(), agents, sessionID)
	project := entry.project()
	switch {
	case errors.Is(entry.err, errLegionRegistryNotOpen):
		return nil
	case project.cause == wakeCauseUnread:
		return fmt.Errorf("read the session's entry in the legion agent registry: %w", entry.err)
	}
	if subject := m.cfg.wakeStore.projectSubject(project); subject != "" {
		report := listenerwire.DeliveryReady{Kind: listenerwire.DeliveryReadyKind, At: m.cfg.now().UnixMilli(), Path: listenerwire.DeliveryReadyPathOld, Session: sessionID}
		if back := change.Start.Back; back != nil && !back.UnreadSince.IsZero() {
			since := back.UnreadSince.UnixMilli()
			report.MissingSince = &since
		}
		payload, err := json.Marshal(report)
		if err != nil {
			return err
		}
		key := report.Kind + ":" + sessionID + ":" + strconv.FormatUint(stay, 10)
		item := contracts.Envelope{
			EventID: id.Keyed(key), Source: "envoy", SourceEventID: id.Keyed(key), Topic: subject, DedupeKey: key, IssuedAt: report.At,
			PayloadSummary: "legion wake: " + report.Kind + " " + sessionID, Payload: string(payload), TraceID: id.New(),
		}
		if _, err := publishWithinBudget(ctx, m.clk(), m.cfg.client, subject, item, key); err != nil {
			return fmt.Errorf("tell the session's project that its deliveries reach it again: %w", err)
		}
		m.logger.Info("the listener told a project that the deliveries of its session reach it again", slog.String("session_id", sessionID), slog.String("topic", subject))
	}
	return m.noteReturn(ctx, sessionID, stay, func(done *session.KnownReturn) { done.Ready = true })
}

func (m *sessionRelays) tellSessionOfReturn(ctx context.Context, sessionID string, change native.TransferChange, done session.KnownReturn) (waits bool, err error) {
	lost, wentTo := timesOfLetter(change)
	newer := func(now, told time.Time) bool { return !now.IsZero() && !now.Equal(told) }
	if done.Told && !newer(lost, done.LostSince) && !newer(wentTo, done.WentToSince) {
		return false, nil
	}
	if back := change.Start.Back; back != nil && back.Places != nil && m.cfg.now().Before(back.Places.Until) {
		return true, nil
	}
	letter, tells := letterOfReturn(sessionID, change, m.cfg.now())
	stay := change.Stay()
	if !tells {
		return false, m.noteReturn(ctx, sessionID, stay, func(done *session.KnownReturn) { done.Told = true })
	}
	var identity bus.NoticeIdentity
	if err := m.noteReturn(ctx, sessionID, stay, func(done *session.KnownReturn) {
		if done.Letter == nil || !done.LostSince.Equal(lost) || !done.WentToSince.Equal(wentTo) {
			minted := newNoticeIdentity()
			done.Told, done.LostSince, done.WentToSince, done.Letter = false, lost, wentTo, &minted
		}
		identity = *done.Letter
	}); err != nil {
		return false, err
	}
	letter.EventID, letter.DedupeKey = identity.EventID, identity.DedupeKey
	path, err := chooseSessionNoticePath(ctx, m.cfg, sessionID)
	if err != nil {
		return false, err
	}
	key := identity.DedupeKey
	if path.onLane {
		if letter, key, err = identifyNotice(letter, identity); err != nil {
			return false, err
		}
	}
	if refusal := deadLetterRefusal(sessionID, letter); refusal != nil {
		m.logger.Error("the listener cannot tell a session that came back what may be missing", slog.String("session_id", sessionID), slog.String("error", refusal.Error()))
		return false, nil
	}
	if err := path.publish(ctx, m.cfg, letter, key); err != nil {
		return false, fmt.Errorf("send the session the letter about its return: %w", err)
	}
	m.logger.Info("the listener told a session that came back what may be missing", slog.String("session_id", sessionID), slog.String("event_id", letter.EventID))
	return false, m.noteReturn(ctx, sessionID, stay, func(done *session.KnownReturn) { done.Told = done.Letter != nil && *done.Letter == identity })
}

func timesOfLetter(change native.TransferChange) (lost, wentTo time.Time) {
	if len(change.Start.Lost) > 0 {
		lost = change.Start.Lost[0].Since
	}
	if back := change.Start.Back; back != nil && back.WentTo != nil {
		wentTo = back.WentTo.Since
	}
	return lost, wentTo
}

func letterOfReturn(sessionID string, change native.TransferChange, at time.Time) (letter contracts.Envelope, tells bool) {
	lines := slices.Concat(linesOfLoss(change), linesOfLeft(change.Start.Back))
	if len(lines) == 0 {
		return contracts.Envelope{}, false
	}
	return contracts.Envelope{
		Source: "envoy", SourceEventID: id.New(), Topic: contracts.LegacyAgentSubject(sessionID), IssuedAt: at.UnixMilli(), TraceID: id.New(),
		PayloadSummary: "Envoy changed how your session gets its messages, and some can be missing.",
		Payload: joinLines(
			"Envoy changed how your session gets its messages back to the way it was before. On the way, some messages can have been lost or left behind:",
			lines,
			"Your session gets new messages as usual. To find what is missing, look at what your session follows, such as issues, pull requests and channels, from the earliest time above on, and ask a sender to send again what you need."),
	}, true
}
