package delivery

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var mergeWindowDecisionsRefusals = []apicode.Refusal{
	core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
	{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery},
}

func (s *Server) getMergeWindowDecisions(w http.ResponseWriter, r *http.Request) {
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var decisions mergeWindowDecisionsV2
	err = pool.InSnapshot(r.Context(), func(tx pgx.Tx) (err error) {
		if decisions.Events, err = mergeWindowDecisionEvents(r.Context(), tx, repo, day); err != nil {
			return err
		}
		repository, err := delivery.ReadWindowRepository(r.Context(), tx, repo)
		if err != nil || repository == nil {
			return err
		}
		decisions.RepositoryReads = mergeWindowRepositoryReadsV2{
			ReadAt:                    &repository.ReadAt,
			CompleteReadAt:            repository.CompleteReadAt,
			GitHubReadinessCompleteAt: repository.GitHubReadinessCompleteAt,
		}
		return nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, decisions)
}

func mergeWindowDecisionEvents(ctx context.Context, tx pgx.Tx, repo string, day time.Time) ([]mergeWindowDecisionEventV2, error) {
	rows, err := tx.Query(ctx, `select number, head, kind, source, source_id, event_at, decided_at, verdict, changed, mergeable, holders, peer_read_until
		from merge_window_events where repo = $1 and event_at >= $2 and event_at < $3 order by event_at, id`, repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeWindowDecisionEventV2, error) {
		var event mergeWindowDecisionEventV2
		err := row.Scan(&event.Number, &event.Head, &event.Kind, &event.Source, &event.SourceID, &event.EventAt, &event.DecidedAt,
			&event.Verdict, &event.Changed, &event.Mergeable, &event.Holders, &event.PeerReadUntil)
		if event.Holders == nil {
			event.Holders = []mergeWindowHolderV2{}
		}
		return event, err
	})
}
