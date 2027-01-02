package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

func (m *sessionDelivery) ofStay(sessionID string, entry session.SessionEntry) session.SessionEntry {
	if !m.returnOf(sessionID).IsOf(entry.ConsumerStay) {
		entry.ConsumerStart, entry.ConsumerCreatedAt, entry.ConsumerUnconfirmed = 0, time.Time{}, ""
	}
	return entry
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

func accountedFor(ctx context.Context, known *session.KnownSessions, sessionID string, stay uint64) func() (bool, error) {
	return func() (bool, error) {
		if known == nil || known.BucketMissing() {
			return false, nil
		}
		record, held, err := known.Read(ctx, sessionID)
		if errors.Is(err, session.ErrMalformedKnownSession) {
			return false, nil
		}
		return held && record.Returned != nil && record.Returned.Stay == stay, err
	}
}

func letterOwed(known *session.KnownSessions, sessionID string, stay uint64) *bus.NoticeIdentity {
	if record, held := known.Get(sessionID); held && record.Returned != nil && record.Returned.Stay == stay && !record.Returned.Told {
		return record.Returned.Letter
	}
	return nil
}

func (m *sessionDelivery) takeReturn(ctx context.Context, d *listenerDeps, sessionID string, stay uint64) error {
	if tookReturn(d, sessionID, stay) {
		return nil
	}
	change, err := m.readReturn(ctx, sessionID, stay)
	if err != nil {
		return err
	}
	_, err = d.registry.TakeReturn(ctx, sessionID, stay, change.Start.Topics, accountedFor(ctx, d.known, sessionID, stay))
	return err
}

func (m *sessionDelivery) takeReturnAtRegistration(ctx context.Context, d *listenerDeps, sessionID string, asked sessionAsked) error {
	if m == nil || m.paths == nil {
		return nil
	}
	if moved := asked.told.Moved; moved != nil && *moved > 0 || m.lastSide(sessionID, nil).Side == sessionpath.NotOld {
		m.askSide(ctx, sessionID, &asked.told)
	}
	return m.takeReturn(ctx, d, sessionID, m.returnOf(sessionID).Stay)
}

func (m *sessionDelivery) takeReturnBeforeRemoval(ctx context.Context, d *listenerDeps, sessionID string, topics []string) error {
	if m == nil || m.paths == nil {
		return nil
	}
	last := m.lastSide(sessionID, nil)
	if last.Side != sessionpath.Old || last.Unread {
		last = m.askSide(ctx, sessionID, nil)
		if last.Side == sessionpath.NotOld && last.Lack == sessionpath.LacksRead {
			return &sideNotKnownError{lack: last.Lack}
		}
	}
	if last.GoesBack && slices.ContainsFunc(topics, func(topic string) bool { return !store.TopicOfRole(topic) }) {
		return errServedElsewhere
	}
	return m.takeReturn(ctx, d, sessionID, cmp.Or(last.Back.Stay, m.returnOf(sessionID).Stay))
}

func (m *sessionDelivery) settleReturn(sessionID string) {
	if m != nil && m.relay != nil {
		m.relay.cameBack(sessionID, false)
	}
}

func (m *sessionRelays) cameBack(sessionID string, changed bool) {
	stay := m.delivery.returnOf(sessionID).Stay
	if stay == 0 || m.delivery.configuredNoGrant() {
		return
	}
	if known, held := m.cfg.known.Get(sessionID); !changed && held {
		if done := known.Returned; done != nil && done.Stay == stay && done.Ready && done.Told && !m.delivery.paths.ReturnTellsMore(sessionID, done.LostSince, done.WentToSince) {
			return
		}
	}
	m.delivery.returned.begin(sessionID, m.finishReturn)
}

func (m *sessionRelays) finishReturn(ctx context.Context, sessionID string, asked <-chan struct{}) (again bool) {
	waits, err := m.finishReturnOnce(ctx, sessionID)
	if ctx.Err() != nil || err == nil && !waits {
		return false
	}
	if err != nil {
		m.logger.Warn("the listener could not finish with a session that came back from another path; it tries again",
			slog.String("session_id", sessionID), slog.String("retry", handedOverRetry.String()), slog.String("error", err.Error()))
	}
	return m.delivery.waitToRetry(ctx, asked)
}

func (m *sessionRelays) finishReturnOnce(ctx context.Context, sessionID string) (waits bool, err error) {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, handedOverCallBudget)
	defer cancel()
	m.delivery.paths.Ask(ctx, sessionID, nil)
	back := m.delivery.returnOf(sessionID)
	if back.Stay == 0 {
		return false, nil
	}
	owed := letterOwed(m.cfg.known, sessionID, back.Stay)
	change, err := m.delivery.readReturn(ctx, sessionID, back.Stay)
	if err != nil {
		return false, err
	}
	if _, err := m.cfg.registry.TakeReturn(ctx, sessionID, back.Stay, change.Start.Topics, accountedFor(ctx, m.cfg.known, sessionID, back.Stay)); err != nil {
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
	from, err := m.comesFrom(ctx, change)
	if err != nil {
		return false, err
	}
	var untold error
	if !done.Ready {
		waits, untold = m.tellProjectOfReturn(ctx, sessionID, back.Stay, missingInReturn(change, from))
	}
	later, err := m.tellSessionOfReturn(ctx, sessionID, change, from, *done, owed)
	return waits || later, errors.Join(untold, err)
}

func (m *sessionRelays) accountForReturn(ctx context.Context, sessionID string, back bus.SessionReturn, change native.TransferChange) (done *session.KnownReturn, err error) {
	err = m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Return(back.Stay, back.Log, back.Start, change.Start.Topics)
		done = record.Returned
		return nil
	})
	return done, err
}

func (m *sessionRelays) noteReturn(ctx context.Context, sessionID string, stay uint64, change func(*session.KnownReturn)) error {
	return m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Returned == nil || record.Returned.Stay != stay {
			return errReturnChanged
		}
		change(record.Returned)
		return nil
	})
}

func (m *sessionRelays) tellProjectOfReturn(ctx context.Context, sessionID string, stay uint64, missing time.Time) (waits bool, err error) {
	var agents *legionAgentRegistry
	if m.cfg.handoff != nil {
		agents = m.cfg.handoff.agents
	}
	entry := readLegionEntry(ctx, m.clk(), agents, sessionID)
	project := entry.project()
	switch {
	case errors.Is(entry.err, errLegionRegistryNotOpen):
		return agents != nil && agents.unread() != nil, nil
	case project.cause == wakeCauseUnread:
		return false, fmt.Errorf("read the session's entry in the legion agent registry: %w", cmp.Or(entry.err, legionagents.ErrMalformedRecord))
	}
	if subject := m.cfg.wakeStore.projectSubject(project); subject != "" {
		report := listenerwire.DeliveryReady{Kind: listenerwire.DeliveryReadyKind, At: m.cfg.now().UnixMilli(), Path: listenerwire.DeliveryReadyPathOld, Session: sessionID}
		if !missing.IsZero() {
			since := missing.UnixMilli()
			report.MissingSince = &since
		}
		payload, err := json.Marshal(report)
		if err != nil {
			return false, err
		}
		key := report.Kind + ":" + sessionID + ":" + strconv.FormatUint(stay, 10)
		item := contracts.Envelope{
			EventID: id.Keyed(key), Source: "envoy", SourceEventID: id.Keyed(key), Topic: subject, DedupeKey: key, IssuedAt: report.At,
			PayloadSummary: "legion wake: " + report.Kind + " " + sessionID, Payload: string(payload), TraceID: id.New(),
		}
		if _, err := publishWithinBudget(ctx, m.clk(), m.cfg.client, subject, item, key); err != nil {
			return false, fmt.Errorf("tell the session's project that its deliveries reach it again: %w", err)
		}
		m.logger.Info("the listener told a project that the deliveries of its session reach it again", slog.String("session_id", sessionID), slog.String("topic", subject))
	}
	return false, m.noteReturn(ctx, sessionID, stay, func(done *session.KnownReturn) { done.Ready = true })
}

func (m *sessionRelays) comesFrom(ctx context.Context, change native.TransferChange) (time.Time, error) {
	if change.Start.Reason == "" {
		return time.Time{}, nil
	}
	first, err := m.cfg.client.NextStoredMessage(ctx, ">", change.Start.Seq+1)
	switch {
	case errors.Is(err, natsgo.ErrMsgNotFound):
		return change.At, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("read the first message that this path can bring: %w", err)
	}
	return first.Time, nil
}

func missingInReturn(change native.TransferChange, from time.Time) (since time.Time) {
	lost, wentTo := change.Start.MissingSince()
	times := []time.Time{lost, wentTo, from}
	if back := change.Start.Back; back != nil {
		times = append(times, back.UnreadSince)
	}
	for _, at := range times {
		if !at.IsZero() && (since.IsZero() || at.Before(since)) {
			since = at
		}
	}
	return since
}

func (m *sessionRelays) tellSessionOfReturn(ctx context.Context, sessionID string, change native.TransferChange, from time.Time, done session.KnownReturn, owed *bus.NoticeIdentity) (waits bool, err error) {
	if done.Told && !change.Start.TellsMore(done.LostSince, done.WentToSince) {
		return false, nil
	}
	if back := change.Start.Back; back != nil && back.Places != nil && m.cfg.now().Before(back.Places.Until) {
		return true, nil
	}
	letter, tells := letterOfReturn(sessionID, change, from, m.cfg.now())
	stay := change.Stay()
	if !tells {
		err := m.noteReturn(ctx, sessionID, stay, func(done *session.KnownReturn) {
			if !done.Told && owed != nil && done.Letter != nil && *owed == *done.Letter {
				done.LostSince, done.WentToSince, done.Letter = time.Time{}, time.Time{}, nil
			}
			done.Told = done.Told || done.Letter == nil
			waits = !done.Told
		})
		return waits, err
	}
	var identity bus.NoticeIdentity
	told := false
	if err := m.noteReturn(ctx, sessionID, stay, func(done *session.KnownReturn) {
		if told = done.Told && !change.Start.TellsMore(done.LostSince, done.WentToSince); told {
			return
		}
		lost, wentTo := change.Start.MissingSince()
		if done.Letter == nil || !done.LostSince.Equal(lost) || !done.WentToSince.Equal(wentTo) {
			minted := newNoticeIdentity()
			done.Told, done.LostSince, done.WentToSince, done.Letter = false, lost, wentTo, &minted
		}
		identity = *done.Letter
	}); err != nil || told {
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

func letterOfReturn(sessionID string, change native.TransferChange, mailFrom, at time.Time) (letter contracts.Envelope, tells bool) {
	gone := linesOfTopics(sessionID, change.Start.Topics)
	lines := slices.Concat(linesOfLoss(change, mailFrom), gone, linesOfLeft(change.Start.Back))
	if len(lines) == 0 {
		return contracts.Envelope{}, false
	}
	from, which := "", "new"
	if len(gone) > 0 {
		which = "all other new"
	}
	if namesATime(change, mailFrom) {
		from = ", from some time before the earliest time above on"
	}
	return contracts.Envelope{
		Source: "envoy", SourceEventID: id.New(), Topic: contracts.LegacyAgentSubject(sessionID), IssuedAt: at.UnixMilli(), TraceID: id.New(),
		PayloadSummary: "Envoy changed how your session gets its messages, and some can be missing.",
		Payload: joinLines(
			"Envoy changed how your session gets its messages back to the way it was before. On the way, some messages can have been lost or left behind:",
			lines,
			"Your session gets "+which+" messages as usual. To find what is missing, look at what your session follows, such as issues, pull requests and channels"+from+", and ask a sender to send again what you need."),
	}, true
}
