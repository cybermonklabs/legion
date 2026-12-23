package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

// publishDeliveryWindow bounds a confirmed send through POST /v1/messages/publish, counted from the
// request's arrival on the route's clock (listenerDeps.clk, publishHandler), which a test may hold
// still: every read, forward and pause of the send happens inside it. It keeps the answer inside
// envoy-client's 5 s attempt, the Legion daemon's 10 s client and the listener's 10 s write
// timeout, and leaves room for two forwards of roleForwardTimeout, so a forward the stream did not
// acknowledge storing is made again.
const publishDeliveryWindow = 4 * time.Second

// publishRetryPause is the wait between one failed attempt of a confirmed send and the next, so a
// recipient whose connection is down is not sent a burst of forwards that reach nobody.
const publishRetryPause = 100 * time.Millisecond

// sendOutcome is how a confirmed send ended, or how its recipient did. An answer that carries a
// reason carries the outcome's string (listenerwire.RoleSendFailure and CapabilityRefusal). A
// send's log line names the outcome as its reason attribute and deliveryStatus's label for it as
// its delivery_status attribute, so the reason reads as the answer does and delivery_status reads
// as the role lane's own lines and the messagesDelivered count do.
type sendOutcome string

const (
	// sendDelivered is a send the stream stored for its recipient, which reads it from its own
	// session consumer.
	sendDelivered sendOutcome = "delivered"
	// sendDedupe is a recipient this route had already stored this dedupe key for, so it was not
	// sent the message again.
	sendDedupe sendOutcome = "dedupe"
	// sendSkipped is a role send from the role's own holder, the role lane's echo skip.
	sendSkipped sendOutcome = "skipped"
	// sendUnclaimed and sendHolderLapsed are a role send with no live holder that kept nothing -
	// keep: false, a role token no claim can name, a keep that would tell nobody (keepTellsNobody),
	// or a keep that failed other than one the bus refused before it sent anything or one no
	// JetStream answered (keepNotSent) - answered 404 (roleSend.noHolder).
	sendUnclaimed    sendOutcome = sendOutcome(roles.Unclaimed)
	sendHolderLapsed sendOutcome = sendOutcome(roles.Lapsed)
	// sendDeliveryFailed is a recipient the stream stored no forward for: none live to forward to,
	// a read that failed or ran out of time, or a forward it did not acknowledge storing.
	sendDeliveryFailed sendOutcome = "delivery_failed"
	// sendCapability is a role holder that cannot take the payload's delivery mode, answered 403.
	sendCapability sendOutcome = "capability"
	// sendKept is a role send with no live holder whose message the listener kept on the role's
	// kept lane instead of refusing it, answered 202 (roleSend.kept).
	sendKept sendOutcome = sendOutcome(roleKeptDeliveryStatus)
	// sendFailed is a send refused as requestRecord.refuseBusUnavailable maps it (a forward or
	// publish NATS refuses or the grant denies, or a keep the bus refused before it sent anything
	// or no JetStream answered, keepNotSent), or a role send whose first resolution of the holder
	// failed, answered as GET /v1/roles/<role> answers it.
	sendFailed sendOutcome = "failed"
	// sendHandedOff is a role send with no live holder that the daemon of the role's newest Legion
	// session took (roleSend.noHolder, handOffToLegion), answered 200 with that session as
	// recipient. It is counted and logged under the label the agent subject's hand-off takes
	// (legionHandedOffDeliveryStatus, offerAgentDeliveryToLegion), and its line names that session.
	sendHandedOff sendOutcome = sendOutcome(legionHandedOffDeliveryStatus)
)

// deliveryStatus is the label the role lane gives the same outcome, which the route counts under
// messagesDelivered and logs as delivery_status, so the route's counts and lines read as the
// lane's: an unclaimed role is skipped, a kept message reads as the lane's own kept, a message
// handed to a stopped agent's daemon reads handed_off as the agent subject's hand-off does, and
// every outcome that is neither taken, skipped, kept nor handed off is failed.
func (o sendOutcome) deliveryStatus() string {
	switch o {
	case sendDelivered, sendDedupe, sendSkipped, sendKept, sendHandedOff:
		return string(o)
	case sendUnclaimed:
		return string(sendSkipped)
	default:
		return string(sendFailed)
	}
}

// forwardWindow is one forward's wait for the stream's acknowledgement that it stored it, read
// from ctx, the send's window on the routes' clock as publishHandler shows it
// (clock.WithShownDeadline): roleForwardTimeout, or what is left of the send when that is less. On
// the real clock ctx reports the send's deadline. A fake's window context keeps its deadline to
// itself and is shown one that bounds nothing, so the window is roleForwardTimeout, and the send
// ends when ctx does: when a test moves the routes' clock past the send's window. The window is
// the forward's bound: the forward (startRoleForward, through listenerDeliveryHandlerConfig's
// forwardRole) is made with bus.Client.StartRequestStoredWithin under a context of that window on
// the clock startRoleForward was built on (clock.Real in production; the held clock of a rig that
// holds the configuration's bounds, holdDeliveryBounds), and its publish and its read of the
// stream's acknowledgement end when that context does. A client with a request wait of its own
// (bus.Client.RequestWait, which only a test sets: the time left to its shared give-up, or a test
// build's storeRequestWaitBuild or listenerRequestWaitOptions) waits that in place of
// roleForwardTimeout, so a forward the server answers late is not ended at 2 s of a loaded
// machine: on the real clock one it never answers ends at that wait, and on a held clock the row
// fails at its own wait.
func forwardWindow(ctx context.Context, client *bus.Client) time.Duration {
	deadline, _ := ctx.Deadline()
	return min(cmp.Or(client.RequestWait(), roleForwardTimeout), time.Until(deadline))
}

// pauseBeforeRetry waits publishRetryPause, or until ctx ends, and reports whether the send has time
// left for another attempt.
func pauseBeforeRetry(ctx context.Context) bool {
	return clock.Real().Sleep(ctx, publishRetryPause) == nil && ctx.Err() == nil
}

// forwardAndWait forwards item to subject, under msgID as its Nats-Msg-Id when that is not empty,
// through the delivery configuration's forwardRole and waits for its outcome, which is the form a
// caller that answers for the forward needs: the publish route answers its sender with what the
// forward did, and the kept lane's drain moves its cursor past the copy (walkKeptRole), where the
// role lane hands the wait over and reports it later. The outcome is the stream's acknowledgement
// that it stored the forward, nothing more: the holder reads the stored copy from its session
// consumer (startRoleForward), and a receipt the forward owes its sender goes once the holder's
// session answers the frame done to its relay (sessionRelays.settleOwedReceipt). The forward
// carries ctx's values, the kept lane's mark of a call made under the role's guard among them
// (bus.WithLockHeld), and none of its cancellation or deadline: window bounds it.
func (cfg listenerDeliveryHandlerConfig) forwardAndWait(ctx context.Context, subject string, item contracts.Envelope, msgID string, window time.Duration, keep bus.Keep) (bus.StoredAck, error) {
	wait, err := cfg.forwardRole(ctx, subject, item, msgID, window, keep)
	if err != nil {
		return bus.StoredAck{}, err
	}
	return wait()
}

// forwardRefused reports whether a forward failed in a way another attempt repeats: NATS refuses
// the envelope or subject however often it is sent (bus.ErrRefused), or the listener's grant does
// not allow the subject (bus.ErrPublishDenied). A role send answers it at once, as
// requestRecord.refuseBusUnavailable maps it (413 or 400 for a refusal, 403 for a denial).
func forwardRefused(err error) bool {
	return errors.Is(err, bus.ErrRefused) || errors.Is(err, bus.ErrPublishDenied)
}

// confirm records that the stream stored item, the message under its dedupe key, for sessionID
// through the route, at sequence. The route's own record (listenerDeps.confirmed) is what a later
// send of the same key reads, so envoy-client's retry of a send skips a recipient the first
// attempt stored it for; the delivery ledger every lane asks is told too, so no lane forwards the
// same key to that session again, on this pod or any other of the machine. A ledger that cannot be
// read or written leaves only the route's own record, under one WARN: the lane that takes the pair
// next settles it itself. It also records the forward under the request that made it
// (forwardRequest), which a later echo of the same request reads (settledBeforeForward).
func (d *listenerDeps) confirm(item contracts.Envelope, sessionID string, sequence uint64) {
	dedupeKey := item.DedupeKey
	d.confirmed.RecordStored(dedupeKey, sessionID, sequence)
	d.confirmed.RecordForward(forwardRequest(item), sessionID, sequence)
	attempt, err := d.delivery.ledger.Attempt(dedupeKey, sessionID)
	if err != nil {
		d.delivery.logger.Warn(ledgerUnavailableLine, slog.String("operation", "attempt"), slog.String("session_id", sessionID), slog.String("dedupe_key", dedupeKey), slog.String("error", err.Error()))
		return
	}
	if attempt.Verdict != dedupe.Proceed {
		return
	}
	recordLedgerAttempt(*d.delivery, item, sessionID, attempt)
}

// forwardRequest is the key the route's record keeps a role forward under for an echo to read:
// everything that makes two role sends the same request, which a repeat of one has in common with
// it - the sender (source and source_session), the role topic and the dedupe key - so a repeat
// reads the forward of its own request and never one another sender, or the same sender to
// another role, made under the same key.
func forwardRequest(item contracts.Envelope) string {
	return strings.Join([]string{item.Source, item.SourceSession, item.Topic, item.DedupeKey}, "\x00")
}

// roleSend is one role message through the publish route. The route does not publish on the role
// lane: it forwards the envelope to the holder's agent subject itself and answers 200 once the
// stream stored that forward for the holder's session consumer, or with the failure once
// publishDeliveryWindow from arrived has passed, so its sender learns whether the message was kept
// for its holder. No holder answers a receipt (startRoleForward), so the 200 is the stream's word
// rather than the holder's. It publishes a delivery exception only behind its 404
// (publishRefusalException). The sender has every other answer. Every
// answer goes through record, the route's one line per request (request_record.go), and is then
// settled: counted, and logged on the send's own delivery line.
//
// Each answer marks the message's take from its sender's count (record.charge) before it is
// written: a wake reported, a forward the stream stored, a forward that failed with no refusal,
// which the stream may have stored for the holder it went to, and a window that ended cost one.
// The mark of a forward that may have been stored stands whatever the send answers next
// (senderCharge.stored): a forward refused, an echo, a repeat the route's own record or the kept
// lane answers, a 403, and a keep that failed. A repeat the kept lane answers is forgiven, which
// cancels the wake's mark alone, and so is a keep whose own publish the bus refused before it sent
// anything or no JetStream answered (senderCharge.keepFailed); every other answer marks nothing,
// so where no forward may have been stored the route's deferred settle gives the take back.
type roleSend struct {
	w      http.ResponseWriter
	record *requestRecord
	d      *listenerDeps
	// ctx is the request's own send window (sendToRole): it bounds the leader read this send's
	// answers confirm the holder by (shownHolder) and the hand-off its give-up makes (noHolder).
	ctx context.Context
	// scope is the edge's scope of the request (edgeScopeOf), nil on every other listener: the
	// holders this send's answers may name (edgeScope.holderConfirmed).
	scope *edgeScope
	// private is the private rule's hold of the request (privateProjects.holdOf), nil on an edge
	// listener and for a request that presented no broker token: its answers name no holder the
	// rule hides from the token (privateHold.hidesHolder), and the send forwards to the holder all
	// the same.
	private *privateHold
	item    contracts.Envelope
	// expectsReply is the request's own expects_reply bytes, whichever of the field's spellings
	// it wrote, which each answer writes back for the envelope it answers (expectsReplyAnswer,
	// api.go): the forwarded envelope's, or the kept copy's for a repeat a keep answers (kept). The
	// envelope the holder is forwarded is untouched by it, and carries the parsed value.
	expectsReply json.RawMessage
	role         string
	// keep is the request's keep field as the route read it, true when it set none: whether
	// this send's give-up keeps the message for the role's next holder (noHolder). It is the
	// send's own rather than the envelope's, so no copy the listener forwards and no answer it
	// writes carries it.
	keep bool
	// retention is Dispatch's requested keep time and the send's key, or zero for the default.
	retention bus.Keep
	// connectedOnly refuses a role without a live holder instead of handing off or keeping.
	connectedOnly bool
	// handoffAsked is nil when the request left the choice to the listener. A false value opts
	// out. A true value asks for a hand-off if the stopped agent is eligible (noHolder).
	handoffAsked *bool
	arrived      time.Time
	holder       string
	// holderEpoch is the holder epoch of the claim the resolution that named holder read
	// (roles.Resolution.HolderEpoch), which this send's forward to holder carries (forwarded,
	// sendToRole), and so does the 200 that answers that forward; 0 for a claim that carries none.
	holderEpoch uint64
	// shown is the resolution that named holder as this send's answers name it (shownHolder,
	// edgeScope.holderConfirmed): the resolution itself on every listener but the edge, and at the
	// edge the resolution of a role no claim holds for a holder the scope does not show, which the
	// send still forwards to. Its HolderState is the state the holder's own record put it in, so the
	// 200 and the 202 of a holder that is not live can say it (GET /v1/roles/<role> says it the
	// same way): a 200 is answered only for a holder a resolution read live, and a 202 kept for a
	// lapsed holder carries unresponsive or gone (kept).
	shown roles.Resolution
	// warnings is what the route's answers name of the topic's old form (store.Registry.ReadRole):
	// the 200 and the 202 carry it, as the subscribe and claim routes' answers carry theirs.
	warnings []string
	attempts int
	// duplicate is whether the forward this send answers is another request's copy the stream
	// already held, which is then the stored forward's envelope (deliveredCopy). A forward this
	// very send made on an earlier attempt, whose acknowledgement was lost, is its own copy and
	// carries no duplicate.
	duplicate bool
	// sender is who the request speaks for, which decides how much of a copy the stream or the
	// kept lane already held the 200 or the 202 may carry (requestSender.answer).
	sender requestSender
	// unanswered is set once a forward of this send failed with no refusal, which may have stored
	// the message for the holder it went to (sendToRole), so a copy a later duplicate verdict names
	// may be that forward's (heldCopy).
	unanswered bool
	// unacknowledged is the error of the send's last forward that went out and was not
	// acknowledged (forwardMayHaveStored), judged by the holder it went to (shownForwardError), and
	// nil while no forward of the send could have stored the message: the stream may store such a
	// forward after the send's window ends, so that end answers maybe_stored (windowEnded).
	unacknowledged error
}

// shownHolder is the holder this send's answers may name: result for a holder the scope shows and the
// stream's leader confirms is a writer's record (edgeScope.holderConfirmed) and the private rule does
// not hide from the request's broker token (privateHold.hidesHolder), and the resolution of a role
// no claim holds for any other - a server-written holder record, a holder of a private project the
// token does not name, and a confirmation read or a private decision that could not be made, among
// them. The send forwards to result.Holder whatever this names, so a read that did not answer fails
// closed to naming no holder rather than refusing a delivery that still happens. A nil scope and a
// nil hold name result as it is, at no read's cost.
func (s *roleSend) shownHolder(result roles.Resolution) roles.Resolution {
	readCtx, cancel := clock.WithShownTimeout(s.d.clk(), s.ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	shown, err := s.scope.holderConfirmed(readCtx, s.d.sessions, result)
	if err != nil {
		return roles.Resolution{State: roles.Unclaimed}
	}
	if shown.State != roles.Unclaimed {
		if hidden, err := s.private.hidesHolder(s.d.sessions, s.d.known, shown.Holder, shown.Entry); err != nil || hidden {
			return roles.Resolution{State: roles.Unclaimed}
		}
	}
	return shown
}

// hold makes result's holder the one this send forwards to, with the holder epoch of the claim
// that resolution read, and result as the scope shows it the one its answers name (shownHolder).
func (s *roleSend) hold(result roles.Resolution) {
	s.holder, s.holderEpoch, s.shown = result.Holder, result.HolderEpoch, s.shownHolder(result)
}

// settle counts and logs the send's outcome, the one delivery line a send writes, once its answer
// is written. It counts and logs as delivery_status the label the role lane gives the same outcome,
// and logs the outcome itself as reason. Its event_id is the copy the stream or the kept lane held
// where the send answered one (requestRecord.held), as the request's own line names it, whatever
// the answer carries. Its session is the send's holder: the one it forwarded to, the one its
// resolution named, or, for a message handed off, the stopped agent's session it was handed to
// (noHolder).
func (s *roleSend) settle(outcome sendOutcome) {
	s.d.delivery.messagesDelivered.Inc([2]string{"delivery_status", outcome.deliveryStatus()})
	level := slog.LevelWarn
	switch outcome {
	case sendDelivered, sendSkipped, sendDedupe, sendUnclaimed, sendKept, sendHandedOff:
		level = slog.LevelInfo
	}
	eventID := s.item.EventID
	if s.record.held != "" {
		eventID = s.record.held
	}
	s.d.delivery.logger.DeliveryLog(level, "listener publish role send", s.holder, s.item.Topic, eventID, outcome.deliveryStatus(),
		slog.String("reason", string(outcome)),
		slog.String("dedupe_key", s.item.DedupeKey),
		slog.Int("attempts", s.attempts),
		slog.String("elapsed", s.d.clk().Now().Sub(s.arrived).String()))
}

// delivered answers 200 with the envelope, the holder shown names and the state that holder's
// record put it in, which GET /v1/roles/<role> names the same way: the send's own resolution
// (shown), or none for a frame of another role (deliveredCopy). epochOf is the holder whose claim
// the envelope's holder_epoch is the epoch of: the holder its forward went to. An answer carries a
// claim's epoch only where it names that claim's holder, so an answer that names no holder (an
// edge listener's holder the scope hides, shownHolder, or a frame of another role) and one that
// names another holder than epochOf (an echo's repeat, which answers the forward stored for the
// earlier holder) are answered with a copy of the envelope without it: the epoch of a claim the
// answer does not name never reaches the sender. s.item itself, which the request's record keeps,
// is left whole.
func (s *roleSend) delivered(outcome sendOutcome, shown roles.Resolution, epochOf string) {
	s.record.holder = s.holder
	answered := s.item
	if shown.Holder == "" || shown.Holder != epochOf {
		answered.HolderEpoch = nil
	}
	s.record.accept(s.w, listenerwire.PublishResponse{Envelope: answered, ExpectsReply: expectsReplyAnswer(s.expectsReply, answered.ExpectsReply), Holder: shown.Holder, HolderState: shown.HolderState, Duplicate: s.duplicate, Warnings: s.warnings})
	s.settle(outcome)
}

// deliveredHeld answers a forward the stream already held on recipient's agent subject, as
// delivered does: 200 with the answer of the forward the stream holds at seq, read back
// (heldCopy, deliveredCopy). recipient is the holder this send forwards to, or, for an echo's
// repeat, the earlier holder the route stored this key's forward for (settledBeforeForward); the
// answer still names the holder this send resolved, or none for a frame of another role. A copy
// that cannot be read is answered as heldCopy answers it.
func (s *roleSend) deliveredHeld(ctx context.Context, recipient string, seq uint64, outcome sendOutcome) {
	if held, _, read := s.heldCopy(ctx, recipient, seq); read {
		s.deliveredCopy(held, recipient, outcome)
	}
}

// heldCopy reads back the forward the stream holds at seq on recipient's agent subject
// (readStoredFrame), with the time the stream stored it, and reports whether it read it. A copy
// that cannot be read, a sequence of 0 among them, is answered as a refused forward is (refused):
// the 503 refuseBusUnavailable writes for errStoredCopyUnread, marking the charge with nothing
// more than the forward already did. After a forward of this send that failed with no refusal
// (unanswered), the copy may be that forward's, so the 503 says maybe_stored too
// (mayBeOwnUnread), as the send and topic routes' does after a resend (publishHeld). The read's
// error names recipient's agent subject: refused judges the holder this send resolved
// (shownForwardError), and an echo's earlier holder, which this send did not resolve, is named at
// the edge only where the stream's leader confirms its record is a writer's registration the
// scope shows (edgeScope.namesHolderConfirmed), on every other listener only where the private
// rule does not hide it from the request's broker token (privateHold.hidesSession), and otherwise
// answered in the listener's own words (hideHolder); a confirmation read or a private decision
// that could not be made fails closed to naming no holder, as shownHolder does.
func (s *roleSend) heldCopy(ctx context.Context, recipient string, seq uint64) (contracts.Envelope, bus.StoredMessage, bool) {
	held, stored, err := readStoredFrame(ctx, s.d.client, s.d.delivery.takeoverFaults, contracts.LegacyAgentSubject(recipient), s.forwarded(), seq)
	if err == nil {
		return held, stored, true
	}
	if s.unanswered {
		err = mayBeOwnUnread{err}
	}
	if recipient != s.holder {
		readCtx, cancel := clock.WithShownTimeout(s.d.clk(), ctx, sendRequestBound(roleHolderReadTimeout))
		named, namedErr := s.scope.namesHolderConfirmed(readCtx, s.d.sessions, recipient)
		cancel()
		if namedErr == nil && named {
			hidden, hideErr := s.private.hidesSession(s.d.sessions, s.d.known, recipient)
			named = hideErr == nil && !hidden
		}
		line := "listener read no stored copy of a role forward to an earlier holder the private rule may hide; its answer names no holder"
		if s.scope != nil {
			line = "edge listener read no stored copy of a role forward to an earlier holder; its answer names no holder"
		}
		if namedErr != nil || !named {
			err = hideHolder(s.d.delivery.logger, line, s.role, recipient, "read role "+s.role+"'s forward to its earlier holder", err)
		}
	}
	s.refused(err)
	return contracts.Envelope{}, bus.StoredMessage{}, false
}

// deliveredCopy answers held, a forward the stream holds for this send's key on recipient's agent
// subject as heldCopy read it back, as delivered does: with the forward mark taken off its dedupe
// key, so the request's record line and the delivery line name the copy the stream holds; the
// forward whole for its own sender, and for anyone else the key-taken answer or the envelope this
// send built (requestSender.answer). duplicate is whether the copy is another request's, which is
// when its event_id is not this send's: a forward this very send made on an earlier attempt, whose
// acknowledgement was lost, carries this send's own. A frame of another role than this send's
// (frameRole) - a send under a key its sender used for another role meets that role's frame -
// names no holder: the session relay and a takeover pass hand the frame to that role's holder,
// and this send resolved no holder of that role. The copy's holder_epoch is recipient's claim's
// (delivered).
func (s *roleSend) deliveredCopy(held contracts.Envelope, recipient string, outcome sendOutcome) {
	shown := s.shown
	if frameRole(held, s.role) != s.role {
		shown = roles.Resolution{}
	}
	held.DedupeKey = strings.TrimPrefix(held.DedupeKey, roleForwardDedupePrefix)
	s.duplicate = s.record.answerStored(&s.item, held, s.sender)
	s.delivered(outcome, shown, recipient)
}

// noSourceSessionNotKept ends the error of the 404 a role publish that names no source session
// gets from a role with no live holder (requestRecord.refuseRoleNoSourceSession), and
// noSourceSessionSendNotKept the error of the same 404 to a send Dispatch marks with its role
// (requestRecord.refuseRoleSendNoSourceSession).
const (
	noSourceSessionNotKept     = "; nothing was kept, because the publish " + noSourceSessionTellsNobody
	noSourceSessionSendNotKept = "; nothing was kept, because the send " + noSourceSessionTellsNobody
	noSourceSessionTellsNobody = "names no source_session: " +
		"a kept copy that no session took within its hour would expire with no notice to its sender"
)

// keepTellsNobody reports whether a copy this send kept would expire with no word to anyone: the
// send asks to be kept and its copy is bus.KeptCopyUnanswered, naming no source session,
// delivering no Dispatch post and asking for no keep time under Dispatch's source. The walk that
// drops a copy at the end of its keep window sends its dead letter to the copy's source session and
// to nobody else, and tells Dispatch of a copy of its delivery of a post with an expiry notice
// (judgeKeptRoleCopy), which Dispatch settles that delivery's attempt by. A copy kept for a time
// Dispatch chose is owed a notice too, naming the original dedupe key and keep time. A Legion
// daemon's publish that asks for a keep time names its own session as its source, so its copy is
// owed a dead letter to that session; one that names no source session tells nobody, and is
// refused as any such send is. With the compatibility setting off, a send that would tell nobody is
// refused rather than kept when its role has no live holder and nothing is handed off (noHolder).
// Its sender learns at once that nothing waits for the role. Dispatch's delivery of a post and
// Dispatch's send that asks for a keep time can be kept without a source session, since Dispatch
// hears of the copy's end.
func (s *roleSend) keepTellsNobody() bool {
	return s.keep && bus.ClassifyKeptCopyFor(s.item, s.retention.For) == bus.KeptCopyUnanswered
}

// resolve resolves the role's holder within ctx (roles.ResolveHolder). Only a send whose keep
// would tell nobody (keepTellsNobody) is resolved from the buckets' stream leaders alone
// (resolveRoleHolderFromLeaders): by default a miss refuses this send with nothing kept if
// nothing is handed off (noHolder). missConfirmed asks keepTellsNobody too, to know that such a
// send's miss was read from the leaders already.
//
// Every other send reads as GET /v1/roles/<role> reads (roleHolderSessions), Dispatch's delivery
// of a post and a send kept for a time Dispatch chose among them. A send that asks to be kept
// and names a session, delivers a Dispatch post, or asks for a keep time is kept when that
// read finds no live holder, and the keep hands the role's kept lane to
// the session that holds the role live (keepForNextHolder), so a copy of a bucket that is behind
// costs the message a pass through the lane and loses it nothing. A `keep: false` send and a send
// whose keep failed get the 404 with nothing kept on that read: the first asked for no keep and
// holds the message itself, so a copy that is behind costs it one more send from its own queue,
// and the second is a keep the bus did not store, whose 404 tells the sender to run its own
// fallback as every 404 of this route does. So neither pays a read of the leaders on every send:
// only a send whose miss a hand-off could take is resolved again from the leaders before its
// message is handed off (missConfirmed).
func (s *roleSend) resolve(ctx context.Context) (roles.Resolution, error) {
	if s.keepTellsNobody() {
		return resolveRoleHolderFromLeaders(ctx, s.d, s.role)
	}
	return roles.ResolveHolder(ctx, s.d.registry, roleHolderSessions{s.d.sessions, s.d.clk()}, s.role)
}

// noHolder answers a role with no live holder. A connected-only request is refused without
// handing off, keeping or waking the role. Otherwise a Legion role whose newest session's daemon
// answers for it takes the message through that daemon (handOffForRequest), whether the role's
// issue has left the workflow or not: that agent has stopped, failed or been suspended with the
// role unclaimed, the daemon's idle release among what suspends it, and the daemon answers this
// message now from its own conversation, or wakes the agent for it. It is answered 200 with the
// envelope, the stopped agent's session as recipient and no holder: recipient takes the place of
// the holder a delivered send names (listenerwire.PublishResponse.Recipient). A repeat under one
// dedupe key whose hand-off the stream already held is answered that hand-off's envelope, read
// back as a stored forward is and with duplicate where it is another request's
// (answerHandedOff). Its delivery line counts and logs it handed_off, naming the session it was
// handed to rather than the holder the resolution found (sendHandedOff, settle). It raises
// no refusal exception and no wake report either, since nothing was refused and the daemon
// decides what wakes the agent. A hand-off whose publish failed, and one whose stored copy cannot
// be read back, are answered as any publish the bus refused is (refused). The hand-off costs the
// sender what its publish stored (senderCharge.published).
//
// No read can take a hand-off back, so noHolder hands off only once the role's holder, resolved
// from the buckets' stream leaders alone (resolveRoleHolderFromLeaders), is found not live either
// (missConfirmed). A send whose keep would tell nobody resolved its holder so from the start
// (resolve), and result is then that confirmation. Every other send's result is a resolution over
// this listener's cache of the holder's record and direct gets (roleHolderSessions, sendToRole),
// which can read as not live a holder the leaders hold live: the cached record, read live when the
// resolution looks it up, can pass its live deadline before the resolution judges it; on a
// replicated bucket the role bucket's copy can answer the claim as it stood before a takeover,
// naming the previous holder, which is not live; and the session bucket's copy can answer that the
// session that took the role has no record yet. Each way a hand-off would give the daemon of the
// role's stopped agent a message the role's live holder never receives. A leader resolution that
// names a live holder, and one that did not answer, hand off nothing, and the message is answered
// below from result, as such a miss was answered before the hand-off existed: kept, while this
// send's keep flag asks for it, by the keep that hands the lane to whoever holds the role now
// after a leader resolution of its own (handOverKeptRole), so a session that took the role
// receives it at once. The shared hand-off path asks for confirmation only after
// legionHandoff.mayHandOff holds and the role's project answers (answeringAgent).
//
// A role the registry holds no entry for, and one whose project does not answer, hand off
// nothing, so the message is kept below as it was before the hand-off existed (INFRA-514).
//
// For a state the listener keeps for (roleKeepable: a role nobody claims, and a claim whose
// holder is not live), and while this send's own keep flag asks for it, it keeps the message for
// the role's next live holder and hands the lane to whoever holds the role now, both in the one
// keep both give-up paths take (keepForNextHolder), and answers kept's 202. A keep that kept
// nothing - one this send's keep flag turned off, one under a role token no claim can name, a keep
// that failed, logged by keepRoleMessage - is answered as a send that kept nothing is, since the
// sender's own fallback must run when the message was not kept: writeRoleHolderError's 404
// (unclaimed or holder_lapsed), which the Legion daemon reads as notify.ErrNoHolder, recorded
// role_unclaimed or role_lapsed, with its refusal exception (publishRefusalException). The role
// lane counts an unclaimed role skipped and a lapsed holder failed when its own keep fails. A keep
// whose publish went out and was never acknowledged (bus.ErrUnacknowledged) is answered so too, as
// at main, although it may have stored the copy: what each role route answers is unchanged here,
// and a sender that publishes again after the 404 gives the role's next holder the message once
// more, which at-least-once delivery allows.
//
// Two failed keeps are not that 404, since the message was not refused for the role and the same
// message sent again is kept once the stream captures the role's kept lane. One is a keep the bus
// refuses before it sends anything, because the deployed stream does not capture that lane
// (bus.ErrSubjectNotDeployed), as during a hub move's quiesce, as a read of its subjects that
// started after the question asked confirms. It is asked before the wake (keptLaneRefusal) and
// answered the not-sent 503 recorded subject_not_deployed, with no wake and no refusal exception
// (keepNotSent). A keep whose own publish (bus.Client.PublishStoredAck) the bus refuses so, on a
// read of its own after a narrowing since that question, is answered the same 503, though its wake
// has gone out. The other is a keep whose publish reaches JetStream, where no stream answers it
// (keepUnanswered): the listener holds its NATS connection, or gets it back within the keep's
// window (roleKeepPublishWindow), and no read made for the request confirms that the stream does
// not capture the lane, since the subjects the client holds still capture it or the read could
// not be made. It is answered the bus-unavailable 503 with Retry-After: 1, recorded
// bus_unavailable, whose text does not say that the stream does not capture the lane, since only
// such a read may say that, and it raises no refusal exception (keepNotSent). Neither costs the
// sender anything, a wake reported before the keep included (senderCharge.keepFailed), unless an
// earlier forward of the same send failed with no refusal, which may have stored the message for
// the holder it went to and marked the charge so (sendToRole): such a send costs one. A keep made
// while the listener has no NATS connection for the whole of the keep's window is neither: its
// publish waits for a reconnect and fails having sent nothing, and it is answered as a keep that
// failed is, the 404 above with its refusal exception, and its wake costs the sender one.
//
// By default, a send whose keep would tell nobody (keepTellsNobody: no source session, no
// Dispatch post delivered and no keep time asked for) keeps nothing and gets that same 404, with
// the same reason, holder fields and exception, its error naming the role and saying that nothing
// was kept and why (noSourceSessionNotKept), recorded role_no_source_session
// (requestRecord.refuseRoleNoSourceSession). With ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1, the
// route can keep this send instead. It tries no hand-off for this keep candidate unless the
// request explicitly asks for one. The resolution is still read from the buckets' leaders
// (resolve) and confirms a miss for a hand-off (missConfirmed).
// A 404 rather than any other status, because every client of this route already reads
// it as "nothing was kept, run your own fallback" (the Legion daemon's notify.ErrNoHolder,
// envoy-client's EnvoyApiError), and no client retries it: envoy-client retries nothing below 500,
// and to a plain HTTP client it is no retry signal, as a 429 or a 503 would be. Dispatch's
// delivery of a post (bus.KeptCopyDispatchDelivery) names no source session and is kept, and raises the
// role's wake, as every kept send does: its copy's end is told to Dispatch, which settles the
// delivery's attempt, recorded queued until then, as undelivered.
// A send that asks for a keep time can also be kept and wakes the role; its notice tells
// Dispatch of its end by the send's dedupe key.
//
// It is also the one place a message to a Legion role of a released issue pod that no daemon
// answers for is seen at all, so once nothing was handed off, and no keep was refused before it,
// it raises the role's wake report (reportRoleWake), one for each send, waiting for neither
// answer. A send that keeps nothing raises it before its 404; a send that keeps raises it once the
// keep is decided, marked kept when the copy is stored, because a daemon starts a role that has no
// claim only on a kept report, so that the role's first process finds the copy. Both answers need
// the wake: a kept copy waits within its keep window until a live session holds the role again,
// and a publish with keep: false keeps nothing and is still answered 404, so only the wake brings
// the released pod back to claim the role, drain what was kept for it (drainKeptRole) and take
// the sender's next attempt. The report names the role and whether its copy was kept, and nothing
// else; which daemon owns it, and whether any claim of that role is released, is for the daemons
// to decide, and a daemon acts on it only for a released claim of its own, or, for a kept report,
// for an unclaimed role of its own issue's task, so for a role whose newest agent is not released
// the wake raised after the hand-off rather than before it changes nothing.
func (s *roleSend) noHolder(result roles.Resolution) {
	if s.connectedOnly {
		s.record.refuse(s.w, http.StatusConflict, outcomeSessionStopped,
			fmt.Sprintf("role %s has no live holder, and a publish that asks for a running session keeps nothing", s.role))
		return
	}
	keepable := s.keep && roleKeepable(result)
	tellsNobody := keepable && s.keepTellsNobody()
	optedOut := tellsNobody && s.d.keepRoleWithoutSourceSession
	if s.handoffAsked != nil {
		optedOut = !*s.handoffAsked
	}
	handed, duplicate, err := s.d.handoff.handOffForRequest(s.ctx, legionHandoffTarget{
		roleToken: s.role, optedOut: optedOut, confirmMiss: s.missConfirmed,
	}, s.record, s.sender, &s.item)
	switch {
	case err != nil:
		s.refused(err)
		return
	case handed != nil:
		s.record.accept(s.w, listenerwire.PublishResponse{Envelope: s.item, ExpectsReply: expectsReplyAnswer(s.expectsReply, s.item.ExpectsReply), Recipient: s.shownRecipient(handed.TargetSession), Duplicate: duplicate, Warnings: s.warnings})
		s.holder = handed.TargetSession
		s.settle(sendHandedOff)
		return
	}
	refuseNoSourceSession := tellsNobody && !s.d.keepRoleWithoutSourceSession
	keeps := keepable && !refuseNoSourceSession
	if keeps {
		if refusal := keptLaneRefusal(s.ctx, *s.d.delivery, s.role, s.retention.For); refusal != nil {
			s.keepNotSent(refusal)
			return
		}
	} else {
		reportRoleWake(s.d, s.d.delivery.logger, s.role, false)
	}
	// The wake is what this message costs its sender, whether it is kept or answered 404 below,
	// but for a keep that the bus refused before it sent anything or that no JetStream answered.
	s.record.charge.woke()
	refuse := s.record.refuseRoleHolder
	if refuseNoSourceSession {
		refuse = s.record.refuseRoleNoSourceSession
	}
	if keeps {
		kept, err := keepForNextHolder(*s.d.delivery, s.role, s.item, s.retention)
		reportRoleWake(s.d, s.d.delivery.logger, s.role, err == nil)
		if err == nil {
			s.kept(result, kept)
			return
		}
		if errors.Is(err, bus.ErrTooLarge) {
			s.record.charge.keepFailed(err)
			s.refused(err)
			return
		}
		if notSent(err) || keepUnanswered(err) {
			// The keep stored nothing: it costs nothing, its wake included, unless an earlier
			// forward may have stored the message (senderCharge.keepFailed).
			s.record.charge.keepFailed(err)
			s.keepNotSent(err)
			return
		}
	}
	refuse(s.w, s.role, s.shownHolder(result))
	// The 404 is written; the refusal's own bus signal goes out behind it (publishRefusalException).
	publishRefusalException(s.d.client, s.d.delivery.logger, s.d.delivery.edge, s.item, result)
	outcome := sendHolderLapsed
	if result.State == roles.Unclaimed {
		outcome = sendUnclaimed
	}
	s.settle(outcome)
}

// shownRecipient is id, the stopped session this send's message was handed to, where this send's
// answers may name it: the edge's scope shows it, confirmed by its stored record
// (edgeScope.namesHolderConfirmed), and the private rule does not hide it from the request's broker
// token, judged by its gone entry and its known-session record (privateHold.hidesSession), since a
// role of no project or of a public project does not make its holder's scope public. Any other id,
// and one either check could not judge, is answered as "": the hand-off stands, and the answer
// names no recipient. A nil scope and a nil hold name id at no read's cost.
func (s *roleSend) shownRecipient(id string) string {
	readCtx, cancel := clock.WithShownTimeout(s.d.clk(), s.ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	named, err := s.scope.namesHolderConfirmed(readCtx, s.d.sessions, id)
	if err == nil && named {
		var hidden bool
		hidden, err = s.private.hidesSession(s.d.sessions, s.d.known, id)
		named = !hidden
	}
	if err != nil || !named {
		return ""
	}
	return id
}

// keepNotSent answers a send whose keep stored nothing, counted and logged failed. Nothing was
// refused for the role and nothing was kept, so no refusal exception goes out, and the same
// message sent again is kept once the stream captures the role's kept lane again. A keep the bus
// refused before it sent anything, because the deployed stream does not capture that lane, as a
// read of its subjects made for the question confirms (keptLaneRefusal, or the keep's own publish,
// bus.Client.PublishStoredAck), is the not-sent 503 with Retry-After: 1, recorded
// subject_not_deployed (requestRecord.refuseBusUnavailable, notSent). A keep whose publish went
// through JetStream and no stream answered, as no such read confirmed that the stream does not
// capture the lane (keepUnanswered), is the bus-unavailable 503 with Retry-After: 1 under
// busUnansweredPrefix, recorded bus_unavailable.
func (s *roleSend) keepNotSent(err error) {
	s.record.refuseBusUnavailable(s.w, err)
	s.settle(sendFailed)
}

// missConfirmed reports whether the role still has no live holder when its holder is read from the
// buckets' stream leaders alone (resolveRoleHolderFromLeaders): the confirmation noHolder asks for
// before a hand-off, through the hand-off's target (confirmMiss). noHolder is handed only a
// resolution of resolve's that found no live holder, so for a send whose keep would tell nobody
// (keepTellsNobody), whose resolutions are the leaders' (resolve), that resolution is the
// confirmation, and nothing is read again. Every other send's holder is resolved again, within the
// send's window and roleHolderReadTimeout, whichever ends first. A resolution that names a live
// holder, or that did not answer, confirms nothing. One that did not answer is logged here, once,
// with the read's own error: the send's answer and its delivery line come from the first
// resolution and do not name it.
func (s *roleSend) missConfirmed() bool {
	if s.keepTellsNobody() {
		return true
	}
	ctx, cancel := clock.WithShownTimeout(s.d.clk(), s.ctx, sendRequestBound(roleHolderReadTimeout))
	defer cancel()
	confirmed, err := resolveRoleHolderFromLeaders(ctx, s.d, s.role)
	if err != nil {
		s.d.delivery.logger.Warn("listener role send could not confirm from the leader that its role has no live holder, so nothing is handed off",
			slog.String("role", s.role),
			slog.String("event_id", s.item.EventID),
			slog.String("error", err.Error()))
		return false
	}
	return confirmed.State != roles.Live
}

// kept answers 202 with the envelope the role's kept lane holds for the message (kept.item): kept
// is true, kept_reason names the state the resolution found - unclaimed, or holder_lapsed for a
// claim whose holder is not live (roleKeepable) - and kept_until names the end of the copy's
// keep window, until which the walk forwards it to the next session that holds the role live.
// A lapsed holder's answer names that holder, its state and when it last registered, as the 404
// holder_lapsed names them, and that the claim stands. Unlike that 404 it carries no holder_epoch:
// its envelope is the kept copy, which carries none, and the walk that forwards the copy writes the
// epoch of the claim it then reads. The message reaches the role's next live holder through a
// handover (drainKeptRole), so this is an answer rather than a refusal, and it settles under its
// own outcome so the send still writes exactly one delivery line.
//
// A repeat of a dedupe key whose copy is still on the lane inside its keep window stored
// nothing new (storeKeptRoleCopy), so the answer comes from that first copy, and the request's
// record line and the send's delivery line name its event id: the copy whole for its own
// sender, and for anyone else the key-taken answer or the envelope this send built
// (requestSender.answer). Such a repeat costs its sender nothing, though noHolder's wake report
// marked its charge, unless an earlier forward of the same send failed with no refusal, which may have stored
// the message for the holder it went to and marked the charge so (sendToRole).
//
// A role publish answers 200 when it delivers, or 202 when the message waits on the role's kept
// lane until kept_until. It answers 404 when nothing was kept and the sender's own fallback must
// run, or 409 when connected_only asked for a live holder and none took the message. With no live
// holder, a send that names no source session is kept only if Dispatch will hear that its keep
// window ended, as for a Dispatch post or an explicit keep_for, or if the compatibility setting
// allows it (noHolder).
func (s *roleSend) kept(result roles.Resolution, kept keptRoleCopy) {
	if kept.repeat {
		s.record.charge.forgive()
	}
	// The kept copy is another request's when its event_id is not this send's, whether the keep
	// read it as a repeat or answered its own resend or in-process refusal with it, which the 202
	// says with duplicate as a 200 does (deliveredHeld), and which tells a client the key-taken
	// answer another sender gets (requestSender.answer) from a whole one.
	duplicate := s.record.answerStored(&s.item, kept.item, s.sender)
	s.hold(result)
	s.record.holder = s.holder
	// At the edge a lapsed holder the scope does not show is named as no holder at all, as GET
	// /v1/roles/<role> names it (shownHolder, which hold called).
	answer := listenerwire.PublishResponse{
		Envelope:     s.item,
		ExpectsReply: expectsReplyAnswer(s.expectsReply, s.item.ExpectsReply),
		Holder:       s.shown.Holder,
		HolderState:  s.shown.HolderState,
		Kept:         true,
		KeptReason:   s.shown.State,
		KeptUntil:    kept.until,
		Duplicate:    duplicate,
		Warnings:     s.warnings,
	}
	if s.shown.LastSeen != 0 {
		answer.LastSeen = &s.shown.LastSeen
	}
	s.record.acceptWith(s.w, http.StatusAccepted, answer)
	s.settle(sendKept)
}

// unresolved answers a first resolution of the holder that did not resolve, as a failed read of
// the role's claim is answered (refuseRoleClaimRead), each under its own outcome; at the edge, and
// for a broker token the private rule may hide a session from, a holder's session read that did not
// answer names no holder (unresolvedHolder).
func (s *roleSend) unresolved(err error) {
	refuseRoleClaimRead(s.w, s.record, s.role, unresolvedHolder(s.scope, s.private, s.role, err, s.d.delivery.logger))
	s.settle(sendFailed)
}

// refused answers a forward NATS refuses however often it is sent, or one the listener's grant
// denies (forwardRefused), as requestRecord.refuseBusUnavailable maps it, and a stored copy that
// could not be read back (heldCopy) the same way. The refusal's own text, and the read's,
// names the subject the forward went to, the holder's agent subject, so at the edge, for a holder
// the scope does not show, the answer is in the listener's own words under the same status, and
// the error goes to the log (shownForwardError). The refused forward stored nothing, so it marks
// nothing: an earlier forward of the same send that may have stored the message has marked the
// charge already (sendToRole).
func (s *roleSend) refused(err error) {
	s.record.holder = s.holder
	s.record.refuseBusUnavailable(s.w, s.shownForwardError("edge listener's forward of a role message was refused, or its stored copy not read; its answer names no holder", err))
	s.settle(sendFailed)
}

// shownForwardError is err, a forward's error, as this send's answer may give it. Such an error
// can name the subject the forward went to, the holder's agent subject, so at the edge, for a
// holder the scope does not show (shown, set by hold from shownHolder's leader-confirmed
// resolution, reads unclaimed: edgeScope.holderConfirmed), it is the listener's
// own words with err beneath, which still decides the answer's status, code and Retry-After, and
// err goes to the log under line (hideHolder). Every other holder's answer carries err as it is.
func (s *roleSend) shownForwardError(line string, err error) error {
	if s.shown.State != roles.Unclaimed {
		return err
	}
	return hideHolder(s.d.delivery.logger, line, s.role, s.holder, "forward role "+s.role+"'s message to its holder", err)
}

// deliveryFailed answers the 504 delivery_failed of a send no forward of which the route counts as
// delivered to its holder, with message as its error: the body names the event, its dedupe key,
// the holder the send may show (shown) and the attempts it made, and the request's record names
// the holder its forwards went to. timedOut and answeredLateForward are its two callers.
func (s *roleSend) deliveryFailed(message string) {
	s.record.holder = s.holder
	s.record.refuseWith(s.w, http.StatusGatewayTimeout, outcomeDeliveryFailed, listenerwire.RoleSendFailure{
		Error:     message,
		Reason:    string(sendDeliveryFailed),
		EventID:   s.item.EventID,
		DedupeKey: s.item.DedupeKey,
		Holder:    s.shown.Holder,
		Attempts:  s.attempts,
	})
	s.settle(sendDeliveryFailed)
}

// timedOut answers the 504 of a send whose window ended with no forward the stream stored for its
// holder and none that may have stored it (windowEnded), recorded delivery_failed
// (deliveryFailed): every forward nothing took (forwardMayHaveStored), or none at all. A 504 costs
// its sender one whether or not a forward went out, so also when the window ended before the first
// forward, or on resolutions that failed or found the holder not live: the limit holds a 504 to be
// the answer after which the listener cannot say whether it stored the message, and does not tell a
// 504 that forwarded nothing from the rest.
func (s *roleSend) timedOut() {
	s.record.charge.stored()
	s.deliveryFailed(fmt.Sprintf("role %s: event %s was not stored for its holder %s within %s (%s)",
		s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), publishDeliveryWindow, sendDeliveryFailed))
}

// maybeStored answers a send whose forward the stream may yet hold for its holder, with err: the
// 503 with Retry-After and listenerwire.CodeMaybeStored the send and publish routes give a request
// that may have been stored (writeBusUnavailable), never a 504 that would tell its sender nothing
// was stored. Four ends give it, and none marks the charge here, since the forward that may have
// stored the message marked it (sendToRole):
//   - The window ended after a forward of the send ended while an earlier forward under the same
//     Nats-Msg-Id was still in process (earlierAttemptInProcess, windowEnded), answered under
//     earlierAttemptInProcessPrefix and recorded earlier_attempt_in_process. err is the error as
//     sendToRole kept it, already judged by the holder its forward went to (shownForwardError), so
//     a holder the send resolved since judges nothing.
//   - The window ended after a forward went out and the stream did not acknowledge it
//     (roleSend.unacknowledged, windowEnded): the stream may store it after the answer.
//   - A forward stored past its fence by the listener's clock that could not be read back
//     (answeredLateForward).
//   - A late forward the listener cannot confirm (errLateFrameUnsettled), recorded as
//     forward_unsettled. None of these answers confirms delivery in the request record.
func (s *roleSend) maybeStored(err error) {
	s.record.holder = s.holder
	s.record.refuseBusUnavailable(s.w, err)
	s.settle(sendDeliveryFailed)
}

// windowEnded answers a send whose window ended with no forward the stream stored for its holder:
// maybeStored when a forward of it ended in process (inProcess, the last such forward's error) or
// when a forward of it went out unacknowledged (unacknowledged), and the 504 (timedOut) otherwise.
func (s *roleSend) windowEnded(inProcess error) {
	switch {
	case inProcess != nil:
		s.maybeStored(inProcess)
	case s.unacknowledged != nil:
		s.maybeStored(fmt.Errorf("%w: role %s: event %s may be stored for its holder %s: a forward went out within %s and the stream did not acknowledge it: %w",
			bus.ErrUnacknowledged, s.role, s.item.EventID, cmp.Or(s.shown.Holder, "(none)"), publishDeliveryWindow, s.unacknowledged))
	default:
		s.timedOut()
	}
}

// forwardMayHaveStored reports whether err, a role forward's failure that is no refusal
// (forwardRefused), leaves the stream possibly holding the forward, as the bus's own rule for a
// send with no answer reads it (sendUnanswered): every failure but the server's no-responders
// answer (nothing took it), the stream's own error answer, which stored nothing, a window that
// ended before the publish was made (bus.ErrWindowEndedBeforePublish), a publish refused while NATS
// reconnects (bus.ErrReconnecting), which the client holds no buffer for, and a request the bus
// refused unsent (bus.RequestUnsent), its connection lost before anything of it left. An
// acknowledgement that did not come before the deadline, or a request lost with its connection
// after its send, may have been stored. An earlier forward still in process is its caller's case
// before this one (earlierAttemptInProcess).
func forwardMayHaveStored(err error) bool {
	var answered *nats.APIError
	switch {
	case errors.Is(err, nats.ErrNoResponders), errors.Is(err, bus.ErrWindowEndedBeforePublish), errors.Is(err, bus.ErrReconnecting),
		bus.RequestUnsent(err), errors.As(err, &answered):
		return false
	}
	return true
}

// settledBeforeForward judges the message to a holder the send has not checked yet, whose session
// entry is entry, by beforeForward, the rules the role lane applies before it forwards, and reports
// whether it answered: an echo (the source session holds the role), answered 200 with nothing
// forwarded; a holder this route already stored this dedupe key for, answered as that stored
// forward with nothing forwarded (standing, deliveredCopy: 200 with it, the stored-copy 503 when it
// cannot be read back, or the 503 maybe_stored when it was stored late and whether a withdrawal
// ended it cannot be settled), unless a late send's withdrawal ended that forward since, which is
// forwarded again past it (sendToRole); a holder that cannot take the payload's delivery mode,
// answered 403 with the refusal sendHandler gives, recorded capability_refused as sendHandler
// records it.
//
// An echo is answered with its own envelope, which no forward stored, unless the route's record
// names a forward the stream stored for another holder for the same request: the same sender,
// role and dedupe key (forwardRequest, dedupe.Cache.Forward) - a session that sent to the role,
// took it, and repeats. The record is written for each holder a send of the request was answered
// for past the echo check: a forward the stream confirmed (confirm), and a repeat the route's
// record answered (the forwardRepeat case below), such as another sender's under the same key,
// or the same sender's to another role the same holder holds. So it never names the echo's
// holder, which is the request's own source session (beforeForward).
// The repeat is answered as that stored forward (deliveredHeld on the earlier holder's subject),
// never with the new envelope built for the repeat, whose event_id no stored message carries.
// The record is this pod's own and lasts 10 minutes: the delivery ledger the pods share holds
// neither the request nor the copy's sequence (dedupe.Cache). A repeat after that or on another
// pod answers its own new envelope and forwards nothing, as at main. No stream lookup finds the
// earlier forward by the request alone, since its message id names the earlier holder's subject.
//
// None of those answers marks the charge: each stores nothing, and an earlier forward of the same
// send that failed with no refusal, which may have stored the message for the holder it went to,
// has marked the charge already (sendToRole).
//
// The dedupe check reads the route's own record (listenerDeps.confirmed), not the delivery
// ledger: the route's confirmation records its stored forward in the ledger too (confirm), but a
// ledger record can also come from another pod, or from another lane's forward, refusal or
// give-up, so it cannot show that this route forwarded the key to this holder. The route's
// record is this pod's alone (README, "State the pods share"), so a send retried against another
// pod of the machine forwards again, and the stream keeps one copy of that forward under its
// Nats-Msg-Id (bus.ForwardMsgID).
func (s *roleSend) settledBeforeForward(ctx context.Context, entry session.SessionEntry) bool {
	verdict := beforeForward(s.item, s.holder, entry, s.d.confirmed.Seen)
	switch verdict.kind {
	case forwardAllowed:
		return false
	case forwardEcho:
		if earlier, seq, stored := s.d.confirmed.Forward(forwardRequest(s.item)); stored {
			s.deliveredHeld(ctx, earlier, seq, sendSkipped)
		} else {
			s.delivered(sendSkipped, s.shown, s.holder)
		}
	case forwardRepeat:
		// The route stored this key's forward for this holder, and its record keeps the
		// sequence the stream holds that forward at, which is the copy this repeat answers. A
		// record that lapsed since the verdict read it is forwarded again, which the stream
		// answers as a duplicate naming the same copy.
		seq, recorded := s.d.confirmed.Stored(s.item.DedupeKey, s.holder)
		if !recorded {
			return false
		}
		held, _, withdrawn, answered := s.standing(ctx, seq)
		if answered {
			return true
		}
		if withdrawn {
			return false
		}
		// Recorded under this request too, as a forward the stream confirmed is (confirm), so
		// its sender's repeat after it takes the role, an echo, answers the same copy.
		s.d.confirmed.RecordForward(forwardRequest(s.item), s.holder, seq)
		s.deliveredCopy(held, s.holder, sendDedupe)
	default:
		s.record.holder = s.holder
		// The refusal names the holder and its title, which an edge answer names only for a
		// holder the scope shows (shown).
		refusal := verdict.refusal
		if s.shown.State == roles.Unclaimed {
			refusal = fmt.Sprintf("the holder of role %s cannot take this message's delivery mode", s.role)
		}
		s.record.refuseWith(s.w, http.StatusForbidden, outcomeCapabilityRefused, listenerwire.CapabilityRefusal{
			Error:  refusal,
			Reason: string(sendCapability),
			Holder: s.shown.Holder,
		})
		s.settle(sendCapability)
	}
	return true
}

// sendToRole delivers a role message through the publish route, answering through record. request
// is the body the route read, and its keep, connected_only, handoff and expects_reply fields,
// which are this send's own and travel on no copy the listener forwards or keeps, are read
// here. retention is the request's verified keep time and original key, which the kept copy and
// stored forwards carry in headers. The first resolution reads the holder within
// sendRequestBudget of arrived (resolve). A publish that asks to be kept but names no source
// session, delivers no Dispatch post and asks for no keep time reads from the buckets' leaders.
// Other publishes read as GET /v1/roles/<role> does. A failed resolution gets that lookup's 503
// or 500 (unresolved). noHolder handles a resolution with no live holder; a connected-only
// request gets its 409 there without a hand-off, keep or wake.
// The first delivery attempt forwards to the holder without reading the claim again. A later
// attempt resolves the holder again, so a holder that relaunched under a new session gets the
// next attempt. An unclaimed role is answered as the first resolution answers it. A holder that
// stopped answering keeps its claim; a connected-only request is then refused 409. Otherwise
// that holder fails only that attempt, as a failed read does. A holder that comes back inside
// the window can still get the message. If the window ends on such attempts, the listener
// answers 504, naming the holder its first resolution found live, and keeps nothing.
// Each attempt forwards the same envelope, until the send meets a withdrawn frame (below), under
// the role forward's dedupe key and under one Nats-Msg-Id, the key and the holder's subject
// (bus.ForwardMsgID), and waits what is left of the send, at most roleForwardTimeout or the
// client's request wait a test sets (forwardWindow), for the stream's acknowledgement that it
// stored it; that acknowledgement is the send's 200, since the holder answers nothing and reads
// the stored copy from its session consumer (startRoleForward).
// The stream, which captures agent subjects, therefore keeps one copy of the forward however many
// attempts there are. Every read takes ctx, the send's window, so none outlasts it: a send whose
// window ends is answered 504, unless a forward of it ended while an earlier forward under its
// Nats-Msg-Id was still in process, or went out unacknowledged, which is the 503 maybe_stored
// (windowEnded): that uncertainty is kept for the rest of the send, past later forwards that sent
// nothing, and a later size refusal answers it too.
// A duplicate acknowledgement names a forward the stream already held under that id: an earlier
// attempt's, or an earlier send's of the same key. It is read back with the time the stream stored
// it (heldCopy) and answered as that forward (deliveredCopy), at once for a frame no withdrawal
// can have marked (frameStoredLate), and for a late one once the stream answers that no mark
// stands for it (standing, lateFrameWithdrawn). A withdrawn one is forwarded again past it
// (pastWithdrawn), and the next pass answers that forward. A late frame whose mark cannot be
// settled is the 503 maybe_stored (maybeStored), never 200. The request's own expects_reply bytes
// are what each answer writes back for the envelope it answers (expectsReplyAnswer, api.go); the
// envelope this send forwards and keeps carries the envelope's own value. scope is the edge's
// scope of the request, nil on every other listener, and private the private rule's hold of it,
// nil where the rule holds nothing: an answer names only a holder both show (shownHolder), and the
// send forwards to the holder whatever it names. sender is
// who the request speaks for (senderOf), which decides how much of a copy the stream or the kept
// lane already held an answer carries. warnings is what its 200 and 202 name of the topic's old
// form.
func sendToRole(ctx context.Context, w http.ResponseWriter, scope *edgeScope, private *privateHold, record *requestRecord, d *listenerDeps, item contracts.Envelope, sender requestSender, request listenerwire.PublishRequest, role string, arrived time.Time, warnings []string, retention bus.Keep) {
	send := &roleSend{w: w, record: record, d: d, ctx: ctx, scope: scope, private: private, item: item, sender: sender,
		expectsReply: request.ExpectsReply, role: role, keep: request.Keep == nil || *request.Keep,
		retention: retention, connectedOnly: request.ConnectedOnly,
		handoffAsked: request.Handoff, arrived: arrived, warnings: warnings}
	// The sender is stamped before the holder is resolved, so the copy a keep stores carries the
	// sender's title, roles and directory exactly as the forward of a live delivery does: the
	// envelope is kept as it is here (keepRoleMessage), and the holder that is handed it later
	// reads the same stamp this send's own 202 names.
	send.item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, item.SourceSession)
	// The stamp can put the message itself past the physical bound. That refusal still precedes
	// resolution, including when there will be no holder and no kept copy.
	if err := d.client.TooLargeToPublish(send.item); err != nil {
		send.refused(err)
		return
	}
	budget, cancelBudget := d.clk().WithDeadline(ctx, arrived.Add(listenerSendRequestBudget))
	firstCtx, cancelFirst := clock.WithShownDeadline(budget)
	resolvedAt := d.delivery.now()
	first, err := send.resolve(firstCtx)
	cancelFirst()
	cancelBudget()
	if err != nil {
		send.unresolved(err)
		return
	}
	if first.State != roles.Live {
		send.noHolder(first)
		return
	}
	send.hold(first)
	if send.settledBeforeForward(ctx, first.Entry) {
		return
	}
	checked := send.holder
	forwarded := send.forwarded()
	resolved := first
	// inProcess is the error of the send's last forward that ended while an earlier forward under
	// its Nats-Msg-Id was still in process, and nil while none did (windowEnded). It is kept for the
	// rest of the send, as unacknowledged is: a later forward, to that holder or another, that
	// stores nothing settles nothing of that earlier one, which the stream may still store.
	var inProcess error
	past := pastWithdrawn{keep: retention}
	// pastLate is set once a forward of this send was stored past its fence and withdrawn, and
	// the send went on past it in a window of its own (answeredLateForward): a second such store
	// is the 503 maybe_stored.
	pastLate := false
	for pass := 0; ; pass++ {
		if pass > 0 || !sessionIsLive(first.HolderState) || roles.ResolutionTooOld(resolvedAt, d.delivery.now()) {
			resolvedAt = d.delivery.now()
			resolved, err = send.resolve(ctx)
			if err != nil && ctx.Err() != nil {
				// The window ended under the resolution: what it read says nothing more.
				break
			}
		}
		if resolved.Holder != "" {
			send.hold(resolved)
		}
		switch {
		case err != nil:
			// Retried below, as every resolution not answered here is.
		case resolved.State == roles.Unclaimed || (send.connectedOnly && resolved.State == roles.Lapsed):
			send.noHolder(resolved)
			return
		case resolved.State == roles.Live:
			if send.holder != checked {
				checked = send.holder
				if send.settledBeforeForward(ctx, resolved.Entry) {
					return
				}
			}
			window := forwardWindow(ctx, d.client)
			if window <= 0 {
				send.windowEnded(inProcess)
				return
			}
			subject := contracts.LegacyAgentSubject(send.holder)
			// Whichever envelope this pass forwards, the send's own or a withdrawn frame with its
			// first sender's event id, it carries the holder epoch of the claim this pass's
			// resolution read.
			attempt, msgID := past.forward(forwarded, send.holder, subject)
			attempt.HolderEpoch = envelopeHolderEpoch(send.holderEpoch)
			// A send whose sender asked for receipts owes it one once the holder's session answers
			// the frame done to its relay (owedReceipt, settleOwedReceipt): the 200 this
			// route answers says the frame is on the holder's subject, not that the session read
			// it. A withdrawn frame's forward again carries the receipt its stored frame owed
			// (past.keep), under the same id.
			keep := past.keep
			if past.msgID == "" && send.keep {
				keep.Receipt = owedReceipt(role, msgID, sendersKey(item.DedupeKey), send.item, retention)
			}
			// The sender is still waiting, so a forward whose relay frame would be past the max
			// payload is refused here, the 413 the routes answer for the same rule
			// (bus.Client.RelayFrameTooLarge), rather than stored for a holder that could be handed
			// it only as the relay's notice; it is measured under the keep it is stored with, the
			// receipt's headers included. The forwards no sender waits on make no such check: the
			// kept lane's walk hands on a copy the stream already holds, and the role lane's
			// delivery a role message it took from its core-NATS subscription, whose publisher waits
			// for no answer. A refusal there would answer no sender: it would end the forward as a
			// delivery exception and hand the holder nothing, where the stored copy reaches its
			// holder whole or as the relay's notice. A send an earlier forward of which may still be
			// stored - one that went out unacknowledged, or ended while an earlier one was in
			// process - is answered as its window's end answers it, maybe_stored (windowEnded),
			// and not 413: a later pass can resolve a holder whose longer subject leaves the frame
			// less room, while the earlier copy may still reach its holder.
			if err := d.client.RelayFrameTooLarge(subject, attempt, msgID, keep); err != nil {
				if inProcess != nil || send.unacknowledged != nil {
					send.windowEnded(inProcess)
					return
				}
				send.refused(err)
				return
			}
			send.attempts++
			// The forward carries the same Nats-Msg-Id on every attempt, so the stream, which
			// captures agent subjects, keeps one copy of it per message and recipient however
			// many attempts this send makes.
			ack, err := d.delivery.forwardAndWait(ctx, subject, attempt, msgID, window, keep)
			if err == nil {
				send.record.charge.stored()
				answered, withdrawn := send.answeredLateForward(ctx, resolvedAt, attempt, msgID, ack)
				if answered {
					return
				}
				if withdrawn != nil {
					if pastLate {
						// A second late store: the forward past the first withdrawal was itself
						// stored past its fence and withdrawn, so the send says what it knows.
						send.maybeStored(fmt.Errorf("%w: role %s: event %s was stored late for its holder %s twice, and both were withdrawn",
							errLateFrameUnsettled, role, item.EventID, cmp.Or(send.shown.Holder, "(none)")))
						return
					}
					// The send's window ended under the late store. The forward past the
					// withdrawal to the role's holder, resolved again now, gets one window of its
					// own (publishDeliveryWindow, on the routes' clock), so the message reaches
					// the role's one holder and the send answers that forward, not the 504.
					pastLate = true
					past = *withdrawn
					fresh, cancelFresh := d.clk().WithTimeout(context.WithoutCancel(send.ctx), publishDeliveryWindow)
					defer cancelFresh()
					var cancelShown context.CancelFunc
					ctx, cancelShown = clock.WithShownDeadline(fresh)
					defer cancelShown()
					// The send's own reads - the holder its 200 names (shownHolder), the
					// hand-off of a send no holder took (noHolder, keptLaneRefusal) and the
					// missed confirmation (missConfirmed) - run in the fresh window too: the
					// first one has ended by now.
					send.ctx = ctx
					continue
				}
				held := attempt
				if ack.Duplicate {
					var stored bus.StoredMessage
					var withdrawn, answered bool
					if held, stored, withdrawn, answered = send.standing(ctx, ack.Sequence); answered {
						return
					}
					if withdrawn {
						past = pastWithdrawn{frame: held, holder: send.holder, msgID: withdrawnForwardMsgID(msgID, ack.Sequence), keep: stored.Keep}
						continue
					}
				}
				d.confirm(item, send.holder, ack.Sequence)
				if ack.Duplicate || past.msgID != "" {
					send.deliveredCopy(held, send.holder, sendDelivered)
					return
				}
				// The 200 is the forward the stream stored, its holder epoch included, as the
				// answer of a repeat that reads that forward back (deliveredCopy) is; an answer
				// that names no holder (an edge listener's hidden holder) carries none (delivered).
				send.item.HolderEpoch = attempt.HolderEpoch
				send.delivered(sendDelivered, send.shown, send.holder)
				return
			}
			if errors.Is(err, bus.ErrDuplicateWithoutSequence) {
				// The stream answered the forward a duplicate of a copy it names no sequence of,
				// and no later reply comes: the 503 that asks again, at once, costing what a
				// forward that may have been stored costs.
				send.record.charge.stored()
				send.deliveredHeld(ctx, send.holder, 0, sendDelivered)
				return
			}
			if forwardRefused(err) {
				send.refused(err)
				return
			}
			// A forward that failed with no refusal may have been stored for its holder, so it
			// costs its sender one whatever this send answers next, and a copy a later verdict
			// names may be its own (heldCopy).
			send.record.charge.stored()
			send.unanswered = true
			// The error is kept as the answer may give it, judged now by the holder this forward
			// went to (shownForwardError): a later pass may hold another holder, one the edge
			// shows, while the error names this one's agent subject.
			if earlierAttemptInProcess(err) {
				inProcess = send.shownForwardError("edge listener's role send ended while an earlier forward was in process; its answer names no holder", err)
			} else if forwardMayHaveStored(err) {
				// The stream may store this forward after the send answers, so a window that
				// ends now is the 503 maybe_stored (windowEnded), not the 504.
				send.unacknowledged = send.shownForwardError("edge listener's role forward went unacknowledged; its answer names no holder", err)
			}
		}
		// Any resolution not answered above (a holder past the live window, which keeps its
		// claim, or a read that failed) fails this attempt only.
		if !pauseBeforeRetry(ctx) {
			break
		}
	}
	send.windowEnded(inProcess)
}

// forwarded is the envelope this send forwards to a holder: its own, under the role forward's
// dedupe key (roleForwardDedupePrefix and the envelope's key), on the holder's agent subject,
// with the holder epoch of the claim the resolution that named that holder read.
func (s *roleSend) forwarded() contracts.Envelope {
	forwarded := s.item
	forwarded.DedupeKey = roleForwardDedupePrefix + s.item.DedupeKey
	forwarded.HolderEpoch = envelopeHolderEpoch(s.holderEpoch)
	return forwarded
}
