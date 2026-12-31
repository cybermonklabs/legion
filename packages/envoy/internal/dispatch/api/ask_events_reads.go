package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type eventIDRead struct {
	ID      int64  `json:"id"`
	Type    string `json:"type"`
	Kind    string `json:"kind,omitempty" enum:"approval,question"`
	Project string `json:"project,omitempty"`
}

var askStateEventList = "('" + strings.Join(asof.AskStateTypes(), "', '") + "')"

const eventVisibilityArgument = `(select arg from record_visibility)`

var eventOwnerVisible = access.OwnedRowClause(eventProject, "ar.session_id", eventVisibilityArgument)

var eventIDsStatement = workflowRecordVisibilitySQL("$4") + `
	select e.id, e.type,
	       case when e.type in ` + askStateEventList + ` and e.payload->>'kind' in ('approval', 'question')
	            then e.payload->>'kind' else '' end,
	       case when e.type in ` + askStateEventList + ` and e.payload->>'kind' in ('approval', 'question')
	            then coalesce(` + eventProject + `, '') else '' end
	` + eventFrom + `
	where e.id > $1 and e.id <= $2
	  and ((` + eventProject + ` is null and ar.session_id is null) or ` + eventOwnerVisible + `)
	  and ` + workflowRecordVisibleSQL

func (s *server) readEventIDs(r *http.Request, who model.Actor, after, through int64, limit int) ([]eventIDRead, error) {
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return nil, err
	}
	args := []any{after, through, limit, string(credential)}
	statement := eventIDsStatement
	if visible, judged := directConversationEventVisibleSQL(who, &args); judged {
		statement += " and " + visible
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), statement+` order by e.id limit $3`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (eventIDRead, error) {
		var event eventIDRead
		err := row.Scan(&event.ID, &event.Type, &event.Kind, &event.Project)
		return event, err
	})
}

type askEventDetailQuery struct {
	askProjectScope
	Assignee string `query:"assignee" enum:"me" required:"true"`
	Kind     string `query:"kind" enum:"approval,ask" required:"true"`
}

var askEventPerson = `(select ` + rows.AskedOfPersonExpression + `
	from (select e.payload->>'asked_of' as asked_of, ` + eventProject + ` as project_key) a
	left join lateral (
		select h.payload->>'assignee' as assignee
		from events h
		where h.issue_key = e.issue_key and h.seq <= e.seq and h.type in ` + asof.IssueStateList() + `
		order by h.seq desc limit 1
	) i on a.asked_of is null
	left join lateral (
		select coalesce(
			(select h.payload->>'assignee' from events h
			 where h.project_key = project.key and h.type = 'settings.project_default_assignee.updated' and h.id <= e.id
			 order by h.seq desc limit 1),
			case when next_default.payload is null then project.default_assignee else
				(select login from jsonb_array_elements_text(next_default.payload->'thread_logins') as logins(login)
				 order by login = (next_default.payload->>'assignee') limit 1) end
		) as default_assignee
		from projects project
		left join lateral (
			select h.payload from events h
			where h.project_key = project.key and h.type = 'settings.project_default_assignee.updated' and h.id > e.id
			order by h.seq limit 1
		) next_default on true
		where project.key = a.project_key
	) p on a.asked_of is null and i.assignee is null)`

var askEventOpeningTurn = `case when e.payload->>'kind' = 'question' and e.payload->'author'->>'kind' = 'user' then (
	select case h.type when 'ask.opened' then 'agent' end
	from events h
	where h.payload->>'id' = e.payload->>'id' and h.id <= e.id
	  and h.type in ` + askStateEventList + ` and h.created_at is not null
	  and (h.type = 'ask.asked_of' or (h.type = 'ask.opened'
	       and h.payload->>'under' <> '' and h.payload->>'asked_of' is null))
	order by h.id desc limit 1
) end`

var askEventWaitingOn = `(select ` + rows.WhoseTurn + `
	from (select ` + store.CastableUUID(`e.payload->>'id'`) + ` as id) ask
	left join lateral (
		select c.id, c.turn, reply.id as event_id
		from comments c
		join lateral (
			select h.id from events h where h.payload->>'id' = c.id::text
			  and h.type in ('comment.created', 'comment.answered') and h.id < e.id
			order by h.id limit 1
		) reply on true
		where c.ask_id = ask.id
		order by reply.id desc limit 1
	) lr on true
	cross join lateral (
		select e.payload->>'kind' as kind, e.payload->'approval' as approval, ` + askEventOpeningTurn + ` as turn,
			case when exists (select from events h
				where h.type = 'ask.handed_back' and h.created_at is not null
				  and h.payload->>'id' = e.payload->>'id' and h.id > lr.event_id and h.id <= e.id)
			then lr.id end as handed_back_reply_id
	) a)`

var askEventDocumentSlug = `(select d.slug from artifacts d
	where d.project_key = ` + eventProject + `
	  and d.id = ` + store.CastableUUID(`coalesce(e.payload->>'scope_artifact_id', e.payload->'anchor'->>'artifact_id')`) + `)`

var askEventDetailPayload = `case
	when e.payload->>'kind' = 'approval' and jsonb_typeof(e.payload->'approval'->'documents') = 'array'
	then jsonb_set(e.payload, '{approval,documents}', ` +
	asks.ApprovalDocumentSlugsSQL("(e.payload->'approval')", eventProject, "requested.document") + `)
	when e.payload->>'kind' = 'question'
	then e.payload || jsonb_strip_nulls(jsonb_build_object('artifact_slug', coalesce(ar.slug, ` + askEventDocumentSlug + `)))
	else e.payload
end`

var askEventDetailStatement = workflowRecordVisibilitySQL("$8") +
	eventHeaderColumns + `, ` + askEventDetailPayload + eventFrom + `
	where e.id = $1 and e.id <= $2 and e.type in ` + askStateEventList + `
	  and e.payload->>'kind' = $3 and ` + eventOwnerVisible + `
	  and ` + asks.ProjectScopePredicate(eventProject, "$5", "$6") + `
	  and ($7 = '' or $3 <> 'question' or not starts_with(coalesce(e.payload->>'question', ''), $7))
	  and ` + askEventPerson + ` = $4 and ` + askEventWaitingOn + ` = 'human'`

func (s *server) getAskEvent(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		core.WriteError(w, r, apicode.InvalidQuery, "event id must be a positive integer")
		return
	}
	query := core.V2Query[askEventDetailQuery](r)
	if query.Assignee != "me" || query.Kind == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "assignee=me and kind=ask or approval are required")
		return
	}
	kind, err := inboxAskKind(query.Kind)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events, err := core.AnswerEvents(s.ReadEventRows(r.Context(), s.RequestReader(r), askEventDetailStatement, id, through, kind,
		model.CanonicalLogin(caller.ID), projectScopeValues(query.Project), projectScopeValues(query.ExcludeProject),
		query.ExcludeQuestionPrefix, string(credential)))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(events) == 0 {
		core.WriteError(w, r, apicode.NotFound, "event not found")
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, events[0])
}
