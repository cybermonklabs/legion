//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// letterSender is the session every refused copy of these tests comes from: the copy's body is an
// envelope that names it as sender.session_id, and the copy's publication digest takes it.
const letterSender = "ses_deadletter_sender"

// letterReason is the reason every refusal of these tests gives.
const letterReason = "agent_input_refused"

// letterCopy stores in context ctx's mailbox of the rig's session a copy from letterSender, as
// fan-out copies a direct message to the session, whose body is an envelope that names that
// sender and carries payload; origin is its origin subject, the session's direct subject under
// catchuptest.CopyProject where empty. It returns the copy's mailbox sequence and its publication
// digest.
func (r *rig) letterCopy(ctx, origin, payload string) (uint64, string) {
	r.t.Helper()
	return r.letterCopyOf(ctx, origin, envelopeFrom(r.t, letterSender, payload))
}

// letterCopyOf is letterCopy with body as the copy's body.
func (r *rig) letterCopyOf(ctx, origin string, body []byte) (uint64, string) {
	r.t.Helper()
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{
		SessionID:     rigSession,
		ContextID:     ctx,
		OriginSubject: origin,
		Sender:        letterSender,
		Data:          body,
	})
	stream, err := r.js.Stream(testnats.Context(r.t), native.MailboxStream)
	if err != nil {
		r.t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	msg, err := stream.GetMsg(testnats.Context(r.t), seq)
	if err != nil {
		r.t.Fatalf("read the copy at %d: %v", seq, err)
	}
	return seq, msg.Header.Get(native.HeaderPublicationDigest)
}

// envelopeFrom is the body of a message sender sent to the rig's session, carrying payload: an
// envelope that names sender as sender.session_id.
func envelopeFrom(t *testing.T, sender, payload string) []byte {
	t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{
		EventID:        id.New(),
		Source:         "agent",
		SourceEventID:  id.New(),
		Topic:          contracts.AgentSubject(catchuptest.CopyProject, rigSession),
		DedupeKey:      id.New(),
		IssuedAt:       time.Now().UnixMilli(),
		PayloadSummary: "a message to the rig's session",
		Payload:        payload,
		TraceID:        id.New(),
		Sender:         &listenerwire.EnvelopeSender{SessionID: sender},
	})
	if err != nil {
		t.Fatalf("encode an envelope from %s: %v", sender, err)
	}
	return body
}

// stampOf is the stored time of the record at seq of ENVOY_MAILBOXES.
func stampOf(t *testing.T, js jetstream.JetStream, seq uint64) time.Time {
	t.Helper()
	stream, err := js.Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	msg, err := stream.GetMsg(testnats.Context(t), seq)
	if err != nil {
		t.Fatalf("read the record at %d of %s: %v", seq, native.MailboxStream, err)
	}
	return msg.Time
}

// refusal is a permanent refusal of the copy at mailboxSeq of ENVOY_MAILBOXES as the stream names
// itself now, under a fresh request id.
func (c *contextClient) refusal(mailboxSeq uint64) listenerwire.CatchupDeadLetterRequest {
	c.t.Helper()
	return listenerwire.CatchupDeadLetterRequest{RequestID: newRequestID(), MailboxStreamID: c.r.writer.MailboxIdentity(), MailboxSeq: mailboxSeq, StoredAt: stampOf(c.t, c.r.js, mailboxSeq), Reason: letterReason, Detail: "the test refuses it"}
}

// deadLetter sends request as the context's dead letter and returns its answer, which must name
// its request id.
func (c *contextClient) deadLetter(request listenerwire.CatchupDeadLetterRequest) listenerwire.CatchupDeadLetterAnswer {
	c.t.Helper()
	answer := ask[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(c.t, request))
	if answer.RequestID != request.RequestID {
		c.t.Fatalf("the dead letter %s was answered for request %s", request.RequestID, answer.RequestID)
	}
	return answer
}

// deadLettered sends request, fails the test unless it is answered a record's sequence, and
// returns that sequence.
func (c *contextClient) deadLettered(request listenerwire.CatchupDeadLetterRequest) uint64 {
	c.t.Helper()
	answer := c.deadLetter(request)
	return stored(c.t, "the dead letter of the copy at "+native.FormatSequence(request.MailboxSeq), answer.Result, answer.Refusal)
}

// deadLetterSubject is the context's dead-letter subject.
func (c *contextClient) deadLetterSubject() string {
	c.t.Helper()
	subject, err := native.DeadLetterSubject(c.sid, c.ctx)
	if err != nil {
		c.t.Fatalf("the dead-letter subject: %v", err)
	}
	return subject
}

// storedLetter is one message of a dead-letter subject: its sequence, its dead letter and its
// headers.
type storedLetter struct {
	seq    uint64
	record listenerwire.CatchupDeadLetterRecord
	header natsgo.Header
}

// deadLetters is every message of the context's dead-letter subject, in order, read at the
// stream's leader, each decoded as a dead letter.
func (c *contextClient) deadLetters() []storedLetter {
	c.t.Helper()
	var out []storedLetter
	for _, msg := range c.r.messagesOn(c.deadLetterSubject()) {
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](msg.Data)
		if err != nil {
			c.t.Fatalf("the message %d of %s is no dead letter: %v", msg.Sequence, msg.Subject, err)
		}
		out = append(out, storedLetter{seq: msg.Sequence, record: record, header: msg.Header})
	}
	return out
}

// lettersOf is each of letters that names the refused copy of digest.
func lettersOf(letters []storedLetter, digest string) []storedLetter {
	var out []storedLetter
	for _, letter := range letters {
		if letter.record.PublicationDigest == digest {
			out = append(out, letter)
		}
	}
	return out
}

// messagesOn is every message of ENVOY_NOTIFICATIONS on subject, in order, read at the stream's
// leader.
func (r *rig) messagesOn(subject string) []*jetstream.RawStreamMsg {
	r.t.Helper()
	var out []*jetstream.RawStreamMsg
	for next := uint64(1); ; {
		msg, err := catchup.NextBySubject(testnats.Context(r.t), r.js, bus.Stream, subject, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return out
		}
		if err != nil {
			r.t.Fatalf("read the messages of %s from %d: %v", subject, next, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

// notice is a dead letter's notice as a sender's notice lane holds it.
type notice struct {
	seq      uint64
	msgID    string
	envelope listenerwire.Envelope
	payload  listenerwire.CatchupDeadLetterNotice
	raw      []byte
}

// notices is every notice on subject, a sender's notice lane, under dedupe key key: each
// message there whose body is an envelope from Envoy under that key, whose payload must decode as
// a dead letter's notice.
func (r *rig) notices(subject, key string) []notice {
	r.t.Helper()
	var out []notice
	for _, msg := range r.messagesOn(subject) {
		var envelope listenerwire.Envelope
		if json.Unmarshal(msg.Data, &envelope) != nil || envelope.Source != listenerwire.CatchupDeadLetterNoticeSource || envelope.DedupeKey != key {
			continue
		}
		payload, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterNotice]([]byte(envelope.Payload))
		if err != nil {
			r.t.Fatalf("the notice at %d of %s carries a payload that is no dead letter's notice: %v", msg.Sequence, subject, err)
		}
		out = append(out, notice{seq: msg.Sequence, msgID: msg.Header.Get(jetstream.MsgIDHeader), envelope: envelope, payload: payload, raw: msg.Data})
	}
	return out
}

// letterKey is the dedupe key of the notice of the context's dead letter of digest.
func (c *contextClient) letterKey(digest string) string {
	c.t.Helper()
	key, err := listenerwire.CatchupDeadLetterDedupeKey(c.sid, c.ctx, digest)
	if err != nil {
		c.t.Fatalf("the dedupe key of a dead letter's notice: %v", err)
	}
	return key
}

// oneNotice fails the test unless subject is a subject of the notice lane and the one letter, a
// dead letter of the context, names, and holds exactly one notice of letter, published under
// catch-up's notice id of the nonce letter holds, notice.catchup.<nonce>, as its Nats-Msg-Id, an id
// the lanes' rule takes on that subject and refuses on the sender's broker wake lane, and with that
// nonce as its envelope's event_id; and returns the notice.
func (c *contextClient) oneNotice(what, subject string, letter storedLetter) notice {
	c.t.Helper()
	_, sender, onLane := native.ParseNoticeSubject(subject)
	if !onLane || letter.record.NoticeSubject != subject {
		c.t.Fatalf("%s: the dead letter at %d names the notice subject %q, want %s, a subject of the notice lane", what, letter.seq, letter.record.NoticeSubject, subject)
	}
	notices := c.r.notices(subject, c.letterKey(letter.record.PublicationDigest))
	if len(notices) != 1 {
		c.t.Fatalf("%s: the sender's notice lane %s holds %d notices of the dead letter at %d, want one", what, subject, len(notices), letter.seq)
	}
	want, err := native.NoticeCatchupMessageID(letter.record.NoticeNonce)
	if err != nil {
		c.t.Fatalf("%s: catch-up's notice id of the nonce the dead letter at %d holds: %v", what, letter.seq, err)
	}
	wake, err := native.BrokerWakeSubject(sender)
	if err != nil {
		c.t.Fatalf("%s: the broker wake lane of %s: %v", what, sender, err)
	}
	got := notices[0]
	if got.msgID != want {
		c.t.Errorf("%s: the notice at %d was published under the Nats-Msg-Id %q, want %q, catch-up's notice id of the nonce its stored record at %d holds", what, got.seq, got.msgID, want, letter.seq)
	}
	if !native.LaneMessageIDAllowed(subject, got.msgID) {
		c.t.Errorf("%s: the lanes' rule refuses the notice's Nats-Msg-Id %q on its subject %s, want it taken", what, got.msgID, subject)
	}
	if native.LaneMessageIDAllowed(wake, got.msgID) {
		c.t.Errorf("%s: the lanes' rule takes the notice's Nats-Msg-Id %q on the sender's broker wake lane %s, want it refused", what, got.msgID, wake)
	}
	if got.envelope.EventID != letter.record.NoticeNonce {
		c.t.Errorf("%s: the notice at %d carries the event_id %q, want the nonce %q its stored record at %d holds", what, got.seq, got.envelope.EventID, letter.record.NoticeNonce, letter.seq)
	}
	return got
}

// letterNotice is the notice lane of letterSender under catchuptest.CopyProject, where the notice
// of a copy of these tests goes.
var letterNotice = must(native.NoticeSubject(catchuptest.CopyProject, letterSender))

// A permanent refusal names its copy by its mailbox sequence alone, and the service builds the dead
// letter and its notice from the copy it reads: a body that names another sender, digest and
// origin in fields no request has changes neither. The dead letter, on the context's dead-letter
// subject with no Nats-Msg-Id, holds the copy's identity, its origin, the refusal's reason and the
// notice's subject and nonce; the notice reaches the sender's notice lane under the copy's origin
// project as an envelope from Envoy under the dead letter's dedupe key and the record's nonce,
// naming the refused message, its recipient and why, and no word of its payload. It is stored
// although a session first stored messages there under each id a writer that derives the notice's
// id from what it names would give it. A copy whose origin project is not the project its body was
// addressed under tells its sender under the origin project; a copy of a project-less direct
// message tells its sender on the sender's project-less notice lane; and a copy whose body names
// no sender is recorded with no notice.
func TestDeadLetterIntakeTellsTheSender(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	const payload = "the words of the refused message"
	seq, digest := r.letterCopy(c.ctx, "", payload)
	key := c.letterKey(digest)
	for _, taken := range []string{key, digest, rigSession + "." + c.ctx + "." + digest, letterNotice + "." + digest, "notice.catchup." + digest} {
		r.writer.NotificationUnderID(letterNotice, taken, []byte(`{"taken":"`+taken+`"}`))
	}
	request := c.refusal(seq)
	var body map[string]any
	if err := json.Unmarshal(encode(t, request), &body); err != nil {
		t.Fatalf("read the dead letter as an object: %v", err)
	}
	body["sender"], body["publication_digest"], body["origin_subject"] = "ses_forged_sender", strings.Repeat("0", 64), "notifications.team.forged"
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the dead letter naming another sender: %v", err)
	}
	answer := ask[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, raw)
	recordSeq := stored(t, "the dead letter", answer.Result, answer.Refusal)

	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].seq != recordSeq {
		t.Fatalf("the dead-letter subject holds %+v, want one record at the answered %d", letters, recordSeq)
	}
	letter := letters[0]
	if ids := letter.header.Values(jetstream.MsgIDHeader); len(ids) != 0 {
		t.Errorf("the dead letter carries the Nats-Msg-Id %v, want none", ids)
	}
	mailbox, err := native.SessionMailboxSubject(rigSession, c.ctx)
	if err != nil {
		t.Fatalf("the mailbox subject: %v", err)
	}
	want := listenerwire.CatchupDeadLetterRecord{
		RecipientSessionID: rigSession,
		RecipientContextID: c.ctx,
		MailboxStreamID:    r.writer.MailboxIdentity(),
		MailboxSubject:     mailbox,
		MailboxSeq:         seq,
		PublicationDigest:  digest,
		OriginSubject:      contracts.AgentSubject(catchuptest.CopyProject, rigSession),
		OriginProject:      catchuptest.CopyProject,
		Reason:             request.Reason,
		Detail:             request.Detail,
		NoticeSubject:      letterNotice,
		NoticeNonce:        letter.record.NoticeNonce,
	}
	if letter.record != want {
		t.Errorf("the dead letter is %+v, want %+v, built from the copy the service read", letter.record, want)
	}
	if len(letter.record.NoticeNonce) != 32 || strings.Trim(letter.record.NoticeNonce, "0123456789abcdef") != "" {
		t.Errorf("the dead letter holds the nonce %q, want 128 bits as 32 lowercase hexadecimal characters", letter.record.NoticeNonce)
	}

	got := c.oneNotice("the notice", letterNotice, letter)
	if got.envelope.Source != listenerwire.CatchupDeadLetterNoticeSource || got.envelope.Topic != letterNotice || got.envelope.SourceSession != "" || got.envelope.Validate() != nil {
		t.Errorf("the notice is the envelope %+v, want a valid one from %s on %s with no source_session", got.envelope, listenerwire.CatchupDeadLetterNoticeSource, letterNotice)
	}
	wantNotice := listenerwire.CatchupDeadLetterNotice{
		RecipientSessionID: rigSession,
		RecipientContextID: c.ctx,
		MailboxSubject:     mailbox,
		MailboxSeq:         seq,
		PublicationDigest:  digest,
		OriginSubject:      want.OriginSubject,
		Reason:             request.Reason,
		Detail:             request.Detail,
	}
	if got.payload != wantNotice {
		t.Errorf("the notice names %+v, want %+v", got.payload, wantNotice)
	}
	if strings.Contains(string(got.raw), payload) {
		t.Errorf("the notice %s copies the refused message's payload", got.raw)
	}

	// A copy of a message to the session's direct subject under another project than the one its
	// body's envelope names.
	underOrigin := must(native.NoticeSubject(otherProject, letterSender))
	seq, digest = r.letterCopy(c.ctx, contracts.AgentSubject(otherProject, rigSession), payload)
	c.deadLettered(c.refusal(seq))
	ofCopy := lettersOf(c.deadLetters(), digest)
	if len(ofCopy) != 1 || ofCopy[0].record.OriginProject != otherProject || ofCopy[0].record.NoticeSubject != underOrigin {
		t.Fatalf("the dead letters of the copy from %s are %+v, want one of origin project %s whose notice goes to %s", otherProject, ofCopy, otherProject, underOrigin)
	}
	c.oneNotice("the notice of the copy from another project", underOrigin, ofCopy[0])

	// A copy of a message to the session's project-less direct subject.
	projectless := must(native.NoticeSubject(contracts.NoProject, letterSender))
	seq, digest = r.letterCopy(c.ctx, contracts.AgentSubject(contracts.NoProject, rigSession), payload)
	c.deadLettered(c.refusal(seq))
	ofCopy = lettersOf(c.deadLetters(), digest)
	if len(ofCopy) != 1 || ofCopy[0].record.OriginProject != "" || ofCopy[0].record.NoticeSubject != projectless {
		t.Fatalf("the project-less copy's dead letters are %+v, want one of no origin project whose notice goes to %s", ofCopy, projectless)
	}
	c.oneNotice("the project-less copy's notice", projectless, ofCopy[0])

	// A sender field in a body that is no envelope does not name a sender for its digest.
	unsent := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx, Data: []byte(`{"no":"envelope","sender":{"session_id":"ses_deadletter_sender"}}`)})
	noSender := c.deadLettered(c.refusal(unsent))
	letters = c.deadLetters()
	if last := letters[len(letters)-1]; last.seq != noSender || last.record.MailboxSeq != unsent || last.record.NoticeSubject != "" || last.record.NoticeNonce != "" {
		t.Errorf("the dead letter of a copy that names no sender is %+v at %d, want one at %d with no notice subject or nonce", last.record, last.seq, noSender)
	}
}

// A message that the agent never opened ends as native.UnopenedReason, whose result is not known:
// its sender reads the words of the delivery design, "What the sender reads", with the time its dead
// letter was stored, and never that the message was refused. The same end sent again finds that
// record and adds no second notice, and the end counts as a stored dead letter and never as a
// refusal. A message a library refuses for good still counts as one, and its sender still reads so.
func TestAnUnopenedMessageTellsItsSenderThatTheResultIsNotKnown(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a message nobody opened")
	end := c.refusal(seq)
	end.Reason, end.Detail = native.UnopenedReason, ""
	recordSeq := c.deadLettered(end)
	end.RequestID = newRequestID()
	if again := c.deadLettered(end); again != recordSeq {
		t.Errorf("the end sent again was answered the record at %d, want the first at %d", again, recordSeq)
	}

	letters := lettersOf(c.deadLetters(), digest)
	if len(letters) != 1 || letters[0].seq != recordSeq || letters[0].record.Reason != native.UnopenedReason {
		t.Fatalf("the dead letters of the message are %+v, want one at %d of reason %s", letters, recordSeq, native.UnopenedReason)
	}
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	record, err := stream.GetMsg(testnats.Context(t), recordSeq)
	if err != nil {
		t.Fatalf("read the dead letter at %d: %v", recordSeq, err)
	}
	got := c.oneNotice("the notice of the unopened message", letterNotice, letters[0])
	want := "The agent had your message and did not confirm it. It is not known whether the agent acted on it. By " +
		record.Time.UTC().Format("2006-01-02T15:04:05Z") +
		" the agent had not opened it again, and it is not sent again by itself. The agent may still open it. Check what was done before you send it again."
	if got.envelope.PayloadSummary != want {
		t.Errorf("the sender reads %q, want %q", got.envelope.PayloadSummary, want)
	}
	if got.payload.Reason != native.UnopenedReason {
		t.Errorf("the notice names the reason %q, want %q", got.payload.Reason, native.UnopenedReason)
	}
	if refused, stored := counter(t, a.service, catchup.RefusedSeries), counter(t, a.service, catchup.DeadLetteredSeries); refused != 0 || stored != 1 {
		t.Errorf("after the end was sent twice, %s reads %d and %s %d, want 0 and 1", catchup.RefusedSeries, refused, catchup.DeadLetteredSeries, stored)
	}

	seq, digest = r.letterCopy(c.ctx, "", "a refused message")
	refusal := c.refusal(seq)
	c.deadLettered(refusal)
	refusedLetter := lettersOf(c.deadLetters(), digest)
	if len(refusedLetter) != 1 {
		t.Fatalf("the refused message has %d dead letters, want one", len(refusedLetter))
	}
	told := c.oneNotice("the notice of the refused message", letterNotice, refusedLetter[0])
	if want := "Session " + rigSession + " refused your message for good: " + refusal.Reason + "."; told.envelope.PayloadSummary != want {
		t.Errorf("the refused message's sender reads %q, want %q", told.envelope.PayloadSummary, want)
	}
	if refused, stored := counter(t, a.service, catchup.RefusedSeries), counter(t, a.service, catchup.DeadLetteredSeries); refused != 1 || stored != 2 {
		t.Errorf("after the refusal, %s reads %d and %s %d, want 1 and 2", catchup.RefusedSeries, refused, catchup.DeadLetteredSeries, stored)
	}

	// The notice of an end stays within the envelope's maximum: its words are shorter than a
	// refusal's of the longest session id and reason.
	longest, _ := longestNotice(t)
	longest.Reason = native.UnopenedReason
	longest.NoticeSubject = strings.Repeat("<", native.SubjectMaxBytes)
	envelope, err := catchup.NoticeEnvelope(longest, strings.Repeat("\x01", listenerwire.CatchupDeadLetterSourceEventIDMaxBytes), time.UnixMilli(native.JSONSequenceMax))
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(envelope); err != nil || len(raw) > listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes {
		t.Errorf("the largest notice of an unopened message encodes to %d bytes, %v; want at most %d", len(raw), err, listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes)
	}
}

// A dead letter whose mailbox sequence holds no data copy of the session is refused copy_not_found
// and stores nothing: a copy the stream no longer holds, its first sequence above it, a sequence
// that holds a marker of the context's mailbox, and one that holds a copy of another session's
// mailbox. The replica counts each.
func TestADeadLetterOfNoDataCopyOfTheSessionIsRefusedCopyNotFound(t *testing.T) {
	const otherSession = "ses_deadletter_other"
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	for _, row := range []struct {
		what    string
		request listenerwire.CatchupDeadLetterRequest
	}{
		{"a copy the stream no longer holds", c.purgedRefusal()},
		{"a marker", c.refusal(r.writer.Marker(rigSession, c.ctx, native.MarkerRegistration, "", ""))},
		{"another session's copy", c.refusal(r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: otherSession, ContextID: c.ctx, Data: envelopeFrom(t, letterSender, "for another session")}))},
	} {
		answer := c.deadLetter(row.request)
		refusedAs(t, "the dead letter of "+row.what, listenerwire.CatchupRefusalCopyNotFound, answer.Result, answer.Refusal)
	}
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Errorf("the refused dead letters left %+v on the dead-letter subject, want nothing", letters)
	}
	if notFound, bad := refusalCounts(t, a); notFound != 3 || bad != 0 {
		t.Errorf("the replica counts %d dead letters copy_not_found and %d bad_request, want 3 and 0", notFound, bad)
	}
}

// purgedRefusal stores a copy in the context's mailbox, builds its refusal from its stored identity
// and time, and purges ENVOY_MAILBOXES through it so the stream's first sequence is above it.
func (c *contextClient) purgedRefusal() listenerwire.CatchupDeadLetterRequest {
	c.t.Helper()
	r := c.r
	seq, _ := r.letterCopy(c.ctx, "", "a copy the stream no longer holds")
	request := c.refusal(seq)
	stream, err := r.js.Stream(testnats.Context(c.t), native.MailboxStream)
	if err != nil {
		c.t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	if err := stream.Purge(testnats.Context(c.t), jetstream.WithPurgeSequence(seq+1)); err != nil {
		c.t.Fatalf("purge %s through %d: %v", native.MailboxStream, seq, err)
	}
	return request
}

// A dead letter whose copy a read answers "no message" for is unavailable while the stream's first
// sequence, read after the miss, is at or below the copy's: "no message" proves no absence. The
// copy's read answers "no message" while the copy is there, and a sequence past the stream's tail
// misses too; each is answered unavailable and stores nothing. Once the read answers again the
// copy's dead letter is stored.
func TestADeadLetterWhoseCopyAnswersNoMessageIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, _ := r.letterCopy(c.ctx, "", "a refused message")
	past := c.refusal(seq)
	past.MailboxSeq = r.writer.MailboxTail() + 10
	var misses atomic.Int64
	restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == native.MailboxStream && read.Subject == "" && read.Seq == seq {
			misses.Add(1)
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	})
	t.Cleanup(restore)
	for _, row := range []struct {
		what    string
		request listenerwire.CatchupDeadLetterRequest
	}{
		{"the copy whose read answers no message", c.refusal(seq)},
		{"a sequence past the tail", past},
	} {
		answer := c.deadLetter(row.request)
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != 1000 {
			raw, _ := json.Marshal(answer)
			t.Errorf("the dead letter of %s was answered %s, want unavailable with a 1000 ms retry", row.what, raw)
		}
	}
	if misses.Load() == 0 {
		t.Fatalf("no read of the copy at %d was answered no message", seq)
	}
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Errorf("the unavailable dead letters left %+v on the dead-letter subject, want nothing", letters)
	}
	restore()
	c.deadLettered(c.refusal(seq))
}

// heldWrite holds the first write of a dead letter on the subject it is armed with, at the
// RecordWriting hook, until the test lets it go on, and counts the writes that reach the hook
// there; every write after the first passes at once.
type heldWrite struct {
	mu       sync.Mutex
	subject  string
	writes   int
	arrived  chan struct{}
	proceeds chan struct{}
}

// arm holds the next first write on subject, and returns the channel its arrival closes and the
// one that lets it go on.
func (h *heldWrite) arm(subject string) (arrived, proceed chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subject, h.writes, h.arrived, h.proceeds = subject, 0, make(chan struct{}), make(chan struct{})
	return h.arrived, h.proceeds
}

func (h *heldWrite) hook(ctx context.Context, subject string) {
	h.mu.Lock()
	if subject != h.subject {
		h.mu.Unlock()
		return
	}
	h.writes++
	first, arrived, proceed := h.writes == 1, h.arrived, h.proceeds
	h.mu.Unlock()
	if !first {
		return
	}
	close(arrived)
	select {
	case <-proceed:
	case <-ctx.Done():
	}
}

// count is how many writes on the armed subject reached the hook since it was armed.
func (h *heldWrite) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writes
}

// A dead-letter write that races a newer record of its subject decides again on it: while the
// service's write is held between its read of the subject and its write, a test-written dead
// letter of another refused copy lands there, so the conditional write is refused, and the
// service stores its record after the newer one. When the newer record is of the same refused
// copy, as another replica's write of the same refusal is, the service stores none of its own and
// answers that record, whose nonce the notice is published under.
func TestADeadLetterWriteThatRacesAnotherWriteOnItsSubjectRetriesOnTheNewerRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	held := &heldWrite{}
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: held.hook}})
	c := r.contextOf(1, rigSession, 0)
	subject := c.deadLetterSubject()
	mailbox, err := native.SessionMailboxSubject(rigSession, c.ctx)
	if err != nil {
		t.Fatalf("the mailbox subject: %v", err)
	}
	racer := func(seq uint64, digest, nonce string) listenerwire.CatchupDeadLetterRecord {
		return listenerwire.CatchupDeadLetterRecord{
			RecipientSessionID: rigSession,
			RecipientContextID: c.ctx,
			MailboxStreamID:    r.writer.MailboxIdentity(),
			MailboxSubject:     mailbox,
			MailboxSeq:         seq,
			PublicationDigest:  digest,
			OriginSubject:      contracts.AgentSubject(catchuptest.CopyProject, rigSession),
			OriginProject:      catchuptest.CopyProject,
			Reason:             letterReason,
			NoticeSubject:      letterNotice,
			NoticeNonce:        nonce,
		}
	}
	race := func(seq uint64, newer listenerwire.CatchupDeadLetterRecord) (uint64, uint64) {
		t.Helper()
		arrived, proceed := held.arm(subject)
		answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, c.refusal(seq)))
		testwait.Receive(t, "the dead letter to reach its write", arrived)
		newerSeq := r.writer.DeadLetterRecord(newer)
		close(proceed)
		got := testwait.Receive(t, "the dead letter's answer", answers)
		if got.err != nil {
			t.Fatalf("the dead letter's answer: %v", got.err)
		}
		return stored(t, "the dead letter that raced a newer record", got.answer.Result, got.answer.Refusal), newerSeq
	}

	seq, digest := r.letterCopy(c.ctx, "", "the refused message")
	otherSeq, otherDigest := r.letterCopy(c.ctx, "", "another refused message")
	recordSeq, newerSeq := race(seq, racer(otherSeq, otherDigest, id.New()))
	letters := c.deadLetters()
	if len(letters) != 2 || letters[0].seq != newerSeq || letters[1].seq != recordSeq || letters[1].record.PublicationDigest != digest || recordSeq <= newerSeq {
		t.Errorf("the dead-letter subject holds %+v, want the newer record at %d and then the service's of %s at the answered %d", letters, newerSeq, digest, recordSeq)
	}
	if n := held.count(); n < 2 {
		t.Errorf("the dead letter wrote %d times, want a retry after its first write was refused", n)
	}
	c.oneNotice("the notice of the dead letter that raced", letterNotice, letters[len(letters)-1])

	sameSeq, sameDigest := r.letterCopy(c.ctx, "", "a refused message another replica records first")
	sameRecordSeq, sameNewerSeq := race(sameSeq, racer(sameSeq, sameDigest, id.New()))
	same := lettersOf(c.deadLetters(), sameDigest)
	if len(same) != 1 || same[0].seq != sameNewerSeq || sameRecordSeq != sameNewerSeq {
		t.Errorf("the dead letters of the copy another replica recorded first are %+v, and the service answered %d; want that replica's record at %d alone", same, sameRecordSeq, sameNewerSeq)
	}
	if len(same) == 1 {
		c.oneNotice("the notice of the dead letter another replica recorded first", letterNotice, same[0])
	}
}

// A refusal sent again, as the library sends one whose answer it lost, through another replica,
// finds the dead letter the first stored and stores no second: both are answered the one record's
// sequence, and the sender holds one notice.
func TestARetriedRefusalStoresOneRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	r.start("b", 1, replicaConfig{})
	first := r.contextOf(0, rigSession, 0)
	again := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(first.ctx, "", "a refused message")
	firstSeq := first.deadLettered(first.refusal(seq))
	againSeq := again.deadLettered(again.refusal(seq))
	letters := first.deadLetters()
	if len(letters) != 1 || firstSeq != againSeq || letters[0].seq != firstSeq || letters[0].record.PublicationDigest != digest {
		t.Fatalf("the refusal and its retry were answered %d and %d, and the subject holds %+v; want one record answered to both", firstSeq, againSeq, letters)
	}
	first.oneNotice("the retried refusal's notice", letterNotice, letters[0])
}

// The service answers a dead letter only once its record is durable, and a refusal the library
// sends again after a replica is killed stores the record once. Killed before the store, while
// its write is held: the replica answers nothing while held, and the subject holds no record;
// the refusal sent again to the other replica stores one and is answered its sequence. Killed
// after the store, while the notice is held: the record is on the subject, and the refusal sent
// again to the other replica answers that record and publishes the notice under its nonce.
func TestDeadLetterIntakeAnswersOnlyAfterTheRecordIsDurable(t *testing.T) {
	rows := []struct {
		name string
		// hooks holds the killed replica at hold.
		hooks func(hold func(context.Context, string)) catchup.Hooks
		// durable is whether the record is stored before the kill.
		durable bool
	}{
		{"killed before the store", func(hold func(context.Context, string)) catchup.Hooks { return catchup.Hooks{RecordWriting: hold} }, false},
		{"killed after the store", func(hold func(context.Context, string)) catchup.Hooks { return catchup.Hooks{NoticePublishing: hold} }, true},
	}
	shared := newRig(t, rigConfig{})
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r := shared.on(t)
			arrived := make(chan struct{})
			var once sync.Once
			hold := func(ctx context.Context, subject string) {
				if !strings.HasPrefix(subject, native.DeadLetterPrefix) {
					return
				}
				once.Do(func() { close(arrived) })
				<-ctx.Done()
			}
			a := r.start("a", 0, replicaConfig{hooks: row.hooks(hold)})
			c := r.contextOf(0, rigSession, i)
			seq, digest := r.letterCopy(c.ctx, "", "a refused message")
			answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, c.refusal(seq)))
			testwait.Receive(t, "the dead letter to reach the point the replica is killed at", arrived)
			testwait.Quiet(t, "the held dead letter's answer", answers, time.Second,
				"the replica is held inside the dead letter, and only an answer it sent before reaching the hold arrives here")
			a.proxy.Cut()
			letters := c.deadLetters()
			if row.durable && (len(letters) != 1 || letters[0].record.PublicationDigest != digest) {
				t.Fatalf("the dead-letter subject holds %+v at the kill after the store, want the record of %s", letters, digest)
			}
			if !row.durable && len(letters) != 0 {
				t.Fatalf("the dead-letter subject holds %+v at the kill before the store, want nothing", letters)
			}
			r.start("b", 1, replicaConfig{})
			retry := r.contextOf(1, rigSession, i)
			recordSeq := retry.deadLettered(retry.refusal(seq))
			letters = c.deadLetters()
			if len(letters) != 1 || letters[0].seq != recordSeq || letters[0].record.PublicationDigest != digest {
				t.Fatalf("after the refusal was sent again the dead-letter subject holds %+v, want one record of %s at the answered %d", letters, digest, recordSeq)
			}
			c.oneNotice("the notice after the kill", letterNotice, letters[0])
		})
	}
}

// The sender holds one notice, under the nonce of the stored dead letter, however often its
// acknowledgement is lost: with the notice's acknowledgement dropped, the replica cannot confirm it
// and answers unavailable; the refusal sent again publishes under the stored record's nonce, which
// the stream answers as a duplicate of the notice. With the acknowledgement of that publish dropped
// too, the replica answers unavailable again, and once it is stopped and another replica started,
// the refusal sent again there takes the nonce from the stored record, not from the stopped
// replica's memory, and still leaves the sender one notice.
func TestTheSenderHoldsOneNoticeAfterDroppedAcknowledgementsAndARestart(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(0, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	// The dead letter is stored next, and its notice after it.
	noticeSeq := r.streamInfo(bus.Stream).State.LastSeq + 2
	unconfirmed := func(what string) {
		t.Helper()
		dropped := a.pinned.WithholdPublishAck(bus.Stream, noticeSeq)
		t.Cleanup(dropped.Release)
		answer := c.deadLetter(c.refusal(seq))
		select {
		case <-dropped.Held():
		default:
			t.Fatalf("%s: the acknowledgement of the notice at %d was not held back, so nothing was dropped", what, noticeSeq)
		}
		dropped.Release()
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
			raw, _ := json.Marshal(answer)
			t.Errorf("%s: the dead letter whose notice's acknowledgement was dropped was answered %s, want unavailable", what, raw)
		}
	}
	oneLetter := func(what string) storedLetter {
		t.Helper()
		letters := c.deadLetters()
		if len(letters) != 1 || letters[0].record.PublicationDigest != digest {
			t.Fatalf("%s: the dead-letter subject holds %+v, want one record of %s", what, letters, digest)
		}
		return letters[0]
	}

	unconfirmed("the first refusal")
	letter := oneLetter("after the dropped acknowledgement")
	if got := c.oneNotice("after the dropped acknowledgement", letterNotice, letter); got.seq != noticeSeq {
		t.Errorf("the notice is at %d, want %d", got.seq, noticeSeq)
	}
	if recordSeq := c.deadLettered(c.refusal(seq)); recordSeq != letter.seq {
		t.Errorf("the refusal sent again was answered %d, want the stored record's %d", recordSeq, letter.seq)
	}
	c.oneNotice("after the refusal was sent again", letterNotice, oneLetter("after the refusal was sent again"))

	unconfirmed("the refusal sent again with its acknowledgement dropped")
	stop, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := a.service.Stop(stop); err != nil {
		t.Fatalf("stop the replica: %v", err)
	}
	r.start("b", 1, replicaConfig{})
	restarted := r.contextOf(1, rigSession, 0)
	if recordSeq := restarted.deadLettered(restarted.refusal(seq)); recordSeq != letter.seq {
		t.Errorf("the refusal sent to the restarted service was answered %d, want the stored record's %d", recordSeq, letter.seq)
	}
	c.oneNotice("after the restart", letterNotice, oneLetter("after the restart"))
}

// A notice the stream stores again carries the stored record's nonce as its event_id, as its first
// publish does, so the sender's host takes the two as one event: ENVOY_NOTIFICATIONS is archived
// once the dead letter is durable, before its notice is sent, and the notice then lands under the
// record's nonce. A restore from that archive keeps the record and loses the notice, and with it
// the stream's record of its Nats-Msg-Id; the refusal sent again to a replica started after the
// restore answers the restored record, and the notice is stored again under the nonce read from it.
func TestANoticeStoredAgainAfterARestoreCarriesItsRecordsNonceAsItsEventID(t *testing.T) {
	r := newRig(t, rigConfig{})
	held := newNoticeHold()
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{NoticePublishing: held.hook}})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, c.refusal(seq)))
	testwait.Receive(t, "the dead letter's notice to come due", held.arrived)
	archive := notificationsArchive(t, r)
	close(held.proceeds)
	got := testwait.Receive(t, "the dead letter's answer", answers)
	if got.err != nil {
		t.Fatalf("the dead letter's answer: %v", got.err)
	}
	recordSeq := stored(t, "the dead letter", got.answer.Result, got.answer.Refusal)
	letters := lettersOf(c.deadLetters(), digest)
	if len(letters) != 1 || letters[0].seq != recordSeq {
		t.Fatalf("the dead letters of the copy are at %v, want one at the answered %d", letterSeqs(letters), recordSeq)
	}
	letter := letters[0]
	c.oneNotice("the notice's first publish", letterNotice, letter)

	stopReplica(t, a)
	restoreNotificationsFrom(t, r, archive, 1)
	if kept := r.notices(letterNotice, c.letterKey(digest)); len(kept) != 0 {
		t.Fatalf("the restore from the archive taken before the notice was sent left %d notices on %s, want none", len(kept), letterNotice)
	}
	r.start("b", 1, replicaConfig{})
	if again := c.deadLettered(c.refusal(seq)); again != letter.seq {
		t.Errorf("the refusal sent again after the restore was answered %d, want the restored record's %d", again, letter.seq)
	}
	c.oneNotice("the notice stored again after the restore", letterNotice, letter)
}

// A notice whose nonce another message took first is stored under a new record's nonce: before the
// notice's first publish, a session stores a message on another subject under catch-up's notice id
// of the nonce the dead letter holds, so the publish is answered as its duplicate; the service
// reads the sequence that answer names, finds another message, stores a new dead letter of the
// same copy with a new nonce, publishes the notice under it and counts the event. The sender holds
// one notice, under the new record's nonce, and the answer names the new record.
func TestANoticeNonceAnotherMessageTookIsReplacedByANewRecordAndNonce(t *testing.T) {
	r := newRig(t, rigConfig{})
	arrived := make(chan struct{})
	proceed := make(chan struct{})
	var once sync.Once
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{NoticePublishing: func(ctx context.Context, _ string) {
		first := false
		once.Do(func() { first = true })
		if !first {
			return
		}
		close(arrived)
		select {
		case <-proceed:
		case <-ctx.Done():
		}
	}}})
	c := r.contextOf(0, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, c.refusal(seq)))
	testwait.Receive(t, "the dead letter's notice to reach its first publish", arrived)
	letters := c.deadLetters()
	if len(letters) != 1 {
		t.Fatalf("the dead-letter subject holds %+v before the notice's first publish, want its record", letters)
	}
	taken := letters[0].record.NoticeNonce
	takenID := must(native.NoticeCatchupMessageID(taken))
	other := contracts.AgentSubject(catchuptest.CopyProject, rigSession)
	takenSeq := r.writer.NotificationUnderID(other, takenID, []byte(`{"took":"the notice's id"}`))
	close(proceed)
	got := testwait.Receive(t, "the dead letter's answer", answers)
	if got.err != nil {
		t.Fatalf("the dead letter's answer: %v", got.err)
	}
	recordSeq := stored(t, "the dead letter whose notice's nonce was taken", got.answer.Result, got.answer.Refusal)
	if notices := r.notices(letterNotice, c.letterKey(digest)); len(notices) != 1 {
		t.Errorf("the sender's notice lane %s holds %d notices of the refused copy after the session took the notice's id, want one", letterNotice, len(notices))
	}
	letters = lettersOf(c.deadLetters(), digest)
	if len(letters) != 2 || letters[1].seq != recordSeq || letters[1].record.NoticeNonce == taken || letters[1].record.NoticeNonce == "" {
		t.Fatalf("the dead letters of the copy are at %v and the answer names %d; want the first record and a new one, answered, under a nonce other than the taken %s", letterSeqs(letters), recordSeq, taken)
	}
	c.oneNotice("the notice published again under a new nonce", letterNotice, letters[1])
	if n := counter(t, a.service, "envoy_catchup_dead_letter_notice_nonce_taken_total"); n != 1 {
		t.Errorf("the service counted %d notices whose nonce was taken, want 1", n)
	}
	if held := r.messagesOn(other); len(held) == 0 || held[len(held)-1].Sequence != takenSeq || held[len(held)-1].Header.Get(jetstream.MsgIDHeader) != takenID {
		t.Errorf("the other subject %s holds %d messages, want the session's message under the taken id %s at %d", other, len(held), takenID, takenSeq)
	}
}

// "No message" from the read of the message a notice's duplicate answer names is no proof that
// another message took the nonce. A refusal sent again publishes its notice under the stored record's
// nonce, which the stream answers as a duplicate of the notice; while the read of the notice's
// sequence answers "no message", the dead letter answers unavailable and stores no second record,
// notice or count. Once the read answers again, the refusal sent again answers the one record.
func TestNoMessageOnANoticesDuplicateCheckIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(0, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	recordSeq := c.deadLettered(c.refusal(seq))
	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].seq != recordSeq {
		t.Fatalf("the dead-letter subject holds %+v, want the record answered at %d", letters, recordSeq)
	}
	notice := c.oneNotice("the first refusal's notice", letterNotice, letters[0])
	var misses atomic.Int64
	restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == bus.Stream && read.Subject == "" && read.Seq == notice.seq {
			misses.Add(1)
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	})
	t.Cleanup(restore)
	answer := c.deadLetter(c.refusal(seq))
	restore()
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
		raw, _ := json.Marshal(answer)
		t.Errorf("the refusal sent again, whose duplicate check read no message at %d, was answered %s, want unavailable", notice.seq, raw)
	}
	if misses.Load() == 0 {
		t.Fatalf("no read of the notice at %d was answered no message", notice.seq)
	}
	if again := lettersOf(c.deadLetters(), digest); len(again) != 1 {
		t.Errorf("the dead letters of the copy are at %v, want the first record alone", letterSeqs(again))
	}
	c.oneNotice("after the duplicate check read no message", letterNotice, letters[0])
	if n := counter(t, a.service, "envoy_catchup_dead_letter_notice_nonce_taken_total"); n != 0 {
		t.Errorf("the service counted %d notices whose nonce was taken, want none", n)
	}
	if again := c.deadLettered(c.refusal(seq)); again != recordSeq {
		t.Errorf("the refusal sent once the read answers again was answered %d, want the record at %d", again, recordSeq)
	}
	c.oneNotice("after the refusal was sent again", letterNotice, letters[0])
}

// letterSeqs is the sequence and the nonce of each of letters.
func letterSeqs(letters []storedLetter) []string {
	var out []string
	for _, letter := range letters {
		out = append(out, native.FormatSequence(letter.seq)+" under the nonce "+letter.record.NoticeNonce)
	}
	return out
}

// A dead letter's record and its notice are sent on the replica's pinned connection, the one that
// never reconnects, and on neither its answering nor its storage connection.
func TestDeadLettersAndNoticesGoOnThePinnedConnection(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, _ := r.letterCopy(c.ctx, "", "a refused message")
	c.deadLettered(c.refusal(seq))
	pinned, reconnecting := a.pinnedSubjects(t), a.subjects(t)
	for _, subject := range []string{c.deadLetterSubject(), letterNotice} {
		if !slices.Contains(pinned, subject) {
			t.Errorf("the replica published %v on its pinned connection, want %s among them", pinned, subject)
		}
		if slices.Contains(reconnecting, subject) {
			t.Errorf("the replica published on %s on its answering or storage connection, want it on the pinned one alone", subject)
		}
	}
}

// noticeHold holds the first notice that comes due, at the NoticePublishing hook, until the test
// lets it go on: the dead letter is durable there, and the notice not yet sent. Every later notice
// passes at once.
type noticeHold struct {
	once     sync.Once
	arrived  chan struct{}
	proceeds chan struct{}
}

func newNoticeHold() *noticeHold {
	return &noticeHold{arrived: make(chan struct{}), proceeds: make(chan struct{})}
}

func (h *noticeHold) hook(ctx context.Context, _ string) {
	first := false
	h.once.Do(func() { first = true })
	if !first {
		return
	}
	close(h.arrived)
	select {
	case <-h.proceeds:
	case <-ctx.Done():
	}
}

// A notice is conditional on its subject's last sequence: a message stored on the sender's subject
// once the dead letter is durable, before the notice is sent, is the sequence the stored notice
// names in Nats-Expected-Last-Subject-Sequence, and the sender's subject ends with one notice,
// under the stored record's nonce.
func TestANoticeLandsConditionalOnItsSubjectsLastSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	held := newNoticeHold()
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{NoticePublishing: held.hook}})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, c.refusal(seq)))
	testwait.Receive(t, "the dead letter's notice to come due", held.arrived)
	before := r.writer.Notification(letterNotice, []byte(`{"stored":"before the notice"}`))
	close(held.proceeds)
	got := testwait.Receive(t, "the dead letter's answer", answers)
	if got.err != nil {
		t.Fatalf("the dead letter's answer: %v", got.err)
	}
	recordSeq := stored(t, "the dead letter", got.answer.Result, got.answer.Refusal)
	letters := lettersOf(c.deadLetters(), digest)
	if len(letters) != 1 || letters[0].seq != recordSeq {
		t.Fatalf("the dead letters of the copy are at %v, want one at the answered %d", letterSeqs(letters), recordSeq)
	}
	landed := c.oneNotice("the notice after a message on its subject", letterNotice, letters[0])
	msg, err := catchup.NextBySubject(testnats.Context(t), r.js, bus.Stream, letterNotice, landed.seq)
	if err != nil || msg.Sequence != landed.seq {
		t.Fatalf("read the notice at %d: %v", landed.seq, err)
	}
	if expected := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); expected != strconv.FormatUint(before, 10) {
		t.Errorf("the notice at %d was stored with %s %q, want %d, the sequence of the message stored on %s before it", landed.seq, jetstream.ExpectedLastSubjSeqHeader, expected, before, letterNotice)
	}
}

// notificationsLimit is ENVOY_NOTIFICATIONS' byte limit in a test that holds it full: small, so a
// fill is quick, with room for what the rig stores there before the fill.
const notificationsLimit = 32 << 10

// limitedNotifications gives ENVOY_NOTIFICATIONS the byte limit notificationsLimit, past which it
// refuses a new message rather than drop a stored one, as the listener's stream does.
func limitedNotifications(store *topology.Store) {
	if store.Stream != nil && store.Stream.Name == bus.Stream {
		store.Stream.MaxBytes = notificationsLimit
		store.Stream.Discard = natsgo.DiscardNew
	}
}

// fillNotifications fills ENVOY_NOTIFICATIONS until it refuses every message no smaller than a
// one-byte fill message, each dead letter and notice among them (testnats.FillStream).
func (r *rig) fillNotifications() {
	r.t.Helper()
	legacy, err := r.operator.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("open the operator's JetStream: %v", err)
	}
	testnats.FillStream(r.t, legacy, bus.Stream, bustest.FillSubject)
}

// freeNotifications lifts ENVOY_NOTIFICATIONS' byte limit, so the stream stores what it refused.
func (r *rig) freeNotifications() {
	r.t.Helper()
	config := r.streamInfo(bus.Stream).Config
	config.MaxBytes = -1
	if _, err := r.js.UpdateStream(testnats.Context(r.t), config); err != nil {
		r.t.Fatalf("lift the byte limit of %s: %v", bus.Stream, err)
	}
}

// unavailableWithRetry fails t unless answer is unavailable with the retry interval of 1000 ms.
func unavailableWithRetry(t *testing.T, what string, answer listenerwire.CatchupDeadLetterAnswer) {
	t.Helper()
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != 1000 {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want unavailable with a 1000 ms retry", what, raw)
	}
}

// While ENVOY_NOTIFICATIONS is full a dead letter's record is refused and nothing is lost: the
// refusal is answered unavailable with its retry interval at once, before deadLetterOperationWait,
// and the dead-letter subject holds nothing; the refusal sent again once room frees stores the
// record once and its notice once, under the record's nonce.
func TestAFullStoreAnswersTheDeadLetterUnavailableAndItsRetryStoresItOnce(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedNotifications})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	r.fillNotifications()
	sent := time.Now()
	answer := c.deadLetter(c.refusal(seq))
	waited := time.Since(sent)
	unavailableWithRetry(t, "the dead letter at the full store", answer)
	if waited >= catchup.DeadLetterOperationWait {
		t.Errorf("the dead letter at the full store was answered after %v, want before deadLetterOperationWait's %v", waited, catchup.DeadLetterOperationWait)
	}
	if letters := c.deadLetters(); len(letters) != 0 {
		t.Fatalf("the refused dead letter left %v on the dead-letter subject, want nothing", letterSeqs(letters))
	}
	r.freeNotifications()
	recordSeq := c.deadLettered(c.refusal(seq))
	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].seq != recordSeq || letters[0].record.PublicationDigest != digest {
		t.Fatalf("after room freed the dead-letter subject holds %v, want one record of %s at the answered %d", letterSeqs(letters), digest, recordSeq)
	}
	c.oneNotice("the notice stored once room freed", letterNotice, letters[0])
}

// A notice whose record is stored waits while ENVOY_NOTIFICATIONS is full and is sent again under
// the record's nonce until it lands: the stream is filled once the dead letter is durable, before
// the notice's first send, and freed once the replica has sent the notice into it twice, within
// the request's wait. The notice that lands carries the nonce the stored record holds, and the
// request answers the record.
func TestANoticeHeldByAFullStoreLandsUnderItsRecordsNonce(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedNotifications})
	held := newNoticeHold()
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{NoticePublishing: held.hook}})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, c.refusal(seq)))
	testwait.Receive(t, "the dead letter's notice to come due", held.arrived)
	r.fillNotifications()
	before := a.count(t, letterNotice)
	close(held.proceeds)
	testwait.UntilBeforeAnswer(t, "the replica to send the notice into the full store twice", "the dead letter", answers, func() (int, bool) {
		sent := a.count(t, letterNotice) - before
		return sent, sent >= 2
	})
	r.freeNotifications()
	got := testwait.Receive(t, "the dead letter's answer", answers)
	if got.err != nil {
		t.Fatalf("the dead letter's answer: %v", got.err)
	}
	recordSeq := stored(t, "the dead letter whose notice the full store held", got.answer.Result, got.answer.Refusal)
	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].seq != recordSeq || letters[0].record.PublicationDigest != digest {
		t.Fatalf("the dead-letter subject holds %v, want one record of %s at the answered %d", letterSeqs(letters), digest, recordSeq)
	}
	c.oneNotice("the notice the full store held", letterNotice, letters[0])
}

// A notice whose record is stored outlives its request: the stream is filled once the dead letter
// is durable, before the notice's first send, and stays full past deadLetterOperationWait, so the
// request answers unavailable with its retry interval and leaves no channel among the sender's
// waiters. No refusal is sent again; the replica still sends the notice into the full store after
// that answer, and once room frees the sender's subject comes to hold one notice, under the stored
// record's nonce, beside the one record.
func TestANoticeHeldPastTheRequestsWaitLandsOnceWithNoRetry(t *testing.T) {
	r := newRig(t, rigConfig{store: limitedNotifications})
	held := newNoticeHold()
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{NoticePublishing: held.hook}})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	sent := time.Now()
	answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, c.refusal(seq)))
	testwait.Receive(t, "the dead letter's notice to come due", held.arrived)
	r.fillNotifications()
	close(held.proceeds)
	got := testwait.Receive(t, "the dead letter's answer", answers)
	waited := time.Since(sent)
	if got.err != nil {
		t.Fatalf("the dead letter's answer: %v", got.err)
	}
	unavailableWithRetry(t, "the dead letter whose notice the full store held", got.answer)
	if waited < catchup.DeadLetterOperationWait {
		t.Errorf("the dead letter was answered after %v, want once deadLetterOperationWait's %v had passed", waited, catchup.DeadLetterOperationWait)
	}
	if waiting := catchup.NoticeWaitersForTest(a.service); waiting != 0 {
		t.Fatalf("the request that ended before its notice landed left %d callers waiting on the notice's sender, want none", waiting)
	}
	answered := a.count(t, letterNotice)
	testwait.Span(t, time.Second, "a sender that outlives its request sends the notice into the full store again at retryPause's pace, several times within this span; nothing marks a sender that stopped")
	if after := a.count(t, letterNotice); after == answered {
		t.Fatalf("the replica sent the notice %d times by its answer and none in the second after it, want it sent again until it lands", answered)
	}
	r.freeNotifications()
	testwait.Until(t, "the sender's subject to hold the notice", func() (int, bool) {
		n := len(r.notices(letterNotice, c.letterKey(digest)))
		return n, n > 0
	})
	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].record.PublicationDigest != digest {
		t.Fatalf("the dead-letter subject holds %v, want the one record of %s", letterSeqs(letters), digest)
	}
	c.oneNotice("the notice that outlived its request", letterNotice, letters[0])
}

// While its replica's hub check refuses, a durable dead letter gets no answer or notice, even
// though the answering connection remains open. Its notice must wait for the check to pass, then
// land once under the stored record's nonce; the same refusal must answer that one record.
func TestANoticeIsNotSentWhileItsReplicasHubCheckRefuses(t *testing.T) {
	var refuse atomic.Bool
	r := newRig(t, rigConfig{})
	held := newNoticeHold()
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{NoticePublishing: held.hook}, hubGate: refusingHubGate(t, &refuse)})
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	request := c.refusal(seq)
	before := a.count(t, letterNotice)
	answers := askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, request))
	testwait.Receive(t, "the dead letter's notice to come due", held.arrived)
	original, err := catchup.PinnedForTest(a.service)
	if err != nil {
		t.Fatalf("the replica has no pinned client: %v", err)
	}
	refuse.Store(true)
	a.pinned.Cut()
	a.pinned.Restore()
	testwait.Until(t, "the hub check to refuse once the pinned connection is dialled again", func() (int, bool) {
		current, err := catchup.PinnedForTest(a.service)
		recorder := httptest.NewRecorder()
		a.service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return recorder.Code, err == nil && current != original && recorder.Code == http.StatusServiceUnavailable
	})
	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].record.PublicationDigest != digest {
		t.Fatalf("the dead-letter subject holds %v before the notice is released, want its one record of %s", letterSeqs(letters), digest)
	}
	letter := letters[0]
	close(held.proceeds)
	testwait.Quiet(t, "the dead letter's answer while its replica's hub check refuses", answers, 2*time.Second,
		"a notice sender that may publish publishes at once and again every retryPause; only the absence of an answer and a publish across this span shows that both wait")
	if sent := a.count(t, letterNotice) - before; sent != 0 {
		t.Errorf("the replica published the notice %d times while its hub check refuses, want none", sent)
	}
	if notices := r.notices(letterNotice, c.letterKey(digest)); len(notices) != 0 {
		t.Errorf("the sender's subject holds %d notices of a replica whose hub check refuses, want none", len(notices))
	}
	if letters := c.deadLetters(); len(letters) != 1 || letters[0].seq != letter.seq || letters[0].record != letter.record {
		t.Fatalf("the dead-letter subject holds %v while the hub check refuses, want its one unchanged record at %d", letterSeqs(letters), letter.seq)
	}
	passHub(t, a, &refuse)
	testwait.Until(t, "the sender's subject to hold the notice after the hub check passes", func() (int, bool) {
		n := len(r.notices(letterNotice, c.letterKey(digest)))
		return n, n > 0
	})
	c.oneNotice("the notice after the hub check passes", letterNotice, letter)
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, c.subject(listenerwire.CatchupVerbDeadLetter))
	if recordSeq := c.deadLettered(request); recordSeq != letter.seq {
		t.Errorf("the same refusal sent after the hub check passes was answered %d, want the stored record's %d", recordSeq, letter.seq)
	}
	if letters := c.deadLetters(); len(letters) != 1 || letters[0].seq != letter.seq || letters[0].record != letter.record {
		t.Fatalf("the dead-letter subject holds %v after the retry, want its one unchanged record at %d", letterSeqs(letters), letter.seq)
	}
	c.oneNotice("the notice after the refusal is sent again", letterNotice, letter)
}

// guardedReplica starts a replica whose guard reads go through seam.
func (r *rig) guardedReplica(seam *guardSeam) *replica {
	r.t.Helper()
	return r.start("a", 0, replicaConfig{hooks: catchup.Hooks{GuardWriting: seam.guardWriting, GuardReads: seam.api}})
}

// A notice whose subject stays unreadable outlives its request: every guard read of the sender's
// subject answers as a record the leader cannot read, the listing that lists it and the get that
// finds no message, past deadLetterOperationWait, so the request answers unavailable with its
// retry interval, and no refusal is sent again. Each attempt of the notice reads the subject
// through the guard and publishes nothing, the subject counts once on
// envoy_unreadable_subject_total for each such attempt, and the sender still sends after the
// answer; once the guard's reads answer as the leader does, the sender's subject comes to hold one
// notice, under the nonce of the one record.
func TestANoticeWhoseSubjectStaysUnreadablePastTheOperationWaitLandsOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	seam := &guardSeam{}
	a := r.guardedReplica(seam)
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	seam.hold(letterNotice)
	sent := time.Now()
	answer := c.deadLetter(c.refusal(seq))
	waited := time.Since(sent)
	if n := a.count(t, letterNotice); n != 0 {
		t.Fatalf("the replica published on %s %d times while its guard read the subject as unreadable, want none", letterNotice, n)
	}
	unavailableWithRetry(t, "the dead letter whose notice's subject stays unreadable", answer)
	if waited < catchup.DeadLetterOperationWait {
		t.Errorf("the dead letter was answered after %v, want once deadLetterOperationWait's %v had passed", waited, catchup.DeadLetterOperationWait)
	}
	_, answered := seam.readsOf("notice", letterNotice)
	testwait.Span(t, time.Second, "a sender that outlives its request makes a guarded attempt at retryPause's pace, several within this span; nothing marks a sender that stopped")
	if _, after := seam.readsOf("notice", letterNotice); after == answered {
		t.Fatalf("the notice made %d guarded attempts by its request's answer and none in the second after it, want it sent again until it lands", answered)
	}
	seam.release()
	testwait.Until(t, "the sender's subject to hold the notice", func() (int, bool) {
		n := len(r.notices(letterNotice, c.letterKey(digest)))
		return n, n > 0
	})
	letters := c.deadLetters()
	if len(letters) != 1 || letters[0].record.PublicationDigest != digest {
		t.Fatalf("the dead-letter subject holds %v, want the one record of %s", letterSeqs(letters), digest)
	}
	c.oneNotice("the notice whose subject stayed unreadable", letterNotice, letters[0])
	reads, guarded := seam.readsOf("notice", letterNotice)
	if counted, _ := unreadableSeries(t, a.service, bus.Stream); counted == 0 || counted != int64(guarded-1) || int64(len(reads)) < 4*counted {
		t.Errorf("the notice made %d guarded attempts with %d reads of its subject, and the replica counted %d unreadable, want one count after four reads for each attempt but the one that landed", guarded, len(reads), counted)
	}
}

// A notice whose guarded send is refused while the guard reads its subject as holding nothing is
// sent again: a message lands on the sender's subject as the guard first lists it, and both of the
// guard's listings, before the send and after its refusal, list nothing there, so the attempt ends
// knowing nothing of the subject. The next attempt reads the subject again, is sent conditional on
// that message's sequence under the record's nonce, and lands once.
func TestANoticeRefusedWhileItsGuardReadsItsSubjectAsEmptyIsSentAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	seam := &guardSeam{}
	a := r.guardedReplica(seam)
	c := r.contextOf(1, rigSession, 0)
	seq, digest := r.letterCopy(c.ctx, "", "a refused message")
	var landed uint64
	var landErr error
	seam.arm(letterNotice, guardStep{answer: notListedAnswer.answer, before: func() {
		landed, landErr = createOn(r, bus.Stream, letterNotice, []byte(`{"stored":"as the guard lists the subject"}`))
	}}, notListedAnswer)
	recordSeq := c.deadLettered(c.refusal(seq))
	if landErr != nil || landed == 0 {
		t.Fatalf("no message was stored on %s as the guard listed it: %v", letterNotice, landErr)
	}
	letters := lettersOf(c.deadLetters(), digest)
	if len(letters) != 1 || letters[0].seq != recordSeq {
		t.Fatalf("the dead letters of the copy are at %v, want one at the answered %d", letterSeqs(letters), recordSeq)
	}
	notice := c.oneNotice("the notice sent again", letterNotice, letters[0])
	msg, err := catchup.NextBySubject(testnats.Context(t), r.js, bus.Stream, letterNotice, notice.seq)
	if err != nil || msg.Sequence != notice.seq {
		t.Fatalf("read the notice at %d: %v", notice.seq, err)
	}
	if expected := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); expected != strconv.FormatUint(landed, 10) {
		t.Errorf("the notice at %d was stored with %s %q, want %d, the message that landed as the guard listed the subject", notice.seq, jetstream.ExpectedLastSubjSeqHeader, expected, landed)
	}
	if n := a.count(t, letterNotice); n != 2 {
		t.Errorf("the replica published on %s %d times, want the refused send and the one that landed", letterNotice, n)
	}
}

// longestNotice is a dead-letter record whose notice has every field but source_event_id at its
// longest: a recipient session id of native.NativeSessionIDMaxBytes, a context id and a digest of
// 64, a mailbox sequence at native.JSONSequenceMax, a reason of CatchupReasonMaxBytes, and an
// origin subject of native.SubjectMaxBytes and a detail of CatchupDetailMaxBytes with a `<`, which
// json.Marshal writes as a six-byte escape, at every byte. Its notice subject is under the notice
// lane, notifications.envoy.notice.<project>.<sid>, the only subject catch-up sends a notice on, of
// native.SubjectMaxBytes with a `<` at every byte of its last two tokens. shortfall is how many
// bytes its envelope, at issued_at native.JSONSequenceMax with a source_event_id of 256 control
// characters, falls short of CatchupDeadLetterNoticeEnvelopeMaxBytes, which counts a `<` at every
// byte of the notice subject.
func longestNotice(t *testing.T) (record listenerwire.CatchupDeadLetterRecord, shortfall int) {
	t.Helper()
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	ctx := strings.Repeat("c", 64)
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatal(err)
	}
	project := strings.Repeat("<", 10)
	unescaped := len(native.NoticePrefix+project+".") - len(project)
	return listenerwire.CatchupDeadLetterRecord{
		RecipientSessionID: sid,
		RecipientContextID: ctx,
		MailboxStreamID:    strings.Repeat("m", native.StreamIDMaxBytes),
		MailboxSubject:     mailbox,
		MailboxSeq:         native.JSONSequenceMax,
		PublicationDigest:  strings.Repeat("d", 64),
		OriginSubject:      strings.Repeat("<", native.SubjectMaxBytes),
		OriginProject:      "PROJECTKEY",
		Reason:             strings.Repeat("r", listenerwire.CatchupReasonMaxBytes),
		Detail:             strings.Repeat("<", listenerwire.CatchupDetailMaxBytes),
		NoticeSubject:      native.NoticePrefix + project + "." + strings.Repeat("<", native.SubjectMaxBytes-unescaped-len(project)),
		NoticeNonce:        strings.Repeat("f", 32),
	}, 5 * unescaped
}

// A notice names its refused copy's event_id as its source_event_id where that id is at most
// CatchupDeadLetterSourceEventIDMaxBytes of UTF-8, and the copy's publication digest where it is
// longer, so every legal notice fits its envelope's maximum: with every other field of the notice
// at its longest (longestNotice, at issued_at native.JSONSequenceMax), a copy whose event_id is 256
// bytes, one whose event_id is 256 control characters, each of which json.Marshal writes as a
// six-byte escape, and one whose event_id is 257 bytes each get a notice that lands, each under its
// own publication digest and nonce, the first two naming that id and the third the digest. Each
// notice is sent as the intake sends a stored record's notice (PublishNoticeForTest), not through
// the intake: the intake's recipient is the rig's session, and its notice subject names the copy's
// project key, which holds no `<`, so no copy the rig stores reaches those bounds.
// The copy's event_id is read by its exact key, as the envelope schema reads it, and the digest
// stands for one the notice cannot name. The rows that show this write each copy's body as JSON
// text and refuse it through the intake, which reads the copy: a body that names event_id " id ",
// one space at each end, and after it EVENT_ID "other", and one that names them in the other order,
// each get a notice naming " id ", spaces kept, which a decode that matches keys in any case reads
// as "other" in one of the two orders; one whose event_id is an escaped lone surrogate, which has no
// UTF-8 encoding, gets a notice naming the digest. One whose event_id is white space alone is no
// envelope, so it states no sender: its dead letter names no notice, and nobody gets one.
func TestANoticeNamesItsCopysEventIDOfUpTo256BytesAndTheDigestPastThem(t *testing.T) {
	r := newRig(t, rigConfig{})
	var issuedAt atomic.Int64
	a := r.start("a", 0, replicaConfig{now: func() time.Time {
		if ms := issuedAt.Load(); ms != 0 {
			return time.UnixMilli(ms)
		}
		return time.Now()
	}})
	longest, _ := longestNotice(t)
	limit := listenerwire.CatchupDeadLetterSourceEventIDMaxBytes
	for i, copied := range []struct{ what, eventID string }{
		{"256 bytes", strings.Repeat("e", limit)},
		{"256 control characters", strings.Repeat("\x01", limit)},
		{"257 bytes", strings.Repeat("e", limit+1)},
	} {
		record := longest
		record.PublicationDigest = strings.Repeat(string(rune('a'+i)), 64)
		record.NoticeNonce = id.New()
		issuedAt.Store(native.JSONSequenceMax)
		held, err := catchup.PublishNoticeForTest(testwait.Context(t), a.service, record, copied.eventID)
		issuedAt.Store(0)
		if err != nil || !held {
			t.Fatalf("the notice of the copy whose event_id is %s was answered %t, %v; want it sent and held", copied.what, held, err)
		}
		key, err := listenerwire.CatchupDeadLetterDedupeKey(record.RecipientSessionID, record.RecipientContextID, record.PublicationDigest)
		if err != nil {
			t.Fatal(err)
		}
		landed := r.notices(record.NoticeSubject, key)
		if want := must(native.NoticeCatchupMessageID(record.NoticeNonce)); len(landed) != 1 || landed[0].msgID != want {
			t.Fatalf("the notice of the copy whose event_id is %s landed as %d notices, want one under %s, catch-up's notice id of its record's nonce", copied.what, len(landed), want)
		}
		want := copied.eventID
		if len(copied.eventID) > limit {
			want = record.PublicationDigest
		}
		if got := landed[0].envelope.SourceEventID; got != want {
			t.Errorf("the notice of the copy whose event_id is %s names the source_event_id %q, want %q", copied.what, got, want)
		}
	}

	c := r.contextOf(1, rigSession, 0)
	letterOf := func(what, before, eventID, after string) (storedLetter, string) {
		t.Helper()
		body := `{` + before + `"event_id":` + eventID + `,"source":"agent","source_event_id":"e","topic":"` + contracts.AgentSubject(catchuptest.CopyProject, rigSession) +
			`","dedupe_key":"d","issued_at":1,"payload_summary":"a refused message","trace_id":"t","sender":{"session_id":"` + letterSender + `"}` + after + `}`
		seq, digest := r.letterCopyOf(c.ctx, "", []byte(body))
		c.deadLettered(c.refusal(seq))
		letters := lettersOf(c.deadLetters(), digest)
		if len(letters) != 1 {
			t.Fatalf("the copy whose event_id is %s has %d dead letters, want one", what, len(letters))
		}
		return letters[0], digest
	}
	for _, copied := range []struct {
		what   string
		before string
		// eventID is the body's event_id as JSON text, and after is the members that end the body.
		eventID, after string
		// named is the notice's source_event_id, empty for the copy's publication digest.
		named string
	}{
		{`" id " and after it an EVENT_ID "other"`, "", `" id "`, `,"EVENT_ID":"other"`, " id "},
		{`" id " after an EVENT_ID "other"`, `"EVENT_ID":"other",`, `" id "`, "", " id "},
		{"an escaped lone surrogate", "", `"\ud800"`, "", ""},
	} {
		letter, digest := letterOf(copied.what, copied.before, copied.eventID, copied.after)
		got := c.oneNotice("the notice of the copy whose event_id is "+copied.what, letterNotice, letter)
		if want := cmp.Or(copied.named, digest); got.envelope.SourceEventID != want {
			t.Errorf("the notice of the copy whose event_id is %s names the source_event_id %q, want %q", copied.what, got.envelope.SourceEventID, want)
		}
	}
	letter, digest := letterOf("white space alone", "", `" \t "`, "")
	if letter.record.NoticeSubject != "" || letter.record.NoticeNonce != "" {
		t.Errorf("the dead letter of the copy whose event_id is white space alone is %+v, want one with no notice subject or nonce", letter.record)
	}
	if notices := r.notices(letterNotice, c.letterKey(digest)); len(notices) != 0 {
		t.Errorf("the sender's notice lane holds %d notices of the copy whose event_id is white space alone, want none", len(notices))
	}
}

// A dead-letter record and a notice each one byte above its declared encoded maximum are refused
// before they are sent, and the replica publishes neither. The record has every field at its bound
// and one byte more of detail. The notice is the largest legal one, with a source_event_id of 256
// control characters, whose envelope encodes at CatchupDeadLetterNoticeEnvelopeMaxBytes, sent at a
// time whose issued_at is one digit longer than native.JSONSequenceMax. The same notice on a
// notice subject of native.SubjectMaxBytes, at issued_at native.JSONSequenceMax, passes
// the check and lands under that id: its envelope is within the 1,280 bytes that a maximum counting
// the id at 256 bytes would lose.
func TestADeadLetterOrNoticeAboveItsMaximumIsRefusedBeforeItIsSent(t *testing.T) {
	r := newRig(t, rigConfig{})
	var issuedAt atomic.Int64
	a := r.start("a", 0, replicaConfig{now: func() time.Time {
		if ms := issuedAt.Load(); ms != 0 {
			return time.UnixMilli(ms)
		}
		return time.Now()
	}})
	c := r.contextOf(1, rigSession, 0)
	longest, shortfall := longestNotice(t)
	quotes := strings.Repeat(`"`, native.SubjectMaxBytes)
	record := longest
	record.OriginSubject, record.NoticeSubject = quotes, quotes
	record.Detail = strings.Repeat(`"`, listenerwire.CatchupDetailMaxBytes) + "x"
	if seq, err := catchup.StoreDeadLetterForTest(testwait.Context(t), a.service, c.deadLetterSubject(), record); err == nil {
		t.Errorf("a dead-letter record one byte above CatchupDeadLetterRecordMaxBytes was stored at %d, want it refused", seq)
	}

	angles := strings.Repeat("<", native.SubjectMaxBytes)
	notice := longest
	notice.NoticeSubject = angles
	eventID := strings.Repeat("\x01", listenerwire.CatchupDeadLetterSourceEventIDMaxBytes)
	key, err := listenerwire.CatchupDeadLetterDedupeKey(longest.RecipientSessionID, longest.RecipientContextID, longest.PublicationDigest)
	if err != nil {
		t.Fatal(err)
	}
	issuedAt.Store(native.JSONSequenceMax)
	held, err := catchup.PublishNoticeForTest(testwait.Context(t), a.service, longest, eventID)
	issuedAt.Store(0)
	if err != nil || !held {
		t.Fatalf("the notice %d bytes short of CatchupDeadLetterNoticeEnvelopeMaxBytes was answered %t, %v; want it sent and held", shortfall, held, err)
	}
	if landed := r.notices(longest.NoticeSubject, key); len(landed) != 1 || landed[0].envelope.SourceEventID != eventID || len(landed[0].raw) != listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes-shortfall {
		t.Fatalf("the notice %d bytes short of CatchupDeadLetterNoticeEnvelopeMaxBytes landed as %d notices, want one of that size naming the 256 control characters", shortfall, len(landed))
	}
	largest, err := catchup.NoticeEnvelope(notice, eventID, time.UnixMilli(native.JSONSequenceMax))
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(largest); err != nil || len(raw) != listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes {
		t.Fatalf("the largest legal notice's envelope encodes to %d bytes, %v; want CatchupDeadLetterNoticeEnvelopeMaxBytes, %d", len(raw), err, listenerwire.CatchupDeadLetterNoticeEnvelopeMaxBytes)
	}
	sending, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	sent := make(chan error, 1)
	issuedAt.Store(1e16)
	go func() {
		_, err := catchup.PublishNoticeForTest(sending, a.service, notice, eventID)
		sent <- err
	}()
	var ended error
	testwait.Until(t, "the notice above its maximum to be refused or published", func() (string, bool) {
		select {
		case ended = <-sent:
			return fmt.Sprintf("refused: %v", ended), true
		default:
			n := a.count(t, angles)
			return fmt.Sprintf("published %d times", n), n > 0
		}
	})
	issuedAt.Store(0)
	if n := a.count(t, angles); n != 0 || ended == nil {
		t.Errorf("the notice one byte above CatchupDeadLetterNoticeEnvelopeMaxBytes was published %d times and ended with %v, want it refused before any send", n, ended)
	}
	if n := a.count(t, c.deadLetterSubject()); n != 0 {
		t.Errorf("the replica published on %s %d times, want the record above its maximum refused before it is sent", c.deadLetterSubject(), n)
	}
}
