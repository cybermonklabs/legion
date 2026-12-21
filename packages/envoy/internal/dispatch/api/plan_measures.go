package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goalMeasuresQuery struct {
	From    string   `query:"from" required:"true"`
	To      string   `query:"to" required:"true"`
	Issue   *string  `query:"issue"`
	Project []string `query:"project"`
}

type goalMeasureItem struct {
	Issue    string `json:"issue"`
	ItemID   string `json:"item_id"`
	BlockID  string `json:"block_id"`
	Revision int64  `json:"revision"`
}

type goalMeasureRemoval struct {
	goalMeasureItem
	HolderSession string     `json:"holder_session"`
	State         string     `json:"state" enum:"open,waiting"`
	RemovedAt     time.Time  `json:"removed_at"`
	Disposition   *string    `json:"disposition" enum:"done,dropped"`
	DispositionAt *time.Time `json:"disposition_at"`
}

type goalMeasureLateWait struct {
	Issue         string    `json:"issue"`
	GoalID        string    `json:"goal_id"`
	ItemID        string    `json:"item_id"`
	Revision      int64     `json:"revision"`
	WakeID        string    `json:"wake_id"`
	EventID       int64     `json:"event_id"`
	HolderSession string    `json:"holder_session"`
	Reason        string    `json:"reason" enum:"check_due,check_repeat"`
	WokeAt        time.Time `json:"woke_at"`
}

type goalMeasureDrop struct {
	goalMeasureItem
	HolderSession string    `json:"holder_session"`
	ChangedAt     time.Time `json:"changed_at"`
}

type goalMeasureHandOff struct {
	goalMeasureItem
	FromHolderSession string    `json:"from_holder_session"`
	ToHolderSession   string    `json:"to_holder_session"`
	ChangedAt         time.Time `json:"changed_at"`
}

type goalMeasureLocalEnd struct {
	model.GoalLocalEnd
	Issue string `json:"issue"`
}

type goalMeasureOpenAtEnd struct {
	goalMeasureItem
	GoalID        string    `json:"goal_id"`
	HolderSession string    `json:"holder_session"`
	State         string    `json:"state" enum:"open,waiting"`
	EndedAt       time.Time `json:"ended_at"`
	EndReason     string    `json:"end_reason"`
}

type goalMeasuresReport struct {
	Removals         []goalMeasureRemoval   `json:"removals" nullable:"false"`
	LateWaits        []goalMeasureLateWait  `json:"late_waits" nullable:"false"`
	UnconfirmedDrops []goalMeasureDrop      `json:"unconfirmed_drops" nullable:"false"`
	HandOffs         []goalMeasureHandOff   `json:"hand_offs" nullable:"false"`
	EarlyLocalEnds   []goalMeasureLocalEnd  `json:"early_local_ends" nullable:"false"`
	OpenAtEnd        []goalMeasureOpenAtEnd `json:"open_at_end" nullable:"false"`
}

// Keep the six lists on one snapshot. Join the prior revision before testing for a transition;
// the prior revision and a removal's eventual disposition can both be outside the report window.
var goalMeasuresStatement = `
with seen_projects as (
    select p.key from projects p where ` + access.ProjectClause("p.key", "$5") + `
), seen_issues as (
    select i.key from issues i join seen_projects p on p.key = i.project_key
    where ($3::text is null or i.key = $3)
      and (coalesce(cardinality($4::text[]), 0) = 0 or i.project_key = any($4))
), item_changes as (
    select i.issue_key as issue, h.item_id, h.revision, h.changed_at, h.item, previous.item as previous
    from plan_owner_item_history h
    join plan_owner_items i on i.item_id = h.item_id
    join seen_issues s on s.key = i.issue_key
    join plan_owner_item_history previous on previous.item_id = h.item_id and previous.revision = h.revision - 1
    where h.changed_at >= $1 and h.changed_at < $2
), removed as (
    select distinct on (c.item_id) c.issue, c.item_id, c.item->>'block_id' as block_id, c.revision,
        c.item->>'holder_session' as holder_session, c.item->>'state' as state, c.changed_at as removed_at
    from item_changes c
    where c.previous->>'removed_at' is null and c.item->>'removed_at' is not null
      and c.item->>'state' in ('open', 'waiting')
    order by c.item_id, c.changed_at, c.revision
), removals as (
    select r.*, closed.item->>'state' as disposition, closed.changed_at as disposition_at
    from removed r
    left join lateral (
        select h.item, h.changed_at from plan_owner_item_history h
        where h.item_id = r.item_id and h.revision > r.revision and h.item->>'state' in ('done', 'dropped')
        order by h.revision limit 1
    ) closed on true
), late_waits as (
    select e.issue_key as issue, w.goal_id, w.item_id, w.revision, w.wake_id, e.id as event_id,
        w.holder_session, w.reason, e.created_at as woke_at
    from events e
    join seen_issues s on s.key = e.issue_key
    join plan_goal_wakes w on w.event_id = e.id and w.issue_key = e.issue_key
    where e.type = 'goal.wake' and w.reason in ('check_due', 'check_repeat')
      and e.created_at >= $1 and e.created_at < $2
      and e.created_at + interval '1 hour' <= $6::timestamptz
      and not exists (
          select from plan_owner_item_history h
          where h.item_id = w.item_id and h.revision > w.revision
            and h.changed_at > e.created_at and h.changed_at <= e.created_at + interval '1 hour'
            and w.holder_session <> '' and (
                (h.actor->>'kind' = 'session' and h.actor->>'proven' = 'true' and h.actor->>'id' = w.holder_session)
                or (h.actor->>'kind' = 'user' and h.actor->'act'->>'session_proven' = 'true'
                    and h.actor->'act'->>'session' = w.holder_session)
            )
      )
), unconfirmed_drops as (
    select distinct on (c.item_id) c.issue, c.item_id, c.item->>'block_id' as block_id, c.revision,
        c.item->>'holder_session' as holder_session, c.changed_at
    from item_changes c
    join lateral (
        select h.item->'requested_by'->>'person' as person
        from plan_owner_item_history h
        where h.item_id = c.item_id and h.revision <= c.revision
          and h.item->'requested_by'->>'person' <> ''
        order by h.revision limit 1
    ) requested on true
    where c.item->>'state' = 'dropped' and c.previous->>'state' <> 'dropped'
      and (c.item->'decided_by'->>'person' is distinct from requested.person
        or c.item->'decided_by'->>'confirmed' is distinct from 'true')
    order by c.item_id, c.changed_at, c.revision
), hand_offs as (
    select c.issue, c.item_id, c.item->>'block_id' as block_id, c.revision, c.changed_at,
        c.previous->>'holder_session' as from_holder_session, c.item->>'holder_session' as to_holder_session
    from item_changes c
    where c.previous->>'holder_session' is distinct from c.item->>'holder_session'
), early_local_ends as (
    select g.issue_key as issue, l.goal_id, l.session_id, l.host_goal_id, l.kind, l.recorded_at
    from dispatch_goal_local_ends l
    join dispatch_goals g on g.goal_id = l.goal_id
    join seen_issues s on s.key = g.issue_key
    where l.recorded_at >= $1 and l.recorded_at < $2
), open_at_end as (
    select g.issue_key as issue, g.goal_id, i.item_id, h.item->>'block_id' as block_id, h.revision,
        h.item->>'state' as state, h.item->>'holder_session' as holder_session, g.ended_at, g.end_reason
    from dispatch_goals g
    join seen_issues s on s.key = g.issue_key
    cross join lateral (select distinct id::uuid as item_id from unnest(g.open_item_ids) as ids(id)) open_items
    join plan_owner_items i on i.item_id = open_items.item_id and i.issue_key = g.issue_key
    cross join lateral (
        select h.item, h.revision from plan_owner_item_history h
        where h.item_id = i.item_id and h.changed_at <= g.ended_at and h.item->>'state' in ('open', 'waiting')
        order by h.revision desc limit 1
    ) h
    where g.ended_at >= $1 and g.ended_at < $2
)
select $3::text is null or exists (
    select from issues i join seen_projects p on p.key = i.project_key where i.key = $3
), (
    select requested.key
    from unnest($4::text[]) with ordinality as requested(key, position)
    left join seen_projects p on p.key = requested.key
    where p.key is null
    order by requested.position limit 1
),
json_build_object(
    'removals', coalesce((select json_agg(r order by r.removed_at, r.item_id) from removals r), '[]'),
    'late_waits', coalesce((select json_agg(w order by w.woke_at, w.event_id) from late_waits w), '[]'),
    'unconfirmed_drops', coalesce((select json_agg(d order by d.changed_at, d.item_id) from unconfirmed_drops d), '[]'),
    'hand_offs', coalesce((select json_agg(h order by h.changed_at, h.item_id, h.revision) from hand_offs h), '[]'),
    'early_local_ends', coalesce((select json_agg(l order by l.recorded_at, l.goal_id, l.session_id, l.host_goal_id, l.kind) from early_local_ends l), '[]'),
    'open_at_end', coalesce((select json_agg(o order by o.ended_at, o.goal_id, o.item_id) from open_at_end o), '[]')
)`

func (s *server) getGoalMeasures(w http.ResponseWriter, r *http.Request) {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return
	}
	query := v2Query[goalMeasuresQuery](r)
	from, err := parseLegionObservationBound(query.From)
	if err != nil || !(strings.HasSuffix(query.From, "Z") || strings.HasSuffix(query.From, "+00:00")) {
		writeError(w, r, apicode.InvalidQuery, "from must be RFC3339 UTC, for example 2026-01-01T00:00:00Z")
		return
	}
	to, err := parseLegionObservationBound(query.To)
	if err != nil || !(strings.HasSuffix(query.To, "Z") || strings.HasSuffix(query.To, "+00:00")) {
		writeError(w, r, apicode.InvalidQuery, "to must be RFC3339 UTC, for example 2026-01-02T00:00:00Z")
		return
	}
	if !to.after(from) {
		writeError(w, r, apicode.InvalidQuery, "to must be later than from")
		return
	}
	var issueSeen bool
	var missingProject *string
	var report json.RawMessage
	err = s.deps.Store.Pool.QueryRow(r.Context(), goalMeasuresStatement,
		from.ceilToMicrosecond(), to.ceilToMicrosecond(), query.Issue, query.Project,
		access.VisibilityArgument(viewer), s.clock().Now()).Scan(&issueSeen, &missingProject, &report)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !issueSeen {
		s.writeHandlerError(w, r, errorf(apicode.IssueNotFound, "no issue %s", *query.Issue))
		return
	}
	if missingProject != nil {
		s.writeHandlerError(w, r, errorf(apicode.ProjectNotFound, "no project %s", *missingProject))
		return
	}
	WriteJSON(w, http.StatusOK, report)
}
