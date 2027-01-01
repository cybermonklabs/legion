package access

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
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

var eventOwnerVisible = access.OwnedRowClause(core.EventProjectSQL, "ar.session_id", eventVisibilityArgument)

var eventIDsSelect = `select e.id, e.type,
	       case when e.type in ` + askStateEventList + ` and e.payload->>'kind' in ('approval', 'question')
	            then e.payload->>'kind' else '' end,
	       case when e.type in ` + askStateEventList + ` and e.payload->>'kind' in ('approval', 'question')
	            then coalesce(` + core.EventProjectSQL + `, '') else '' end
	` + core.EventOwnersSQL

func (s *Server) readEventIDs(r *http.Request, who model.Actor, after, through int64, limit int) ([]eventIDRead, error) {
	prefix, visible, args, err := eventLogRecordVisibility(r.Context(), who, []any{after, through, limit})
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), prefix+eventIDsSelect+`
		where e.id > $1 and e.id <= $2`+visible+` order by e.id limit $3`, args...)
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
	asks.InboxProjectScope
	Assignee string `query:"assignee" enum:"me" required:"true"`
	Kind     string `query:"kind" enum:"approval,ask" required:"true"`
}

var askEventPerson = `(select ` + askrows.AskedOfPersonExpression + `
	from (select e.payload->>'asked_of' as asked_of, ` + core.EventProjectSQL + ` as project_key) a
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

var askEventWaitingOn = `(select ` + askrows.WhoseTurn + `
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
		select e.payload->>'kind' as kind, e.payload->'approval' as approval,
			(select case when h.type = 'ask.opened' and h.payload->>'under' <> ''
			               and h.payload->'author'->>'kind' = 'user' and h.payload->>'asked_of' is null
			             then 'agent' end
			 from events h
			 where h.type in ('ask.opened', 'ask.asked_of') and h.created_at > '-infinity'
			   and h.payload->>'id' = e.payload->>'id' and h.id <= e.id
			   and not (h.payload @> '{"restored":true}')
			 order by h.id desc limit 1) as turn,
			case when exists (select from events h
				where h.type = 'ask.handed_back' and h.created_at is not null
				  and h.payload->>'id' = e.payload->>'id' and h.id > lr.event_id and h.id <= e.id)
			then lr.id end as handed_back_reply_id
	) a)`

var askEventDocumentSlug = `(select d.slug from artifacts d
	where d.project_key = ` + core.EventProjectSQL + `
	  and d.id = ` + store.CastableUUID(`coalesce(e.payload->>'scope_artifact_id', e.payload->'anchor'->>'artifact_id')`) + `)`

var askEventDetailPayload = `case
	when e.payload->>'kind' = 'approval' and jsonb_typeof(e.payload->'approval'->'documents') = 'array'
	then jsonb_set(e.payload, '{approval,documents}', ` +
	asks.ApprovalDocumentSlugsSQL("(e.payload->'approval')", core.EventProjectSQL, "requested.document") + `)
	when e.payload->>'kind' = 'question'
	then e.payload || jsonb_strip_nulls(jsonb_build_object('artifact_slug', coalesce(ar.slug, ` + askEventDocumentSlug + `)))
	else e.payload
end`

func askProjectScopePredicate(project, included, excluded string) string {
	return `(cardinality(` + included + `::text[]) = 0 or ` + project + ` = any(` + included + `))
		and not (coalesce(` + project + `, '') = any(` + excluded + `::text[]))`
}

var askEventDetailStatement = workflowRecordVisibilitySQL("$8") +
	core.EventSelectWithPayload(askEventDetailPayload) + `
	where e.id = $1 and e.id <= $2 and e.type in ` + askStateEventList + `
	  and e.payload->>'kind' = $3 and ` + eventOwnerVisible + `
	  and ` + askProjectScopePredicate(core.EventProjectSQL, "$5", "$6") + `
	  and ($7 = '' or $3 <> 'question' or not starts_with(coalesce(e.payload->>'question', ''), $7))
	  and ` + askEventPerson + ` = $4 and ` + askEventWaitingOn + ` = 'human'`

func (s *Server) getAskEvent(w http.ResponseWriter, r *http.Request) {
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
	kind, err := asks.InboxKind(query.Kind)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := core.CredentialArgumentIn(r.Context())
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
		model.CanonicalLogin(caller.ID), asks.InboxProjectKeys(query.Project), asks.InboxProjectKeys(query.ExcludeProject),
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
