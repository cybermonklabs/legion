package going

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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

// cardPersonSQL is shortCardPerson of the jsonb SQL expression author.
func cardPersonSQL(author string) string {
	return `coalesce(lower(btrim(case when ` + author + ` ->> 'kind' = 'user' then ` + author + ` ->> 'id' else ` + author + ` ->> 'owner' end,
      E' \t\n\x0b\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000') collate "C"),
    coalesce(` + author + ` ->> 'kind', '') || ':' || coalesce(` + author + ` ->> 'id', ''))`
}

var shortCardStopQuery = `select coalesce(
  (select coalesce(last.data->>'code', $2) from (` + graphstore.LastPartSQL("part.name, part.data", "$1::uuid") + `) last
     where last.name in (` + graphstore.TerminalFrameNamesSQL + `)),
  case when exists (select 1 from ` + graphstore.LiveRunsSQL + ` newer where ` + cardPersonSQL("newer.author") + ` = ` + cardPersonSQL("r.author") + `
    and newer.created_at >= r.created_at and (newer.created_at, newer.id::uuid) > (r.created_at, r.id::uuid)) then $3 else '' end)
from ` + graphstore.RunFactsSQL("$1::uuid") + ` r`

func (s *Server) shortCardStop(ctx context.Context, id string) (string, error) {
	var reason string
	err := s.Deps.Store.Pool.QueryRow(ctx, shortCardStopQuery, id, going.AnswerStopped, going.AnswerSuperseded).Scan(&reason)
	return reason, err
}

func (s *Server) HoldShortCard(ctx context.Context, cancel context.CancelCauseFunc, request GoingRequest) *duty.Hold {
	holder, err := uuid.Parse(request.ID)
	if err != nil {
		cancel(err)
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	acquiring, stopAcquiring := context.WithCancelCause(context.Background())
	defer stopAcquiring(nil)
	stopCancellation := context.AfterFunc(ctx, func() { stopAcquiring(context.Cause(ctx)) })
	defer stopCancellation()
	if deadline, bounded := ctx.Deadline(); bounded {
		var stopDeadline context.CancelFunc
		acquiring, stopDeadline = context.WithDeadline(acquiring, deadline)
		defer stopDeadline()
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
			if ctx.Err() != nil {
				return nil
			}
			hold, err := duty.TryHold(acquiring, s.Deps.Store.Pool, "short-card:"+shortCardPerson(request.Author), holder,
				duty.HoldOptions{TTL: 15 * time.Second, Renew: 2 * time.Second, Margin: 3 * time.Second})
			if err != nil {
				if acquiring.Err() == nil {
					cancel(err)
				}
				return nil
			}
			if hold != nil {
				if ctx.Err() != nil || acquiring.Err() != nil {
					releaseShortCard(hold)
					return nil
				}
				return hold
			}
		case !errors.Is(err, pgx.ErrNoRows):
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

func (s *Server) watchShortCard(ctx context.Context, cancel context.CancelCauseFunc, hold *duty.Hold, id string) func() {
	ctx, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		cancel(err)
		return func() {}
	}
	watching, stop := context.WithCancel(ctx)
	var watchingWork duty.Work
	watchingWork.Go(func() {
		tick := time.NewTicker(shortCardCheck)
		defer tick.Stop()
		for {
			reason, err := s.shortCardStop(watching, id)
			if err != nil {
				if watching.Err() == nil {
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
				cancel(going.Stop{Code: contracts.GoingErrorServerBusy})
				return
			case <-tick.C:
			}
		}
	})
	return func() { stop(); watchingWork.Wait() }
}

func releaseShortCard(hold *duty.Hold) {
	ctx, stop := duty.LeaseCall()
	defer stop()
	if err := hold.Release(ctx); err != nil {
		slog.Warn("dispatch going: release short-card slot", apirefusal.LogFields(err)...)
	}
}
