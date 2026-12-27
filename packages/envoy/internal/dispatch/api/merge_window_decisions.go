package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type mergeWindowDecisionsV2 struct {
	Events []mergeWindowDecisionEventV2 `json:"events" nullable:"false"`
}

type mergeWindowDecisionEventV2 struct {
	Number        int                   `json:"number"`
	Head          string                `json:"head"`
	Kind          string                `json:"kind" enum:"push,closed,reopened,convert_to_draft,ready_for_review,approved,changes_requested,review_dismissed,added_to_merge_queue,removed_from_merge_queue,base_ref_changed,main_push,check_run,labeled,unlabeled,rank,issue_link,result,design_gate,group_started,group_ended,peer_read_decision"`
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
	undeclaredKeyRefusal, repositoryPathInvalidRefusal,
	{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery},
}

func (s *server) getMergeWindowDecisions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	ctx, pool, viewer, err := s.beginItemRead(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer pool.Rollback(ctx)
	rows, err := pool.Query(ctx, `select number, head, kind, source, source_id, event_at, decided_at, verdict, changed, mergeable, holders, peer_read_until
		from merge_window_events where repo = $1 and event_at >= $2 and event_at < $3 order by event_at, id`, repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeWindowDecisionEventV2, error) {
		var event mergeWindowDecisionEventV2
		err := row.Scan(&event.Number, &event.Head, &event.Kind, &event.Source, &event.SourceID, &event.EventAt, &event.DecidedAt,
			&event.Verdict, &event.Changed, &event.Mergeable, &event.Holders, &event.PeerReadUntil)
		if event.Holders == nil {
			event.Holders = []mergeWindowHolderV2{}
		}
		return event, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var numbers []int
	for _, event := range events {
		numbers = append(numbers, event.Number)
		for _, holder := range event.Holders {
			numbers = append(numbers, holder.Number)
		}
	}
	visible, err := s.readMergeBotVisibility(ctx, pool, viewer, repo, numbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	events = slices.DeleteFunc(events, func(e mergeWindowDecisionEventV2) bool { return e.Number > 0 && !visible.sees(e.Number) })
	for i := range events {
		events[i].Holders = slices.DeleteFunc(events[i].Holders, func(h mergeWindowHolderV2) bool { return !visible.sees(h.Number) })
	}
	WriteJSON(w, http.StatusOK, mergeWindowDecisionsV2{Events: events})
}
