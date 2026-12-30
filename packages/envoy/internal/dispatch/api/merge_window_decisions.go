package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeWindowDecisionsV2 struct {
	Events []mergeWindowDecisionEventV2 `json:"events" nullable:"false"`
}

type mergeWindowDecisionEventV2 struct {
	Number        int                   `json:"number"`
	Head          string                `json:"head"`
	Kind          string                `json:"kind" enum:"push,closed,reopened,convert_to_draft,ready_for_review,approved,changes_requested,review_dismissed,added_to_merge_queue,removed_from_merge_queue,base_ref_changed,main_push,check_run,labeled,unlabeled,rank,issue_link,result,design_gate,group_started,group_ended,peer_read_decision"`
	Source        string                `json:"source" enum:"github,dispatch"`
	SourceID      string                `json:"source_id" description:"The source event's recorded id. For group_started and group_ended, it is the staging id, or empty when hidden or missing for a reader who does not see every project."`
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

func (s *server) getMergeWindowDecisions(w http.ResponseWriter, r *http.Request) {
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	ctx, tx, viewer, err := s.BeginItemRead(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	open, err := s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !open {
		core.WriteJSON(w, http.StatusOK, mergeWindowDecisionsV2{Events: []mergeWindowDecisionEventV2{}})
		return
	}
	events, err := readMergeWindowEvents(ctx, tx, repo, day)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var numbers []int
	for _, event := range events {
		numbers = append(numbers, event.Number)
		for _, holder := range event.Holders {
			numbers = append(numbers, holder.Number)
		}
	}
	visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, numbers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events = slices.DeleteFunc(events, func(e mergeWindowDecisionEventV2) bool { return e.Number > 0 && !visible.sees(e.Number) })
	for i := range events {
		events[i].Holders = slices.DeleteFunc(events[i].Holders, func(h mergeWindowHolderV2) bool { return !visible.sees(h.Number) })
	}
	if !visible.all {
		var ids []string
		for _, event := range events {
			if event.Kind == "group_started" || event.Kind == "group_ended" {
				ids = append(ids, event.SourceID)
			}
		}
		stagings, err := readableMergeBotStagings(ctx, tx, repo, ids)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		for i := range events {
			event := &events[i]
			if (event.Kind == "group_started" || event.Kind == "group_ended") && !stagings[event.SourceID] {
				event.SourceID = ""
			}
		}
	}
	core.WriteJSON(w, http.StatusOK, mergeWindowDecisionsV2{Events: events})
}

func readMergeWindowEvents(ctx context.Context, q store.Queryer, repo string, day time.Time) ([]mergeWindowDecisionEventV2, error) {
	rows, err := q.Query(ctx, `select number, head, kind, source, source_id, event_at, decided_at, verdict, changed, mergeable, holders, peer_read_until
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
