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

// shortCardStopQuery tests the state of the newer answers outside their read: with the state in it, the planner can take
// graph_nodes_interaction_live, which leads to the newer answers of every person, for graph_nodes_short_answer_person.
var shortCardStopQuery = `select coalesce(
  (select coalesce(last.data->>'code', $2) from (` + graphstore.LastPartSQL("part.name, part.data", "$1::uuid") + `) last
     where last.name in (` + graphstore.TerminalFrameNamesSQL + `)),
  case when exists (select 1 from (select newer.state from going_request_nodes newer where newer.card_person = r.card_person
    and newer.created_at >= r.created_at and (newer.created_at, newer.id::uuid) > (r.created_at, r.id::uuid) offset 0) asked
    where asked.state <> '` + graphstore.StateGone + `') then $3 else '' end)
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
