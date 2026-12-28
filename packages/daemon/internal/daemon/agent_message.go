package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The deduplication mark and the pending delivery commit together.
const releasedAgentSource = string(record.OutboxKindAgentMessage)

// releasedWakes keeps the target session on the outbox row through a pause,
// a retry or a restart. The claim token alone can name a later conversation.
type releasedWakes struct {
	outbox *outbox
	now    func() time.Time
	log    *slog.Logger
}

func (w releasedWakes) Wake(ctx context.Context, wake answerloop.Wake) error {
	queued := false
	// The write is its own transaction (store.Transact), which runs the commit hook the row's
	// write registers once it commits.
	if err := store.Transact(ctx, w.outbox.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := w.outbox.records.MarkProcessed(ctx, tx, releasedAgentSource, wake.Key)
		if err != nil || !fresh {
			return err
		}
		row, err := record.NewOutboxRow(wake.Issue, record.AgentMessage{Role: wake.Role, Claim: wake.Token, Session: wake.Session,
			Text: wake.Text, Decision: wake.Decision}, w.now())
		if err != nil {
			return fmt.Errorf("the message %s for the released %s: %w", wake.Key, wake.Session, err)
		}
		queued = true
		return w.outbox.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("give the message %s to the released %s: %w", wake.Key, wake.Session, err)
	}
	if queued {
		w.log.Info("answers: a message for a released agent is queued to wake it", "key", wake.Key, "issue", wake.Issue,
			"role", wake.Role, "session", wake.Session)
	}
	return nil
}

// A pause holds this row until resume. Only the session on the row may
// receive it. A claim that has ended uses the undelivered decision route.
func (r *outbox) agentMessage(ctx context.Context, row record.OutboxRow, payload record.AgentMessage) error {
	if r.notices == nil {
		return errors.New("agent message executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("agent message executor has no claim supervisor")
	}
	// The row names the agent's own claim, a numbered agent's too. A row that a daemon before the
	// field queued names none, and stands for its role's own token.
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "session", payload.Session}
	decision := r.carriedDecision(row, payload, token)
	if decision != nil {
		attributes = append(attributes, "decision", decision.ID)
	}
	finish := func(ctx context.Context, delivered bool, _ uint64) error {
		if !delivered {
			if err := r.passUndelivered(ctx, decision); err != nil {
				return err
			}
		}
		return r.finishAgentMessage(ctx, row)
	}
	// Listener acceptance and row completion are separate commits. A restart
	// can find the original session abandoned after the listener accepted it.
	if first := row.FirstPublish; first != nil && first.NoticeRecorded {
		if first.DedupeKey != record.OutboxPublishKey(row.ID, row.CreatedAt) || payload.Session == "" ||
			(first.NoticeRecipient != "" && first.NoticeRecipient != payload.Session) {
			return fmt.Errorf("agent message %d: recorded acceptance does not match the addressed session", row.ID)
		}
		return finish(ctx, true, 0)
	}
	if prior, sent := r.sentBefore(ctx, row); sent && prior.holder == payload.Session {
		return finish(ctx, true, 0)
	}
	protected := payload.Session != "" && (row.FirstPublish != nil && row.FirstPublish.WakeProtocol ||
		r.sessionWakeOutcomes && row.FirstPublish == nil && row.Attempts == 0)
	var send func(context.Context) (string, error)
	if protected {
		first, err := r.beginSessionWake(ctx, row, payload)
		if err != nil {
			return err
		}
		settle := func(ctx context.Context, state string) error {
			return r.settleSessionWake(ctx, row, token, payload, first, state, decision)
		}
		if first.StreamSeq != 0 {
			observed, err := r.askSessionWake(ctx, row, payload.Session, &first, listenerwire.WakeRead)
			if err != nil {
				return err
			}
			if observed.State != listenerwire.WakeOpen {
				return settle(ctx, observed.State)
			}
		}
		var winner string
		send = func(ctx context.Context) (string, error) {
			m := heldMessage{token: token, session: payload.Session, what: "the original session wake"}
			if err := r.sessionNoticeReady(ctx, m, first.DedupeKey); err != nil {
				return "", err
			}
			outcome, err := r.askSessionWake(ctx, row, payload.Session, &first, listenerwire.WakeOriginal)
			winner = outcome.State
			return payload.Session, err
		}
		finish = func(ctx context.Context, delivered bool, _ uint64) error {
			if !delivered {
				outcome, err := r.askSessionWake(ctx, row, payload.Session, &first, listenerwire.WakeFallback)
				if err != nil {
					return err
				}
				winner = outcome.State
			}
			return settle(ctx, winner)
		}
	}
	if first := row.FirstPublish; !protected && first != nil && payload.Session != "" {
		if first.DedupeKey != record.OutboxPublishKey(row.ID, row.CreatedAt) || r.wakeHistory == nil {
			return fmt.Errorf("agent message %d: cannot reconcile its original key", row.ID)
		}
		stored, err := r.wakeHistory().StoredWake(ctx, *first, r.project, payload.Session, dispatch.DaemonSession(r.dispatchProject))
		if err != nil {
			return fmt.Errorf("reconcile wake %d: %w", row.ID, err)
		}
		if stored {
			r.recordRoleNotice(ctx, row, notify.RoleTopicPrefix+string(token), first.Message, payload.Session, false,
				json.RawMessage(first.Payload), first.DedupeKey, []claim.Role{payload.Role})
			return finish(ctx, true, 0)
		}
		if r.sessionWakeOutcomes {
			return wait.Errorf("outbox row %d waits for a positive receipt for its legacy wake", row.ID)
		}
	}
	if !protected && r.sessionWakeOutcomes && payload.Session != "" {
		return wait.Errorf("outbox row %d has no proof that its legacy wake was never attempted", row.ID)
	}
	abandoned := payload.Abandoned // Rows written before the session history migration.
	if !abandoned && payload.Session != "" {
		abandoned, err = store.ReadOnly(ctx, r.pool, "look up the abandoned session of a wake", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found bool
			err := tx.QueryRow(ctx, `select exists (select from abandoned_answer_sessions
				where claim=$1 and issue=$2 and role=$3 and session=$4)`, string(token), row.Issue, string(payload.Role), payload.Session).Scan(&found)
			return found, err
		})
		if err != nil {
			return fmt.Errorf("look up abandonment of %s: %w", payload.Session, err)
		}
	}
	if abandoned {
		return finish(ctx, false, 0)
	}
	err = r.deliverHeld(ctx, row, heldMessage{token: token, role: payload.Role, session: payload.Session,
		what: fmt.Sprintf("the message for the released %s of %s", payload.Role, row.Issue), message: payload.Text,
		attributes: attributes,
		end: finish,
		send: send,
		claimEnded: "outbox message for a released agent finished undelivered: the claim ended, failed or abandoned the addressed session",
		delivered:  "outbox message for a released agent delivered"})
	if protected && errors.Is(err, notify.ErrRefused) {
		return finish(ctx, false, 0)
	}
	return err
}

func (r *outbox) finishAgentMessage(ctx context.Context, row record.OutboxRow) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.finishAgentMessageWithin(ctx, tx, row)
	})
}

func (r *outbox) finishAgentMessageWithin(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if err := r.recordOwedNotice(ctx, tx, row); err != nil {
		return err
	}
	return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
}

// Phase owners start during the resume pass. A root architect can be
// stopped outside its own phase. Use the same session wake the listener
// would report, keyed by this row so a retry cannot start it twice.
func (r *outbox) resumeForMessage(ctx context.Context, row record.OutboxRow, m heldMessage) error {
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	result, err := intake.ApplyFact(ctx, r.pool, releasedAgentSource, key, intake.ListenerWake{
		Kind: intake.ListenerWakeAgent, Session: m.session, At: row.CreatedAt, Report: key,
	}, r.handlers...)
	if err != nil {
		return fmt.Errorf("wake session %s: %w", m.session, err)
	}
	if result.Refusal != nil {
		return fmt.Errorf("wake session %s refused: %v", m.session, result.Refusal)
	}
	return wait.Routine(wait.Errorf("%s waits for session %s to resume", m.what, m.session))
}

// Checking the role holder alone leaves a race with a fresh-session retry.
// The daemon sends its own notice directly to the recorded session. It is
// never a delegated answer, and must not re-enter the answer loop.
func (r *outbox) sendSessionNotice(ctx context.Context, row record.OutboxRow, m heldMessage, message string) (string, error) {
	publisher, ok := r.notices.(answerloop.Envoy)
	if !ok {
		return "", errors.New("the agent message publisher cannot send to a session")
	}
	topic := notify.RoleTopicPrefix + string(m.token)
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	if err := r.sessionNoticeReady(ctx, m, key); err != nil {
		return "", err
	}
	message, payload, key, err := r.firstPublish(ctx, row, message, message, key)
	if err != nil {
		return "", err
	}
	if err := publisher.Send(ctx, notify.Message{
		Target: m.session, SourceSession: dispatch.DaemonSession(r.dispatchProject), Text: message,
		IdempotencyKey: key, ConnectedOnly: true,
	}); err != nil {
		return "", err
	}
	r.recordRoleNotice(ctx, row, topic, message, m.session, false, payload, key, []claim.Role{m.role})
	return m.session, nil
}

func (r *outbox) sessionNoticeReady(ctx context.Context, m heldMessage, key string) error {
	if err := r.heldBack(ctx, notify.RoleTopicPrefix+string(m.token), key); err != nil {
		return err
	}
	holder, state, err := r.notices.RoleHolder(ctx, string(m.token))
	if err != nil {
		return err
	}
	if holder != m.session || state != notify.StateLive {
		return wait.Errorf("%s waits for %s to hold %s live, found %s", m.what, m.session, m.token, holderNamed(holder, state))
	}
	return nil
}

// carriedDecision is the person's decision an agent_message row carries
// (record.AgentMessage.Decision), as the decision of the agent's conversation the row names for
// token, the claim the row is for; nil for a row that carries none.
func (r *outbox) carriedDecision(row record.OutboxRow, payload record.AgentMessage, token claim.Token) *answerloop.Decision {
	d := payload.Decision
	if d == nil {
		return nil
	}
	return &answerloop.Decision{AgentMessageDecision: *d, Conversation: store.AgentConversation{
		Session: payload.Session, Project: r.project, Issue: row.Issue, Role: payload.Role, Token: token}}
}

// passRefusedDecision passes on the decision an agent_message row carries whose message the
// listener refused for the message itself (finishRefused): no session of the claim is ever handed
// that message, so the row ends undelivered, and its decision goes on as at each of agentMessage's
// undelivered ends (passUndelivered), or it would reach nobody.
func (r *outbox) passRefusedDecision(ctx context.Context, row record.OutboxRow) error {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	message, ok := payload.(record.AgentMessage)
	if !ok {
		return fmt.Errorf("outbox row %d of kind %s holds %T, not an agent message", row.ID, row.Kind, payload)
	}
	if message.Session != "" && (r.sessionWakeOutcomes || row.FirstPublish != nil && row.FirstPublish.WakeProtocol) {
		return fmt.Errorf("outbox row %d cannot settle a session wake from an unproved refusal", row.ID)
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, message.Role, message.Claim)
	if err != nil {
		return fmt.Errorf("the %s of %s: %w", message.Role, row.Issue, err)
	}
	return r.passUndelivered(ctx, r.carriedDecision(row, message, token))
}

// passUndelivered passes on decision, the person's decision a message ends undelivered with, as
// the decision of an agent that is not released is passed on (routedDecisions, answerloop's
// Decisions): the agent-decision notice, to the architect that owns the issue while it holds its
// role, else to the controller, unless the parked-decision relay carries it, as the answer loop
// read once where it gave the decision to the wake (record.AgentMessageDecision.Relayed,
// routedDecisions.Pass) rather than as the relay would read the tree now. That pass is marked by
// the decision's id, so a row retried after a stop between the pass and its finish passes nothing
// again. A message that carries no decision passes nothing.
func (r *outbox) passUndelivered(ctx context.Context, decision *answerloop.Decision) error {
	if decision == nil {
		return nil
	}
	return routedDecisions{outbox: r, now: r.now, log: r.log}.Pass(ctx, *decision)
}
