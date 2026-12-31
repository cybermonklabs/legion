package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (m *sessionRelays) expiryCheckedSkips(stored bus.StoredMessage, frame copyrules.StoredFrame, maxAge time.Duration) bool {
	return copyrules.LaneMessageRefusal(frame.Subject(), stored.HeaderBlock) != "" || expiryNeverTold(stored, frame, maxAge) ||
		judgeSource(m.cfg, stored.Subject, stored.Keep.Origin, stored.Data).reason != ""
}

// expiryNeverTold reports whether no session is told when stored expires unread: a message that the listener does not
// admit, one on the listener's own lane, a session's list, and one whose sender gave it a shorter life than the stream
// does.
func expiryNeverTold(stored bus.StoredMessage, frame copyrules.StoredFrame, maxAge time.Duration) bool {
	return frame.Refusal() != "" || bus.ListenerOwnLaneOf(stored.Subject) != "" || strings.HasPrefix(stored.Subject, native.SessionListPrefix) || maxAge > 0 && stored.EndsBefore(maxAge)
}

// expiryReceiptSubject is the subject of the receipt behind frame where frame is the reference of a CI copy, and empty
// for any other message. The reference is also stored under a repository's former name, and the receipt under its current
// name alone.
func (m *sessionRelays) expiryReceiptSubject(frame copyrules.StoredFrame) string {
	canonical := m.cfg.repositoryRenames.CanonicalTopic(frame.Subject())
	if contracts.GitHubCICopyReferenceStreamSubject(canonical) == "" {
		return ""
	}
	envelope, err := roleframe.DecodeEnvelope(frame.Data())
	if err != nil || envelope.Topic != frame.Subject() {
		return ""
	}
	envelope.Topic = canonical
	if _, reference := contracts.DecodeGitHubCICopyReference(canonical, envelope); !reference {
		return ""
	}
	return contracts.GitHubCICopyReceiptSubject(canonical)
}

func (m *sessionRelays) expiryCandidate(sessionID, streamID string, stored bus.StoredMessage, frame copyrules.StoredFrame) session.ExpiryCandidate {
	if refusal := frame.Refusal(); refusal != "" {
		return session.ExpiryCandidate{AccessFacts: session.ExpiryAccessFacts{Unread: refusal, EdgeRules: []session.ExpiryAccessRule{{Reason: refusal}}}}
	}
	return session.ExpiryCandidate{StreamID: streamID, Sequence: stored.Sequence, StoredAt: stored.Time.UnixMilli(), AccessFacts: m.expiryCheckedAccessFacts(sessionID, stored.Keep.Origin, frame)}
}

func (m *sessionRelays) recipientCandidate(sessionID string, shared session.ExpiryCandidate, stored bus.StoredMessage, frame copyrules.StoredFrame) session.ExpiryCandidate {
	if !bytes.Contains(stored.Data, []byte(sessionID)) {
		return shared
	}
	return m.expiryCandidate(sessionID, shared.StreamID, stored, frame)
}

func (m *sessionRelays) oweExpiryMessage(ctx context.Context, c *expiryCycle) (bool, error) {
	if c.spent(m) {
		return false, nil
	}
	frame, refusal := copyrules.ReadStoredFrame(c.next.Subject, c.next.Data)
	if refusal != "" {
		return true, nil
	}
	if m.expiryCheckedSkips(c.next, frame, c.stream.MaxAge) {
		return true, nil
	}
	receipt := m.expiryReceiptSubject(frame)
	recipients, err := m.expiryRecipients(c.walk.StreamID, c.next, frame)
	if err != nil {
		return false, err
	}
	passes := func(recipient expiryRecipient) bool {
		return m.expiry.floors[recipient.record.SessionID].floor >= c.next.Sequence
	}
	reaches := func(recipient expiryRecipient) bool {
		return expiryReachOf(recipient.record).owes(c.walk.StreamID, c.next, receipt)
	}
	owe := func(owed []expiryRecipient) (bool, error) {
		for i, recipient := range owed {
			if i > 0 && c.spent(m) {
				return false, nil
			}
			if err := m.recordOwed(ctx, recipient.record.SessionID, recipient.owed); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	var unread, passed []expiryRecipient
	for _, recipient := range recipients {
		if passes(recipient) {
			passed = append(passed, recipient)
		} else if reaches(recipient) {
			unread = append(unread, recipient)
		}
	}
	for window := range slices.Chunk(unread, expiryWalkReadAhead) {
		if c.spent(m) {
			return false, nil
		}
		if err := m.readExpiryFloors(ctx, c.next.Sequence, window); err != nil {
			return false, err
		}
		var owed []expiryRecipient
		for _, recipient := range window {
			if passes(recipient) {
				passed = append(passed, recipient)
			} else {
				owed = append(owed, recipient)
			}
		}
		if done, err := owe(owed); !done {
			return false, err
		}
	}
	unproven := slices.DeleteFunc(passed, func(recipient expiryRecipient) bool {
		return m.expiry.floors[recipient.record.SessionID].order < c.nextOrder
	})
	if len(unproven) == 0 {
		return true, nil
	}
	if c.spent(m) {
		return false, nil
	}
	exists, err := m.cfg.client.StoredMessageExists(ctx, c.next.Sequence)
	if err != nil || exists {
		return exists, err
	}
	return owe(slices.DeleteFunc(unproven, func(recipient expiryRecipient) bool { return !reaches(recipient) }))
}

func (m *sessionRelays) expiryStartFloor(sessionID, streamID string) (floor uint64, starting bool) {
	if creating := m.delivery.inFlight(sessionID); creating != nil {
		return creating.start.AckFloor, true
	}
	if started, relayed := m.expiryStarted(sessionID); started || !relayed {
		return 0, false
	}
	if relay := m.expiryRelay(sessionID, streamID); relay != nil {
		return relay.StartFloor(), true
	}
	return 0, false
}

func (m *sessionRelays) readExpiryFloors(ctx context.Context, sequence uint64, recipients []expiryRecipient) error {
	reads := make([]expiryFloorRead, len(recipients))
	errs := make([]error, len(recipients))
	sideBySide(len(recipients), func(i int) {
		sessionID := recipients[i].record.SessionID
		floor, starting := m.expiryStartFloor(sessionID, recipients[i].owed.StreamID)
		if !starting {
			floor, errs[i] = m.expiryFloor(ctx, sessionID)
		}
		reads[i].floor = floor
		reads[i].order = m.expiry.order.Load()
	})
	for i, recipient := range recipients {
		if errs[i] != nil {
			return fmt.Errorf("read the position of %s for the message at %d: %w", recipient.record.SessionID, sequence, errs[i])
		}
		m.expiry.floors[recipient.record.SessionID] = reads[i]
	}
	return nil
}

// expiryFloor is 0 for a session whose position cannot be read, so that its mail counts as unread. A read that was held
// or got no answer is an error instead: it says nothing of the session, and the next cycle asks again.
func (m *sessionRelays) expiryFloor(ctx context.Context, sessionID string) (uint64, error) {
	floor, err := m.readExpiryPlace(ctx, sessionID)
	noAnswer := errors.Is(err, bus.ErrStoredReadsHeld) || errors.Is(err, bus.ErrStoredReadUnanswered)
	if err != nil && ctx.Err() == nil && lostConnection(err) == nil && !noAnswer {
		return 0, nil
	}
	return floor, err
}

type expiryRecipient struct {
	record session.KnownSession
	owed   session.ExpiryCandidate
}

func (m *sessionRelays) expiryRecipients(streamID string, stored bus.StoredMessage, frame copyrules.StoredFrame) ([]expiryRecipient, error) {
	if refusal := frame.Refusal(); refusal != "" {
		return nil, fmt.Errorf("expiry frame: %s", refusal)
	}
	known := m.cfg.known
	var recipients []expiryRecipient
	add := func(record session.KnownSession, owed session.ExpiryCandidate) {
		if !record.Expiry.Covers(owed) {
			recipients = append(recipients, expiryRecipient{record: record, owed: owed})
		}
	}
	if named := sessionNamedBy(stored.Subject); named != "" {
		matched := map[string]session.KnownSession{}
		known.MatchEach(stored.Subject, func(record session.KnownSession) { matched[record.SessionID] = record })
		if record, held := known.Get(named); held {
			matched[named] = record
		}
		for sessionID, record := range matched {
			add(record, m.expiryCandidate(sessionID, streamID, stored, frame))
		}
	} else {
		shared := m.expiryCandidate("", streamID, stored, frame)
		known.MatchEach(contracts.PublicForm(stored.Subject), func(record session.KnownSession) {
			add(record, m.recipientCandidate(record.SessionID, shared, stored, frame))
		})
	}
	if err := known.ReadErr(); err != nil {
		return nil, err
	}
	if !known.Opened() {
		return nil, session.ErrKnownSessionsUnavailable
	}
	return recipients, nil
}

type expiryReach struct {
	record session.KnownSession
	forms  [][][]string
}

func expiryReachOf(record session.KnownSession) expiryReach {
	reach := expiryReach{record: record, forms: make([][][]string, len(record.Topics))}
	for i, topic := range record.Topics {
		for _, form := range contracts.TopicForms(topic) {
			reach.forms[i] = append(reach.forms[i], strings.Split(form, "."))
		}
	}
	return reach
}

func (r expiryReach) takes(streamID string, stored bus.StoredMessage) bool {
	if named, underForm := formSession(stored.Subject); underForm {
		return named == r.record.SessionID
	}
	subject := strings.Split(contracts.PublicForm(stored.Subject), ".")
	var topics []string
	for i, topic := range r.record.Topics {
		if slices.ContainsFunc(r.forms[i], func(form []string) bool { return bus.TokensContain(form, subject) }) &&
			r.record.Expiry.Followed(streamID, topic, stored.Sequence) {
			topics = append(topics, topic)
		}
	}
	filters := bus.SessionConsumerFilters(bus.SessionOwnSubjects(r.record.SessionID), sessionConsumerFilter(r.record.SessionID, topics))
	return slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, stored.Subject) })
}

// owes is takes, except for the reference of a CI copy whose receipt, on the subject receipt, stands for it.
func (r expiryReach) owes(streamID string, stored bus.StoredMessage, receipt string) bool {
	return r.takes(streamID, stored) && !r.receiptStands(streamID, receipt, stored.Sequence)
}

// receiptStands reports whether the session takes the receipt, on the subject receipt, that the stream holds right behind
// the CI copy's reference at sequence. A follow of the receipt that is newer than the reference does not count, since the
// walk would not owe the session that receipt.
func (r expiryReach) receiptStands(streamID, receipt string, sequence uint64) bool {
	return receipt != "" && r.takes(streamID, bus.StoredMessage{Subject: receipt, Sequence: sequence})
}

func (m *sessionRelays) recordOwed(ctx context.Context, sessionID string, next session.ExpiryCandidate) error {
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: next.StreamID}
		}
		record.Expiry.Pass(next)
		return nil
	})
	if bus.LeaderReturnedNoMessage(err) {
		m.logSkippedRecord(sessionID, err)
		return nil
	}
	if err != nil {
		return fmt.Errorf("record that %s is owed the message at %d: %w", sessionID, next.Sequence, err)
	}
	return nil
}

func (m *sessionRelays) updateExpiry(ctx context.Context, sessionID string, change func(record *session.KnownSession, revision uint64) error) error {
	err := m.cfg.known.UpdateExpiry(ctx, sessionID, change)
	if errors.Is(err, kvchunk.ErrDamaged) {
		m.logSkippedRecord(sessionID, err)
		return nil
	}
	return err
}

func (m *sessionRelays) logSkippedRecord(sessionID string, err error) {
	m.logger.Warn("the expiry walk skipped a known-session record it cannot read",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
}

func (m *sessionRelays) reconcileRunning(ctx context.Context, streamID string, term expiryTerm) error {
	running := slices.DeleteFunc(m.cfg.known.UnsettledSessions(), func(sessionID string) bool {
		entry, state := m.sessions.Lookup(sessionID)
		return state != session.Live || entry.MachineID != m.machineID || m.expiryStarting(sessionID)
	})
	var failed []error
	for window := range slices.Chunk(running, expiryPositionReadsAtOnce) {
		if !term.current(m) {
			break
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failed, err)...)
		}
		failed = append(failed, m.reconcileTogether(ctx, streamID, window)...)
	}
	return errors.Join(failed...)
}

func (m *sessionRelays) reconcileTogether(ctx context.Context, streamID string, sessionIDs []string) (failed []error) {
	looks, errs, err := m.lookAtExpiry(ctx, streamID, sessionIDs...)
	if err != nil {
		return []error{err}
	}
	for i, sessionID := range sessionIDs {
		err := errs[i]
		if err == nil {
			err = m.reconcileExpiry(ctx, sessionID, m.expiryReadOf(sessionID, looks[i]))
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("reconcile what %s is owed: %w", sessionID, err))
		}
	}
	return failed
}

// reconcileExpiry judges sessionID's record by read.
func (m *sessionRelays) reconcileExpiry(ctx context.Context, sessionID string, read session.ExpiryRead) error {
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: read.StreamID}
		}
		record.Expiry.Reconcile(m.writtenExpiry(sessionID, read))
		return nil
	})
	if err != nil {
		return err
	}
	return m.expiryJudged(ctx, sessionID, read)
}

// expiryJudged follows the write of a judgement by read. A message that the session answered after read was taken was
// not owed yet, so its answer wrote nothing, and the judgement then recorded it as owed.
func (m *sessionRelays) expiryJudged(ctx context.Context, sessionID string, read session.ExpiryRead) error {
	m.expiryGone(sessionID, read)
	record, _ := m.cfg.known.Get(sessionID)
	answered := m.answeredExpiry(sessionID, read.StreamID)
	since := slices.DeleteFunc(slices.Clone(read.Unanswered), func(message session.ExpiryCandidate) bool {
		return !answered(message.Sequence) || !record.Expiry.Owes(message.Key())
	})
	if len(since) == 0 {
		return nil
	}
	return m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		for _, message := range since {
			record.Expiry.Withhold(message.Key())
		}
		return nil
	})
}

// judgeExpiry asks where sessionID's consumer stands and judges the session's record by the answer.
func (m *sessionRelays) judgeExpiry(ctx context.Context, sessionID string) error {
	look, err := m.lookAtOneExpiry(ctx, sessionID)
	if err != nil {
		return err
	}
	return m.reconcileExpiry(ctx, sessionID, m.expiryReadOf(sessionID, look))
}

func (m *sessionRelays) settleWithheld(sessionID, streamID string, sequence uint64) {
	key := session.ExpiryKey{StreamID: streamID, Sequence: sequence}
	m.expirySettled(sessionID, key)
	record, held := m.cfg.known.Get(sessionID)
	if !held || !record.Expiry.Owes(key) {
		return
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Withhold(key)
		return nil
	}); err != nil {
		m.warnUnsettled(sessionID, key, err)
	}
}

func (m *sessionRelays) warnUnsettled(sessionID string, key session.ExpiryKey, err error) {
	m.logger.Warn("session relay could not record a settled message; if it expires, the session can be told that messages may be missing",
		slog.String("session_id", sessionID), slog.Uint64("stream_seq", key.Sequence), slog.String("error", err.Error()))
}

func (m *sessionRelays) expiryAnswerMarked(sessionID string) bool {
	record, held := m.cfg.known.Get(sessionID)
	return held && record.Expiry != nil && record.Expiry.Told
}

// expiryAnswerCounts reports whether the session's answer to the message under key changes its record, or is the last
// answer to old mail, which can close its open sets. The caller holds framesMu.
func (m *sessionRelays) expiryAnswerCounts(sessionID string, key session.ExpiryKey) bool {
	record, held := m.cfg.known.Get(sessionID)
	return held && (record.Expiry.AnswerCounts(key) || record.Expiry.Unsettled() && m.lastOldAnswerLocked(sessionID, key))
}

type answerBatch struct {
	keys  []session.ExpiryKey
	write sync.Once
	err   error
}

func (m *sessionRelays) settleAnswered(sessionID string, key session.ExpiryKey) error {
	m.framesMu.Lock()
	batch := m.waitingAnswers[sessionID]
	if batch == nil {
		if m.waitingAnswers == nil {
			m.waitingAnswers = map[string]*answerBatch{}
		}
		batch = &answerBatch{}
		m.waitingAnswers[sessionID] = batch
	}
	batch.keys = append(batch.keys, key)
	m.framesMu.Unlock()
	batch.write.Do(func() { batch.err = m.writeAnswers(sessionID, batch) })
	return batch.err
}

func (m *sessionRelays) writeAnswers(sessionID string, batch *answerBatch) error {
	unlock := m.answerWrites.lock(sessionID)
	defer unlock()
	m.framesMu.Lock()
	delete(m.waitingAnswers, sessionID)
	last := slices.ContainsFunc(batch.keys, func(key session.ExpiryKey) bool { return m.lastOldAnswerLocked(sessionID, key) })
	m.framesMu.Unlock()
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		for _, key := range batch.keys {
			record.Expiry.Answer(key)
		}
		return nil
	}); err != nil {
		for _, key := range batch.keys {
			m.warnUnsettled(sessionID, key, err)
		}
		return err
	}
	if last {
		m.judgeAfterAnswer(sessionID)
	}
	return nil
}
