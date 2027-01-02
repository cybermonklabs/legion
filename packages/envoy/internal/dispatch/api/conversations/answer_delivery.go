package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
)

// This file is the delivery side of INFRA-204's "One answer": Dispatch writes the answer grant of a
// delivery when it records the delivery for a writer that sends the answer key, gives that writer
// the delivery's answer origin beside the event in the listener's frame, refuses an unkeyed writer
// for a protected delivery, and moves a role's protected delivery from the Oh My Pi engine writer to
// the harness writer only after AnswerTransferEvidence proves both releases and every Dispatch
// target, and every earlier unkeyed reply is settled and bound.

var errEarlierAnswerDelivery = errors.New("an earlier delivery has not been reconciled")

// unkeyedWriterText is the failure of a send that would reach a writer without the answer key for
// a protected delivery.
const unkeyedWriterText = "the delivery cannot use an unkeyed writer"

// deliveryAnswerGrant is the answer grant of a post's delivery to target, without its delivery
// identity: the answer route of the post's kind, the original recipient and the post as origin.
func deliveryAnswerGrant(post listenerwire.DispatchPost, target string) answerstore.Grant {
	route := listenerwire.AnswerMessageReply
	if post.Kind == listenerwire.DispatchPostComment {
		route = listenerwire.AnswerCommentReply
	}
	return answerstore.Grant{Recipient: target, Route: route, Origin: post.ID}
}

// answerDeliveryOf is the delivery identity that an answer key names for one attempt of a post's
// delivery: the same for every attempt of the delivery, so that the answer key stays the same after
// recovery or a move of the role (INFRA-204, "One answer"). A message's attempts already share their
// idempotency key (model.MessageIdempotencyKey). A comment mention's retry adds ":<attempt>" to its
// idempotency key (model.CommentMentionIdempotencyKey), which the answer identity leaves out:
// <comment>:<target>:<mode>.
func answerDeliveryOf(post listenerwire.DispatchPost, idempotencyKey string, attempt int) string {
	if post.Kind != listenerwire.DispatchPostComment || attempt < 2 {
		return idempotencyKey
	}
	return strings.TrimSuffix(idempotencyKey, ":"+strconv.Itoa(attempt))
}

// answerIntentKey is the idempotency key of attempt's delivery intent for the answer identity of g:
// the inverse of answerDeliveryOf.
func answerIntentKey(g answerstore.Grant, attempt int) string {
	if g.Route != listenerwire.AnswerCommentReply || attempt < 2 {
		return g.Delivery
	}
	return g.Delivery + ":" + strconv.Itoa(attempt)
}

// answerGrant is the full answer grant of d's delivery.
func (d resolvedDelivery) answerGrant() answerstore.Grant {
	g := deliveryAnswerGrant(d.post, d.route)
	g.Delivery = answerDeliveryOf(d.post, d.idempotencyKey, d.attempt)
	return g
}

func answerOriginOf(g answerstore.Grant) listenerwire.AnswerOrigin {
	return listenerwire.AnswerOrigin{Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Origin: g.Origin}
}

// withAnswerOrigin is a delivery frame with g's answer origin beside its event, where the keyed
// writer reads it (answer_origin).
func withAnswerOrigin(frame []byte, g answerstore.Grant) ([]byte, error) {
	origin, err := json.Marshal(answerOriginOf(g))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frame, &fields); err != nil || fields["event"] == nil || fields["delivery"] == nil ||
		fields["answer_origin"] != nil {
		return nil, errors.New("the protected delivery frame is invalid")
	}
	fields["answer_origin"] = origin
	return json.Marshal(fields)
}

// sendAnswerDelivery sends d through the answer key where its delivery needs it. It answers handled
// false where d goes out the way it did before INFRA-204: an unprotected delivery that no stopped
// answer worker receives. A protected delivery that only an unkeyed writer would receive fails.
func (s *Server) sendAnswerDelivery(ctx context.Context, d PreparedDelivery) (SendOutcome, bool) {
	target := d.target
	if !d.throughRoleService && target.stoppedAnswer && !d.connectedOnly {
		if outcome, handled := s.sendStoppedAnswerDelivery(ctx, d); handled {
			return outcome, true
		}
	}
	protected, err := s.settleUnkeyedDelivery(ctx, d.resolvedDelivery)
	if err != nil {
		return SendOutcome{failure: "could not read whether the delivery is protected: " + err.Error()}, true
	}
	if !protected {
		return SendOutcome{}, false
	}
	if d.throughRoleService || target.SessionID == nil || target.redirect != nil {
		return SendOutcome{failure: unkeyedWriterText}, true
	}
	return s.sendProtectedLiveDelivery(ctx, d), true
}

// sendStoppedAnswerDelivery records the answer grant of d for the stopped Legion agent that the
// listener names for its route, with the principal that registered that agent's session, and sends
// d to that agent with the answer origin in its frame. It answers handled false where the listener
// names no stopped answer worker.
func (s *Server) sendStoppedAnswerDelivery(ctx context.Context, d PreparedDelivery) (SendOutcome, bool) {
	role, session := "", core.Deref(d.target.SessionID)
	keptForRole := d.target.redirect != nil && d.target.redirect.keepForRole != ""
	if keptForRole {
		role, session = d.target.redirect.keepForRole, ""
	}
	registration, err := s.Deps.Envoy.StoppedAnswerRegistration(ctx, session, role)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		return SendOutcome{}, false
	}
	if err != nil {
		return SendOutcome{failure: "the stopped delivery has no verified receiving principal"}, true
	}
	g := d.answerGrant()
	frame, err := withAnswerOrigin(d.frame, g)
	if err != nil {
		return SendOutcome{failure: err.Error()}, true
	}
	binding := answerstore.Binding{Session: registration.SessionID, Principal: registration.Principal}
	if err := s.recordAnswerDelivery(ctx, d.resolvedDelivery, g, binding); err != nil {
		return SendOutcome{failure: "the stopped delivery grant could not be recorded: " + err.Error()}, true
	}
	input := listenerSendInput(binding.Session, d.target.Delivery, d.body, d.idempotencyKey, d.urgency, d.wanted, frame, d.connectedOnly)
	if d.target.redirect == nil {
		input.Role = routeRole(d.route)
	}
	input.DirectSend, input.Project, input.LimitPassed = d.directSend, d.project, d.sendLimitPassed
	sentAt := time.Now()
	send, err := s.Deps.Envoy.Send(ctx, input)
	roundTrip := time.Since(sentAt)
	if errors.Is(err, dispatchenvoy.ErrSendLimit) {
		return SendOutcome{notSent: true}, true
	}
	if err == nil && (send.Recipient != binding.Session || send.Kept) {
		return SendOutcome{failure: "the listener did not confirm the bound answer recipient", sendMade: true, roundTrip: roundTrip}, true
	}
	var outcome SendOutcome
	if keptForRole && err == nil {
		outcome = SendOutcome{reached: binding.Session, queued: send.State == dispatchenvoy.SendStateStopped,
			duplicate: send.Duplicate, destination: "role_forward"}
		if !send.Duplicate {
			outcome.envelopeID = &send.EnvelopeID
		}
	} else {
		outcome = sendAnswer(d.resolvedDelivery, send, err)
	}
	outcome.sendMade, outcome.roundTrip = true, roundTrip
	return outcome, true
}

// sendProtectedLiveDelivery sends a protected delivery to the live session that its route names,
// with the answer origin in its frame. The session must hold the delivery's answer grant with the
// principal of its live registration, or, for a role's retry, take it over from the earlier
// receiving writer through transferPendingAnswer.
func (s *Server) sendProtectedLiveDelivery(ctx context.Context, d PreparedDelivery) SendOutcome {
	session := *d.target.SessionID
	registration, err := s.Deps.Envoy.LiveMoveRegistration(ctx, session)
	if err != nil || registration.SessionID != session || registration.RegistrationPrincipal == "" {
		return SendOutcome{failure: "the protected delivery has no verified receiving principal"}
	}
	g := d.answerGrant()
	frame, err := withAnswerOrigin(d.frame, g)
	if err != nil {
		return SendOutcome{failure: err.Error()}
	}
	binding := answerstore.Binding{Session: registration.SessionID, Principal: registration.RegistrationPrincipal}
	err = s.recordAnswerDelivery(ctx, d.resolvedDelivery, g, binding)
	if errors.Is(err, errEarlierAnswerDelivery) && d.attempt > 1 && routeRole(g.Recipient) != "" {
		err = s.transferPendingAnswer(ctx, g, binding, d.attempt)
	}
	if err != nil {
		return SendOutcome{failure: "the protected delivery could not be recorded: " + err.Error()}
	}
	input := listenerSendInput(session, d.target.Delivery, d.body, d.idempotencyKey, d.urgency, d.wanted, frame, d.connectedOnly)
	input.Role = routeRole(d.route)
	input.DirectSend, input.Project, input.LimitPassed = d.directSend, d.project, d.sendLimitPassed
	sentAt := time.Now()
	send, err := s.Deps.Envoy.Send(ctx, input)
	roundTrip := time.Since(sentAt)
	if errors.Is(err, dispatchenvoy.ErrSendLimit) {
		return SendOutcome{notSent: true}
	}
	if err == nil && (send.Recipient != session || send.Kept) {
		return SendOutcome{failure: "the listener did not confirm the bound answer recipient", sendMade: true, roundTrip: roundTrip}
	}
	outcome := sendAnswer(d.resolvedDelivery, send, err)
	outcome.sendMade, outcome.roundTrip = true, roundTrip
	return outcome
}

// settleUnkeyedDelivery reads whether a grant protects d's delivery. An unprotected attempt that goes
// out without the answer key can no longer start a grant: an unkeyed writer may answer it.
func (s *Server) settleUnkeyedDelivery(ctx context.Context, d resolvedDelivery) (protected bool, err error) {
	if _, err := uuid.Parse(d.post.ID); err != nil || s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return false, nil
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	g := d.answerGrant()
	protected, err = answerstore.Protected(ctx, tx, g.Route, g.Origin, &g.Recipient)
	if err != nil || protected {
		return protected, err
	}
	if _, err := tx.Exec(ctx, `update delivery_intents set answer_eligible=false
		where post_kind=$1 and post_id=$2 and target=$3 and attempt=$4 and dedupe_id=$5 and answer_eligible`,
		d.post.Kind, d.post.ID, d.route, d.attempt, d.idempotencyKey); err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}

// recordAnswerDelivery records that binding receives d's attempt under the answer grant g. A fresh
// first attempt that no unkeyed writer was sent issues the grant to binding; any other attempt needs
// binding to hold the grant already, and errEarlierAnswerDelivery says that it does not.
func (s *Server) recordAnswerDelivery(ctx context.Context, d resolvedDelivery, g answerstore.Grant, binding answerstore.Binding) error {
	id, err := uuid.Parse(g.Origin)
	if err != nil || id.String() != g.Origin || !answerOriginOf(g).Valid() || !core.FitsIntegerColumn(d.attempt) ||
		d.attempt < 1 || s.Deps.Store == nil {
		return answerstore.ErrForbidden
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var delivered bool
	if g.Route == listenerwire.AnswerCommentReply {
		if err := lockCommentAttemptTx(ctx, tx, g.Origin, d.route, d.attempt); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `select exists(select 1 from comment_deliveries where comment_id=$1 and target=$2
			and (attempt<$3 or (attempt=$3 and reply_id is not null)))`, g.Origin, d.route, d.attempt).Scan(&delivered)
	} else {
		if err := lockMessageAttemptTx(ctx, tx, g.Origin, d.attempt); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `select exists(select 1 from message_deliveries where message_id=$1
			and (attempt<$2 or (attempt=$2 and reply_id is not null)))`, g.Origin, d.attempt).Scan(&delivered)
	}
	if err != nil {
		return err
	}
	var actual string
	var sends int
	var eligible bool
	err = tx.QueryRow(ctx, `select dedupe_id,attempt_count,answer_eligible from delivery_intents
		where post_kind=$1 and post_id=$2 and target=$3 and attempt=$4 for update`,
		d.post.Kind, g.Origin, d.route, d.attempt).Scan(&actual, &sends, &eligible)
	if err != nil || answerDeliveryOf(d.post, actual, d.attempt) != g.Delivery {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return answerstore.ErrForbidden
	}
	if err := pinAnswerAttempt(ctx, tx, g, binding.Session, d.attempt); err != nil {
		return err
	}
	if !eligible || delivered || sends > 0 || d.attempt != 1 {
		found, err := answerstore.Authorize(ctx, tx, g, binding)
		if errors.Is(err, answerstore.ErrForbidden) {
			return errEarlierAnswerDelivery
		}
		if err != nil {
			return err
		}
		if found != g {
			return answerstore.ErrForbidden
		}
		mapped, err := answerstore.Attempt(ctx, tx, g, d.route, d.attempt)
		if err != nil {
			return err
		}
		// A retry that reaches the writer that already holds the grant keeps the key it answers with,
		// unless an unkeyed writer was sent that attempt.
		if !mapped && (d.attempt == 1 || !eligible) {
			return errEarlierAnswerDelivery
		}
	} else {
		if err := answerstore.Issue(ctx, tx, g, binding); err != nil {
			return err
		}
		if err := answerstore.RecordOriginal(ctx, tx, g, binding); err != nil {
			return err
		}
	}
	if err := answerstore.RecordAttempt(ctx, tx, g, d.route, d.attempt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func pinAnswerAttempt(ctx context.Context, tx pgx.Tx, g answerstore.Grant, session string, attempt int) error {
	var pinned string
	var err error
	if g.Route == listenerwire.AnswerCommentReply {
		err = tx.QueryRow(ctx, `update comment_deliveries set session_id=$4
			where comment_id=$1 and target=$2 and attempt=$3
			and coalesce(session_id,'') in ('',$4) and state='pending'
			returning session_id`, g.Origin, g.Recipient, attempt, session).Scan(&pinned)
	} else {
		err = tx.QueryRow(ctx, `update message_deliveries d set session_id=$4
			from messages m where m.id=d.message_id and d.message_id=$1 and m.target=$2 and d.attempt=$3
			and coalesce(d.session_id,'') in ('',$4) and d.state='pending'
			returning d.session_id`, g.Origin, g.Recipient, attempt, session).Scan(&pinned)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return answerstore.ErrForbidden
	}
	return err
}

// transferPendingAnswer moves a role's protected delivery to next, the live holder that its retry
// nextAttempt reaches, from the binding that received its first attempt.
func (s *Server) transferPendingAnswer(ctx context.Context, g answerstore.Grant, next answerstore.Binding, nextAttempt int) error {
	evidence := s.Deps.AnswerTransfer
	if evidence == nil {
		return errors.New("answer transfer evidence is unavailable")
	}
	history, err := answerTransferAttempts(ctx, s.Deps.Store.Pool, g)
	if err != nil {
		return err
	}
	if len(history) < 2 || history[0].number != 1 || !establishedAnswerTransfer(history, history[0].session, next.Session, nextAttempt) {
		return errors.New("the original delivery recipient or receiving attempts are not established")
	}
	first := history[0]
	var previous answerstore.Binding
	if first.keyed {
		previous, err = answerstore.Original(ctx, s.Deps.Store.Pool, g)
		if err != nil {
			return fmt.Errorf("read the original protected receiving binding: %w", err)
		}
	} else {
		prior, ok := evidence.(answerstore.PriorAnswerRegistration)
		if !ok {
			return errors.New("historical evidence of the unkeyed receiving principal is unavailable")
		}
		previous.Session = first.session
		previous.Principal, err = prior.OriginalAnswerPrincipal(ctx, g, first.session)
		if err != nil {
			return err
		}
	}
	if previous.Session != first.session || previous.Principal == "" {
		return answerstore.ErrForbidden
	}
	return s.transferAnswerDelivery(ctx, g, previous, next, nextAttempt, evidence)
}

type answerTransferAttempt struct {
	number  int
	session string
	post    string
	mapped  bool
	keyed   bool
	fresh   bool
}

// transferAnswerDelivery moves g from previous, the Oh My Pi engine writer, to next, the harness
// writer that receives attempt nextAttempt. It refuses unless both releases send the answer key,
// every Dispatch target keeps the reservation, and every earlier unkeyed attempt is settled: its
// stored reply is bound to the reservation, or its writer exited with no request. An attempt sent
// with the answer key is never drained or bound: its keyed post reserves the key itself.
func (s *Server) transferAnswerDelivery(
	ctx context.Context, g answerstore.Grant, previous, next answerstore.Binding, nextAttempt int, evidence answerstore.AnswerTransferEvidence,
) error {
	if evidence == nil || s.Deps.Store == nil || s.Deps.Envoy == nil || routeRole(g.Recipient) == "" || g.Delivery == "" ||
		previous.Session == "" || previous.Principal == "" || next.Session == "" || next.Principal == "" ||
		nextAttempt < 2 || !core.FitsIntegerColumn(nextAttempt) {
		return answerstore.ErrForbidden
	}
	if id, err := uuid.Parse(g.Origin); err != nil || id.String() != g.Origin {
		return answerstore.ErrForbidden
	}
	if err := evidence.VerifyOhMyPiKeyedRelease(ctx, g, previous); err != nil {
		return fmt.Errorf("verify the Oh My Pi keyed release: %w", err)
	}
	if err := evidence.VerifyHarnessKeyedRelease(ctx, g, next); err != nil {
		return fmt.Errorf("verify the harness keyed release: %w", err)
	}
	targets, err := evidence.DispatchTargets(ctx, g)
	if err != nil {
		return fmt.Errorf("read the Dispatch targets: %w", err)
	}
	if len(targets) == 0 {
		return errors.New("the Dispatch targets are unknown")
	}
	for _, target := range targets {
		if target == "" {
			return errors.New("a Dispatch target is unknown")
		}
		probe, err := evidence.ProbeAnswerReservation(ctx, target)
		if err != nil {
			return fmt.Errorf("probe the answer reservation at Dispatch target %q: %w", target, err)
		}
		if probe.CreatedStatus != http.StatusCreated || probe.ReplayStatus != http.StatusOK ||
			probe.CreatedPost == "" || probe.CreatedPost != probe.ReplayedPost ||
			probe.ReplayHeader != "?1" || probe.StoredReplies != 1 {
			return fmt.Errorf("Dispatch target %q did not replay one stored answer", target)
		}
	}
	before, err := answerTransferAttempts(ctx, s.Deps.Store.Pool, g)
	if err != nil {
		return err
	}
	if !establishedAnswerTransfer(before, previous.Session, next.Session, nextAttempt) {
		return errors.New("the delivery's original recipient or runtime attempts are not established")
	}
	settled := make(map[int]answerstore.UnkeyedAnswerSettlement)
	for _, old := range before[:len(before)-1] {
		if old.keyed {
			continue
		}
		var outcome answerstore.UnkeyedAnswerSettlement
		outcome.Post, outcome.Binding, err = answerstore.UnkeyedCallback(ctx, s.Deps.Store.Pool, g, old.number, old.session)
		if errors.Is(err, pgx.ErrNoRows) {
			outcome, err = evidence.DrainUnkeyedAnswer(ctx, g, old.session, old.number)
		}
		if err != nil {
			return fmt.Errorf("settle unkeyed attempt %d: %w", old.number, err)
		}
		if (outcome.Post == "") != outcome.ExitedWithoutRequest ||
			outcome.Post != "" && (outcome.Binding.Session != old.session || outcome.Binding.Principal == "" ||
				old.number == 1 && outcome.Binding != previous) {
			return fmt.Errorf("the outcome of unkeyed attempt %d is unknown", old.number)
		}
		settled[old.number] = outcome
	}

	registration, err := s.Deps.Envoy.LiveMoveRegistration(ctx, next.Session)
	if err != nil {
		return fmt.Errorf("read the harness receiving registration: %w", err)
	}
	if registration.SessionID != next.Session || registration.RegistrationPrincipal != next.Principal {
		return answerstore.ErrForbidden
	}

	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, attempt := range before {
		if attempt.keyed && attempt.number != nextAttempt {
			continue
		}
		if g.Route == listenerwire.AnswerCommentReply {
			err = lockCommentAttemptTx(ctx, tx, g.Origin, g.Recipient, attempt.number)
		} else {
			err = lockMessageAttemptTx(ctx, tx, g.Origin, attempt.number)
		}
		if err != nil {
			return err
		}
	}
	kind := listenerwire.DispatchPostMessage
	if g.Route == listenerwire.AnswerCommentReply {
		kind = listenerwire.DispatchPostComment
	}
	var guard int
	if err := tx.QueryRow(ctx, `select 1 from delivery_intents
		where post_kind=$1 and post_id=$2 and target=$3 and attempt=$4 and dedupe_id=$5 for update`,
		kind, g.Origin, g.Recipient, nextAttempt, answerIntentKey(g, nextAttempt)).Scan(&guard); err != nil {
		return err
	}
	current, err := answerTransferAttempts(ctx, tx, g)
	if err != nil {
		return err
	}
	if len(current) != len(before) || !establishedAnswerTransfer(current, previous.Session, next.Session, nextAttempt) {
		return answerstore.ErrForbidden
	}
	key := listenerwire.AnswerKey(g.Recipient, g.Delivery, g.Route, g.Origin)
	if key == "" {
		return answerstore.ErrForbidden
	}
	haveGrant := current[len(current)-1].keyed
	for i, old := range current[:len(current)-1] {
		if old.number != before[i].number || old.session != before[i].session || old.keyed != before[i].keyed {
			return answerstore.ErrForbidden
		}
		if old.keyed {
			if old.session == previous.Session {
				found, err := answerstore.Authorize(ctx, tx, g, previous)
				if err != nil {
					return err
				}
				if found != g {
					return answerstore.ErrForbidden
				}
			}
			haveGrant = true
			continue
		}
		outcome := settled[old.number]
		if old.post != outcome.Post {
			return fmt.Errorf("the stored reply for unkeyed attempt %d does not match its settlement", old.number)
		}
		if outcome.Post != "" {
			if err := bindVerifiedPriorAnswer(ctx, tx, g, key, outcome.Binding, next, g.Recipient, old.number); err != nil {
				return fmt.Errorf("bind the prior reply for attempt %d: %w", old.number, err)
			}
			haveGrant = true
		}
	}
	if haveGrant {
		err = answerstore.Bind(ctx, tx, g, next)
	} else {
		err = answerstore.Issue(ctx, tx, g, next)
	}
	if err != nil {
		return err
	}
	if err := answerstore.RecordAttempt(ctx, tx, g, g.Recipient, nextAttempt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func establishedAnswerTransfer(attempts []answerTransferAttempt, previous, next string, nextAttempt int) bool {
	if len(attempts) < 2 {
		return false
	}
	last := attempts[len(attempts)-1]
	if last.number != nextAttempt || last.session != next || !last.mapped || !last.fresh && !last.keyed {
		return false
	}
	previousFound := false
	for _, attempt := range attempts[:len(attempts)-1] {
		if !attempt.mapped || attempt.session == "" {
			return false
		}
		previousFound = previousFound || attempt.session == previous
	}
	return previousFound
}

type answerAttemptsQueryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// answerTransferAttempts lists the attempts of g's delivery in order: each one's receiving session
// and stored reply, whether its delivery intent carries g's delivery identity (mapped), whether it
// was recorded for a writer with the answer key (keyed), and whether it is still unsent (fresh).
func answerTransferAttempts(ctx context.Context, q answerAttemptsQueryer, g answerstore.Grant) ([]answerTransferAttempt, error) {
	var from, mapped string
	switch g.Route {
	case listenerwire.AnswerCommentReply:
		mapped = `i.dedupe_id = $3 || case when d.attempt > 1 then ':' || d.attempt::text else '' end`
		from = `from comment_deliveries d
			left join delivery_intents i on i.post_kind='comment' and i.post_id=d.comment_id and i.target=d.target and i.attempt=d.attempt
			where d.comment_id=$1 and d.target=$2`
	case listenerwire.AnswerMessageReply:
		mapped = `i.dedupe_id = $3`
		from = `from message_deliveries d join messages m on m.id=d.message_id
			left join delivery_intents i on i.post_kind='message' and i.post_id=d.message_id and i.target=m.target and i.attempt=d.attempt
			where d.message_id=$1 and m.target=$2`
	default:
		return nil, answerstore.ErrForbidden
	}
	rows, err := q.Query(ctx, `select d.attempt,coalesce(d.session_id,''),coalesce(d.reply_id::text,''),coalesce(`+mapped+`,false),
		exists(select 1 from answer_delivery_attempts a where a.route=$4 and a.origin=$1::uuid::text
			and a.target=$2 and a.attempt=d.attempt and a.recipient=$2 and a.delivery=$3),
		coalesce(i.answer_eligible and i.attempt_count=0 and d.state='pending' and d.reply_id is null,false)
		`+from+` order by d.attempt`, g.Origin, g.Recipient, g.Delivery, g.Route)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (answerTransferAttempt, error) {
		var attempt answerTransferAttempt
		err := row.Scan(&attempt.number, &attempt.session, &attempt.post, &attempt.mapped, &attempt.keyed, &attempt.fresh)
		return attempt, err
	})
}

// bindVerifiedPriorAnswer binds the stored unkeyed reply of attempt, which previous sent, to g's
// answer reservation, so that the next writer's keyed post replays it.
func bindVerifiedPriorAnswer(ctx context.Context, tx pgx.Tx, g answerstore.Grant, key string, previous, next answerstore.Binding, target string, attempt int) error {
	if g.Recipient != target || strings.TrimSpace(previous.Session) == "" || previous.Principal == "" || attempt < 1 ||
		key != listenerwire.AnswerKey(g.Recipient, g.Delivery, g.Route, g.Origin) {
		return answerstore.ErrForbidden
	}
	var post, author string
	var proven bool
	var err error
	switch g.Route {
	case listenerwire.AnswerCommentReply:
		err = tx.QueryRow(ctx, `select c.id::text,c.author->>'id',coalesce((c.author->>'proven')::boolean,false)
			from comment_deliveries d join comments c on c.id=d.reply_id
			join delivery_intents i on i.post_kind='comment' and i.post_id=d.comment_id
				and i.target=d.target and i.attempt=d.attempt
			where d.comment_id=$1 and d.target=$2 and d.attempt=$3 and d.session_id=$4
			and i.dedupe_id=$5 and d.state='sent' and c.author->>'kind'='session' and c.answers=d.comment_id
			and not exists (select 1 from comment_deliveries x where x.comment_id=d.comment_id and x.target=d.target
				and x.attempt<>d.attempt and x.reply_id is not null and x.reply_id<>d.reply_id)
			for update of d`, g.Origin, target, attempt, previous.Session, answerIntentKey(g, attempt)).Scan(&post, &author, &proven)
	case listenerwire.AnswerMessageReply:
		err = tx.QueryRow(ctx, `select m.id::text,m.author->>'id',coalesce((m.author->>'proven')::boolean,false)
			from message_deliveries d join messages m on m.id=d.reply_id
			join delivery_intents i on i.post_kind='message' and i.post_id=d.message_id and i.attempt=d.attempt
			where d.message_id=$1 and i.target=$2 and d.attempt=$3 and d.session_id=$4
			and i.dedupe_id=$5 and d.state='sent' and m.author->>'kind'='session' and m.in_reply_to=d.message_id
			and not exists (select 1 from message_deliveries x where x.message_id=d.message_id
				and x.attempt<>d.attempt and x.reply_id is not null and x.reply_id<>d.reply_id)
			for update of d`, g.Origin, target, attempt, previous.Session, answerIntentKey(g, attempt)).Scan(&post, &author, &proven)
	default:
		return answerstore.ErrForbidden
	}
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (author != previous.Session || !proven) {
		return answerstore.ErrForbidden
	}
	if err != nil {
		return err
	}
	if err := answerstore.Issue(ctx, tx, g, previous); err != nil {
		return err
	}
	if replay, err := answerstore.Reserve(ctx, tx, g, key, post); err != nil || replay != "" && replay != post {
		if err != nil {
			return err
		}
		return answerstore.ErrOtherTarget
	}
	if err := answerstore.RecordAttempt(ctx, tx, g, target, attempt); err != nil {
		return err
	}
	return answerstore.Bind(ctx, tx, g, next)
}
