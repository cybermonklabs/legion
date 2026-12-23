package api

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// mergeWindowDecisionsV2 is GET /api/v2/merge-window/decisions's answer: the merge window's
// decision journal of the repository on the day, oldest first.
type mergeWindowDecisionsV2 struct {
	Events []mergeWindowDecisionEventV2 `json:"events" nullable:"false"`
}

// mergeWindowDecisionEventV2 is one row of merge_window_events: an event that can change a pull
// request's verdict, and what the pass of the window that judged it decided, decided_at null
// until one has.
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

// mergeWindowHolderV2 is one pull request a held verdict names, at the head it holds at.
type mergeWindowHolderV2 struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// mergeWindowDecisionsRefusals are the refusals of the merge-bot day reads' query
// (parseMergeBotDay). Every Dispatch holds the journal, so none is FEATURE_OFF.
var mergeWindowDecisionsRefusals = []apicode.Refusal{
	undeclaredKeyRefusal, repositoryPathInvalidRefusal,
	{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery},
}

// getMergeWindowDecisions answers GET /api/v2/merge-window/decisions: the rows of
// merge_window_events of repo whose event_at falls in the UTC day, by event_at and then id. It
// writes nothing.
func (s *server) getMergeWindowDecisions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	repo, day, ok := parseMergeBotDay(w, r)
	if !ok {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), `select number, head, kind, source, source_id, event_at, decided_at, verdict, changed, mergeable, holders, peer_read_until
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
	WriteJSON(w, http.StatusOK, mergeWindowDecisionsV2{Events: events})
}
