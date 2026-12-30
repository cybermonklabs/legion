package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const ProjectNamesDescription = "A limited member can name only themselves, the project owner, and people who wrote, acted, or were named on items the member can read in the project. "
const LimitedAssigneeDescription = ProjectNamesDescription + "Other emails are refused with 400 ASSIGNEE_NOT_ALLOWED. "
const LimitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const LimitedCommentMentionDescription = ProjectNamesDescription + LimitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "

func RestrictedPersonViewer(ctx context.Context) (model.Viewer, bool) {
	viewer := viewerOrNobody(ctx, false)
	return viewer, !viewer.Open
}

var projectNamedPeopleSQL = projectNamedPeopleQuery("$1", "$2", "$3")

func projectNamedPeopleQuery(project, person, candidates string) string {
	return `
with project_issues as (
	select key, assignee from public.issues where project_key = ` + project + `
), project_documents as (
	select a.id, a.issue_key, a.created_by
	from project_issues i join public.artifacts a on a.issue_key = i.key
	union all
	select id, issue_key, created_by from public.artifacts
	where project_key = ` + project + ` and issue_key is null and session_id is null
), project_asks as (
	select a.id, a.asked_of, a.asked_of_by, ` + askrows.AskedOfPersonExpression + ` as person
	from project_issues i join ` + askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.AskedOf, askrows.AskedOfBy)) + ` a on a.issue_key = i.key
	join public.projects p on p.key = ` + project + `
	union all
	select a.id, a.asked_of, a.asked_of_by, a.person
	from project_documents d join ` + askrows.Now(askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.AskedOf, askrows.AskedOfBy, askrows.Person)) + ` a on a.artifact_id = d.id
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
	select ` + person + `::text where ` + person + ` <> ''
	union all
	select owner from public.projects where key = ` + project + `
	union all
	select case when actor->>'kind' = 'user' then actor->>'id' else actor->>'owner' end from actors
	union all
	select assignee from project_issues
	union all
	select recipient.email from project_asks a
	cross join lateral (values (a.asked_of), (a.asked_of_by), (a.person)) as recipient(email)
	union all
	select assignee from item_events where type like 'issue.%'
	union all
	select recipient.email from item_events e
	cross join lateral (values (e.asked_of), (e.asked_of_by)) as recipient(email)
	where e.type like 'ask.%'
	union all
	select m.login from project_asks a join public.item_person_mentions m on m.ask_id = a.id
	union all
	select m.login from public.comments c
	cross join lateral (select login from public.item_person_mentions where comment_id = c.id offset 0) m
	where c.deleted_at is null and (c.issue_key in (select key from project_issues) or c.artifact_id in (select id from project_documents))
	union all
	select m.login from project_issues i join public.messages p on p.issue_key = i.key
	join public.item_person_mentions m on m.message_id = p.id where p.deleted_at is null
)
select distinct p.email from named join public.people p on p.email = named.email
where ` + candidates + `::text[] is null or p.email = any(` + candidates + `)`
}

func ProjectNamedPeople(ctx context.Context, q Queryer, viewer model.Viewer, project string, candidates []string) ([]string, error) {
	if project != "" && !viewer.Reads(project) {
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

// HideUnknownPeople puts the system actor in place of each actor whose person a limited member may not know in project.
func HideUnknownPeople(ctx context.Context, q Queryer, project string, actors ...*model.Actor) error {
	viewer, limited := RestrictedPersonViewer(ctx)
	if !limited {
		return nil
	}
	people := make([]string, 0, len(actors))
	for _, actor := range actors {
		if person, acts := ActorPerson(*actor); acts {
			people = append(people, person)
		}
	}
	if len(people) == 0 {
		return nil
	}
	known, err := ProjectNamedPeople(ctx, q, viewer, project, people)
	if err != nil {
		return err
	}
	for _, actor := range actors {
		if person, acts := ActorPerson(*actor); acts && !slices.Contains(known, person) {
			*actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		}
	}
	return nil
}
