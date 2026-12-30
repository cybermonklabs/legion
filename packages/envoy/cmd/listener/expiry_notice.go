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

// expiryNotice is what a session is told: under key, where its host confirms. The front gap of a relay's start is told
// under its own key, and the record can hold it only after its frame has gone out.
type expiryNotice struct {
	key      session.ExpiryKey
	confirms bool
	front    bool
}

func gapWithoutNotice(owed string) (bool, bus.RelayGapReason) {
	if owed != "" {
		return true, bus.RelayGapRepositoryWithheld
	}
	return false, bus.RelayGapRetention
}

func expiryPending(expiry *session.KnownExpiry) bool {
	return expiry != nil && (expiry.Unsettled() || len(expiry.Reports)+len(expiry.Lost)+len(expiry.Notices) > 0)
}

func (m *sessionRelays) expiryNotice(ctx context.Context, sessionID, streamID string, confirmed, gone *session.ExpiryKey) (*expiryNotice, error) {
	return m.judgeExpiryNotice(ctx, sessionID, streamID, expiryAsk{confirmed: confirmed, gone: gone})
}

// expiryAsk is what a notice rests on beside the record. A registration asks nothing about the consumer. A relay's
// start brings the position of its restart, and sends its front gap itself.
type expiryAsk struct {
	confirmed, gone *session.ExpiryKey
	start           *session.ExpiryAnswer
}

func (m *sessionRelays) judgeExpiryNotice(ctx context.Context, sessionID, streamID string, ask expiryAsk) (*expiryNotice, error) {
	if m.cfg.known == nil {
		return nil, nil
	}
	if held, known := m.cfg.known.Get(sessionID); !known || (ask.confirmed == nil && ask.gone == nil && !expiryPending(held.Expiry)) {
		return nil, nil
	}
	var notice *expiryNotice
	var told *session.ExpiryReport
	var read *session.ExpiryRead
	framed, answered := ask.gone != nil && ask.start != nil, false
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, revision uint64) error {
		notice, told = nil, nil
		entry, _ := m.sessions.Get(sessionID)
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		expiry := record.Expiry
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
				read = &taken
			}
			expiry.Reconcile(m.writtenExpiry(*read))
		}
		if framed {
			answered = m.frontAnswered(sessionID, *ask.gone)
			expiry.ReportFront(m.permitsExpiry(sessionID), *ask.gone, answered)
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
		m.noteExpiryTold(sessionID, streamID, *told, ask.gone != nil)
	}
	return notice, nil
}

func (m *sessionRelays) readForNotice(ctx context.Context, sessionID, streamID string, start *session.ExpiryAnswer) (session.ExpiryRead, error) {
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return session.ExpiryRead{}, err
	}
	if stream.StreamID != streamID {
		start = nil
	}
	return m.expiryReadOf(sessionID, expiryLook{stream: stream, answer: start}), nil
}

// judgeExpiryStart judges the session's record beside its relay's first pull, from the position that the restart
// answered. It asks nothing about the consumer: the server would answer only after its search for the first message.
func (m *sessionRelays) judgeExpiryStart(ctx context.Context, sessionID string, start bus.SessionConsumerStart, gone *session.ExpiryKey) <-chan *expiryNotice {
	judged := make(chan *expiryNotice, 1)
	answer := &session.ExpiryAnswer{Position: start.ExpiryPosition(), Relay: m.expiryRelay(sessionID, start.StreamID)}
	m.runs.Go(func() {
		ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
		defer cancel()
		notice, err := m.judgeExpiryNotice(ctx, sessionID, start.StreamID, expiryAsk{gone: gone, start: answer})
		if err != nil && !errors.Is(context.Cause(ctx), context.Canceled) {
			m.logger.Warn("session relay could not judge the session's expired mail; its next registration asks again",
				slog.String("session_id", sessionID), slog.String("error", err.Error()))
		}
		if notice != nil && (gone == nil || notice.key != *gone) {
			judged <- notice
		}
	})
	return judged
}

func (m *sessionRelays) noteExpiryTold(sessionID, streamID string, report session.ExpiryReport, front bool) {
	if !front {
		m.gaps.count(sessionID)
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

// keepSettledPosition judges a stopping session's record by its consumer, which is about to be deleted, and keeps what
// that consumer settles of the mail that the walk has still to pass. Its losses are then due at the session's return.
func (m *sessionDelivery) keepSettledPosition(ctx context.Context, sessionID string) {
	relays := m.expiryRelays()
	if relays == nil {
		return
	}
	look, walk, read, gone, err := relays.lookAtStoppingExpiry(ctx, sessionID)
	if gone {
		if again, walked, reread, _, failed := relays.lookAtStoppingExpiry(ctx, sessionID); failed == nil && again.answer != nil &&
			again.stream.StreamID == look.stream.StreamID && again.answer.Position.Created.Equal(look.answer.Position.Created) {
			look, walk, read = again, walked, reread
		}
	}
	if err == nil && look.answer == nil {
		return
	}
	if err == nil {
		stream := look.stream
		first := look.answer.Position.Start
		if !read.Proof.At.IsZero() {
			first = read.Proof.From
		}
		err = relays.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
			if record.Expiry == nil {
				record.Expiry = &session.KnownExpiry{StreamID: stream.StreamID}
			}
			record.Expiry.Reconcile(relays.writtenExpiry(read))
			record.Expiry.KeepSettled(session.ExpirySettled{StreamID: stream.StreamID, FirstSequence: max(stream.First, walk.Through+1, first), Sequence: look.answer.Position.Floor})
			record.Expiry.Stop()
			return nil
		})
		if err == nil {
			err = relays.expiryJudged(ctx, sessionID, read)
		}
	}
	if err != nil {
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) lookAtStoppingExpiry(ctx context.Context, sessionID string) (look expiryLook, walk session.ExpiryWalk, read session.ExpiryRead, relayGone bool, err error) {
	if look, err = m.lookAtOneExpiry(ctx, sessionID); err != nil || look.answer == nil {
		return look, walk, read, false, err
	}
	walk, _ = m.expiryWalkOf(look.stream.StreamID)
	read, relayGone = m.expiryReadBeside(sessionID, look)
	return look, walk, read, relayGone, nil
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

func (d *listenerDeps) tellExpiry(ctx context.Context, ends time.Time, body listenerwire.SubscribeRequest, streamFirst uint64, answer *listenerwire.SubscribeResponse, logger *logging.Logger) (told func()) {
	relays := d.consumers.expiryRelays()
	if relays == nil || answer.Delivery == nil || answer.Delivery.StreamID == "" {
		return nil
	}
	gone := frontGone(answer.Delivery, streamFirst)
	creating := d.consumers.inFlight(body.SessionID) != nil
	var notice *expiryNotice
	var err error
	if !creating {
		noticeCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, min(ends.Sub(d.clk().Now()), knownRecordWriteBound()))
		defer cancel()
		notice, err = relays.expiryNotice(noticeCtx, body.SessionID, answer.Delivery.StreamID, confirmedGap(body), gone)
	}
	if err != nil {
		logger.Warn("listener could not judge a session's expired mail; its next registration asks again",
			slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
	}
	delivery := *answer.Delivery
	if (creating || err != nil) && gone != nil && subscribeDelivery(body).ConfirmsGap {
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
