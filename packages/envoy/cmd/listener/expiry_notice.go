package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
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
	gap := session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: first - 1}
	if position = max(position, m.toldBeside(sessionID, record.Expiry, gap)); position >= gap.Sequence {
		return false
	}
	walk, placed := m.expiryWalkOf(streamID)
	registered := record.Expiry == nil || record.Expiry.StreamID != streamID || position >= record.Expiry.RegisteredAfter
	return !placed || walk.EarlyDrop || !registered || position+1 < walk.KnownFrom || first > walk.Through+1
}

// toldBeside is session.KnownExpiry.ToldBeside for a session whose client confirms. To any other client a notice ends
// once it has gone out, so one that stands has not. A session with no entry comes back from a stop, and its
// registration gives each notice that stands again.
func (m *sessionRelays) toldBeside(sessionID string, expiry *session.KnownExpiry, gap session.ExpiryKey) uint64 {
	if entry, err := m.sessions.Get(sessionID); err == nil && !entry.ConfirmsGap {
		return 0
	}
	return expiry.ToldBeside(gap, m.permitsExpiry(sessionID))
}

func (m *sessionRelays) gapConfirmed(sessionID string, key session.ExpiryKey) bool {
	if m.cfg.known == nil {
		return false
	}
	record, _ := m.cfg.known.Get(sessionID)
	return record.Expiry.HasConfirmed(key)
}

func (m *sessionRelays) clampedKey(sessionID, streamID string, first uint64, made time.Time) *session.ExpiryKey {
	front := session.ExpiryKey{StreamID: session.FrontKeyStream(streamID), Sequence: max(first, 2) - 1}
	if m.cfg.known == nil {
		return &front
	}
	record, _ := m.cfg.known.Get(sessionID)
	if !record.Expiry.HasConfirmed(front) && m.toldBeside(sessionID, record.Expiry, front) < front.Sequence {
		return &front
	}
	return session.StartKey(streamID, made)
}

func (m *sessionRelays) frontTold(body listenerwire.SubscribeRequest, point session.ToldResumePoint, first uint64, told *session.ToldResumePoint) bool {
	if told == nil || *told != point {
		return false
	}
	if m == nil || m.cfg.known == nil || !subscribeDelivery(body).ConfirmsGap {
		return true
	}
	gone := max(first, 2) - 1
	record, held := m.cfg.known.Get(body.SessionID)
	return !held || record.Expiry.FrontNoticed(point.StreamID, max(point.Seq, gone-1))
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

// expiryNotice is what a session is told: under key, where its host confirms. The front gap of a relay's start is told
// under its own key, and the record can hold it only after its frame has gone out.
//
// Where waits is set there is nothing to tell now: the record keeps the front gap of a registration for a later notice.
type expiryNotice struct {
	key      session.ExpiryKey
	confirms bool
	front    bool
	waits    bool
}

func gapWithoutNotice(owed string) (bool, bus.RelayGapReason) {
	if owed != "" {
		return true, bus.RelayGapRepositoryWithheld
	}
	return false, bus.RelayGapRetention
}

func expiryPending(expiry *session.KnownExpiry, relayFronts []session.ExpiryKey) bool {
	if expiry == nil {
		return false
	}
	other := func(key session.ExpiryKey) bool { return !slices.Contains(relayFronts, key) }
	return expiry.Unsettled() || len(expiry.Lost) > 0 || slices.ContainsFunc(expiry.Notices, other) ||
		slices.ContainsFunc(expiry.Reports, func(report session.ExpiryReport) bool { return other(report.Key) })
}

func setAsideFronts(expiry *session.KnownExpiry, relayFronts []session.ExpiryKey) []session.ExpiryKey {
	if len(relayFronts) == 0 {
		return nil
	}
	var aside []session.ExpiryKey
	expiry.Reports = slices.DeleteFunc(expiry.Reports, func(report session.ExpiryReport) bool {
		if !slices.Contains(relayFronts, report.Key) {
			return false
		}
		aside = append(aside, report.Key)
		return true
	})
	if aside == nil {
		return nil
	}
	expiry.Notices = slices.DeleteFunc(expiry.Notices, func(notice session.ExpiryKey) bool { return slices.Contains(aside, notice) })
	expiry.Told = false
	return aside
}

// expiryAsk is what a notice rests on beside the record. A registration asks nothing about the consumer, and names it
// by the time at which it was made, since a session that comes back has no relay yet. It brings the mark it was heard
// at, and leaves to their first frames the front reports of relay starts after it. Where its own answer says a gap of
// the front, it leaves none: the answer has that report's key then, so that a host shows the gap once. A relay's start
// brings the position of its restart, and sends its front gap itself. first is the stream's first sequence that a new
// notice is told with (session.ExpiryReport.Front). Where the judgement reads the stream, it is the one that it reads.
// The consumer's start is for the log line alone.
type expiryAsk struct {
	confirmed, gone *session.ExpiryKey
	made            time.Time
	start           *session.ExpiryAnswer
	heard           uint64
	frontReported   func()
	first, from     uint64
}

func (m *sessionRelays) judgeExpiryNotice(ctx context.Context, sessionID, streamID string, ask expiryAsk) (*expiryNotice, error) {
	if m.cfg.known == nil {
		return nil, nil
	}
	if held, known := m.cfg.known.Get(sessionID); !known || (ask.confirmed == nil && ask.gone == nil && !expiryPending(held.Expiry, m.frontsReportedAfter(sessionID, ask.heard))) {
		return nil, nil
	}
	var notice *expiryNotice
	var told *session.ExpiryReport
	var read *relayRead
	framed, answered := ask.gone != nil && ask.start != nil, false
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, revision uint64) error {
		notice, told = nil, nil
		entry, _ := m.sessions.Get(sessionID)
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		expiry := record.Expiry
		toldBefore := expiry.Told
		var aside []session.ExpiryKey
		if ask.gone == nil {
			aside = setAsideFronts(expiry, m.frontsReportedAfter(sessionID, ask.heard))
		}
		if ask.confirmed != nil {
			expiry.Confirm(*ask.confirmed)
		}
		if ask.gone != nil && ask.start == nil && entry.ConfirmsGap {
			expiry.Notice(*ask.gone)
		}
		if expiry.Unsettled() {
			if read == nil {
				taken, err := m.readForNotice(ctx, sessionID, streamID, ask.start)
				if err != nil {
					return err
				}
				read, ask.first = &taken, taken.First
			}
			expiry.Reconcile(m.writtenExpiry(ctx, sessionID, *read))
		}
		under := ask.made
		if relay := m.expiryRelay(sessionID, streamID); relay != nil {
			under = relay.Began()
		}
		if framed {
			answered = m.frontAnswered(sessionID, *ask.gone)
			before := len(expiry.Reports)
			expiry.ReportFront(m.permitsExpiry(sessionID), *ask.gone, answered, under)
			if len(expiry.Reports) > before {
				ask.frontReported()
			}
		}
		report, fresh := expiry.Report(m.permitsExpiry(sessionID), session.ExpiryReportKey(revision), under)
		if fresh {
			expiry.ToldWith(report.Key, streamID, ask.first)
		}
		for _, gone := range aside {
			waitOver := !fresh && (!toldBefore || m.frontAnswered(sessionID, gone))
			expiry.ReportFront(m.permitsExpiry(sessionID), gone, waitOver, time.Time{})
		}
		expiry.Told = expiry.Told || fresh
		if report == nil {
			if ask.gone != nil && slices.ContainsFunc(expiry.Notices, func(held session.ExpiryKey) bool {
				return held.StreamID == ask.gone.StreamID && held.Sequence >= ask.gone.Sequence
			}) {
				notice = &expiryNotice{waits: true}
			}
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
	if read != nil {
		if err := m.expiryJudged(ctx, sessionID, *read); err != nil {
			return nil, err
		}
	}
	if framed && !answered && m.frontAnswered(sessionID, *ask.gone) {
		if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
			record.Expiry.Answer(session.ExpiryKey{})
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if told != nil {
		m.noteExpiryTold(sessionID, streamID, *told, ask)
	}
	return notice, nil
}

func (m *sessionRelays) readForNotice(ctx context.Context, sessionID, streamID string, start *session.ExpiryAnswer) (relayRead, error) {
	if start == nil {
		if relay := m.expiryRelay(sessionID, streamID); relay != nil {
			start = relay.Looked(m.expiryLook(sessionID, streamID))
		}
	}
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return relayRead{}, err
	}
	if stream.StreamID != streamID {
		start = nil
	}
	return m.expiryReadOf(sessionID, expiryLook{stream: stream, answer: start}), nil
}

// judgeExpiryStart judges the session's record beside its relay's first pull, from the position that the restart
// answered. It asks nothing about the consumer: the server would answer only after its search for the first message.
func (m *sessionRelays) judgeExpiryStart(ctx context.Context, run *relayRun, start bus.SessionConsumerStart, gone *session.ExpiryKey) <-chan *expiryNotice {
	sessionID, at := run.sessionID, run.restartedAt.Load()
	judged := make(chan *expiryNotice, 1)
	answer := &session.ExpiryAnswer{Position: start.ExpiryPosition(), Relay: m.expiryRelay(sessionID, start.StreamID)}
	m.runs.Go(func() {
		ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
		defer cancel()
		notice, err := m.judgeExpiryNotice(ctx, sessionID, start.StreamID, expiryAsk{gone: gone, start: answer, first: start.FirstSeq, from: answer.Position.Start,
			frontReported: func() { m.frontReported(run, *gone, at) }})
		if err != nil && !errors.Is(context.Cause(ctx), context.Canceled) {
			m.logger.Warn("session relay could not judge the session's expired mail; its next registration asks again",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		if notice != nil && !notice.waits && (gone == nil || notice.key != *gone) {
			judged <- notice
		}
	})
	return judged
}

func (m *sessionRelays) noteExpiryTold(sessionID, streamID string, report session.ExpiryReport, ask expiryAsk) {
	lost, knownBy := report.FirstMessage(), "front"
	if lost > 0 {
		knownBy = "message"
	}
	m.logger.Info("listener tells a session of missing messages",
		slog.String("session_id", sessionID), slog.String("stream_id", streamID), slog.String("known_by", knownBy),
		slog.Uint64("stream_seq", lost), slog.Uint64("stream_first_seq", ask.first), slog.Uint64("consumer_start", ask.from))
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

func (m *sessionDelivery) registeredExpiry(body listenerwire.SubscribeRequest, outcome sessionDeliveryOutcome) *session.KnownExpiry {
	if m.expiryRelays() == nil || outcome.answer == nil || outcome.answer.StreamID == "" {
		return nil
	}
	expiry := &session.KnownExpiry{StreamID: outcome.answer.StreamID, RegisteredAfter: outcome.streamLast, Returning: outcome.wasStopped}
	if outcome.creating {
		expiry.Confirming = confirmedGap(body)
		if gone := frontGone(outcome.answer, outcome.streamFirst); gone != nil && subscribeDelivery(body).ConfirmsGap {
			expiry.Notices = []session.ExpiryKey{*gone}
		}
	}
	return expiry
}

func frontGone(answer *listenerwire.DeliveryAnswer, streamFirst uint64) *session.ExpiryKey {
	if answer.Gap == nil || !*answer.Gap {
		return nil
	}
	return &session.ExpiryKey{StreamID: session.FrontKeyStream(answer.StreamID), Sequence: max(streamFirst, 2) - 1}
}

func confirmedGap(body listenerwire.SubscribeRequest) *session.ExpiryKey {
	key := subscribeDelivery(body).ConfirmedGap
	if key == nil {
		return nil
	}
	return &session.ExpiryKey{StreamID: key.StreamID, Sequence: key.Sequence}
}

func (d *listenerDeps) expiryOwed(body listenerwire.SubscribeRequest, registered sessionDeliveryOutcome, delivery *listenerwire.DeliveryAnswer) bool {
	relays := d.consumers.expiryRelays()
	if relays == nil || delivery == nil || delivery.StreamID == "" {
		return false
	}
	if frontGone(delivery, registered.streamFirst) != nil || confirmedGap(body) != nil {
		return true
	}
	held, known := relays.cfg.known.Get(body.SessionID)
	return known && expiryPending(held.Expiry, relays.frontsReportedAfter(body.SessionID, registered.heard))
}

func (d *listenerDeps) tellExpiry(ctx context.Context, ends time.Time, body listenerwire.SubscribeRequest, registered sessionDeliveryOutcome, answer *listenerwire.SubscribeResponse, logger *logging.Logger) (told func()) {
	relays := d.consumers.expiryRelays()
	if relays == nil || answer.Delivery == nil || answer.Delivery.StreamID == "" {
		return nil
	}
	gone := frontGone(answer.Delivery, registered.streamFirst)
	start, creating := d.consumers.consumerCreating(body.SessionID)
	var notice *expiryNotice
	var err error
	if !creating {
		noticeCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, min(ends.Sub(d.clk().Now()), knownRecordWriteBound()))
		defer cancel()
		if relays.beforeExpiryNotice != nil {
			relays.beforeExpiryNotice(body.SessionID)
		}
		notice, err = relays.judgeExpiryNotice(noticeCtx, body.SessionID, answer.Delivery.StreamID,
			expiryAsk{confirmed: confirmedGap(body), gone: gone, made: registered.consumerCreatedAt, heard: registered.heard, first: registered.streamFirst, from: registered.consumerStart})
	}
	if err != nil {
		logger.Warn("listener could not judge a session's expired mail; its next registration asks again",
			slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
	}
	delivery := *answer.Delivery
	waits := notice != nil && notice.waits
	if gone != nil && subscribeDelivery(body).ConfirmsGap {
		neverNoticed := creating && start.Clamped && relays.gapConfirmed(body.SessionID, *gone)
		if err != nil || waits || creating && !neverNoticed {
			delivery.Gap = new(false)
			answer.Delivery = &delivery
		}
	}
	if notice == nil || waits {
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
