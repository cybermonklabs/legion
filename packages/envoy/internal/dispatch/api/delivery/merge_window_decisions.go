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
		decisions.RepositoryReads, err = readMergeWindowRepositoryReads(r.Context(), tx, repo)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, decisions)
}

func readMergeWindowRepositoryReads(ctx context.Context, tx pgx.Tx, repo string) (mergeWindowRepositoryReadsV2, error) {
	repository, err := delivery.ReadWindowRepository(ctx, tx, repo)
	if err != nil || repository == nil {
		return mergeWindowRepositoryReadsV2{}, err
	}
	return mergeWindowRepositoryReadsV2{
		ReadAt:                    &repository.ReadAt,
		CompleteReadAt:            repository.CompleteReadAt,
		GitHubReadinessCompleteAt: repository.GitHubReadinessCompleteAt,
	}, nil
}

const (
	mergeWindowDecisionsSelect = `select id, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, mergeable, holders, peer_read_until`
	mergeWindowDecisionsDay    = `from merge_window_events where repo = $1 and event_at >= $2 and event_at < $3`
)

func mergeWindowDecisionEvents(ctx context.Context, tx pgx.Tx, repo string, day time.Time) ([]mergeWindowDecisionEventV2, error) {
	rows, err := tx.Query(ctx, mergeWindowDecisionsSelect+` `+mergeWindowDecisionsDay+` order by event_at, id`, windowDayArguments(repo, day)...)
	if err != nil {
		return nil, err
	}
	events, err := pgx.CollectRows(rows, scanMergeWindowDecision)
	return windowRows(events), err
}

func scanMergeWindowDecision(row pgx.CollectableRow) (windowRow[mergeWindowDecisionEventV2], error) {
	var stored windowRow[mergeWindowDecisionEventV2]
	event := &stored.row
	err := row.Scan(&stored.id, &event.Number, &event.Head, &event.Kind, &event.Source, &event.SourceID, &event.EventAt, &event.DecidedAt,
		&event.Verdict, &event.Changed, &event.Mergeable, &event.Holders, &event.PeerReadUntil)
	if event.Holders == nil {
		event.Holders = []mergeWindowHolderV2{}
	}
	return stored, err
}
