package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func expiryCheckedSkips(stored bus.StoredMessage, frame copyrules.StoredFrame, maxAge time.Duration) bool {
	return copyrules.LaneMessageRefusal(frame.Subject(), stored.HeaderBlock) != "" || expiryNeverTold(stored, frame, maxAge)
}

// expiryNeverTold reports whether no session is told when stored expires unread: a message that the listener does not
// admit, one on the listener's own lane, a session's list, and one whose sender gave it a shorter life than the stream
// does.
func expiryNeverTold(stored bus.StoredMessage, frame copyrules.StoredFrame, maxAge time.Duration) bool {
	return frame.Refusal() != "" || bus.ListenerOwnLaneOf(stored.Subject) != "" || strings.HasPrefix(stored.Subject, native.SessionListPrefix) || maxAge > 0 && stored.EndsBefore(maxAge)
}

// expiryReceipt is the receipt before frame, by its subject and its place, where frame is the reference of a CI copy at
// sequence, and empty for any other message.
func (m *sessionRelays) expiryReceipt(frame copyrules.StoredFrame, sequence uint64) bus.StoredMessage {
	canonical := m.cfg.repositoryRenames.CanonicalTopic(frame.Subject())
	if contracts.GitHubCICopyReferenceStreamSubject(canonical) == "" {
		return bus.StoredMessage{}
	}
	envelope, err := roleframe.DecodeEnvelope(frame.Data())
	if err != nil || envelope.Topic != frame.Subject() {
		return bus.StoredMessage{}
	}
	envelope.Topic = canonical
	reference, ok := contracts.DecodeGitHubCICopyReference(canonical, envelope)
	if !ok {
		return bus.StoredMessage{}
	}
	return ciReceiptOf(canonical, reference, sequence)
}

// ciReceiptOf is the receipt of the CI copy whose reference is on canonical at sequence. A reference of an older webhook
// names no place, and its receipt counts as the message right before it. The reference is also stored under a
// repository's former name, and the receipt under its current name, canonical's, alone.
func ciReceiptOf(canonical string, reference contracts.GitHubCIReceipt, sequence uint64) bus.StoredMessage {
	if selectedControl == "no-place-is-the-start" {
		return ciReceiptOfControlNoPlaceIsTheStart(canonical, reference, sequence)
	}
	if selectedControl == "place-is-ignored" {
		return ciReceiptOfControlPlaceIsIgnored(canonical, reference, sequence)
	}
	return bus.StoredMessage{Subject: contracts.GitHubCICopyReceiptSubject(canonical), Sequence: cmp.Or(reference.ReceiptSequence, sequence-1)}
}

func (m *sessionRelays) oldestOwed(ctx context.Context, sessionID, streamID string, from uint64) (uint64, error) {
	if selectedControl == "damaged-record-refuses" {
		return m.oldestOwedControlDamagedRecordRefuses(ctx, sessionID, streamID, from)
	}
	if selectedControl == "failed-read-is-nothing-owed" {
		return m.oldestOwedControlFailedReadIsNothingOwed(ctx, sessionID, streamID, from)
	}
	if selectedControl == "own-copy-says-what-is-owed" {
		return m.oldestOwedControlOwnCopySaysWhatIsOwed(ctx, sessionID, streamID, from)
	}
	expiry, err := m.cfg.known.ReadExpiry(ctx, sessionID)
	if errors.Is(err, session.ErrKnownSessionsUnavailable) || errors.Is(err, kvchunk.ErrDamaged) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return expiry.OldestOwed(streamID, from), nil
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
	if expiryCheckedSkips(c.next, frame, c.stream.MaxAge) {
		return true, nil
	}
	receipt := m.expiryReceipt(frame, c.next.Sequence)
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
	var beaten []error
	owe := func(owed []expiryRecipient) (bool, error) {
		for i, recipient := range owed {
			if i > 0 && c.spent(m) {
				return false, errors.Join(beaten...)
			}
			err := m.recordOwed(ctx, recipient.record.SessionID, recipient.owed)
			if errors.Is(err, session.ErrRecordWrittenSince) {
				beaten = append(beaten, err)
				continue
			}
			if err != nil {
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
			return false, errors.Join(beaten...)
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
		return len(beaten) == 0, errors.Join(beaten...)
	}
	if c.spent(m) {
		return false, errors.Join(beaten...)
	}
	exists, err := m.cfg.client.StoredMessageExists(ctx, c.next.Sequence)
	if err != nil {
		return false, err
	}
	if !exists {
		if done, err := owe(slices.DeleteFunc(unproven, func(recipient expiryRecipient) bool { return !reaches(recipient) })); !done {
			return false, err
		}
	}
	return len(beaten) == 0, errors.Join(beaten...)
}

func (m *sessionRelays) expiryStartFloor(sessionID, streamID string) (floor uint64, starting bool) {
	if selectedControl == "start-floor-is-zero" {
		return m.expiryStartFloorControlStartFloorIsZero(sessionID, streamID)
	}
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
	if refused := slices.DeleteFunc(slices.Clone(errs), func(err error) bool { return !consumerGrantRefused(err) }); len(refused) > 0 {
		return fmt.Errorf("%w: %d for the message at %d: %w", errExpiryPlaceRefused, len(refused), sequence, refused[0])
	}
	for i, recipient := range recipients {
		if errs[i] != nil {
			return fmt.Errorf("read the position of %s for the message at %d: %w", recipient.record.SessionID, sequence, errs[i])
		}
		m.expiry.floors[recipient.record.SessionID] = reads[i]
	}
	return nil
}

// expiryFloor is 0 for a session whose position cannot be read, so that its mail counts as unread. A read that was held,
// got no answer, or is refused for a missing right is an error instead: it says nothing of the session, and the next
// cycle asks again. A walk that stays at one place does not renew its lease, so another listener can take it.
func (m *sessionRelays) expiryFloor(ctx context.Context, sessionID string) (uint64, error) {
	if selectedControl == "refused-read-counts-unread" {
		return m.expiryFloorControlRefusedReadCountsUnread(ctx, sessionID)
	}
	floor, err := m.readExpiryPlace(ctx, sessionID)
	noAnswer := errors.Is(err, bus.ErrStoredReadsHeld) || errors.Is(err, bus.ErrStoredReadUnanswered)
	if err != nil && ctx.Err() == nil && lostConnection(err) == nil && !noAnswer && !consumerGrantRefused(err) {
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
		owed.Noted = true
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

// owes is takes, except for the reference of a CI copy whose receipt stands for it.
func (r expiryReach) owes(streamID string, stored, receipt bus.StoredMessage) bool {
	return r.takes(streamID, stored) && !r.receiptStands(streamID, receipt)
}

// receiptStands reports whether the session takes receipt, the one of a CI copy. A follow that is newer than the receipt
// does not count, since the walk would not owe the session that receipt.
func (r expiryReach) receiptStands(streamID string, receipt bus.StoredMessage) bool {
	return receipt.Subject != "" && r.takes(streamID, receipt)
}

func (m *sessionRelays) recordOwed(ctx context.Context, sessionID string, next session.ExpiryCandidate) error {
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: next.StreamID}
		}
		record.Expiry.Pass(next)
		return nil
	}); err != nil {
		return fmt.Errorf("record that %s is owed the message at %d: %w", sessionID, next.Sequence, err)
	}
	return nil
}

// oweShown records in one write the mail of frames that the session could lose without a word, before the relay shows
// any of them: each message that is due a mark, and any other that losesSilently, except one that the session has
// answered here. Other mail costs no write. A store that is not open can stay so for long, and the mail does not wait
// for it: the relay shows it, and its marks are late.
func (m *sessionRelays) oweShown(ctx context.Context, run *relayRun, streamID string, frames []readyFrame) error {
	if selectedControl == "closed-store-holds-mail" {
		return m.oweShownControlClosedStoreHoldsMail(ctx, run, streamID, frames)
	}
	if selectedControl == "unwritten-mark-counts-as-written" {
		return m.oweShownControlUnwrittenMarkCountsAsWritten(ctx, run, streamID, frames)
	}
	record, held := m.cfg.known.Get(run.sessionID)
	var mail []shownMail
	for _, frame := range frames {
		if frame.mail.due || held && m.losesSilently(record.Expiry, frame.mail.ExpiryCandidate) {
			mail = append(mail, frame.mail)
		}
	}
	if len(mail) > 0 {
		answered := m.answeredExpiry(run.sessionID, streamID)
		mail = slices.DeleteFunc(mail, func(shown shownMail) bool { return answered(shown.ExpiryCandidate) })
	}
	if len(mail) == 0 {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, run.sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		for _, shown := range mail {
			if !shown.due {
				passed := shown.ExpiryCandidate
				passed.Shown = nil
				record.Expiry.Pass(passed)
			}
			if shown.Shown != nil {
				record.Expiry.Show(shown.ExpiryCandidate)
			}
		}
		return nil
	}); errors.Is(err, session.ErrKnownSessionsUnavailable) {
		m.expiryMarked(run, streamID, mail, session.ExpiryMarkLate)
		return nil
	} else if err != nil {
		return fmt.Errorf("record that %s is owed the messages that it is about to be shown, %d of them: %w", run.sessionID, len(mail), err)
	}
	m.expiryMarked(run, streamID, mail, session.ExpiryMarkWritten)
	return nil
}

// oweLate writes the late marks of the relays here once the store is open. They go the way of the session's answers, so
// an answer that comes meanwhile is written after them.
func (m *sessionRelays) oweLate(ctx context.Context) {
	if selectedControl == "late-marks-stay-unwritten" {
		m.oweLateControlLateMarksStayUnwritten(ctx)
		return
	}
	if !m.cfg.known.Opened() {
		return
	}
	writes := map[*answerWrite]struct{}{}
	m.framesMu.Lock()
	for record := range m.records {
		if record.ended || m.repliesClosed {
			continue
		}
		for _, shown := range record.expiry.progress.Late() {
			writes[m.queueAnswerLocked(record.sessionID, owedAnswer{key: shown.Key(), shown: &shown})] = struct{}{}
		}
	}
	m.framesMu.Unlock()
	for write := range writes {
		if !closedWithin(ctx, write.ended) {
			return
		}
	}
}

// losesSilently reports whether shown could be lost without a word though no mark is due: the expiry walk has passed it
// and nothing on the record would tell its loss, or the record owes it and an earlier consumer can have handed it out.
func (m *sessionRelays) losesSilently(expiry *session.KnownExpiry, shown session.ExpiryCandidate) bool {
	if expiry.Owes(shown.Key()) {
		return shown.Shown != nil
	}
	walk, placed := m.expiryWalkOf(shown.StreamID)
	return placed && shown.Sequence <= walk.Through && !expiryTells(expiry, shown)
}

func expiryTells(expiry *session.KnownExpiry, shown session.ExpiryCandidate) bool {
	return expiry.Covers(shown) || expiry != nil && slices.ContainsFunc(expiry.Open, func(set session.ExpiryOpenSet) bool {
		return set.StreamID == shown.StreamID && set.Sequence < shown.Sequence && set.AccessFacts.Equal(shown.AccessFacts)
	})
}

const (
	expiryWriteWait    = 10 * time.Millisecond
	expiryWriteWaitMax = 160 * time.Millisecond
	// expiryStoredFromWait is short, since the write of a session's record waits for that read.
	expiryStoredFromWait = time.Second
)

// updateExpiry writes what change makes of sessionID's record. The session's answers, its judgements and the walk all
// write that record, here and in other listeners, so one of them can lose all the tries of UpdateExpiry. It then tries
// again until its time is over, since a notice or an answer that it gave up could reach the session a second time. That
// time is one record's own, so that a walk still comes to the other sessions.
func (m *sessionRelays) updateExpiry(ctx context.Context, sessionID string, change func(record *session.KnownSession, revision uint64) error) error {
	if selectedControl == "record-write-tries-without-end" {
		return m.updateExpiryControlRecordWriteTriesWithoutEnd(ctx, sessionID, change)
	}
	last := m.clk().Now().Add(relayRestartCallBudget())
	err := m.cfg.known.UpdateExpiry(ctx, sessionID, change)
	for wait := expiryWriteWait; errors.Is(err, session.ErrRecordWrittenSince) && m.clk().Now().Before(last); wait = min(2*wait, expiryWriteWaitMax) {
		if m.clk().Sleep(ctx, wait/2+rand.N(wait/2)) != nil {
			break
		}
		again := m.cfg.known.UpdateExpiry(ctx, sessionID, change)
		if again != nil && ctx.Err() != nil {
			break
		}
		err = again
	}
	if errors.Is(err, kvchunk.ErrDamaged) {
		m.logger.Warn("the expiry walk skipped a known-session record it cannot read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return nil
	}
	return err
}

// sessionsWaitingOnGone lists the sessions whose relay here waits for the answer to a message that has left the stream.
func (m *sessionRelays) sessionsWaitingOnGone(stream bus.ExpiryStreamState) (sessionIDs []string) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if !record.ended && record.expiry.progress != nil && record.expiry.streamID == stream.StreamID && record.expiry.progress.WaitsBefore(stream.First) {
			sessionIDs = append(sessionIDs, record.sessionID)
		}
	}
	return sessionIDs
}

func (m *sessionRelays) reconcileRunning(ctx context.Context, streamID string, stream bus.ExpiryStreamState, term expiryTerm) error {
	if selectedControl == "young-gone-asks-nobody" {
		return m.reconcileRunningControlYoungGoneAsksNobody(ctx, streamID, stream, term)
	}
	judged := append(m.cfg.known.UnsettledSessions(), m.sessionsWaitingOnGone(stream)...)
	slices.Sort(judged)
	running := slices.DeleteFunc(slices.Compact(judged), func(sessionID string) bool {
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
func (m *sessionRelays) reconcileExpiry(ctx context.Context, sessionID string, read relayRead) error {
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: read.StreamID}
		}
		record.Expiry.Reconcile(m.writtenExpiry(ctx, sessionID, read))
		return nil
	})
	if err != nil {
		return err
	}
	return m.expiryJudged(ctx, sessionID, read)
}

// expiryJudged follows the write of a judgement by read. A message that was answered or withheld while that write was on
// its way was not owed yet, so its answer wrote nothing, and the judgement then recorded it as owed. No delivery is
// named, so a message that a relay has marked as shown again stays owed.
func (m *sessionRelays) expiryJudged(ctx context.Context, sessionID string, read relayRead) error {
	if selectedControl == "judged" {
		return m.expiryJudgedControlJudged(ctx, sessionID, read)
	}
	m.expiryGone(sessionID, read)
	record, _ := m.cfg.known.Get(sessionID)
	answered := m.answeredExpiry(sessionID, read.StreamID)
	since := slices.DeleteFunc(slices.Clone(read.Unanswered), func(message session.ExpiryCandidate) bool {
		return message.Sequence < read.First || !record.Expiry.Owes(message.Key()) ||
			!answered(message) && m.expiryWaits(sessionID, message.Key(), read.relay)
	})
	if len(since) == 0 {
		return nil
	}
	return m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		for _, message := range since {
			record.Expiry.Withhold(message.Key(), session.ExpiryDelivery{})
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

// settleWithheld records that the listener does not show sessionID the delivery msg, and reports whether the consumer
// may hear so. It may not where the message has been shown again since: the server takes an acknowledgement of any
// delivery for the message itself. Of a message that can have been handed out before, the bucket's leader is asked: the
// copy of the record here can still be without the mark of the listener that showed it.
func (m *sessionRelays) settleWithheld(sessionID, streamID string, msg bus.SessionMessage) bool {
	if selectedControl == "copy-withheld" {
		return m.settleWithheldControlCopyWithheld(sessionID, streamID, msg)
	}
	key := session.ExpiryKey{StreamID: streamID, Sequence: msg.StreamSeq}
	handedOut := m.handedOutBefore(sessionID, key, msg.StoredAt)
	delivery, last := m.expiryWithheld(sessionID, key, msg.ConsumerSeq)
	if !last {
		return false
	}
	record, _ := m.cfg.known.Get(sessionID)
	if m.cfg.known == nil || !handedOut && !record.Expiry.Owes(key) {
		return true
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Withhold(key, delivery)
		return nil
	}); err != nil {
		m.warnUnsettled(sessionID, key, err)
	}
	record, _ = m.cfg.known.Get(sessionID)
	return !record.Expiry.ShownAfter(key, delivery)
}

func (m *sessionRelays) warnUnsettled(sessionID string, key session.ExpiryKey, err error) {
	m.logger.Warn("session relay could not record a settled message; if it expires, the session can be told that messages may be missing",
		slog.String("session_id", sessionID), slog.Uint64("stream_seq", key.Sequence), slog.String("error", err.Error()))
}

// expiryAnswerCounts reports whether the session's answer to the message under key changes its record, or is the last
// answer to old mail, which can close its open sets. The caller holds framesMu.
func (m *sessionRelays) expiryAnswerCounts(sessionID string, key session.ExpiryKey) bool {
	record, held := m.cfg.known.Get(sessionID)
	return held && (record.Expiry.AnswerCounts(key) || record.Expiry.Unsettled() && m.lastOldAnswerLocked(sessionID, key))
}

// answerWrite takes each answer that comes before it begins. err may be read once ended is closed.
type answerWrite struct {
	answers []owedAnswer
	ended   chan struct{}
	err     error
}

// owedAnswer is the session's answer to the message under key. Where withheld names a delivery, it is the word that the
// session was not shown that delivery. owed is whether the record held the message when that word came. The walk can
// record it while the write is on its way, and another listener can have shown it before that, with no mark. Where shown
// is set, the host has that message, and the record has to owe it: a socket had withheld it, or its mark is late.
type owedAnswer struct {
	key      session.ExpiryKey
	withheld *session.ExpiryDelivery
	owed     bool
	shown    *session.ExpiryCandidate
}

func (a owedAnswer) record(record *session.KnownSession) {
	switch {
	case a.shown != nil:
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: a.key.StreamID}
		}
		record.Expiry.Show(*a.shown)
	case a.withheld != nil:
		record.Expiry.Answer(session.ExpiryKey{})
		if a.owed || record.Expiry.ShownAgain(a.key) {
			record.Expiry.Withhold(a.key, *a.withheld)
		}
	default:
		record.Expiry.Answer(a.key)
	}
}

func (m *sessionRelays) writeAnswerLocked(sessionID string, key session.ExpiryKey, withheld *session.ExpiryDelivery) *answerWrite {
	record, _ := m.cfg.known.Get(sessionID)
	return m.queueAnswerLocked(sessionID, owedAnswer{key: key, withheld: withheld, owed: record.Expiry.Owes(key)})
}

func (m *sessionRelays) queueAnswerLocked(sessionID string, answer owedAnswer) *answerWrite {
	if selectedControl == "aside" {
		return m.queueAnswerLockedControlAside(sessionID, answer)
	}
	write := m.waitingAnswers[sessionID]
	if write == nil {
		if m.waitingAnswers == nil {
			m.waitingAnswers = map[string]*answerWrite{}
		}
		write = &answerWrite{ended: make(chan struct{})}
		m.waitingAnswers[sessionID] = write
		m.lines.Go(func() { m.writeAnswers(sessionID, write) })
	}
	write.answers = append(write.answers, answer)
	return write
}

func (m *sessionRelays) writeAnswers(sessionID string, write *answerWrite) {
	if selectedControl == "aside" {
		m.writeAnswersControlAside(sessionID, write)
		return
	}
	defer close(write.ended)
	unlock := m.answerWrites.lock(sessionID)
	defer unlock()
	m.framesMu.Lock()
	delete(m.waitingAnswers, sessionID)
	last := slices.ContainsFunc(write.answers, func(answer owedAnswer) bool { return m.lastOldAnswerLocked(sessionID, answer.key) })
	m.framesMu.Unlock()
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayRestartCallBudget())
	defer cancel()
	write.err = m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		for _, answer := range write.answers {
			answer.record(record)
		}
		return nil
	})
	if write.err != nil {
		for _, answer := range write.answers {
			if answer.shown == nil {
				m.warnUnsettled(sessionID, answer.key, write.err)
				continue
			}
			m.logger.Warn("session relay could not record as owed a message that the host has; if it expires with no answer, the session can be left untold",
				slog.String("session_id", sessionID), slog.Uint64("stream_seq", answer.key.Sequence), slog.String("error", write.err.Error()))
		}
		return
	}
	if last {
		m.judgeAfterAnswer(sessionID)
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for _, answer := range write.answers {
		if answer.shown != nil {
			m.lateMarkWrittenLocked(sessionID, answer.key)
		}
	}
	for _, held := range m.heldAnswers[sessionID] {
		held.waitsUntil = time.Time{}
	}
}

func (m *sessionRelays) queueAnswerLockedControlAside(sessionID string, answer owedAnswer) *answerWrite {
	var write *answerWrite
	if write == nil {
		if m.waitingAnswers == nil {
			m.waitingAnswers = map[string]*answerWrite{}
		}
		write = &answerWrite{ended: make(chan struct{})}
		m.waitingAnswers[sessionID] = write
		m.lines.Go(func() { m.writeAnswers(sessionID, write) })
	}
	write.answers = append(write.answers, answer)
	return write
}

func (m *sessionRelays) writeAnswersControlAside(sessionID string, write *answerWrite) {
	defer close(write.ended)
	m.framesMu.Lock()
	delete(m.waitingAnswers, sessionID)
	last := slices.ContainsFunc(write.answers, func(answer owedAnswer) bool { return m.lastOldAnswerLocked(sessionID, answer.key) })
	m.framesMu.Unlock()
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayRestartCallBudget())
	defer cancel()
	write.err = m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		for _, answer := range write.answers {
			answer.record(record)
		}
		return nil
	})
	if write.err != nil {
		for _, answer := range write.answers {
			if answer.shown == nil {
				m.warnUnsettled(sessionID, answer.key, write.err)
				continue
			}
			m.logger.Warn("session relay could not record as owed a message that the host has; if it expires with no answer, the session can be left untold",
				slog.String("session_id", sessionID), slog.Uint64("stream_seq", answer.key.Sequence), slog.String("error", write.err.Error()))
		}
		return
	}
	if last {
		m.judgeAfterAnswer(sessionID)
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for _, answer := range write.answers {
		if answer.shown != nil {
			m.lateMarkWrittenLocked(sessionID, answer.key)
		}
	}
	for _, held := range m.heldAnswers[sessionID] {
		held.waitsUntil = time.Time{}
	}
}

func (m *sessionRelays) oweShownControlClosedStoreHoldsMail(ctx context.Context, run *relayRun, streamID string, frames []readyFrame) error {
	record, held := m.cfg.known.Get(run.sessionID)
	var mail []shownMail
	for _, frame := range frames {
		if frame.mail.due || held && m.losesSilently(record.Expiry, frame.mail.ExpiryCandidate) {
			mail = append(mail, frame.mail)
		}
	}
	if len(mail) > 0 {
		answered := m.answeredExpiry(run.sessionID, streamID)
		mail = slices.DeleteFunc(mail, func(shown shownMail) bool { return answered(shown.ExpiryCandidate) })
	}
	if len(mail) == 0 {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, run.sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		for _, shown := range mail {
			if !shown.due {
				passed := shown.ExpiryCandidate
				passed.Shown = nil
				record.Expiry.Pass(passed)
			}
			if shown.Shown != nil {
				record.Expiry.Show(shown.ExpiryCandidate)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("record that %s is owed the messages that it is about to be shown, %d of them: %w", run.sessionID, len(mail), err)
	}
	m.expiryMarked(run, streamID, mail, session.ExpiryMarkWritten)
	return nil
}

func (m *sessionRelays) settleWithheldControlCopyWithheld(sessionID, streamID string, msg bus.SessionMessage) bool {
	key := session.ExpiryKey{StreamID: streamID, Sequence: msg.StreamSeq}
	handedOut := m.handedOutBefore(sessionID, key, msg.StoredAt)
	delivery, last := m.expiryWithheld(sessionID, key, msg.ConsumerSeq)
	if !last {
		return false
	}
	record, _ := m.cfg.known.Get(sessionID)
	if m.cfg.known == nil || (true || !handedOut) && !record.Expiry.Owes(key) {
		return true
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		record.Expiry.Withhold(key, delivery)
		return nil
	}); err != nil {
		m.warnUnsettled(sessionID, key, err)
	}
	record, _ = m.cfg.known.Get(sessionID)
	return !record.Expiry.ShownAfter(key, delivery)
}

func (m *sessionRelays) oldestOwedControlDamagedRecordRefuses(ctx context.Context, sessionID, streamID string, from uint64) (uint64, error) {
	expiry, err := m.cfg.known.ReadExpiry(ctx, sessionID)
	if errors.Is(err, session.ErrKnownSessionsUnavailable) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return expiry.OldestOwed(streamID, from), nil
}

func (m *sessionRelays) oldestOwedControlFailedReadIsNothingOwed(ctx context.Context, sessionID, streamID string, from uint64) (uint64, error) {
	expiry, err := m.cfg.known.ReadExpiry(ctx, sessionID)
	if errors.Is(err, session.ErrKnownSessionsUnavailable) || errors.Is(err, kvchunk.ErrDamaged) {
		return 0, nil
	}
	if err != nil {
		return 0, nil
	}
	return expiry.OldestOwed(streamID, from), nil
}

func (m *sessionRelays) expiryJudgedControlJudged(ctx context.Context, sessionID string, read relayRead) error {
	m.expiryGone(sessionID, read)
	record, _ := m.cfg.known.Get(sessionID)
	answered := m.answeredExpiry(sessionID, read.StreamID)
	since := slices.DeleteFunc(slices.Clone(read.Unanswered), func(message session.ExpiryCandidate) bool {
		return message.Sequence < read.First || !record.Expiry.Owes(message.Key()) ||
			!answered(message)
	})
	if len(since) == 0 {
		return nil
	}
	return m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		for _, message := range since {
			record.Expiry.Withhold(message.Key(), session.ExpiryDelivery{})
		}
		return nil
	})
}

func (m *sessionRelays) oweLateControlLateMarksStayUnwritten(ctx context.Context) {
	if ctx != nil {
		return
	}
	writes := map[*answerWrite]struct{}{}
	m.framesMu.Lock()
	for record := range m.records {
		if record.ended || m.repliesClosed {
			continue
		}
		for _, shown := range record.expiry.progress.Late() {
			writes[m.queueAnswerLocked(record.sessionID, owedAnswer{key: shown.Key(), shown: &shown})] = struct{}{}
		}
	}
	m.framesMu.Unlock()
	for write := range writes {
		if !closedWithin(ctx, write.ended) {
			return
		}
	}
}

func ciReceiptOfControlNoPlaceIsTheStart(canonical string, reference contracts.GitHubCIReceipt, sequence uint64) bus.StoredMessage {
	return bus.StoredMessage{Subject: contracts.GitHubCICopyReceiptSubject(canonical), Sequence: min(reference.ReceiptSequence, sequence-1)}
}

func (m *sessionRelays) oldestOwedControlOwnCopySaysWhatIsOwed(ctx context.Context, sessionID, streamID string, from uint64) (uint64, error) {
	record, _ := m.cfg.known.Get(sessionID)
	expiry, err := record.Expiry, ctx.Err()
	if errors.Is(err, session.ErrKnownSessionsUnavailable) || errors.Is(err, kvchunk.ErrDamaged) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return expiry.OldestOwed(streamID, from), nil
}

func ciReceiptOfControlPlaceIsIgnored(canonical string, reference contracts.GitHubCIReceipt, sequence uint64) bus.StoredMessage {
	return bus.StoredMessage{Subject: contracts.GitHubCICopyReceiptSubject(canonical), Sequence: cmp.Or(sequence-1, reference.ReceiptSequence)}
}

func (m *sessionRelays) updateExpiryControlRecordWriteTriesWithoutEnd(ctx context.Context, sessionID string, change func(record *session.KnownSession, revision uint64) error) error {
	err := m.cfg.known.UpdateExpiry(ctx, sessionID, change)
	for wait := expiryWriteWait; errors.Is(err, session.ErrRecordWrittenSince); wait = min(2*wait, expiryWriteWaitMax) {
		if m.clk().Sleep(ctx, wait/2+rand.N(wait/2)) != nil {
			break
		}
		again := m.cfg.known.UpdateExpiry(ctx, sessionID, change)
		if again != nil && ctx.Err() != nil {
			break
		}
		err = again
	}
	if errors.Is(err, kvchunk.ErrDamaged) {
		m.logger.Warn("the expiry walk skipped a known-session record it cannot read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return nil
	}
	return err
}

func (m *sessionRelays) expiryFloorControlRefusedReadCountsUnread(ctx context.Context, sessionID string) (uint64, error) {
	floor, err := m.readExpiryPlace(ctx, sessionID)
	noAnswer := errors.Is(err, bus.ErrStoredReadsHeld) || errors.Is(err, bus.ErrStoredReadUnanswered)
	if err != nil && ctx.Err() == nil && lostConnection(err) == nil && !noAnswer {
		return 0, nil
	}
	return floor, err
}

func (m *sessionRelays) expiryStartFloorControlStartFloorIsZero(sessionID, streamID string) (floor uint64, starting bool) {
	if creating := m.delivery.inFlight(sessionID); creating != nil {
		return creating.start.AckFloor, true
	}
	if started, relayed := m.expiryStarted(sessionID); started || !relayed {
		return 0, false
	}
	if relay := m.expiryRelay(sessionID, streamID); relay != nil {
		return 0, true
	}
	return 0, false
}

func (m *sessionRelays) oweShownControlUnwrittenMarkCountsAsWritten(ctx context.Context, run *relayRun, streamID string, frames []readyFrame) error {
	record, held := m.cfg.known.Get(run.sessionID)
	var mail []shownMail
	for _, frame := range frames {
		if frame.mail.due || held && m.losesSilently(record.Expiry, frame.mail.ExpiryCandidate) {
			mail = append(mail, frame.mail)
		}
	}
	if len(mail) > 0 {
		answered := m.answeredExpiry(run.sessionID, streamID)
		mail = slices.DeleteFunc(mail, func(shown shownMail) bool { return answered(shown.ExpiryCandidate) })
	}
	if len(mail) == 0 {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, run.sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		for _, shown := range mail {
			if !shown.due {
				passed := shown.ExpiryCandidate
				passed.Shown = nil
				record.Expiry.Pass(passed)
			}
			if shown.Shown != nil {
				record.Expiry.Show(shown.ExpiryCandidate)
			}
		}
		return nil
	}); errors.Is(err, session.ErrKnownSessionsUnavailable) {
		m.expiryMarked(run, streamID, mail, session.ExpiryMarkWritten)
		return nil
	} else if err != nil {
		return fmt.Errorf("record that %s is owed the messages that it is about to be shown, %d of them: %w", run.sessionID, len(mail), err)
	}
	m.expiryMarked(run, streamID, mail, session.ExpiryMarkWritten)
	return nil
}

func (m *sessionRelays) reconcileRunningControlYoungGoneAsksNobody(ctx context.Context, streamID string, stream bus.ExpiryStreamState, term expiryTerm) error {
	judged := m.cfg.known.UnsettledSessions()
	slices.Sort(judged)
	running := slices.DeleteFunc(slices.Compact(judged), func(sessionID string) bool {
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
