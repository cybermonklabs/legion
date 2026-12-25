package catchup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context's dead letters and the notice each tells its sender. A permanent refusal names the
// refused copy by its ENVOY_MAILBOXES sequence, the stream identity that it counts in and its stored
// time alone, and the service reads the copy itself (refusedCopy), so no request names the copy's
// sender, digest or origin. The dead-letter record goes on the context's dead-letter subject of
// ENVOY_NOTIFICATIONS (native.DeadLetterSubject) with no Nats-Msg-Id, conditional on the subject's
// last sequence (storeDeadLetter), and holds the notice's subject and a 128-bit nonce before the
// notice is first published. The notice is a write of an envelope on the sender's notice lane
// (native.NoticeSubject), conditional on that subject's last sequence, whose envelope event_id is the
// nonce the stored record holds and whose Nats-Msg-Id is catch-up's notice id of that nonce
// (native.NoticeCatchupMessageID), both read from that record for every publish (publishNotice), so
// however many times a refusal is sent, on any replica, the sender holds one notice; and since the
// nonce is drawn at random and kept in a subject no session publishes on, no session can take either
// of the notice's ids first. Both writes go on the replica's pinned connection, each goes through the
// guard (createIfAbsent) where its subject holds no value, and each is refused before it is sent
// where it encodes past its declared maximum (listenerwire.CatchupDeadLetterRecordMaxBytes,
// CatchupDeadLetterNoticeEnvelopeMaxBytes).

const (
	// deadLetterOperationWait bounds one dead letter's request, its reads, writes and notice
	// included: one not done by then is answered unavailable, and the library sends the refusal
	// again. A notice whose record is stored is sent on past it (sendNotice).
	deadLetterOperationWait = 10 * time.Second
	// noticeAttemptWait is how long one publish of a notice waits for the stream's
	// acknowledgement before it is sent again under the same nonce.
	noticeAttemptWait = 3 * time.Second
)

// DeadLetterRefusalsSeries counts each dead letter the replica refused for good, by code:
// copy_not_found, and bad_request for one it could not read. The library that sent it stores no dead
// letter of the copy, and the copy's sender gets no notice.
const DeadLetterRefusalsSeries = "envoy_catchup_dead_letter_refusals_total"

// serveDeadLetter is the deadletter endpoint, envoy.catchup.v1.deadletter.session.<sid>.<ctx>:
// the request subject's context refuses for good the copy at the request's mailbox sequence, and
// is answered the sequence of the copy's dead-letter record once that record is durable and its
// notice stored (deadLetter). Each request so answered is a permanent refusal a library reported,
// and counts once on the refused series (RefusedSeries), a refusal sent again among them. A refusal
// that has no dead letter for good (refusedCopy, refusedPredecessorCopy) is answered copy_not_found
// and counts on DeadLetterRefusalsSeries. One that the service cannot decide yet is answered
// unavailable, and so is a dead letter whose reads or writes fail or do not end within
// deadLetterOperationWait; no unavailable answer counts.
func (s *Service) serveDeadLetter(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupDeadLetterRequest) (listenerwire.CatchupDeadLetterAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupDeadLetterAnswer, bool) {
		return listenerwire.CatchupDeadLetterAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbDeadLetter)
	if !ok {
		s.badDeadLetter(req, errors.New("its subject names no session and context of the native path"))
		return refuse(badRequest())
	}
	ctx, cancel := context.WithTimeout(ctx, deadLetterOperationWait)
	defer cancel()
	seq, err := s.deadLetter(ctx, sid, cid, request)
	if err != nil {
		refusal := s.operationRefusal(err, req.Subject(), request.RequestID)
		if refusal.Code == listenerwire.CatchupRefusalCopyNotFound {
			s.deadLetterRefusals.Inc(deadLetterRefusalLabel(refusal.Code))
		}
		return refuse(refusal)
	}
	s.refused.Inc()
	return listenerwire.CatchupDeadLetterAnswer{RequestID: request.RequestID, Result: &listenerwire.CatchupRecordResult{RecordSeq: seq}}, true
}

// badDeadLetter counts and logs a dead letter that is refused bad_request for reason.
func (s *Service) badDeadLetter(req *bus.ServiceRequest, reason error) {
	sid, cid, _ := sessionContext(req.Subject(), listenerwire.CatchupVerbDeadLetter)
	s.deadLetterRefusals.Inc(deadLetterRefusalLabel(listenerwire.CatchupRefusalBadRequest))
	s.logger.Error("catch-up refused a dead letter bad_request, so the refused copy has no dead letter and its sender no notice", "session", sid, "context", cid, "reason", reason)
}

func deadLetterRefusalLabel(code listenerwire.CatchupRefusalCode) [2]string {
	return [2]string{"code", string(code)}
}

// deadLetter records that context cid of session sid refused the copy request names, with the
// request's reason, and tells the copy's sender, and answers the sequence of the record: the copy
// as the service read it (refusedCopy) makes the record, stored once (storeDeadLetter); a copy
// whose body names a sender gets a notice on that sender's notice lane, under the copy's origin
// project or the project-less token, sent under the stored record's nonce (sendNotice) once
// the record is durable. A nonce another message took first makes a new record with a new nonce,
// which the notice is sent under, and is counted. So the answer comes only once the record is
// durable and the sender holds its notice; at ctx's end it is unavailable, and the notice is still
// sent until it lands.
func (s *Service) deadLetter(ctx context.Context, sid, cid string, request listenerwire.CatchupDeadLetterRequest) (uint64, error) {
	refused, err := s.refusedCopy(ctx, sid, cid, request)
	if err != nil {
		return 0, err
	}
	subject, err := native.DeadLetterSubject(sid, cid)
	if err != nil {
		return 0, err
	}
	record := listenerwire.CatchupDeadLetterRecord{
		RecipientSessionID: sid,
		RecipientContextID: cid,
		MailboxStreamID:    refused.identity,
		MailboxSubject:     refused.subject,
		MailboxSeq:         refused.seq,
		PublicationDigest:  refused.copy.PublicationDigest,
		OriginSubject:      refused.copy.OriginSubject,
		OriginProject:      refused.copy.OriginProject,
		Reason:             request.Reason,
		Detail:             request.Detail,
	}
	if refused.sender != "" {
		record.NoticeSubject, err = native.NoticeSubject(cmp.Or(refused.copy.OriginProject, contracts.NoProject), refused.sender)
		if err != nil {
			return 0, err
		}
	}
	if refused.passed {
		conn, err := s.pinned()
		if err != nil {
			return 0, err
		}
		stored, _, _, err := s.deadLetterOf(ctx, conn, subject, record)
		if err != nil {
			return 0, err
		}
		if stored == nil {
			return 0, refusedWith(listenerwire.CatchupRefusalCopyNotFound)
		}
	}
	taken := ""
	for {
		stored, err := s.storeDeadLetter(ctx, subject, record, taken)
		if err != nil {
			return 0, err
		}
		if stored.record.NoticeSubject == "" {
			return stored.seq, nil
		}
		s.hooks.noticeDue(ctx, subject)
		var outcome noticeOutcome
		outcomes, forget := s.sendNotice(stored.record, refused.eventID)
		select {
		case outcome = <-outcomes:
		case <-ctx.Done():
			forget()
			return 0, fmt.Errorf("the notice of the dead letter at %d of %s has not landed: %w", stored.seq, subject, ctx.Err())
		}
		if outcome.err != nil {
			return 0, outcome.err
		}
		if outcome.held {
			return stored.seq, nil
		}
		taken = stored.record.NoticeNonce
		s.noticeNonceTaken.Inc()
		s.logger.Warn("catch-up found the nonce of a dead letter's notice taken by another message, and stores the dead letter again under a new nonce",
			"subject", subject, "seq", stored.seq, "notice_subject", stored.record.NoticeSubject)
	}
}

// refusedCopy is a refused copy as the service read it from ENVOY_MAILBOXES.
type refusedCopy struct {
	// identity is ENVOY_MAILBOXES' identity at the read, which seq counts in.
	identity string
	subject  string
	seq      uint64
	// copy is the copy's digest and origin, as a frame of it names them.
	copy native.FrameCopy
	// sender is the copy's stated sender as its publication digest takes it (native.StatedSender),
	// and "" for a body that is no supported envelope or names no session id of the native path;
	// eventID is that envelope's event_id as the envelope schema reads it (native.StatedEventID).
	sender  string
	eventID string
	// passed reports that the copy is a predecessor's at or below the context's progress through it:
	// its refusal is answered only the dead letter already stored, since the progress moves past a
	// refused copy once its dead letter is durable.
	passed bool
}

// refusedCopy reads the copy that context cid of session sid refuses: the record at the request's
// sequence of the ENVOY_MAILBOXES identity it names, stored at the request's stored time, as the
// refused frame carried all three.
//
// An earlier identity of the stream (capture.earlier) is copy_not_found: a restore gave the sequence
// to another copy. A server that lost its quorum answers the identity from before a restore for a
// while, so any other identity may be one it has yet to learn, and is an error, answered
// unavailable. So is a record stored at another time: it is another copy, and the reads of the
// record and of the identity were answered from two streams. The two are compared as instants, to
// the nanosecond.
//
// A missing copy is copy_not_found once the stream's first sequence is above it, or once it is past
// the age at which a session copy leaves, since a role copy, which has no expiry, can hold the first
// sequence down. A record that is no copy of a session's mailbox is copy_not_found, a copy of any
// context of sid's own is taken, and refusedPredecessorCopy decides another session's.
func (s *Service) refusedCopy(ctx context.Context, sid, cid string, request listenerwire.CatchupDeadLetterRequest) (refusedCopy, error) {
	seq := request.MailboxSeq
	msg, missed := s.store.MessageAt(ctx, native.MailboxStream, seq)
	if missed != nil && !errors.Is(missed, bus.ErrNoMessage) {
		return refusedCopy{}, fmt.Errorf("read the refused copy at %d of %s: %w", seq, native.MailboxStream, missed)
	}
	taken, err := s.captureTail(ctx, s.store)
	if err != nil {
		return refusedCopy{}, err
	}
	notFound := refusedWith(listenerwire.CatchupRefusalCopyNotFound)
	if request.MailboxStreamID != taken.identity {
		earlier, err := taken.earlier(request.MailboxStreamID)
		if err != nil {
			return refusedCopy{}, err
		}
		if earlier {
			return refusedCopy{}, notFound
		}
		return refusedCopy{}, fmt.Errorf("the refused copy at %d counts in the identity %s of %s, which names %s and whose recovery records do not hold it", seq, request.MailboxStreamID, native.MailboxStream, taken.identity)
	}
	if missed != nil {
		// "No message" proves no absence. The stream's first sequence, read after the miss, does
		// once it is above the copy's: a stale answer is never above the true one.
		if taken.first > seq || s.now().Sub(request.StoredAt) > s.retentionTTL+s.retentionSkew {
			return refusedCopy{}, notFound
		}
		return refusedCopy{}, fmt.Errorf("the copy at %d of %s, stored at %s, read as none at or above its first sequence %d", seq, native.MailboxStream, request.StoredAt, taken.first)
	}
	if !msg.Time.Equal(request.StoredAt) {
		return refusedCopy{}, fmt.Errorf("the record at %d of %s was stored at %s, and the refused copy at %s", seq, native.MailboxStream, msg.Time, request.StoredAt)
	}
	frame, err := storedFrame(msg, taken.identity, request.RequestID)
	if err != nil || frame.Mailbox != native.MailboxKindSession || frame.Item.Type != native.ItemTypeCopy || frame.Item.Copy == nil {
		return refusedCopy{}, notFound
	}
	passed := false
	if frame.MailboxSession != sid {
		if passed, err = s.refusedPredecessorCopy(ctx, sid, cid, taken, frame); err != nil {
			return refusedCopy{}, err
		}
	}
	refused := refusedCopy{identity: taken.identity, subject: msg.Subject, seq: seq, copy: *frame.Item.Copy, passed: passed}
	if sender := native.StatedSender(msg.Data); native.ValidNativeSessionID(sender) {
		refused.sender = sender
		refused.eventID = native.StatedEventID(msg.Data)
	}
	return refused, nil
}

// refusedPredecessorCopy decides the refusal of frame, a copy of another session's mailbox, by the
// context's stored progress through that session, which says whether the service sent the context the
// copy, whatever the context's scope, a project's visibility, the chain or the predecessor's state is
// now: the service stores a progress only through a session that it saw in the chain. At or below
// sent_through and in no unsent range the copy was sent, and passed where it is at or below the
// progress. Any other is copy_not_found, one above sent_through too: a library refuses a copy only
// after the answer of the read that sent it, which comes after that read raised sent_through.
//
// Only where the progress key holds no value does the chain say whether the session is a predecessor.
// It is asked before anything of the copy counts, so that a session learns nothing of a mailbox that
// was never in its chain. What is not direct mail above the floor of its own context (directMail) is
// copy_not_found with no write.
//
// copy_not_found ends the refusal for good, and a progress from before the read that sent the copy
// would give it wrongly. So that answer needs the progress it rests on to stand (progressStands), on
// the pinned connection that every write of a progress goes on; a newer one decides again.
func (s *Service) refusedPredecessorCopy(ctx context.Context, sid, cid string, taken capture, frame native.Frame) (passed bool, err error) {
	conn, err := s.pinned()
	if err != nil {
		return false, err
	}
	pred, seq := frame.MailboxSession, frame.Sequence
	notFound := refusedWith(listenerwire.CatchupRefusalCopyNotFound)
	for {
		key, err := s.readProgress(ctx, conn, sid, cid, pred, taken.identity)
		if err != nil {
			return false, err
		}
		if key.empty {
			chain, err := s.readChain(ctx, sid)
			if err != nil {
				return false, err
			}
			if !slices.ContainsFunc(chain, func(row ChainRow) bool { return row.Predecessor == pred }) {
				return false, notFound
			}
		}
		direct, err := s.directMail(ctx, pred, predecessorFloors(s.store, taken.identity, pred), frame)
		if err != nil {
			return false, err
		}
		if !direct {
			return false, notFound
		}
		if seq <= key.value.Progress {
			return true, nil
		}
		unsent := slices.ContainsFunc(key.value.Unsent, func(r listenerwire.CatchupUnsentRange) bool { return r.First <= seq && seq <= r.Last })
		if seq <= key.value.SentThrough && !unsent {
			return false, nil
		}
		stands, err := s.progressStands(ctx, conn, taken, key)
		if err != nil {
			return false, err
		}
		if stands {
			return false, notFound
		}
	}
}

// storedDeadLetter is a dead-letter record a subject holds, and its sequence.
type storedDeadLetter struct {
	record listenerwire.CatchupDeadLetterRecord
	seq    uint64
}

// storeDeadLetter is the dead letter of record's refused copy on subject: the newest record of the
// subject that names the copy's publication digest (deadLetterOf), unless its nonce is taken, the
// nonce a notice found another message under; else record, holding a fresh nonce where it names a
// notice subject, stored with no Nats-Msg-Id conditional on the subject's last sequence
// (bus.Client.PublishIfLastSubjectSequence), through the guard (createIfAbsent) where the subject
// holds no value. Its reads and writes go on the pinned connection that stands at its start, and
// with none standing it is unavailable. So a retried refusal reads the subject for its record
// before it stores, and stores none twice. A write that loses to a newer record of the subject, or
// whose guard finds a value there, decides again on what the subject then holds; one whose
// acknowledgement does not come within recordAttemptWait, or that fails otherwise, is resolved by
// the same read, which finds it by its digest where it landed, and whose conditional write the
// stream refuses should it land after. A write that ENVOY_NOTIFICATIONS refuses because it is full,
// one on a subject whose record the leader cannot read, and one the replica holds back because it
// may store nothing now (mayStore), stored nothing and are an error at once, which the request
// answers unavailable: the library sends the refusal again, and that is stored once room frees,
// the leader reads the subject or the replica may store again.
// Each record this call stores counts once on the dead-lettered series: at its acknowledgement,
// or, for a write it could not confirm, when the read finds the very record it wrote stored after
// the sequence that write was conditional on.
func (s *Service) storeDeadLetter(ctx context.Context, subject string, record listenerwire.CatchupDeadLetterRecord, taken string) (storedDeadLetter, error) {
	conn, err := s.pinned()
	if err != nil {
		return storedDeadLetter{}, err
	}
	// unconfirmed is the record of this call's last write whose acknowledgement did not come, and
	// unconfirmedAfter the last sequence that write was conditional on.
	var unconfirmed *listenerwire.CatchupDeadLetterRecord
	var unconfirmedAfter uint64
	for {
		found, last, valued, err := s.deadLetterOf(ctx, conn, subject, record)
		if err != nil {
			return storedDeadLetter{}, err
		}
		if found != nil && (taken == "" || found.record.NoticeNonce != taken) {
			if unconfirmed != nil && found.seq > unconfirmedAfter && found.record == *unconfirmed {
				s.deadLettered.Inc()
			}
			return *found, nil
		}
		fresh := record
		if fresh.NoticeSubject != "" {
			fresh.NoticeNonce = id.New()
		}
		data, err := listenerwire.EncodeCatchup(fresh)
		if err != nil {
			return storedDeadLetter{}, fmt.Errorf("encode the dead letter of %s: %w", subject, err)
		}
		s.hooks.recordWrites(ctx, subject)
		after, failedAtOnce := last, true
		write := func(ctx context.Context, expected uint64) (uint64, error) {
			after = expected
			attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
			defer cancel()
			kind := kindDeadLetterAgain
			if !valued {
				kind = kindDeadLetter
			}
			if err := s.hooks.conditional(attempt, kind, subject, expected); err != nil {
				return 0, err
			}
			seq, err := conn.PublishIfLastSubjectSequence(attempt, bus.Stream, bus.SubjectWrite{Subject: subject, Data: data}, "", expected)
			failedAtOnce = attempt.Err() == nil
			return seq, err
		}
		var seq uint64
		if valued {
			seq, err = write(ctx, last)
		} else {
			seq, err = s.createIfAbsent(ctx, conn, bus.Stream, subject, kindDeadLetter, write)
		}
		switch {
		case err == nil:
			s.deadLettered.Inc()
			return storedDeadLetter{record: fresh, seq: seq}, nil
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
			continue
		case errors.Is(err, bus.ErrStreamFull), errors.Is(err, bus.ErrUnreadableSubject), errors.Is(err, errStoresHeld):
			return storedDeadLetter{}, fmt.Errorf("store the dead letter on %s: %w", subject, err)
		case ctx.Err() != nil:
			return storedDeadLetter{}, ctx.Err()
		}
		unconfirmed, unconfirmedAfter = &fresh, after
		s.logger.Info("catch-up reads back a dead letter whose store it could not confirm", "subject", subject, "error", err)
		if failedAtOnce {
			waitOut(ctx, retryPause)
		}
	}
}

// deadLetterOf reads subject's messages forward at the leader of ENVOY_NOTIFICATIONS on conn, one
// read for each, and answers the newest dead letter that names record's refused copy (its
// publication digest), nil when none does; the subject's last sequence, 0 when it holds no message,
// which a write of a new record is conditional on; and whether that last message is a value rather
// than a delete or purge marker. A message that does not decode as a dead letter of record's
// context is logged and passed over: it names no refused copy of the context.
func (s *Service) deadLetterOf(ctx context.Context, conn *bus.Client, subject string, record listenerwire.CatchupDeadLetterRecord) (*storedDeadLetter, uint64, bool, error) {
	var found *storedDeadLetter
	var last uint64
	var valued bool
	for next := uint64(1); ; {
		msg, err := s.nextStored(ctx, conn, bus.Stream, subject, next, ReadMissKey)
		if errors.Is(err, bus.ErrNoMessage) {
			return found, last, valued, nil
		}
		if err != nil {
			return nil, 0, false, fmt.Errorf("read the dead letters of %s from %d: %w", subject, next, err)
		}
		last, next, valued = msg.Sequence, msg.Sequence+1, !markerMessage(msg)
		stored, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](msg.Data)
		if err != nil || stored.RecipientSessionID != record.RecipientSessionID || stored.RecipientContextID != record.RecipientContextID {
			s.logger.Warn("catch-up passed over a message of a dead-letter subject that is no dead letter of its context", "subject", subject, "seq", msg.Sequence, "error", err)
			continue
		}
		if stored.MailboxSubject == record.MailboxSubject && stored.MailboxSeq == record.MailboxSeq && stored.MailboxStreamID == record.MailboxStreamID {
			found = &storedDeadLetter{record: stored, seq: msg.Sequence}
		}
	}
}

// publishNotice sends the notice of record (noticeEnvelope, encoded once) on record.NoticeSubject
// until ENVOY_NOTIFICATIONS holds it, and reports whether it does. Each attempt goes on the pinned
// connection that stands at it, with catch-up's notice id of record.NoticeNonce, the nonce the
// stored record holds, as its Nats-Msg-Id (native.NoticeCatchupMessageID,
// bus.Client.PublishIfLastSubjectSequenceWithID). It first reads the last message of the notice's
// subject at the leader on that connection (readKey): a value makes the send
// conditional on its sequence, and a delete or purge marker, or "no message" on a subject the
// leader's index does not list, makes it an expect-empty write through the guard (createIfAbsent),
// which sends nothing over a record the leader cannot read; a subject the index lists whose two
// reads miss is a read that failed. A send that lost to a message stored after that read reads
// again and is sent again, and so is one whose guard found a value, or found none once its write
// was refused. One the full stream refused, one whose acknowledgement did not come within
// noticeAttemptWait, one with no pinned connection standing, one whose subject the leader cannot
// read and one whose read or connection failed are sent again under the same id, after
// retryPause where they failed at once, so one that did land is answered as a duplicate; one the
// replica holds back because it may store nothing now (mayStore) is not sent, and is tried again
// after retryPause. A duplicate answer is read, never taken as stored: the message at the sequence
// it names is the notice when it is on the notice's subject and names the same refused message
// (noticeAt); any other message took the id first, which reports false. A read that finds no
// message there, a refusal that no resend changes and ctx's end are errors, and so is an envelope
// past listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes, before any send.
func (s *Service) publishNotice(ctx context.Context, record listenerwire.CatchupDeadLetterRecord, eventID string) (bool, error) {
	letter, err := noticeEnvelope(record, eventID, s.now())
	if err != nil {
		return false, err
	}
	data, err := json.Marshal(letter)
	if err != nil {
		return false, fmt.Errorf("encode the dead letter's notice on %s: %w", record.NoticeSubject, err)
	}
	if len(data) > listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes {
		return false, fmt.Errorf("the dead letter's notice on %s encodes to %d bytes, past %d", record.NoticeSubject, len(data), listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes)
	}
	write := bus.SubjectWrite{Subject: record.NoticeSubject, Data: data}
	msgID, err := native.NoticeCatchupMessageID(record.NoticeNonce)
	if err != nil {
		return false, fmt.Errorf("the dead letter's notice on %s: %w", record.NoticeSubject, err)
	}
	publication := bus.PublicationID(msgID)
	for {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("publish the dead letter's notice on %s: %w", record.NoticeSubject, err)
		}
		conn, err := s.pinned()
		if err != nil {
			waitOut(ctx, retryPause)
			continue
		}
		newest, read, err := s.readKey(ctx, conn, bus.Stream, record.NoticeSubject, ReadMissKey)
		if err != nil {
			s.logger.Info("catch-up reads again the subject of a dead letter's notice: its read failed", "subject", record.NoticeSubject, "error", err)
			waitOut(ctx, retryPause)
			continue
		}
		var ack bus.StoredAck
		failedAtOnce := true
		send := func(ctx context.Context, expected uint64) (uint64, error) {
			attempt, cancel := context.WithTimeout(ctx, noticeAttemptWait)
			defer cancel()
			var err error
			kind := kindNoticeAgain
			if read != keyFound {
				kind = kindNotice
			}
			if err := s.hooks.conditional(attempt, kind, record.NoticeSubject, expected); err != nil {
				return 0, err
			}
			ack, err = conn.PublishIfLastSubjectSequenceWithID(attempt, bus.Stream, write, "", expected, publication)
			failedAtOnce = attempt.Err() == nil
			return ack.Sequence, err
		}
		if read == keyFound {
			_, err = send(ctx, newest.Sequence)
		} else {
			_, err = s.createIfAbsent(ctx, conn, bus.Stream, record.NoticeSubject, kindNotice, send)
		}
		switch {
		case err == nil && !ack.Duplicate:
			return true, nil
		case err == nil:
			return s.noticeAt(ctx, ack.Sequence, letter)
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
			continue
		case errors.Is(err, errStoresHeld):
			waitOut(ctx, retryPause)
			continue
		case ctx.Err() != nil:
			return false, fmt.Errorf("publish the dead letter's notice on %s: %w", record.NoticeSubject, ctx.Err())
		case errors.Is(err, bus.ErrStreamRefused) || errors.Is(err, bus.ErrRefused):
			return false, fmt.Errorf("publish the dead letter's notice on %s: %w", record.NoticeSubject, err)
		}
		s.logger.Info("catch-up sends a dead letter's notice again under its nonce", "subject", record.NoticeSubject, "error", err)
		if failedAtOnce {
			waitOut(ctx, retryPause)
		}
	}
}

// noticeAt reports whether ENVOY_NOTIFICATIONS holds letter at seq, read at the stream's leader
// (bus.Client.MessageAt): a message on letter's topic there whose envelope is from letter's source
// under letter's dedupe key, which names the refused message and its recipient. Only a message that
// differs reports false. "No message" at seq is an error, which the dead letter answers unavailable:
// nats-server v2.15.4 answers it for a load error and from a leader that lost its quorum too, so it
// proves no other message took the nonce.
func (s *Service) noticeAt(ctx context.Context, seq uint64, letter listenerwire.Envelope) (bool, error) {
	msg, err := s.store.MessageAt(ctx, bus.Stream, seq)
	if err != nil {
		return false, fmt.Errorf("read the message at %d that the notice's duplicate answer names: %w", seq, err)
	}
	if msg.Subject != letter.Topic {
		return false, nil
	}
	var stored listenerwire.Envelope
	if json.Unmarshal(msg.Data, &stored) != nil {
		return false, nil
	}
	return stored.Source == letter.Source && stored.DedupeKey == letter.DedupeKey, nil
}

// noticeEnvelope is record's notice to its sender, modelled on the kept role copy's dead letter
// (cmd/listener, keptRoleDeadLetter): an envelope from source
// listenerwire.CatchupDeadLetterNoticeSource on record's notice subject, with no source_session of
// its own, under the dedupe key listenerwire.CatchupDeadLetterDedupeKey of the recipient's
// session and context and the copy's publication digest. Its event_id is the record's nonce, which
// the Nats-Msg-Id every publish of the notice is sent under carries after catch-up's prefix
// (native.NoticeCatchupMessageID), so the sender's host takes every publish of it, one the stream
// stores again after a restore among them, as one event, and no session can take that id first,
// as it could one derived from what the notice names. Its source_event_id
// names the refused message's envelope, eventID, where that is at most
// listenerwire.CatchupDeadLetterSourceEventIDMaxBytes, and the copy's digest where the copy names
// none, a longer one or one of white space alone, which Validate refuses as a source_event_id
// though the envelope schema admits it as an event_id, so the largest legal notice encodes at
// listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes and every notice validates; its payload is
// the record's listenerwire.CatchupDeadLetterNotice: the refused message's identity, its recipient
// and why, and no copy of its payload. issued_at is now, the service's clock at the publish.
func noticeEnvelope(record listenerwire.CatchupDeadLetterRecord, eventID string, now time.Time) (listenerwire.Envelope, error) {
	key, err := listenerwire.CatchupDeadLetterDedupeKey(record.RecipientSessionID, record.RecipientContextID, record.PublicationDigest)
	if err != nil {
		return listenerwire.Envelope{}, err
	}
	payload, err := listenerwire.EncodeCatchup(listenerwire.CatchupDeadLetterNotice{
		RecipientSessionID: record.RecipientSessionID,
		RecipientContextID: record.RecipientContextID,
		MailboxSubject:     record.MailboxSubject,
		MailboxSeq:         record.MailboxSeq,
		PublicationDigest:  record.PublicationDigest,
		OriginSubject:      record.OriginSubject,
		Reason:             record.Reason,
		Detail:             record.Detail,
	})
	if err != nil {
		return listenerwire.Envelope{}, fmt.Errorf("encode the dead letter's notice on %s: %w", record.NoticeSubject, err)
	}
	if len(eventID) > listenerwire.CatchupDeadLetterSourceEventIDMaxBytes || strings.TrimSpace(eventID) == "" {
		eventID = record.PublicationDigest
	}
	letter := listenerwire.Envelope{
		EventID:        record.NoticeNonce,
		Source:         listenerwire.CatchupDeadLetterNoticeSource,
		SourceEventID:  eventID,
		Topic:          record.NoticeSubject,
		DedupeKey:      key,
		IssuedAt:       now.UnixMilli(),
		PayloadSummary: "Session " + record.RecipientSessionID + " refused your message for good: " + record.Reason + ".",
		Payload:        string(payload),
		TraceID:        id.New(),
	}
	return letter, letter.Validate()
}

// waitOut waits d, or until ctx ends.
func waitOut(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}
