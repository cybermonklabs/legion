package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

const shortCardCheck = 100 * time.Millisecond

func shortCardPerson(author model.Actor) string {
	switch {
	case author.Kind == "user":
		return model.CanonicalLogin(author.ID)
	case author.Owner != nil:
		return model.CanonicalLogin(*author.Owner)
	default:
		return author.Kind + ":" + author.ID
	}
}

var shortCardStopQuery = `select coalesce(
  (select coalesce(e.data->>'code', $2) from going_events e
     where e.request_id = r.id and e.name in (` + graphstore.TerminalFrameNamesSQL + `)),
  case when exists (select 1 from going_requests newer where newer.card_person = r.card_person
    and (newer.created_at, newer.id) > (r.created_at, r.id)) then $3 else '' end)
from going_requests r where r.id = $1::uuid`

func (s *server) shortCardStop(ctx context.Context, id string) (string, error) {
	var reason string
	err := s.deps.Store.Pool.QueryRow(ctx, shortCardStopQuery, id, going.AnswerStopped, going.AnswerSuperseded).Scan(&reason)
	return reason, err
}

func (s *server) holdShortCard(ctx context.Context, cancel context.CancelCauseFunc, request goingRequest) *duty.Hold {
	holder, err := uuid.Parse(request.ID)
	if err != nil {
		cancel(err)
		return nil
	}
	tick := time.NewTicker(shortCardCheck)
	defer tick.Stop()
	for {
		reason, err := s.shortCardStop(ctx, request.ID)
		switch {
		case reason != "":
			cancel(going.Stop{Code: reason})
			return nil
		case err == nil:
			hold, err := duty.TryHold(ctx, s.deps.Store.Pool, "short-card:"+shortCardPerson(request.Author), holder,
				duty.HoldOptions{TTL: 15 * time.Second, Renew: 2 * time.Second, Margin: 3 * time.Second})
			if err != nil {
				slog.Warn("dispatch going: hold the person's short-card slot", "request", request.ID, "error", err)
				cancel(err)
				return nil
			}
			if hold != nil {
				return hold
			}
		case !errors.Is(err, pgx.ErrNoRows):
			slog.Warn("dispatch going: read whether the short card stopped", "request", request.ID, "error", err)
			cancel(err)
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (s *server) watchShortCard(ctx context.Context, cancel context.CancelCauseFunc, hold *duty.Hold, id string) func() {
	// The watcher and answerer acquire database connections concurrently.
	ctx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		slog.Warn("dispatch going: watch the short card", "request", id, "error", err)
		cancel(err)
		return func() {}
	}
	watching, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(shortCardCheck)
		defer tick.Stop()
		for {
			reason, err := s.shortCardStop(watching, id)
			if err != nil {
				if watching.Err() == nil {
					slog.Warn("dispatch going: read whether the short card stopped", "request", id, "error", err)
					cancel(err)
				}
				return
			}
			if reason != "" {
				cancel(going.Stop{Code: reason})
				return
			}
			select {
			case <-watching.Done():
				return
			case <-hold.Lost():
				slog.Warn("dispatch going: the short card lost its person's slot", "request", id)
				cancel(going.Stop{Code: contracts.GoingErrorServerBusy})
				return
			case <-tick.C:
			}
		}
	}()
	return func() { stop(); <-done }
}

func releaseShortCard(hold *duty.Hold) {
	ctx, stop := duty.LeaseCall()
	defer stop()
	if err := hold.Release(ctx); err != nil {
		slog.Warn("dispatch going: release short-card slot", "error", err)
	}
}
