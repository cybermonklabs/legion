package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/listenerwire"
)

var errEarlierAnswerDelivery = errors.New("an earlier delivery has not been reconciled")

func deliveryAnswerGrant(d resolvedDelivery) answerstore.Grant {
	route := listenerwire.AnswerMessageReply
	if d.post.Kind == listenerwire.DispatchPostComment {
		route = listenerwire.AnswerCommentReply
	}
	return answerstore.Grant{Recipient: d.route, Delivery: d.idempotencyKey, Route: route, Origin: d.post.ID}
}

func answerOriginOf(g answerstore.Grant) listenerwire.AnswerOrigin {
	return listenerwire.AnswerOrigin{Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Origin: g.Origin}
}

func (s *server) sendStoppedAnswerDelivery(ctx context.Context, d resolvedDelivery) (sendOutcome, bool) {
	role, session := "", deref(d.target.SessionID)
	if d.target.redirect != nil {
		role = d.target.redirect.keepForRole
	}
	registration, err := s.deps.Envoy.StoppedAnswerRegistration(ctx, session, role)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		return sendOutcome{}, false
	}
	if err != nil {
		return sendOutcome{failure: "the stopped delivery has no verified receiving principal"}, true
	}
	g := deliveryAnswerGrant(d)
	origin, err := json.Marshal(answerOriginOf(g))
	if err != nil {
		return sendOutcome{failure: "the protected delivery origin could not be encoded"}, true
	}
	var frame map[string]json.RawMessage
	if err := json.Unmarshal(d.frame, &frame); err != nil || frame["event"] == nil || frame["delivery"] == nil || frame["answer_origin"] != nil {
		return sendOutcome{failure: "the protected delivery frame is invalid"}, true
	}
	frame["answer_origin"] = origin
	payload, err := json.Marshal(frame)
	if err != nil {
		return sendOutcome{failure: "the protected delivery frame could not be encoded"}, true
	}
	binding := answerstore.Binding{Session: registration.SessionID, Principal: registration.Principal}
	if err := s.recordAnswerDelivery(ctx, d, g, binding); err != nil {
		return sendOutcome{failure: "the stopped delivery grant could not be recorded: " + err.Error()}, true
	}
	input := listenerSendInput(binding.Session, d.target.Delivery, d.body, d.idempotencyKey, d.urgency, d.wanted, d.wake, payload, d.connectedOnly)
	input.DirectSend = d.directSend
	send, err := s.deps.Envoy.Send(ctx, input)
	outcome := sendOutcome{reached: binding.Session}
	if err != nil {
		outcome.failure = listenerFailureText(err)
		return outcome, true
	}
	if send.Recipient != binding.Session || send.Kept {
		outcome.failure = "the listener did not confirm the bound answer recipient"
		return outcome, true
	}
	outcome.queued, outcome.duplicate = send.State == dispatchenvoy.SendStateStopped, send.Duplicate
	if !send.Duplicate {
		outcome.envelopeID = &send.EnvelopeID
	}
	return outcome, true
}

func (s *server) sendHarnessAnswerDelivery(ctx context.Context, d resolvedDelivery) sendOutcome {
	if s.deps.HarnessSessions == nil || s.deps.Envoy == nil || d.target.forkSession.String() != deref(d.target.SessionID) || d.route == "" {
		return sendOutcome{failure: "the harness delivery has no verified receiving session"}
	}
	registration, err := s.deps.Envoy.LiveMoveRegistration(ctx, *d.target.SessionID)
	if err != nil || registration.SessionID != *d.target.SessionID || registration.RegistrationPrincipal == "" {
		return sendOutcome{failure: "the harness delivery has no verified receiving principal"}
	}
	g := deliveryAnswerGrant(d)
	binding := answerstore.Binding{Session: registration.SessionID, Principal: registration.RegistrationPrincipal}
	err = s.recordAnswerDelivery(ctx, d, g, binding)
	if errors.Is(err, errEarlierAnswerDelivery) && d.attempt > 1 && routeRole(g.Recipient) != "" {
		err = s.transferPendingHarnessAnswer(ctx, g, binding, d.attempt)
	}
	if err != nil {
		return sendOutcome{failure: "the protected delivery could not be recorded: " + err.Error()}
	}
	grant := answerOriginOf(g)
	_, dup, err := s.deps.HarnessSessions.Submit(ctx, d.target.forkSession, legionsession.Input{
		DeliveryID: d.idempotencyKey, Text: d.body, Wake: d.wake != nil && *d.wake, Source: "dispatch", AnswerOrigin: &grant,
	})
	if err != nil {
		return sendOutcome{failure: "the harness did not acknowledge the protected delivery"}
	}
	return sendOutcome{reached: registration.SessionID, duplicate: dup}
}

func (s *server) recordLegacyAnswerDelivery(ctx context.Context, d resolvedDelivery) error {
	if _, err := uuid.Parse(d.post.ID); err != nil || s.deps.Store == nil {
		return nil
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `update delivery_intents set answer_eligible=false
		where post_kind=$1 and post_id=$2 and target=$3 and attempt=$4 and dedupe_id=$5`,
		d.post.Kind, d.post.ID, d.route, d.attempt, d.idempotencyKey)
	if err != nil {
		return err
	}
	g := deliveryAnswerGrant(d)
	protected, err := answerstore.Protected(ctx, tx, g.Route, g.Origin, &g.Recipient)
	if err != nil {
		return err
	}
	if protected {
		return answerstore.ErrForbidden
	}
	return tx.Commit(ctx)
}

func (s *server) recordAnswerDelivery(ctx context.Context, d resolvedDelivery, g answerstore.Grant, binding answerstore.Binding) error {
	id, err := uuid.Parse(g.Origin)
	if err != nil || id.String() != g.Origin || !answerOriginOf(g).Valid() || !fitsIntegerColumn(d.attempt) ||
		d.attempt < 1 || s.deps.Store == nil {
		return answerstore.ErrForbidden
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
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
	if err != nil || actual != g.Delivery {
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
		if !mapped {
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

func (s *server) transferPendingHarnessAnswer(ctx context.Context, g answerstore.Grant, next answerstore.Binding, nextAttempt int) error {
	evidence := s.deps.AnswerTransfer
	if evidence == nil {
		return errors.New("answer transfer evidence is unavailable")
	}
	history, err := answerTransferAttempts(ctx, s.deps.Store.Pool, g)
	if err != nil {
		return err
	}
	if len(history) < 2 || history[0].number != 1 || !establishedAnswerTransfer(history, history[0].session, next.Session, nextAttempt) {
		return errors.New("the original delivery recipient or receiving attempts are not established")
	}
	first := history[0]
	var previous answerstore.Binding
	if first.keyed {
		previous, err = answerstore.Original(ctx, s.deps.Store.Pool, g)
		if err != nil {
			return fmt.Errorf("read the original protected receiving binding: %w", err)
		}
	} else {
		prior, ok := evidence.(PriorAnswerRegistration)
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

// PriorAnswerRegistration identifies the broker principal of an earlier unkeyed attempt from
// its historical registration evidence.
type PriorAnswerRegistration interface {
	OriginalAnswerPrincipal(context.Context, answerstore.Grant, string) (string, error)
}

// AnswerTransferEvidence verifies the deployed releases and settles earlier unkeyed requests.
type AnswerTransferEvidence interface {
	VerifyOhMyPiKeyedRelease(context.Context, answerstore.Grant, answerstore.Binding) error
	VerifyHarnessKeyedRelease(context.Context, answerstore.Grant, answerstore.Binding) error
	DispatchTargets(context.Context, answerstore.Grant) ([]string, error)
	ProbeAnswerReservation(context.Context, string) (AnswerReservationProbe, error)
	DrainUnkeyedAnswer(context.Context, answerstore.Grant, string, int) (UnkeyedAnswerSettlement, error)
}

type AnswerReservationProbe struct {
	CreatedStatus, ReplayStatus             int
	CreatedPost, ReplayedPost, ReplayHeader string
	StoredReplies                           int
}

type UnkeyedAnswerSettlement struct {
	Binding              answerstore.Binding
	Post                 string
	ExitedWithoutRequest bool
}

type answerTransferEvidence = AnswerTransferEvidence
type answerReservationProbe = AnswerReservationProbe
type unkeyedAnswerSettlement = UnkeyedAnswerSettlement

type answerTransferAttempt struct {
	number  int
	session string
	post    string
	mapped  bool
	keyed   bool
	fresh   bool
}

func (s *server) transferAnswerDelivery(
	ctx context.Context, g answerstore.Grant, previous, next answerstore.Binding, nextAttempt int, evidence answerTransferEvidence,
) error {
	if evidence == nil || s.deps.Store == nil || s.deps.Envoy == nil || routeRole(g.Recipient) == "" || g.Delivery == "" ||
		previous.Session == "" || previous.Principal == "" || next.Session == "" || next.Principal == "" ||
		nextAttempt < 2 || !fitsIntegerColumn(nextAttempt) {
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
	before, err := answerTransferAttempts(ctx, s.deps.Store.Pool, g)
	if err != nil {
		return err
	}
	if !establishedAnswerTransfer(before, previous.Session, next.Session, nextAttempt) {
		return errors.New("the delivery's original recipient or runtime attempts are not established")
	}
	settled := make(map[int]unkeyedAnswerSettlement)
	for _, old := range before[:len(before)-1] {
		if old.keyed {
			continue
		}
		var outcome unkeyedAnswerSettlement
		outcome.Post, outcome.Binding, err = answerstore.UnkeyedCallback(ctx, s.deps.Store.Pool, g, old.number, old.session)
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

	registration, err := s.deps.Envoy.LiveMoveRegistration(ctx, next.Session)
	if err != nil {
		return fmt.Errorf("read the harness receiving registration: %w", err)
	}
	if registration.SessionID != next.Session || registration.RegistrationPrincipal != next.Principal {
		return answerstore.ErrForbidden
	}

	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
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
	kind := "message"
	if g.Route == listenerwire.AnswerCommentReply {
		kind = "comment"
	}
	var guard int
	if err := tx.QueryRow(ctx, `select 1 from delivery_intents
		where post_kind=$1 and post_id=$2 and target=$3 and attempt=$4 and dedupe_id=$5 for update`,
		kind, g.Origin, g.Recipient, nextAttempt, g.Delivery).Scan(&guard); err != nil {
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
			if err := s.bindVerifiedPriorAnswer(ctx, tx, g, key, outcome.Binding, next, g.Recipient, old.number); err != nil {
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

func answerTransferAttempts(ctx context.Context, q queryer, g answerstore.Grant) ([]answerTransferAttempt, error) {
	var from string
	switch g.Route {
	case listenerwire.AnswerCommentReply:
		from = `from comment_deliveries d
			left join delivery_intents i on i.post_kind='comment' and i.post_id=d.comment_id and i.target=d.target and i.attempt=d.attempt
			where d.comment_id=$1 and d.target=$2`
	case listenerwire.AnswerMessageReply:
		from = `from message_deliveries d join messages m on m.id=d.message_id
			left join delivery_intents i on i.post_kind='message' and i.post_id=d.message_id and i.target=m.target and i.attempt=d.attempt
			where d.message_id=$1 and m.target=$2`
	default:
		return nil, answerstore.ErrForbidden
	}
	rows, err := q.Query(ctx, `select d.attempt,coalesce(d.session_id,''),coalesce(d.reply_id::text,''),coalesce(i.dedupe_id=$3,false),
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

func (s *server) bindVerifiedPriorAnswer(ctx context.Context, tx pgx.Tx, g answerstore.Grant, key string, previous, next answerstore.Binding, target string, attempt int) error {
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
			for update of d`, g.Origin, target, attempt, previous.Session, g.Delivery).Scan(&post, &author, &proven)
	case listenerwire.AnswerMessageReply:
		err = tx.QueryRow(ctx, `select m.id::text,m.author->>'id',coalesce((m.author->>'proven')::boolean,false)
			from message_deliveries d join messages m on m.id=d.reply_id
			join delivery_intents i on i.post_kind='message' and i.post_id=d.message_id and i.attempt=d.attempt
			where d.message_id=$1 and i.target=$2 and d.attempt=$3 and d.session_id=$4
			and i.dedupe_id=$5 and d.state='sent' and m.author->>'kind'='session' and m.in_reply_to=d.message_id
			and not exists (select 1 from message_deliveries x where x.message_id=d.message_id
				and x.attempt<>d.attempt and x.reply_id is not null and x.reply_id<>d.reply_id)
			for update of d`, g.Origin, target, attempt, previous.Session, g.Delivery).Scan(&post, &author, &proven)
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

// terminalAnswerHTTPClient uses the endpoint and authenticated client supplied by the caller's
// deployment authority. It reads a committed seal. It does not hold the authority to seal.
type terminalAnswerHTTPClient struct {
	endpoint string
	client   *http.Client
	current  func(context.Context, listenerwire.AnswerTerminalSubject) error
}

func (c terminalAnswerHTTPClient) read(ctx context.Context, g answerstore.Grant, previous answerstore.Binding,
	attempt int, subject listenerwire.AnswerTerminalSubject,
) (UnkeyedAnswerSettlement, error) {
	if c.client == nil || c.current == nil || subject.Session != previous.Session ||
		subject.Principal != previous.Principal || subject.Attempt != attempt || subject.Origin != answerOriginOf(g) || !subject.Valid() {
		return UnkeyedAnswerSettlement{}, answerstore.ErrForbidden
	}
	destination, err := url.Parse(c.endpoint)
	if err != nil || destination.Scheme != "https" || destination.Hostname() == "" || destination.User != nil ||
		destination.Fragment != "" || destination.RawQuery != "" || destination.ForceQuery || destination.Opaque != "" {
		return UnkeyedAnswerSettlement{}, answerstore.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request := listenerwire.AnswerTerminalRequest{
		Subject: subject, Challenge: rand.Text(), Operation: listenerwire.AnswerTerminalRead,
	}
	data, err := json.Marshal(request)
	if err != nil {
		return UnkeyedAnswerSettlement{}, err
	}
	input, err := http.NewRequestWithContext(ctx, http.MethodPost, destination.String(), bytes.NewReader(data))
	if err != nil {
		return UnkeyedAnswerSettlement{}, err
	}
	input.Header.Set("Content-Type", "application/json")
	input.Header.Set("Accept", "application/json")
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(input)
	if err != nil {
		return UnkeyedAnswerSettlement{}, fmt.Errorf("read the daemon's terminal writer evidence: %w", err)
	}
	defer response.Body.Close()
	media, _, mediaErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.StatusCode != http.StatusOK || response.TLS == nil || len(response.TLS.VerifiedChains) == 0 ||
		mediaErr != nil || media != "application/json" {
		return UnkeyedAnswerSettlement{}, answerstore.ErrForbidden
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, listenerwire.AnswerTerminalWireLimit+1))
	if err != nil || len(body) > listenerwire.AnswerTerminalWireLimit {
		return UnkeyedAnswerSettlement{}, errors.New("the terminal writer receipt could not be read within its bound")
	}
	var receipt listenerwire.AnswerTerminalResponse
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&receipt); err != nil || dec.Decode(new(any)) != io.EOF ||
		receipt.Request != request || !receipt.ExitedWithoutRequest {
		return UnkeyedAnswerSettlement{}, answerstore.ErrForbidden
	}
	if err := c.current(ctx, subject); err != nil {
		return UnkeyedAnswerSettlement{}, fmt.Errorf("verify that the answer assignment is still current: %w", err)
	}
	return UnkeyedAnswerSettlement{Binding: previous, ExitedWithoutRequest: true}, nil
}
