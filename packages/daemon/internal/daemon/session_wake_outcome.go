package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var errSessionWakeReservation = errors.New("reserve the original session wake")

type sessionWakePublisher interface {
	Send(context.Context, notify.Message) error
	SessionWake(context.Context, listenerwire.SessionWakeRequest) (listenerwire.SessionWakeResponse, error)
}

func (r *outbox) beginSessionWake(ctx context.Context, row record.OutboxRow, payload record.AgentMessage) (record.FirstPublish, error) {
	if row.FirstPublish != nil {
		if !row.FirstPublish.WakeProtocol || row.FirstPublish.DedupeKey != record.OutboxPublishKey(row.ID, row.CreatedAt) {
			return record.FirstPublish{}, fmt.Errorf("outbox row %d has a different original session wake", row.ID)
		}
		return *row.FirstPublish, nil
	}
	message := payload.Text
	if payload.Role == claim.RoleReviewer {
		message += reviewround.Contract("", r.commentReviews())
	}
	text, err := json.Marshal(message)
	if err != nil {
		return record.FirstPublish{}, err
	}
	first := record.FirstPublish{Message: message, Payload: string(text), DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt), WakeProtocol: true}
	var kept record.FirstPublish
	bounded, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	if err := store.Transact(bounded, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		kept, err = r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, first, nil)
		return err
	}); err != nil {
		return record.FirstPublish{}, fmt.Errorf("%w: %w", errSessionWakeReservation, err)
	}
	if !kept.WakeProtocol || kept.DedupeKey != first.DedupeKey {
		return record.FirstPublish{}, fmt.Errorf("outbox row %d was already attempted on the legacy route", row.ID)
	}
	return kept, nil
}

func (r *outbox) askSessionWake(ctx context.Context, row record.OutboxRow, session string, first *record.FirstPublish, action string) (listenerwire.SessionWakeResponse, error) {
	publisher := r.sessionWakeSender
	if publisher == nil {
		return listenerwire.SessionWakeResponse{}, fmt.Errorf("the listener client cannot decide session wakes")
	}
	request := listenerwire.SessionWakeRequest{Action: action, Delivery: listenerwire.SessionWakeDelivery{
		Sender: dispatch.DaemonSession(r.dispatchProject), Key: first.DedupeKey, Session: session, Text: first.Message,
	}}
	if first.StreamSeq == 0 {
		request.Action = listenerwire.WakePrepare
		prepared, err := publisher.SessionWake(ctx, request)
		if err != nil {
			return listenerwire.SessionWakeResponse{}, err
		}
		if prepared.State != listenerwire.WakeOpen {
			return listenerwire.SessionWakeResponse{}, fmt.Errorf("outbox row %d: the listener did not open its session wake", row.ID)
		}
		err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.BindSessionWake(ctx, tx, row, prepared.Guard.Stream, prepared.Guard.Sequence)
		})
		if err != nil {
			return listenerwire.SessionWakeResponse{}, err
		}
		first.StreamCreated, first.StreamSeq = prepared.Guard.Stream, prepared.Guard.Sequence
	}
	request.Action = action
	request.Guard = listenerwire.SessionWakeGuard{Stream: first.StreamCreated, Sequence: first.StreamSeq}
	return publisher.SessionWake(ctx, request)
}

func (r *outbox) settleSessionWake(ctx context.Context, row record.OutboxRow, token claim.Token, payload record.AgentMessage, first record.FirstPublish, state string, decision *answerloop.Decision) error {
	switch state {
	case listenerwire.WakeOriginal:
		r.recordRoleNotice(ctx, row, notify.RoleTopicPrefix+string(token), first, notify.Published{Holder: payload.Session},
			json.RawMessage(first.Payload), []claim.Role{payload.Role})
	case listenerwire.WakeFallback:
		return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if decision != nil {
				route := routedDecisions{outbox: r, now: r.now, log: r.log}
				if err := route.passWithin(ctx, tx, *decision, func(context.Context, pgx.Tx) (bool, error) { return decision.Relayed, nil }); err != nil {
					return err
				}
			}
			return r.finishAgentMessageWithin(ctx, tx, row)
		})
	default:
		return fmt.Errorf("outbox row %d has no terminal session wake outcome", row.ID)
	}
	return r.finishAgentMessage(ctx, row)
}
