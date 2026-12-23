package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const projectNamesDescription = "A limited member can name only themselves, the project owner, and people who wrote, acted, or were named on items the member can read in the project. "
const limitedAssigneeDescription = projectNamesDescription + "Other emails are refused with 400 ASSIGNEE_NOT_ALLOWED. "
const limitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const limitedCommentMentionDescription = projectNamesDescription + limitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "

func restrictedPersonViewer(ctx context.Context) (model.Viewer, bool) {
	// A credential's write scope is not a grant to read names from that project.
	viewer, carried := cachedViewerFrom(ctx, false)
	return viewer, carried && !viewer.Open
}

// Only item authors, actors and named people are evidence. Private read marks and routing
// subscribers can appear in project events or thread lists without being named on an item.
const projectNamedPeopleSQL = `
with project_issues as (
	select key, assignee from public.issues where project_key = $1
), project_documents as (
	select a.id, a.issue_key, a.created_by
	from project_issues i join public.artifacts a on a.issue_key = i.key
	union all
	select id, issue_key, created_by from public.artifacts
	where project_key = $1 and issue_key is null and session_id is null
), project_asks as (
	select a.id, a.asked_of, a.asked_of_by, ` + inboxsql.AskedOfPersonExpression + ` as waiting_on_person
	from project_issues i join public.asks a on a.issue_key = i.key
	join public.projects p on p.key = $1
	union all
	select a.id, a.asked_of, a.asked_of_by, ` + inboxsql.AskedOfPersonExpression + `
	from project_documents d join public.asks a on a.artifact_id = d.id
	left join project_issues i on i.key = a.issue_key
	join public.projects p on p.key = $1
), item_events as (
	select e.actor, e.type, e.payload->>'assignee' as assignee, e.payload->>'asked_of' as asked_of,
		e.payload->>'asked_of_by' as asked_of_by
	from project_issues i join public.events e on e.issue_key = i.key
	union all
	select e.actor, e.type, e.payload->>'assignee', e.payload->>'asked_of', e.payload->>'asked_of_by'
	from project_documents a join public.events e on e.artifact_id = a.id where a.issue_key is null
), actors as (
	select actor from item_events
	union all
	select created_by from project_documents
	union all
	select credit.author from project_documents a join public.artifact_versions v on v.artifact_id = a.id
	cross join lateral jsonb_array_elements(nullif(v.authors, 'null'::jsonb)) as credit(author)
), named(email) as (
	select $2::text where $2 <> ''
	union all
	select owner from public.projects where key = $1
	union all
	select case when actor->>'kind' = 'user' then actor->>'id' else actor->>'owner' end from actors
	union all
	select assignee from project_issues
	union all
	select recipient.email from project_asks a
	cross join lateral (values (a.asked_of), (a.asked_of_by), (a.waiting_on_person)) as recipient(email)
	union all
	select assignee from item_events where type like 'issue.%'
	union all
	select recipient.email from item_events e
	cross join lateral (values (e.asked_of), (e.asked_of_by)) as recipient(email)
	where e.type like 'ask.%'
	union all
	select m.login from project_asks a join public.item_person_mentions m on m.ask_id = a.id
	union all
	select m.login from public.comments c join public.item_person_mentions m on m.comment_id = c.id
	where c.deleted_at is null and (c.issue_key in (select key from project_issues) or c.artifact_id in (select id from project_documents))
	union all
	select m.login from project_issues i join public.messages p on p.issue_key = i.key
	join public.item_person_mentions m on m.message_id = p.id where p.deleted_at is null
)
select distinct p.email from named join public.people p on p.email = named.email
where $3::text[] is null or p.email = any($3)`

// projectNamedPeople returns the visible, signed-in people, limited to candidates when supplied.
func projectNamedPeople(ctx context.Context, q queryer, viewer model.Viewer, project string, candidates []string) ([]string, error) {
	if project != "" && !viewerReads(viewer, project) {
		project = ""
	}
	rows, err := q.Query(ctx, projectNamedPeopleSQL, project, viewer.Person, candidates)
	if err != nil {
		return nil, fmt.Errorf("read people visible in the project: %w", err)
	}
	people, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read people visible in the project: %w", err)
	}
	return people, nil
}
