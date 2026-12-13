package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

// reportPublishAttempt tells the client's WithPublishAttempt callback, when it set one, of one
// publish attempt on subject. Each publish entry point calls it first and once; one that only hands
// its call to another entry point leaves it to that one, so the call is reported once. A nil
// client reports nothing, so an entry point answers one as it did (PublishTakesJetStream).
func (c *Client) reportPublishAttempt(subject string) {
	if c != nil && c.publishAttempt != nil {
		c.publishAttempt(subject)
	}
}

// Publish routes role lanes, their delivery-exception lanes and every notification topic that
// neither the deployed stream nor this build captures through core NATS (UsesCoreTransport, a
// topic other than a role lane judged again on a read of the deployed stream's subjects first
// where PublishTakesJetStream makes one); every notification the deployed stream captures, as the
// client judges it, retains JetStream durability. A topic this build stores never takes core NATS:
// while the deployed stream does not capture it, as a read of its subjects that started after the
// publish asked confirms, Publish sends nothing and returns ErrSubjectNotDeployed, so its caller
// reports the failure rather than a message nothing stored (undeployedOnFreshRead). Its signature
// is an interface method in cistore, outbox and webhook, so a caller that wants JetStream's
// duplicate verdict calls PublishReportingDuplicate instead, and one that has a deadline of its
// own calls PublishWithin.
func (c *Client) Publish(item contracts.Envelope) error {
	_, err := c.PublishReportingDuplicate(item)
	return err
}

// PublishWithin publishes as Publish does, bounded by the earlier of ctx's own deadline and
// publishBound rather than by publishBound alone, on the JetStream path (publishStoredEnvelope)
// and the core NATS path (PublishCoreContext) alike: the wait for a reconnect, the flush and the
// JetStream acknowledgement each end with that bound. A core publish and its flush take nats.go's
// connection lock before they wait on ctx, so a send made while a reconnect's handshake holds that
// lock waits for that attempt, up to the client's connect timeout (connectTimeout, 5 s), past that
// bound; readWithin lists such calls. The listener's HTTP handlers bound their publishes by their
// own ctx the same way, through PublishEachWithin (the webhook routes), PublishAckWithinKeptFor
// (the send route) and PublishAckOn (the publish route), and its wake reports through
// PublishStoredAck (publishWithinBudget in cmd/listener), so an attempt that cannot reach the bus
// ends inside the bound the report gave it, but for that wait.
func (c *Client) PublishWithin(ctx context.Context, item contracts.Envelope) error {
	_, err := c.PublishReportingDuplicateWithin(ctx, item)
	return err
}

// PublishReportingDuplicate publishes as Publish does and reports whether
// JetStream recognised the message as one the stream already holds. That is only
// ever possible for an envelope whose dedupe key names the upstream event
// (contracts.DedupeKeyNamesTheUpstreamEvent), the only one published under a
// MsgId, and only within the stream's duplicate window; a core-transport topic
// has no acknowledgement at all and always reports false.
//
// True means "the stream already held this MsgId", not "this call published
// nothing new": the reconnect retry (sendStored) republishes after a failure that
// may have landed, so the very publish that put the message on the subject can
// come back a duplicate. PublishAckWithin tells that case apart (StoredAck.Resent).
func (c *Client) PublishReportingDuplicate(item contracts.Envelope) (bool, error) {
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), context.Background(), publishBound)
	defer cancel()
	return c.PublishReportingDuplicateWithin(ctx, item)
}

// PublishReportingDuplicateWithin publishes as PublishReportingDuplicate does, reporting the same
// duplicate verdict over the same two transports, bounded by the earlier of ctx's own deadline and
// publishBound, as PublishWithin is. A topic the subjects the client holds leave uncaptured
// (UsesCoreTransport) is sent over core NATS once a read of them again within ctx agrees, and on
// those subjects wherever that read is not made (PublishTakesJetStream): inside
// streamSubjectsRereadGap of the last such read, while one is in flight and younger than its own
// bound (subjectsRereadWait), with no connection or no grant to read the stream, and for a role
// lane, which reads nothing. During a roll a topic only the
// newer build's subject captures, added since this client last read them, would otherwise go over
// core NATS from an older build's publish: the stream stores that copy too, but under no
// Nats-Msg-Id, so a repeat of an envelope that earns one is stored again, and with no
// acknowledgement, so a store the stream refuses (ErrStreamFull) goes unreported. A read that
// fails, or one ctx ends before, leaves the topic on core NATS as the subjects the client held
// judge it too: a direct publish in the roll window inside the gap or during an unanswered read
// goes over core NATS, stored, with no MsgId and no acknowledgement. A topic this build stores
// that the deployed stream does not capture is refused as PublishAckWithin refuses it
// (ErrSubjectNotDeployed). The verdict is PublishAckWithin's Duplicate, a resend's included.
func (c *Client) PublishReportingDuplicateWithin(ctx context.Context, item contracts.Envelope) (bool, error) {
	ack, err := c.PublishAckWithin(ctx, item)
	return ack.Duplicate, err
}

// StoredAck is the stream's acknowledgement of a stored publish (PublishStoredAck,
// PublishAckWithin, StoreMessage): the stream that stored the copy, the stream sequence of the copy
// the stream holds under the publish's message id, whether an earlier publish stored that copy, and
// whether the acknowledgement answers a resend. A duplicate's Sequence is that earlier copy's, which
// nats-server names in its answer, so a caller can read the copy the stream already holds
// (MessageAt, or NextStoredMessage at that sequence).
//
// Resent is a publish sent a second time after the connection closed under the first
// (sendStored). The first may have reached the stream before the close, so a Duplicate that comes
// with Resent may name the copy this very call stored: a caller that charges nothing for a repeat
// of an earlier message (cmd/listener's sender limit, and its keep of a role message) reads such a
// verdict as the call's own copy rather than as a repeat. cmd/listener's publishPastInProcess sets
// it for the same reason on the answer to a publish it made again after the stream refused, as
// still in process, a send of the same call that nothing had answered (ErrUnacknowledged).
// StoreMessage sends once, so it never sets it.
type StoredAck struct {
	Stream    string
	Sequence  uint64
	Duplicate bool
	Resent    bool
}

// PublishStoredAck publishes item to the notification stream on subject, under Nats-Msg-Id msgID,
// none when it is empty, with ctx as its bound as PublishWithin's is (the send's wait for nats.go's
// connection lock is not bounded by it), for a caller that names both the subject it is stored on
// and the stored message itself, and returns the stream's acknowledgement. It is how the listener
// keeps a role message it could not deliver: stored on that role's kept subject (KeptRoleSubject)
// while the envelope keeps its own topic field, so the holder that later takes the role is handed
// the message as its sender sent it. Every listener that keeps the same message writes it under one
// id (KeptMsgID), and the keep reads the acknowledgement to tell a new copy from one the stream
// already held, and which copy that is (cmd/listener/role_keep.go). publishJetStream publishes an
// envelope on its own topic, under the id it derives, through the same body
// (publishStoredEnvelope) but not through this function, so without its refusal: its caller,
// publishAckOn (reached from PublishAckOn and PublishAckWithinKeptFor), has judged that already.
//
// A duplicate is no error: it comes back Duplicate, with the sequence of the copy the stream
// holds, and Resent where it answers a resend. A subject this build stores (StreamCaptures) that
// the deployed stream does not capture, as a read of its subjects that started after this call
// confirms, is refused before anything is sent with an error wrapping ErrSubjectNotDeployed, from
// the judgement PublishAckOn, UndeployedRefusal and PublishRetained refuse by
// (undeployedOnFreshRead), which this function asks once, after checkSubject: a hub move's quiesce
// narrows a role's kept lane so, and the same publish made again is stored once the stream
// captures the subject again. A read that cannot be made refuses nothing, and the publish goes
// through JetStream. Its other refusals are checkSubject's and those of every stored publish
// (ErrTooLarge, ErrRefused, ErrPublishDenied, ErrStreamFull), and ErrDuplicateInProcess while a
// clustered stream is still storing an earlier publish under the same id. Any other subject is sent
// over JetStream, so it must be one the deployed stream captures, or nothing answers the publish. A
// failure after a send that nothing answered wraps ErrUnacknowledged, since the stream may hold the
// copy (sendStored).
func (c *Client) PublishStoredAck(ctx context.Context, subject string, item contracts.Envelope, msgID string) (StoredAck, error) {
	c.reportPublishAttempt(subject)
	return c.publishStoredAck(ctx, subject, item, msgID, nil)
}

// PublishStoredAckKeptFor publishes like PublishStoredAck and stores a positive keep time
// and the send's dedupe key in the keep headers, without changing the envelope.
func (c *Client) PublishStoredAckKeptFor(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (StoredAck, error) {
	c.reportPublishAttempt(subject)
	return c.publishStoredAck(ctx, subject, item, msgID, keep.header())
}

// publishStoredAck checks the stored subject and stream path before publishing the envelope,
// with the same refusal and acknowledgement for writes with or without a header. A client made
// WithoutStreamSubjects holds no deployed subjects to judge the subject by, so it refuses the
// publish before anything is sent (ErrNoStreamSubjects).
func (c *Client) publishStoredAck(ctx context.Context, subject string, item contracts.Envelope, msgID string, header nats.Header) (StoredAck, error) {
	if c.withoutStreamSubjects {
		return StoredAck{}, fmt.Errorf("%w: a stored publish on %s", ErrNoStreamSubjects, subject)
	}
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return StoredAck{}, subjectNotDeployed(subject)
	}
	return c.publishStoredEnvelope(ctx, subject, item, msgID, header)
}

// ErrNoStreamSubjects is the ErrRefused of a stored publish of an envelope (Store, PublishStoredAck,
// PublishStoredAs) on a client made WithoutStreamSubjects: such a client holds none of the
// deployed stream's subjects, which the publish is judged by, so nothing is sent, however often it
// is made.
var ErrNoStreamSubjects error = refusal("the client reads none of the deployed stream's subjects")

// publishStoredEnvelope is the body of a stored publish of an envelope once its subject has been
// checked (checkSubject) and its path decided: the envelope's encoding, the acknowledgement bound,
// the connect, the physical payload check (checkEnvelopePayload) and the send (sendStored). It
// reads no transport verdict of its own (publishPathOf): its two callers decide the path before
// it: publishStoredAck by its own refusal of a subject the deployed stream does not capture
// (undeployedOnFreshRead), and publishJetStream through its caller, publishAckOn (PublishAckOn and
// PublishAckWithinKeptFor).
//
// header holds the caller's keep headers (Keep.header), or nothing. header itself is not changed:
// the Nats-Msg-Id goes into a copy.
func (c *Client) publishStoredEnvelope(ctx context.Context, subject string, item contracts.Envelope, msgID string, header nats.Header) (StoredAck, error) {
	data, err := json.Marshal(item)
	if err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, publishBound)
	defer cancel()
	if err := c.ensureConnWithContext(ctx); err != nil {
		return StoredAck{}, err
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: header}
	if msgID != "" {
		msg.Header = maps.Clone(header)
		if msg.Header == nil {
			msg.Header = make(nats.Header, 1)
		}
		msg.Header.Set(nats.MsgIdHdr, msgID)
	}
	// The check reads the connection the connect found connected (Connection), not the flag its
	// events keep (ConnectedConn): that flag still reads down for a connection nats.go has
	// reconnected while the reconnect's event waits behind an earlier callback. The send's options
	// add no header, so the check weighs every header the send writes.
	if err := checkEnvelopePayload(ctx, c.Connection(), msg); err != nil {
		return StoredAck{}, err
	}
	return c.sendStored(ctx, msg)
}

// PublishStoredAs is PublishStoredAck for a caller that needs no acknowledgement: the listener's
// dead letter of a kept role copy it dropped, stored on the sender's agent subject
// (cmd/listener's endKeptCopyWithDeadLetter), which every listener that sends it publishes under
// one id, so the stream keeps one copy. A duplicate the stream drops counts as published, which is
// the ordinary case for such a letter rather than a fault. Its refusals are PublishStoredAck's,
// ErrSubjectNotDeployed among them.
func (c *Client) PublishStoredAs(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
	_, err := c.PublishStoredAck(ctx, subject, item, msgID)
	return err
}

// publishJetStream publishes item to the notification stream with ctx as its bound, and returns the
// stream's acknowledgement (StoredAck). Its one caller, publishAckOn (reached from PublishAckOn
// and PublishAckWithinKeptFor), has taken item's path from
// its own caller's judgement (PublishTakesJetStream) and refused a topic this build stores that
// the deployed stream does not capture (undeployedOnFreshRead), so this reads no verdict again: it
// checks the topic (checkSubject) and publishes through publishStoredEnvelope, the body
// PublishStoredAck runs after its own refusal. The MsgId,
// where the envelope earns one, is the dedupe key and the topic together, because one upstream
// event can be published on several topics under one key - a GitHub comment that mentions the
// trigger is published on its mention topic beside its comment topic - and each of those must be
// retained. The bound publishStoredEnvelope sets is the earlier of the caller's own deadline and
// publishBound, since WithTimeout keeps the parent's deadline when that is the earlier one;
// publishBound is what bounds a caller that passed none.
// The acknowledgement wait is still taken from publishAcknowledgementClock, the seam a test uses
// to expire that bound without spending it. The bound also covers the caller's wait when the
// publish is held by nats.go's connection lock (sendStored).
//
// A publish the server refuses under the connection's own publish permissions is answered
// ErrPublishDenied, as a publish window's sends are (window.acknowledged): a denied JetStream
// publish is acknowledged by nothing, so its caller would otherwise meet the acknowledgement
// wait's timeout, or a no-responders error, and never the denial. What names it is the violation
// the connection recorded under this very subject (deniedPublish), from the time this publish put
// the message on the wire on: a violation of another subject no longer stands in for this
// publish's, as it did while the connection's one last error was what the denial was read off, and
// one recorded before this send belongs to an earlier publish of the subject.
//
// A ctx that has already ended never puts the message on the wire here, and that protection is
// the dependency's rather than this repository's: the jetstream handle's PublishMsg under ctx is a
// request, and nats.go's requestWithContext returns ctx.Err() before it sends anything (nats.go
// v1.55.0, context.go), on each send (sendStored makes each one a single request,
// jetstream.WithRetryAttempts(0)) and on the reconnect retry below alike. That read comes after
// ensureConnWithContext has returned, so it also refuses a ctx cancelled as a reconnect wait ends.
// So the core path's own check (publishConfirmed's read of ctx) has no counterpart here, and it is
// not redundant with this one: a change that stopped sending under ctx, or a nats.go that stopped
// checking first, would reopen the case on this path silently.
// TestAPublishWithAnEndedContextSendsNothing pins it, so either change fails that test instead of
// reaching the wire. What a context that ends during the acknowledgement wait leaves is a message
// the stream may hold while the caller is answered failure; that is the acknowledgement's own
// ambiguity, which the MsgId's duplicate window absorbs for an envelope that earns one, and which
// the failure names (ErrUnacknowledged, sendStored).
func (c *Client) publishJetStream(ctx context.Context, item contracts.Envelope, header nats.Header) (StoredAck, error) {
	msgID := ""
	if contracts.DedupeKeyNamesTheUpstreamEvent(item) {
		msgID = ForwardMsgID(item.DedupeKey, item.Topic)
	}
	if err := checkSubject(item.Topic); err != nil {
		return StoredAck{}, err
	}
	return c.publishStoredEnvelope(ctx, item.Topic, item, msgID, header)
}

// ErrUnacknowledged is wrapped by the error of a stored publish that failed and may still have put
// its message in the stream: a send went out while its context was live and nothing answered it
// (sendUnanswered). The stream may hold the message, or store it yet from bytes still on their way
// to the server, so a caller that counts what it stored counts this one too (cmd/listener's sender
// limit). It wraps the failure itself, so every comparison the failure answered
// (context.DeadlineExceeded, nats.ErrConnectionClosed, nats.ErrDisconnected and the rest) still holds.
//
// A failure before anything was sent does not wrap it: a subject or an envelope refused before the
// send, a wait for a reconnect that ended before any send, and a context that had already ended,
// under which nats.go sends nothing (publishJetStream). Nor does a server's answer, a refusal (an
// *nats.APIError, ErrStreamFull, ErrDuplicateInProcess) or no stream answering the subject
// (nats.ErrNoStreamResponse), since the stream stored nothing, unless an earlier send of the same
// call went unanswered: then the resend is what the server refused (sendStored). A denied publish
// (ErrPublishDenied) never wraps it, since the grant that denied it denied every send of the call.
var ErrUnacknowledged = errors.New("the stream did not acknowledge the publish, so it may hold the message")

// sendUnanswered reports whether err, from a JetStream publish handed to nats.go under a live
// context, leaves the send unanswered rather than refused, so that it may have reached the stream.
// It is a positive list of what nats.go v1.55.0's publish request (the jetstream handle's
// PublishMsg, RequestMsgWithContext under it) returns once its request is out and no answer came:
// under its context, the context's own error when it ends during the
// acknowledgement wait, nats.ErrConnectionClosed when the connection closes with the request
// outstanding (clearPendingRequestCalls closes the reply's channel), and nats.ErrDisconnected
// when reconnect interrupts that request. nats.ErrTimeout is the same wait's end where a publish
// takes a timeout instead of a context. Two of the list also come back before a send,
// nats.ErrConnectionClosed from a connection that closed between the connect and the send and the
// context's error from one that ended in the instant before nats.go's own check, and they count all
// the same, since telling them apart would race the close and the deadline. Every other error is
// the server's answer or a refusal before the send.
func sendUnanswered(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, nats.ErrTimeout) || errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected)
}

// unacknowledged is err wrapped in ErrUnacknowledged when a send of the call may have stored the
// message (mayHold), and err as it is otherwise.
func unacknowledged(err error, mayHold bool) error {
	if !mayHold {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnacknowledged, err)
}

// sendStored publishes data to subject on the notification stream under options, once more if the
// connection had closed under it, and names a refusal as the ErrPublishDenied, ErrTooLarge,
// ErrStreamFull or ErrDuplicateInProcess it is. It is the one send of the stored path: its callers
// (publishStoredEnvelope, publishStoredRaw) bound ctx and connected first, and ctx bounds each send
// and its acknowledgement wait. It publishes through the client's jetstream handle
// (jetStreamHandle) and reads that handle's answers as the legacy context gave them
// (storedSendAnswer). Each send is made under ctx as the handle is to see it, with a deadline
// (clock.WithShownDeadline): the handle bounds a send whose context reports none by its own request
// wait on the wall clock, and a context a clocktest.Fake made keeps its deadline to itself, so ctx's
// own end is what ends the send. A send no stream takes
// (nats.ErrNoStreamResponse) is sent again while the notification stream is there, its subjects
// capture subject, and ctx lasts (sentAgainWhileNoStream, streamWillNotTake), as a stream whose
// leader has just taken the lead answers until the stream subscribes to its subjects. A stream
// whose subjects do not capture subject, as a hub move's quiesce narrows a role's kept lane, cannot
// take it, so it is sent once. On a stream-not-found answer to STREAM.INFO, which a lagging member
// holding the assignment can also give before building its local copy, streamWillNotTake reads the
// meta leader's $JS.API.STREAM.NAMES filtered by subject within the same run's read limit, reading
// the server's refusal as it arrives (refusedBy): if the stream is listed, the publish keeps being
// sent again; if it is absent, or the names read is refused, unanswered, or errors, it falls back
// to stop after one send. A publish no stream took fails with that answer, which stored nothing.
// Each send is one request (jetstream.WithRetryAttempts(0)), so every pause between two sends is the
// bus loop's, which stops before a send once ctx has ended: nats.go's own loop sends again with a
// ctx that ended in its pause and answers ctx's error (nats.go v1.55.0 jetstream/publish.go:280-293),
// which would read below as a send that may have stored the message.
//
// A send the server refuses under the connection's own publish permissions is answered
// ErrPublishDenied at once, as soon as the client records the refusal (recordPublishDenial), and
// not once the acknowledgement wait has run out: the server reports the refusal on the connection
// and never in the send's own answer, so each send runs on a goroutine of its own while this waits
// on its answer and on the refusal signal taken before it went out (refusalSignal), and reads the
// record when the signal fires (deniedPublish), as a window's send does (window.acknowledged). A
// refusal of another send leaves this one waiting. The send a refusal answered first ends with ctx,
// which every caller cancels as it returns, so its goroutine outlives the call only until nats.go
// reads that end; what it answers then is dropped. A refusal recorded only after the send's own
// error came back is read then (the record's read after the error), from the moment the first of
// the sends that led to that error began, since each of them was to subject. The goroutine costs
// about a microsecond against the round trip to the server every send makes. The send itself runs
// through Bounded on ctx, so its answer comes at ctx's end even when nats.go still needs its
// connection lock to remove the request's reply entry, and a send whose context ended before it
// began is not sent.
//
// A failure after a send that may have reached the stream wraps ErrUnacknowledged: ctx was live
// as the send was made, read just before it, and what came back was no answer (sendUnanswered).
// Once one send of the call is such a send, every failure after it wraps it too, the resend's and
// that of the reconnect before the resend, since the first send may have stored the message. A
// denied publish never wraps it. The resend's acknowledgement is Resent, since its Duplicate may
// name the copy the first send stored. The resend after a reconnect starts under the loop's own
// rule (nearEnd), read once the reconnect is done: not once ctx is canceled or within
// noStreamMargin of its deadline, when the call fails with the first send's answer instead.
func (c *Client) sendStored(ctx context.Context, msg *nats.Msg, options ...jetstream.PublishOpt) (StoredAck, error) {
	type answer struct {
		sent *nats.Msg
		ack  *jetstream.PubAck
		err  error
	}
	shown, _ := clock.WithShownDeadline(ctx) // the view arms nothing, so its function releases nothing
	once := append(slices.Clip(options), jetstream.WithRetryAttempts(0))
	resent := false
	// send makes one send, one request, and returns the moment it began, the message nats.go sent,
	// and the first of its own answer and the server's refusal of it (deniedPublish), which is an
	// ErrPublishDenied. The message is the send's own copy once nats.go has returned from the send
	// (Bounded answered), with the headers nats.go wrote into it, so a refusal names what nats.go
	// weighed (refused). It is nil when the refusal answered first or Bounded gave up on the send,
	// since nats.go can still be writing into the copy then: such a send's error is the denial or
	// ctx's, never the nats.ErrMaxPayload that refused reads the message for.
	send := func() (time.Time, *nats.Msg, *jetstream.PubAck, error) {
		_, js := c.jetStreamHandle()
		signal := c.refusalSignal()
		if !resent && c.beforeStoredSend != nil {
			c.beforeStoredSend(false)
		}
		// Each send gets a message of its own, as js.Publish makes one: nats.go writes the options'
		// headers into the message it is given, msg.Header is the caller's, and a send that a refusal
		// answered first, or that the bound gave up on, runs on after sendStored returns.
		out := &nats.Msg{Subject: msg.Subject, Data: msg.Data, Header: maps.Clone(msg.Header)}
		sentAt := time.Now()
		answered := make(chan answer, 1)
		go func() {
			ack, returned, err := Bounded(ctx, nil, func() (*jetstream.PubAck, error) {
				ack, err := js.PublishMsg(shown, out, once...)
				return ack, storedSendAnswer(err)
			})
			got := answer{ack: ack, err: err}
			if returned {
				got.sent = out
			}
			answered <- got
		}()
		for {
			select {
			case got := <-answered:
				return sentAt, got.sent, got.ack, got.err
			case <-signal:
				signal = c.refusalSignal()
				if denied := c.deniedPublish(msg.Subject, sentAt); denied != nil {
					return sentAt, nil, nil, denied
				}
			}
		}
	}
	willNotTake := func(ctx context.Context) bool {
		conn, js := c.jetStreamHandle()
		return streamWillNotTake(ctx, msg.Subject, c,
			func() ([]string, error) {
				return readStreamSubjects(ctx, c, conn, js)
			},
			func(readCtx context.Context) (bool, error) {
				return refusedBy(c, []string{jsAPI("STREAM.NAMES")}, func() (bool, error) {
					name, err := js.StreamNameBySubject(readCtx, msg.Subject)
					if err != nil {
						return false, err
					}
					return name == Stream, nil
				})
			},
		)
	}
	// live is whether ctx was live as the last send was made, read just before it.
	live := false
	// sentAgain is send, sent again while no stream takes the publish (sentAgainWhileNoStream), with
	// the moment its first send began and the message of its last send, whose answer it returns.
	sentAgain := func() (time.Time, *nats.Msg, *jetstream.PubAck, error) {
		var first time.Time
		var last *nats.Msg
		ack, err := sentAgainWhileNoStream(ctx, func() (*jetstream.PubAck, error) {
			live = ctx.Err() == nil
			sentAt, sent, ack, err := send()
			if first.IsZero() {
				first = sentAt
			}
			last = sent
			return ack, err
		}, willNotTake)
		return first, last, ack, err
	}
	sentAt, sent, ack, err := sentAgain()
	if errors.Is(err, ErrPublishDenied) {
		return StoredAck{}, err
	}
	mayHold := live && sendUnanswered(err)
	if err != nil && (errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrDisconnected)) {
		if errors.Is(err, nats.ErrConnectionClosed) && c.beforeStoredSend != nil {
			c.beforeStoredSend(true)
		}
		if err := c.ensureConnWithContext(ctx); err != nil {
			return StoredAck{}, unacknowledged(err, mayHold)
		}
		if !nearEnd(ctx) {
			resent = true
			sentAt, sent, ack, err = sentAgain()
			if errors.Is(err, ErrPublishDenied) {
				return StoredAck{}, err
			}
			mayHold = mayHold || live && sendUnanswered(err)
		}
	}
	if err != nil {
		if denied := c.deniedPublish(msg.Subject, sentAt); denied != nil {
			return StoredAck{}, denied
		}
		return StoredAck{}, unacknowledged(storedRefusal(c.refused(err, sent)), mayHold)
	}
	return StoredAck{Stream: ack.Stream, Sequence: ack.Sequence, Duplicate: ack.Duplicate, Resent: resent}, nil
}

// ErrCursorMoved is wrapped by the error of a PublishCursorAt the stream refused because its
// subject's last sequence was no longer the one the caller read: another writer advanced the
// cursor in between, and this write stored nothing. It is the one failure of that call which says
// the caller lost a race rather than that the bus is unwell, so a caller reads the cursor again
// and decides, where it retries any other failure.
var ErrCursorMoved = errors.New("the cursor moved under this write")

// PublishCursorAt publishes the raw bytes data to the notification stream on subject - bytes of
// the caller's own, not an envelope - only while the stream's last sequence on subject is
// expected, and returns the sequence the stream stored them at. expected is the sequence of the
// message the caller read on subject, and 0 when it read none, which stores only while the stream
// holds nothing there (jetstream.WithExpectLastSequencePerSubject).
//
// It is what the listener's per-role drain cursor is written with. Two listeners draining one role
// at once each read the cursor and write the one after it, and only the first of them may land:
// the second would otherwise move the cursor back over a kept message the first had already
// forwarded, or forward one twice. The loser's error wraps ErrCursorMoved and stored nothing.
// Every other failure keeps the error the publish path reports: ErrPublishDenied for a write the
// connection's user may not make, ErrTooLarge for a subject or body past the server's bounds,
// ErrStreamFull while the stream holds its byte limit, and ctx's error when ctx ends first, which
// wraps ErrUnacknowledged once the write went out, since the stream may then hold it (sendStored).
// A write whose first send went unanswered and whose resend the stream refused for the cursor's
// sequence wraps ErrUnacknowledged too, not ErrCursorMoved: the first send may have stored it and
// moved the cursor itself, so the caller reads the cursor back to tell (cursorMoved).
func (c *Client) PublishCursorAt(ctx context.Context, subject string, data []byte, expected uint64) (uint64, error) {
	c.reportPublishAttempt(subject)
	ack, err := c.publishStoredRaw(ctx, subject, data, jetstream.WithExpectLastSequencePerSubject(expected))
	if err != nil {
		return 0, cursorMoved(err)
	}
	return ack.Sequence, nil
}

// PublishRetained publishes data, bytes of the caller's own rather than an envelope, to subject on
// the notification stream within ctx's bound as PublishCursorAt's, and returns the stream's
// acknowledgement, as PublishStoredAck does for an envelope. subject must be one this build stores
// (StreamCaptures), and any other is refused here before anything is sent, whatever the deployed
// stream captures: this check reads only the subjects this build compiles, and JetStream answers a
// publish to a subject no stream captures only with "no responders", or not at all. A subject this
// build stores that the deployed stream does not capture, as a read of its subjects that started
// after this call confirms, is refused before anything is sent with an error wrapping
// ErrSubjectNotDeployed, from the judgement PublishAckWithin refuses an envelope's topic by
// (undeployedOnFreshRead): a hub move's quiesce narrows the stream so, and the same publish made
// again is stored once the stream captures the subject again. A read that cannot be made refuses
// nothing, and the publish goes through JetStream. A msgID that is not empty is the publish's
// Nats-Msg-Id, so the stream keeps one copy of every publish under it within its duplicate window,
// and a publish under one it already holds comes back Duplicate, with the sequence of that copy,
// and Resent where it answers a resend. The listener hands a stopped Legion agent's message to its
// daemon this way
// (cmd/listener/legion_handoff.go), under a MsgId every listener derives alike, so the copies two
// listeners publish for one bus message collapse. Its other refusals are checkSubject's
// (ErrTooLarge, ErrInvalidSubject) and sendStored's: ErrPublishDenied, ErrTooLarge, ErrStreamFull,
// ErrDuplicateInProcess while a clustered stream is still storing an earlier publish under the
// same id, and ctx's error when ctx ends first; a failure after a send nothing answered wraps
// ErrUnacknowledged, since the stream may hold the copy.
func (c *Client) PublishRetained(ctx context.Context, subject string, data []byte, msgID string) (StoredAck, error) {
	c.reportPublishAttempt(subject)
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	if !StreamCaptures(subject) {
		return StoredAck{}, fmt.Errorf("the notification stream does not capture %q", subject)
	}
	if c.undeployedOnFreshRead(ctx, c.AskDeployedSubjects(), subject) {
		return StoredAck{}, subjectNotDeployed(subject)
	}
	var id jetstream.PublishOpt
	if msgID != "" {
		id = jetstream.WithMsgID(msgID)
	}
	return c.publishStoredRaw(ctx, subject, data, id)
}

// publishStoredRaw publishes the raw bytes data to the notification stream on subject - bytes of
// the caller's own rather than an envelope - under extra, one publish option, or none when extra
// is nil, and returns the server's acknowledgement.
// It is the body of every raw write of the stored path: the subject check, the acknowledgement
// bound, the connect and the send (sendStored). Its callers name their own failures, since what
// a refusal means is theirs: PublishCursorAt and Client.WriteTakeoverRecordAt, which write under a
// precondition and read a lost one by preconditionLost; Client.WriteTakeoverRecord, which writes
// only while its subject holds nothing and reads the subject back after a resend's refusal, to
// tell its own claim's record from another's; Client.WriteHandoverRecord, which writes only while
// its subject holds nothing and reads any refusal of that as the record being there already; and
// SessionConsumers.recordResumeFloorAt, which writes a record whose one writer keeps no sequence
// to write against, so the newest write stands.
//
// extra is one option rather than a variadic list because each caller has exactly one or none,
// and PublishRetained's is nil when it names no id.
func (c *Client) publishStoredRaw(ctx context.Context, subject string, data []byte, extra jetstream.PublishOpt) (StoredAck, error) {
	if err := checkSubject(subject); err != nil {
		return StoredAck{}, err
	}
	ctx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, publishBound)
	defer cancel()
	if err := c.ensureConnWithContext(ctx); err != nil {
		return StoredAck{}, err
	}
	// The caller can reuse data when this call returns, even if nats.go has not returned yet.
	if ctx.Done() != nil {
		data = bytes.Clone(data)
	}
	msg := &nats.Msg{Subject: subject, Data: data}
	if extra == nil {
		return c.sendStored(ctx, msg)
	}
	return c.sendStored(ctx, msg, extra)
}

// cursorMoved names a cursor write's lost precondition (preconditionLost) as the ErrCursorMoved it
// is, and returns any other error as it is.
func cursorMoved(err error) error {
	if preconditionLost(err) {
		return fmt.Errorf("%w: %w", ErrCursorMoved, err)
	}
	return err
}

// preconditionLost reports whether err is the server's refusal of a write whose expected last
// sequence per subject (jetstream.WithExpectLastSequencePerSubject) did not match, and so proof
// that the write stored nothing because another writer moved the subject. The refusal is either
// code JetStream answers a lost conditional write with (IsCASConflict): on a stream of more than
// one copy a write that meets another writer's write still being replicated is answered 10164, not
// 10071, and has lost all the same. A refusal that wraps ErrUnacknowledged is no such proof: it
// refused a resend after a send that went unanswered (sendStored), and that first send may have
// stored this write and moved the subject itself. It is the one test the two writes that name the
// sequence they read take a refusal by: PublishCursorAt (cursorMoved) and
// Client.WriteTakeoverRecordAt. Client.WriteTakeoverRecord, whose precondition is an empty subject,
// takes a refusal by the same rule: one that wraps no ErrUnacknowledged is another writer's record,
// and one that wraps it counts as stored only when a read of the subject finds this write's claim.
func preconditionLost(err error) bool {
	return IsCASConflict(err) && !errors.Is(err, ErrUnacknowledged)
}

// PublishCoreContext publishes item directly to subject under ctx, confirming the server accepted
// it (publishConfirmed), so a nil error means it did: a publish NATS denies (a permissions
// violation of a per-client grant), a flush that fails and a publish the server cannot be shown
// to have accepted all return an error. The subject can differ from item.Topic when an
// authoritative router forwards an envelope while retaining its original topic for the recipient.
//
// ctx is the publish's bound, so it is both what the wait for a reconnect ends with and the window
// publishConfirmed flushes and confirms within. A caller answering inside a deadline of its own
// (the listener's routes: a publish through PublishAckWithinKeptFor, PublishAckOn or
// PublishEachWithin) is held past it
// only by the publish's and the flush's waits for nats.go's connection lock, which they take
// before they wait on ctx: a publish made while a reconnect's handshake holds that lock waits for
// the attempt (readWithin lists such calls).
// The bound taken below is the earlier of ctx's own deadline and publishBound, since WithTimeout
// keeps the parent's deadline when that is the earlier one; publishBound is what bounds a caller
// that passed none.
//
// A ctx that has ended puts nothing on the wire: ensureConnWithContext returns its error rather
// than wait for a reconnect or dial one, and publishConfirmed refuses it immediately before the
// publish, which also catches a cancel that lands as a reconnect completes. A deadline arrives
// spent through publishHandler (cmd/listener/api.go), whose reads before the publish (the sender
// stamp's) share the route's deadline with it.
func (c *Client) PublishCoreContext(ctx context.Context, subject string, item contracts.Envelope) error {
	c.reportPublishAttempt(subject)
	return c.publishCore(ctx, subject, item)
}

// publishCore is PublishCoreContext's publish, for publishAckOn, whose own entry points have
// reported the attempt already.
func (c *Client) publishCore(ctx context.Context, subject string, item contracts.Envelope) error {
	if err := checkSubject(subject); err != nil {
		return err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	ctx, cancel := clock.WithShownTimeout(c.ownClock(), ctx, publishBound)
	defer cancel()
	if err := c.ensureConnWithContext(ctx); err != nil {
		return err
	}
	conn := c.Connection()
	msg := &nats.Msg{Subject: subject, Data: data}
	if err := checkEnvelopePayload(ctx, conn, msg); err != nil {
		return err
	}
	return c.publishConfirmed(ctx, conn, msg, conn.PublishMsg)
}

// ForwardMsgID is the Nats-Msg-Id of an envelope whose dedupe key is dedupeKey
// sent to subject: the key, a colon, the subject. A publish and a window's
// JetStream send stamp an envelope that earns a MsgId with it
// (publishJetStream, window.sendJetStream), so each topic one upstream event
// is published on keeps its own copy, and a forward passes it to
// StartRequestStoredWithin as the forward's Nats-Msg-Id. A stream that captures
// subject stores a forward sent again to the same subject once, within its
// duplicate window, and one sent to another subject again, as a message of its
// own there.
func ForwardMsgID(dedupeKey, subject string) string {
	return dedupeKey + ":" + subject
}

// KeptMsgID is the Nats-Msg-Id of the kept copy of a role message whose dedupe key is dedupeKey:
// its forward id on that role's kept subject (ForwardMsgID, KeptRoleSubject). Every
// listener of the deployment takes the same raw role publish on its own role-lane subscription,
// so each of them may find the role undeliverable and write a kept copy of that one message.
// Under one id the stream's duplicate window collapses those copies into the single stored copy
// the next holder of the role is handed.
func KeptMsgID(dedupeKey, role string) string {
	return ForwardMsgID(dedupeKey, KeptRoleSubject(role))
}

// ErrNoForwardMsgID is the ErrRefused of a forward sent with no Nats-Msg-Id. A forward's one
// lasting copy is the stored one, so the name the stream keeps it under is what holds it to one
// copy per message and recipient however often the forward is sent, and every caller has that
// name (ForwardMsgID). An unnamed forward is stored again by every attempt, so
// StartRequestStoredTo refuses it rather than send it, as a window's Request does
// (RequestOptions.MsgID).
var ErrNoForwardMsgID error = refusal("a forward without a " + nats.MsgIdHdr)

// ErrForwardNotStored is returned by a forward's Wait when the stream's acknowledgement that it
// stored the forward did not arrive before the deadline, or came back as the stream's error: the
// forward's one lasting copy, which the holder's session consumer delivers, is missing. The
// forward does not count as delivered; the listener reports it delivery_failed.
var ErrForwardNotStored = errors.New("bus: the stream did not acknowledge storing the forward")

// StartRequestStoredTo publishes a forward of item to subject and returns once the server has it,
// leaving the wait for the stream's acknowledgement to the returned forward's Wait, so a caller
// can publish forwards in order on one goroutine and wait for each on another. The window,
// timeout, starts with this call. Every holder is reached this way: no session subscribes to its
// agent subject any more, so the forward's one lasting copy is the stored one, which the holder's
// session consumer delivers through the listener's relay, with acknowledgement and redelivery.
// A positive keep time adds the two keep headers so a later takeover can copy them.
//
// The forward carries msgID as its Nats-Msg-Id header, and an empty msgID is refused
// ErrNoForwardMsgID before anything is sent. A sender that forwards one
// envelope again under one MsgId until it is stored leaves the stream one copy per message and
// recipient, however many attempts it makes, and the stream acknowledges each repeat as a
// duplicate, which counts as stored. An error here is the publish's own, before any reply could
// arrive (a refused, denied or invalid forward, a connection that never came back within
// timeout); every returned forward must be waited for, which releases its reply subscription.
//
// This form, with its window as a duration on the machine's clock, stays for the tests of this
// package that call it; a caller that holds its own bound gives it to StartRequestStoredWithin.
func (c *Client) StartRequestStoredTo(subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep Keep) (*PendingForward, error) {
	c.reportPublishAttempt(subject)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	forward, err := c.startStoredForward(ctx, subject, item, msgID, keep)
	if err != nil {
		return nil, err
	}
	forward.deadline, _ = ctx.Deadline()
	return forward, nil
}

// StartRequestStoredWithin is StartRequestStoredTo with the forward's window given as ctx, the
// caller's own bound, rather than as a duration: the publish and its confirmation end when ctx
// does, and so does Wait's read of the stream's acknowledgement (NextMsgWithContext), on whichever
// clock made ctx. ctx must report a deadline: the publish's confirmation reads ctx.Deadline() and
// takes a context that reports none as a window already spent (publishConfirmed, windowSpent),
// so a context a fake made, which keeps its deadline to itself, is passed shown one
// (clock.WithShownDeadline). ctx must stay live until Wait returns.
func (c *Client) StartRequestStoredWithin(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (*PendingForward, error) {
	c.reportPublishAttempt(subject)
	forward, err := c.startStoredForward(ctx, subject, item, msgID, keep)
	if err != nil {
		return nil, err
	}
	forward.ctx = ctx
	return forward, nil
}

// startStoredForward is the publish both forms make, within ctx: the forward to subject under
// msgID, with its reply inbox subscribed first.
func (c *Client) startStoredForward(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep Keep) (*PendingForward, error) {
	if msgID == "" {
		return nil, fmt.Errorf("%w: to %q", ErrNoForwardMsgID, subject)
	}
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}
	if err := c.ensureConnWithContext(ctx); err != nil {
		return nil, err
	}
	conn := c.Connection()
	life := lifeOf(conn).current()
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	headers := keep.header()
	if headers == nil {
		headers = make(nats.Header, 1)
	}
	headers.Set(nats.MsgIdHdr, msgID)
	forward := &nats.Msg{
		Subject: subject,
		Reply:   inbox,
		Data:    data,
		Header:  headers,
	}
	err = c.publishConfirmed(ctx, conn, forward, conn.PublishMsg)
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		endReplies(replies, false)
		return nil, err
	}
	return &PendingForward{replies: replies, life: life, unconfirmed: err}, nil
}

// PendingForward is a forward StartRequestStoredTo or StartRequestStoredWithin published, whose
// replies Wait reads.
type PendingForward struct {
	// replies is the forward's reply inbox, which the stream answers on.
	replies *nats.Subscription
	// life is the life of the connection replies was subscribed in (connLife), which says where
	// Wait ends replies (endReplies).
	life <-chan struct{}
	// The forward's window: ctx, the caller's bound (StartRequestStoredWithin), or, where ctx is
	// nil, deadline on the machine's clock (StartRequestStoredTo).
	ctx      context.Context
	deadline time.Time
	// unconfirmed is publishConfirmed's error for a publish it could not confirm, which the
	// stream's acknowledgement may still overrule; nil when it confirmed the publish.
	unconfirmed error
}

// next reads the forward's next reply within its window. A window that ended is nats.ErrTimeout,
// as NextMsg reports it.
func (f *PendingForward) next() (*nats.Msg, error) {
	if f.ctx != nil {
		response, err := f.replies.NextMsgWithContext(f.ctx)
		if err != nil && f.ctx.Err() != nil {
			return nil, nats.ErrTimeout
		}
		return response, err
	}
	remaining := time.Until(f.deadline)
	if remaining <= 0 {
		return nil, nats.ErrTimeout
	}
	return f.replies.NextMsg(remaining)
}

// Wait reads the forward's replies until the stream has acknowledged storing it or its window
// ends, releases its reply subscription (endReplies), and returns the stream's acknowledgement:
// the sequence of the copy it holds under the forward's Nats-Msg-Id, and Duplicate where an
// earlier forward stored that copy. No acknowledgement within the window is ErrForwardNotStored,
// wrapping, when publishConfirmed could not confirm the publish, the reason for that. The stream's
// error answer, the server's no-responders answer (nothing captured the subject), and the stream's
// duplicate acknowledgement that names no sequence are each ErrForwardNotStored wrapping that
// answer. A clustered stream's refusal of a forward whose Nats-Msg-Id an earlier forward still has
// in process wraps ErrDuplicateInProcess too, since the same forward sent again once the earlier
// one is stored is acknowledged as its duplicate (cmd/listener's publishPastInProcess). The
// duplicate that names no sequence wraps ErrDuplicateWithoutSequence, which says the stream
// answered and no later reply comes, so a caller that answers for the forward can say so at once
// rather than wait out its window. Any other reply is not the stream's acknowledgement and is
// passed over.
//
// Wait unsubscribes on its caller's goroutine only for a reply it took while the connection was
// still in the life replies was subscribed in. Once nats.go reports the connection lost, a
// reconnect's handshake can hold nats.go's connection lock, which the unsubscribe waits for. So a
// reply taken then, also one that was waiting in the inbox, ends the inbox off that goroutine.
func (f *PendingForward) Wait() (StoredAck, error) {
	replied := false
	defer func() { endReplies(f.replies, replied && lifeCurrent(f.life)) }()
	for {
		response, err := f.next()
		if errors.Is(err, nats.ErrTimeout) {
			break
		}
		if err != nil {
			// The server's no-responders answer: nothing, not even a stream, took the forward.
			if errors.Is(err, nats.ErrNoResponders) {
				replied = true
				return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, err)
			}
			return StoredAck{}, err
		}
		ack, ok := readPublishAcknowledgement(response.Data)
		if !ok {
			// A stream's duplicate with sequence 0 names no copy (nats-server v2.10.29 sent one for
			// an id it had staged at 0; the 2.11 line answers that with the in-process error, and
			// later lines stage nothing): nothing says the forward is stored, and no later reply
			// comes. Any other reply that is no acknowledgement (readPublishAcknowledgement) is
			// passed over.
			if ack.Stream != "" && ack.Duplicate {
				replied = true
				return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, ErrDuplicateWithoutSequence)
			}
			continue
		}
		replied = true
		// The stream's error answer to the forward, which no later reply changes.
		if ack.Error != nil {
			return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, duplicateInProcess(ack.Error))
		}
		return StoredAck{Stream: ack.Stream, Sequence: ack.Seq, Duplicate: ack.Duplicate}, nil
	}
	if f.unconfirmed != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrForwardNotStored, f.unconfirmed)
	}
	return StoredAck{}, ErrForwardNotStored
}

// ErrDuplicateWithoutSequence is wrapped by a forward's Wait when the stream answered it as a
// duplicate of a copy it named no sequence of, so no copy can be read back (PendingForward.Wait).
var ErrDuplicateWithoutSequence = errors.New("the stream acknowledged a duplicate with no sequence")

// publishAcknowledgement is a stream's answer to a publish it captured: the stream, the sequence
// it stored the message at (a duplicate's earlier sequence) and whether it was a duplicate, or its
// error.
type publishAcknowledgement struct {
	Stream    string         `json:"stream"`
	Seq       uint64         `json:"seq"`
	Duplicate bool           `json:"duplicate"`
	Error     *nats.APIError `json:"error"`
}

// readPublishAcknowledgement reads data as a stream's publish acknowledgement, reporting false for
// any other reply: one that is not JSON, or JSON naming neither a stored sequence nor an error.
func readPublishAcknowledgement(data []byte) (publishAcknowledgement, bool) {
	var ack publishAcknowledgement
	if json.Unmarshal(data, &ack) != nil {
		return publishAcknowledgement{}, false
	}
	return ack, ack.Error != nil || (ack.Stream != "" && ack.Seq > 0)
}
