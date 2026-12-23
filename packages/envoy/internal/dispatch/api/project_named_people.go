package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const projectNamesDescription = "A limited member can name only themselves, the project owner, and people who have written or acted in the project. "
const limitedAssigneeDescription = projectNamesDescription + "Other emails are refused with 400 ASSIGNEE_NOT_ALLOWED. "
const limitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const limitedCommentMentionDescription = projectNamesDescription + limitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "

func restrictedPersonViewer(ctx context.Context) (model.Viewer, bool) {
	// A credential's write scope is not a grant to read names from that project.
	viewer, carried := cachedViewerFrom(ctx, false)
	return viewer, carried && !viewer.Open
}

// The project's access list is not a list of people the caller has seen. Use the actors
// of project, issue and document events, and the document authors credited on versions:
// a document event can name a different actor from a version's contributing authors.
const projectNamedPeopleSQL = `
with project_issues as (
	select key from public.issues where project_key = $1
), project_documents as (
	select a.id, a.issue_key, a.created_by
	from project_issues i join public.artifacts a on a.issue_key = i.key
	union all
	select id, issue_key, created_by from public.artifacts
	where project_key = $1 and issue_key is null and session_id is null
), actors as (
	select actor from public.events where project_key = $1
	union all
	select e.actor from project_issues i join public.events e on e.issue_key = i.key
	union all
	select e.actor from project_documents a join public.events e on e.artifact_id = a.id where a.issue_key is null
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
