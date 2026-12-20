package catchup

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context's dead letters and the notice each tells its sender. A permanent refusal names the
// refused copy by its ENVOY_MAILBOXES sequence alone, and the service reads the copy itself
// (refusedCopy), so no request names the copy's sender, digest or origin. The dead-letter record
// goes on the context's dead-letter subject of ENVOY_NOTIFICATIONS (native.DeadLetterSubject) with
// no Nats-Msg-Id, conditional on the subject's last sequence (storeDeadLetter), and holds the
// notice's subject and a 128-bit nonce before the notice is first published. The notice is an
// ordinary stored publish on the sender's direct subject whose Nats-Msg-Id is the nonce the stored
// record holds, read from that record for every publish (publishNotice), so however many times a
// refusal is sent, on any replica, the sender holds one notice; and since the nonce is drawn at
// random and kept in a subject no session publishes on, no session can take the notice's id
// first.

const (
	// deadLetterOperationWait bounds one dead letter, its reads, writes and notice included: one
	// not done by then is answered unavailable, and the library sends the refusal again.
	deadLetterOperationWait = 10 * time.Second
	// noticeAttemptWait is how long one publish of a notice waits for the stream's
	// acknowledgement before it is sent again under the same nonce.
	noticeAttemptWait = 3 * time.Second
)

// serveDeadLetter is the deadletter endpoint, envoy.catchup.v1.deadletter.session.<sid>.<ctx>:
// the request subject's context refuses for good the copy at the request's mailbox sequence, and
// is answered the sequence of the copy's dead-letter record once that record is durable and its
// notice stored (deadLetter). Each request so answered is a permanent refusal a library reported,
// and counts once on the refused series (RefusedSeries), a refusal sent again among them. A
// sequence below the stream's first, or one that holds no data copy of the session, is refused
// copy_not_found; a sequence that reads as holding nothing at or above the first is answered
// unavailable, and so is a dead letter whose reads or writes fail or do not end within
// deadLetterOperationWait; none counts.
func (s *Service) serveDeadLetter(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupDeadLetterRequest) (listenerwire.CatchupDeadLetterAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupDeadLetterAnswer, bool) {
		return listenerwire.CatchupDeadLetterAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbDeadLetter)
	if !ok {
		return refuse(badRequest())
	}
	ctx, cancel := context.WithTimeout(ctx, deadLetterOperationWait)
	defer cancel()
	seq, err := s.deadLetter(ctx, sid, cid, request)
	if err != nil {
		return refuse(s.operationRefusal(err, req.Subject(), request.RequestID))
	}
	s.refused.Inc()
	return listenerwire.CatchupDeadLetterAnswer{RequestID: request.RequestID, Result: &listenerwire.CatchupRecordResult{RecordSeq: seq}}, true
}

// deadLetter records that context cid of session sid refused the copy request names, with the
// request's reason, and tells the copy's sender, and answers the sequence of the record: the copy
// as the service read it (refusedCopy) makes the record, stored once (storeDeadLetter); a copy
// whose body names a sender gets a notice on that sender's direct subject, under the copy's
// origin project or the project-less token, published under the stored record's nonce
// (publishNotice) once the record is durable. A nonce another message took first makes a new
// record with a new nonce, which the notice is published under, and is counted. So the answer
// comes only once the record is durable and the sender holds its notice.
func (s *Service) deadLetter(ctx context.Context, sid, cid string, request listenerwire.CatchupDeadLetterRequest) (uint64, error) {
	refused, err := s.refusedCopy(ctx, sid, cid, request.RequestID, request.MailboxSeq)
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
		record.NoticeSubject = contracts.AgentSubject(cmp.Or(refused.copy.OriginProject, contracts.NoProject), refused.sender)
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
		held, err := s.publishNotice(ctx, stored.record, refused.eventID)
		if err != nil {
			return 0, err
		}
		if held {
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
	// eventID is that envelope's event id.
	sender  string
	eventID string
}

// A predecessor copy is authorized from the current chain and sent_through rather than from a
// mailbox subject supplied by the caller.
func (s *Service) refusedCopy(ctx context.Context, sid, cid, requestID string, seq uint64) (refusedCopy, error) {
	pair, err := s.captureTail(ctx, s.store)
	if err != nil {
		return refusedCopy{}, err
	}
	notFound := refusedWith(listenerwire.CatchupRefusalCopyNotFound)
	msg, err := s.store.MessageAt(ctx, native.MailboxStream, seq)
	if errors.Is(err, bus.ErrNoMessage) {
		// "No message" proves no absence. The stream's first sequence, read after the miss, does
		// once it is above the copy's: a stale answer is never above the true one.
		status, err := s.store.StreamStatus(ctx, native.MailboxStream, "")
		if err != nil {
			return refusedCopy{}, fmt.Errorf("read the first sequence of %s after the copy at %d read as none: %w", native.MailboxStream, seq, err)
		}
		if status.FirstSequence > seq {
			return refusedCopy{}, notFound
		}
		return refusedCopy{}, fmt.Errorf("the copy at %d of %s read as none at or above its first sequence %d", seq, native.MailboxStream, status.FirstSequence)
	}
	if err != nil {
		return refusedCopy{}, fmt.Errorf("read the refused copy at %d of %s: %w", seq, native.MailboxStream, err)
	}
	if msg.Sequence != seq {
		return refusedCopy{}, notFound
	}
	frame, err := storedFrame(msg, pair.identity, requestID)
	if err != nil || frame.Mailbox != native.MailboxKindSession || frame.Item.Type != native.ItemTypeCopy || frame.Item.Copy == nil {
		return refusedCopy{}, notFound
	}
	if frame.MailboxSession != sid {
		chain, err := s.readChain(ctx, sid)
		if err != nil {
			return refusedCopy{}, err
		}
		index := slices.IndexFunc(chain, func(row ChainRow) bool { return row.Predecessor == frame.MailboxSession })
		if index < 0 || chain[index].State == PredecessorLive || !msg.Time.Before(chain[index].EffectiveEnd) {
			return refusedCopy{}, notFound
		}
		scope, err := s.scopeOf(ctx, sid, cid)
		if err != nil {
			return refusedCopy{}, err
		}
		in := &inheritance{sid: sid, cid: cid, identity: pair.identity, tail: pair.tail, requestID: requestID, scope: scope, conn: s.store}
		p, err := s.predecessorOf(ctx, in, chain[index])
		if err != nil {
			return refusedCopy{}, err
		}
		if seq > p.progress.value.SentThrough {
			return refusedCopy{}, notFound
		}
		eligible, err := s.inheritable(ctx, in, frame.MailboxSession, p.floors, frame)
		if err != nil {
			return refusedCopy{}, err
		}
		if !eligible {
			return refusedCopy{}, notFound
		}
	}
	refused := refusedCopy{identity: pair.identity, subject: msg.Subject, seq: seq, copy: *frame.Item.Copy}
	if sender := native.StatedSender(msg.Data); native.ValidNativeSessionID(sender) {
		refused.sender = sender
		var envelope listenerwire.Envelope
		if json.Unmarshal(msg.Data, &envelope) == nil {
			refused.eventID = envelope.EventID
		}
	}
	return refused, nil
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
// (bus.Client.PublishIfLastSubjectSequence). So a retried refusal reads the subject for its record
// before it stores, and stores none twice. A write that loses to a newer record of the subject
// decides again on what the subject then holds; one whose acknowledgement does not come within
// recordAttemptWait, or that fails otherwise, is resolved by the same read, which finds it by its
// digest where it landed, and whose conditional write the stream refuses should it land after.
// Each record this call stores counts once on the dead-lettered series: at its acknowledgement,
// or, for a write it could not confirm, when the read finds the very record it wrote stored after
// the sequence that write was conditional on.
func (s *Service) storeDeadLetter(ctx context.Context, subject string, record listenerwire.CatchupDeadLetterRecord, taken string) (storedDeadLetter, error) {
	// unconfirmed is the record of this call's last write whose acknowledgement did not come, and
	// unconfirmedAfter the last sequence that write was conditional on.
	var unconfirmed *listenerwire.CatchupDeadLetterRecord
	var unconfirmedAfter uint64
	for {
		found, last, err := s.deadLetterOf(ctx, subject, record)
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
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		seq, err := s.store.PublishIfLastSubjectSequence(attempt, bus.Stream, bus.SubjectWrite{Subject: subject, Data: data}, "", last)
		failedAtOnce := attempt.Err() == nil
		cancel()
		switch {
		case err == nil:
			s.deadLettered.Inc()
			return storedDeadLetter{record: fresh, seq: seq}, nil
		case errors.Is(err, bus.ErrWrongLastSequence):
			continue
		case ctx.Err() != nil:
			return storedDeadLetter{}, ctx.Err()
		}
		unconfirmed, unconfirmedAfter = &fresh, last
		s.logger.Info("catch-up reads back a dead letter whose store it could not confirm", "subject", subject, "error", err)
		if failedAtOnce {
			waitOut(ctx, retryPause)
		}
	}
}

// deadLetterOf reads subject's messages forward at the leader of ENVOY_NOTIFICATIONS, one read for
// each, and answers the newest dead letter that names record's refused copy (its publication
// digest), nil when none does, and the subject's last sequence, 0 when it holds no message, which
// a write of a new record is conditional on. A message that does not decode as a dead letter of
// record's context is logged and passed over: it names no refused copy of the context.
func (s *Service) deadLetterOf(ctx context.Context, subject string, record listenerwire.CatchupDeadLetterRecord) (*storedDeadLetter, uint64, error) {
	var found *storedDeadLetter
	var last uint64
	for next := uint64(1); ; {
		msg, err := s.store.NextBySubject(ctx, bus.Stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return found, last, nil
		}
		if err != nil {
			return nil, 0, fmt.Errorf("read the dead letters of %s from %d: %w", subject, next, err)
		}
		last, next = msg.Sequence, msg.Sequence+1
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

// publishNotice publishes the notice of record (noticeEnvelope) on record.NoticeSubject, an
// ordinary stored publish of an envelope on ENVOY_NOTIFICATIONS (bus.Client.Store) whose
// publication id, its Nats-Msg-Id, is record.NoticeNonce, the nonce the stored record holds, and
// reports whether the stream holds the notice. A publish whose acknowledgement does not come within
// noticeAttemptWait is sent again under the same nonce, so one that did land is answered as a
// duplicate. A duplicate answer is read, never taken as stored: the message at the sequence it
// names is the notice when it is on the notice's subject and names the same refused message
// (noticeAt); any other message took the nonce first, which reports false. A read that finds no
// message there, a refusal of the stream (streamRefused) and ctx's end are errors.
func (s *Service) publishNotice(ctx context.Context, record listenerwire.CatchupDeadLetterRecord, eventID string) (bool, error) {
	letter, err := noticeEnvelope(record, eventID, s.now())
	if err != nil {
		return false, err
	}
	for {
		attempt, cancel := context.WithTimeout(ctx, noticeAttemptWait)
		ack, err := s.store.Store(attempt, record.NoticeSubject, bus.PublicationID(record.NoticeNonce), letter)
		failedAtOnce := attempt.Err() == nil
		cancel()
		switch {
		case err == nil && !ack.Duplicate:
			return true, nil
		case err == nil:
			return s.noticeAt(ctx, ack.Sequence, letter)
		case ctx.Err() != nil:
			return false, fmt.Errorf("publish the dead letter's notice on %s: %w", record.NoticeSubject, ctx.Err())
		case streamRefused(err):
			return false, fmt.Errorf("publish the dead letter's notice on %s: %w", record.NoticeSubject, err)
		}
		s.logger.Info("catch-up sends a dead letter's notice again under its nonce: its store was not confirmed", "subject", record.NoticeSubject, "error", err)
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
// session and context and the copy's publication digest, whose event id is derived from that key,
// so every publish of it names one event. Its source_event_id names the refused message's
// envelope, eventID, or its digest where the copy names none; its payload is the record's
// listenerwire.CatchupDeadLetterNotice: the refused message's identity, its recipient and why, and
// no copy of its payload. issued_at is now, the service's clock at the publish.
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
	keyed := sha256.Sum256([]byte(key))
	letter := listenerwire.Envelope{
		EventID:        hex.EncodeToString(keyed[:16]),
		Source:         listenerwire.CatchupDeadLetterNoticeSource,
		SourceEventID:  cmp.Or(eventID, record.PublicationDigest),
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
