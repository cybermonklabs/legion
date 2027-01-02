package delivery

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

type mergeWindowDecisionsV2 struct {
	Events          []mergeWindowDecisionEventV2 `json:"events" nullable:"false"`
	RepositoryReads mergeWindowRepositoryReadsV2 `json:"repository_reads"`
}

type mergeWindowRepositoryReadsV2 struct {
	ReadAt                    *time.Time `json:"read_at"`
	CompleteReadAt            *time.Time `json:"complete_read_at"`
	GitHubReadinessCompleteAt *time.Time `json:"github_readiness_complete_at"`
}

type mergeWindowDecisionEventV2 struct {
	Number        int                   `json:"number"`
	Head          string                `json:"head"`
	Kind          string                `json:"kind" enum:"push,closed,reopened,convert_to_draft,ready_for_review,approved,changes_requested,review_dismissed,added_to_merge_queue,removed_from_merge_queue,base_ref_changed,main_push,ruleset_changed,check_run,labeled,unlabeled,rank,issue_link,result,design_gate,group_started,group_ended,peer_read_decision"`
	Source        string                `json:"source" enum:"github,dispatch"`
	SourceID      string                `json:"source_id"`
	EventAt       time.Time             `json:"event_at"`
	DecidedAt     *time.Time            `json:"decided_at"`
	PeerReadUntil *time.Time            `json:"peer_read_until,omitempty"`
	Verdict       string                `json:"verdict" enum:",held,free,unread"`
	Changed       bool                  `json:"changed"`
	Mergeable     string                `json:"mergeable"`
	Holders       []mergeWindowHolderV2 `json:"holders" nullable:"false"`
}

type mergeWindowHolderV2 struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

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
