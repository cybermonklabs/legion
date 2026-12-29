package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeWindowDecisionsV2 struct {
	Events               []mergeWindowDecisionEventV2 `json:"events" nullable:"false"`
	LatestCommittedInput *mergeWindowInputV2          `json:"latest_committed_input,omitempty"`
	PassHistory          *mergeWindowPassHistoryV2    `json:"pass_history,omitempty"`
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
	LabelName     *string               `json:"label_name,omitempty"`
	ActorLogin    *string               `json:"actor_login,omitempty"`
	ActorAppID    *int64                `json:"actor_app_id,omitempty"`
}

type mergeWindowHolderV2 struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type mergeWindowInputV2 struct {
	Input     string    `json:"input"`
	DecidedAt time.Time `json:"decided_at"`
	Judgement int64     `json:"judgement"`
	PassID    *int64    `json:"pass_id,omitempty"`
}

type mergeWindowPassHistoryV2 struct {
	Number          int                 `json:"number"`
	ObservedAt      time.Time           `json:"observed_at"`
	ThroughPassID   *int64              `json:"through_pass_id,omitempty"`
	NextAfterPassID *int64              `json:"next_after_pass_id,omitempty"`
	Passes          []mergeWindowPassV2 `json:"passes" nullable:"false"`
}

type mergeWindowPassV2 struct {
	PassID         int64                      `json:"pass_id"`
	PreviousPassID *int64                     `json:"previous_pass_id,omitempty"`
	Input          string                     `json:"input"`
	DecidedAt      time.Time                  `json:"decided_at"`
	RecordedAt     time.Time                  `json:"recorded_at"`
	DecisionCount  int64                      `json:"decision_count"`
	Complete       bool                       `json:"complete"`
	Decision       *mergeWindowPassDecisionV2 `json:"decision,omitempty"`
}

type mergeWindowPassDecisionV2 struct {
	Head          string                `json:"head"`
	Verdict       string                `json:"verdict" enum:"held,free,unread"`
	Mergeable     string                `json:"mergeable"`
	Holders       []mergeWindowHolderV2 `json:"holders" nullable:"false"`
	PeerReadUntil *time.Time            `json:"peer_read_until,omitempty"`
}

type mergeWindowDecisionsQuery struct {
	mergeBotDayQuery
	PullRequest   *int   `query:"pull_request" min:"1" max:"2147483647"`
	AfterPassID   *int64 `query:"after_pass_id" min:"1"`
	ThroughPassID *int64 `query:"through_pass_id" min:"1"`
}

const mergeWindowPassPageSize = 100

var mergeWindowDecisionsRefusals = []apicode.Refusal{
	undeclaredKeyRefusal, repositoryPathInvalidRefusal,
	{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery},
}

func (s *server) getMergeWindowDecisions(w http.ResponseWriter, r *http.Request) {
	query := v2Query[mergeWindowDecisionsQuery](r)
	repo, day, ok := parseMergeBotDayQuery(w, r, query.mergeBotDayQuery)
	if !ok {
		return
	}
	if query.PullRequest == nil && (query.ThroughPassID != nil || query.AfterPassID != nil) {
		writeError(w, r, apicode.InvalidQuery, "the pass history bounds require pull_request")
		return
	}
	if query.AfterPassID != nil && (query.ThroughPassID == nil || *query.AfterPassID >= *query.ThroughPassID) {
		writeError(w, r, apicode.InvalidQuery, "after_pass_id requires a larger through_pass_id")
		return
	}
	ctx, tx, viewer, err := s.beginItemRead(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	answer := mergeWindowDecisionsV2{Events: []mergeWindowDecisionEventV2{}}
	repositoryVisible, err := s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !repositoryVisible {
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	if viewer.All || viewer.EveryProject {
		err = store.AsOwnerIn(ctx, tx, store.OwnerReadsMergeReports, func(q store.Queryer) error {
			var err error
			answer.LatestCommittedInput, err = readMergeWindowInput(ctx, q, repo)
			if err == nil && query.PullRequest != nil {
				answer.PassHistory, err = readMergeWindowPassHistory(ctx, q, repo, query, answer.LatestCommittedInput)
			}
			return err
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if query.PullRequest != nil {
			WriteJSON(w, http.StatusOK, answer)
			return
		}
	}
	answer.Events, err = readMergeWindowEvents(ctx, tx, repo, day)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var numbers []int
	for _, event := range answer.Events {
		numbers = append(numbers, event.Number)
		for _, holder := range event.Holders {
			numbers = append(numbers, holder.Number)
		}
	}
	visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, numbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.Events = slices.DeleteFunc(answer.Events, func(e mergeWindowDecisionEventV2) bool { return e.Number > 0 && !visible.sees(e.Number) })
	for i := range answer.Events {
		answer.Events[i].Holders = slices.DeleteFunc(answer.Events[i].Holders, func(h mergeWindowHolderV2) bool { return !visible.sees(h.Number) })
	}
	if !visible.all {
		var ids []string
		for _, event := range answer.Events {
			if event.Kind == "group_started" || event.Kind == "group_ended" {
				ids = append(ids, event.SourceID)
			}
		}
		stagings, err := readableMergeBotStagings(ctx, tx, repo, ids)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for i := range answer.Events {
			event := &answer.Events[i]
			if (event.Kind == "group_started" || event.Kind == "group_ended") && !stagings[event.SourceID] {
				event.SourceID = ""
			}
		}
	}
	WriteJSON(w, http.StatusOK, answer)
}

func readMergeWindowEvents(ctx context.Context, tx store.Queryer, repo string, day time.Time) ([]mergeWindowDecisionEventV2, error) {
	rows, err := tx.Query(ctx, `select number, head, kind, source, source_id, event_at, decided_at, verdict, changed, mergeable,
		holders, peer_read_until, label_name, actor_login, actor_app_id
		from merge_window_events where repo = $1 and event_at >= $2 and event_at < $3 order by event_at, id`, repo, day, day.AddDate(0, 0, 1))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeWindowDecisionEventV2, error) {
		var event mergeWindowDecisionEventV2
		err := row.Scan(&event.Number, &event.Head, &event.Kind, &event.Source, &event.SourceID, &event.EventAt, &event.DecidedAt,
			&event.Verdict, &event.Changed, &event.Mergeable, &event.Holders, &event.PeerReadUntil, &event.LabelName, &event.ActorLogin, &event.ActorAppID)
		if event.Holders == nil {
			event.Holders = []mergeWindowHolderV2{}
		}
		return event, err
	})
}

func readMergeWindowInput(ctx context.Context, tx store.Queryer, repo string) (*mergeWindowInputV2, error) {
	var input mergeWindowInputV2
	err := tx.QueryRow(ctx, `select i.input, i.decided_at, i.judgement,
		case when p.writer_xid::xid = i.xmin and p.input = i.input and p.decided_at = i.decided_at
			and pg_snapshot_xmax(pg_current_snapshot())::text::numeric - p.writer_xid::text::numeric between 1 and 2147483647 then p.pass_id end
		from merge_window_decision_inputs i
		left join lateral (
			select pass_id, writer_xid, input, decided_at from merge_window_decision_passes where repo=$1 order by pass_id desc limit 1
		) p on true
		where i.repo=$1`, repo).Scan(&input.Input, &input.DecidedAt, &input.Judgement, &input.PassID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &input, err
}

func readMergeWindowPassHistory(ctx context.Context, tx store.Queryer, repo string, query mergeWindowDecisionsQuery, latest *mergeWindowInputV2) (*mergeWindowPassHistoryV2, error) {
	answer := &mergeWindowPassHistoryV2{Number: *query.PullRequest, Passes: []mergeWindowPassV2{}}
	tip := query.ThroughPassID
	if tip == nil && latest != nil {
		tip = latest.PassID
	}
	if err := tx.QueryRow(ctx, `select clock_timestamp(), (
		select pass_id from merge_window_decision_passes where repo=$1 and pass_id=$2
		and ($3::bigint is null or exists (
			select from merge_window_decision_passes where repo=$1 and pass_id=$3
		))
	)`, repo, tip, query.AfterPassID).Scan(&answer.ObservedAt, &answer.ThroughPassID); err != nil {
		return nil, err
	}
	if answer.ThroughPassID == nil {
		return answer, nil
	}
	rows, err := tx.Query(ctx, `with page as materialized (
		select pass_id, previous_pass_id, input, decided_at, recorded_at, decision_count
		from merge_window_decision_passes
		where repo=$1 and pass_id>coalesce($2::bigint,0) and pass_id<=$3
		order by pass_id limit $4
	)
	select p.pass_id, p.previous_pass_id, p.input, p.decided_at, p.recorded_at, p.decision_count,
		p.decision_count = (select count(*) from merge_window_pass_decisions c where c.pass_id=p.pass_id),
		case when d.pass_id is not null then jsonb_build_object('head',d.head,'verdict',d.verdict,
			'mergeable',d.mergeable,'holders',coalesce(nullif(d.holders,'null'::jsonb),'[]'::jsonb),'peer_read_until',d.peer_read_until) end
	from page p left join merge_window_pass_decisions d on d.pass_id=p.pass_id and d.number=$5
	order by p.pass_id`, repo, query.AfterPassID, *answer.ThroughPassID, mergeWindowPassPageSize+1, answer.Number)
	if err != nil {
		return nil, err
	}
	answer.Passes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeWindowPassV2, error) {
		var pass mergeWindowPassV2
		err := row.Scan(&pass.PassID, &pass.PreviousPassID, &pass.Input, &pass.DecidedAt, &pass.RecordedAt, &pass.DecisionCount, &pass.Complete, &pass.Decision)
		return pass, err
	})
	if err != nil {
		return nil, err
	}
	if len(answer.Passes) > mergeWindowPassPageSize {
		answer.Passes = answer.Passes[:mergeWindowPassPageSize]
		answer.NextAfterPassID = &answer.Passes[len(answer.Passes)-1].PassID
	}
	return answer, nil
}
