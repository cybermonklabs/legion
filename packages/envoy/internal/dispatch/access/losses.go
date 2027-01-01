package access

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// Losses is what a viewer stopped seeing, as the event log tells it. Any says that a project was
// taken from the viewer, or may have been: a group's change does not record whom it took out, and
// no event records when a restricted member became one. Hidings are the events that made a project
// private that the viewer does not see, a restricted member's too, who can become a full one before
// such an event arrives (HiddenByVisibility).
type Losses struct {
	Any     bool
	Hidings []int64
}

// HiddenByVisibility says whether the change of project to private hid it from viewer: one that sees
// public projects by their visibility and does not see this one now.
func HiddenByVisibility(viewer model.Viewer, project string) bool {
	return viewer.Open && !viewer.Reads(project)
}

// LossesSince reads what the events after the id since took from viewer, judged by what viewer sees
// now. It answers for each kind of change that a write of this package records
// (recordProjectChanges, groupChangeEvent), so a new kind that takes a project from someone is
// added here too.
//
// Under a context that carries a span (WithSpan), the call is inside it.
func LossesSince(ctx context.Context, q store.Queryer, viewer model.Viewer, since int64) (Losses, error) {
	defer Span(ctx)()
	if SeesEveryRow(viewer) {
		return Losses{}, nil
	}
	person := ViewerPerson("$2")
	var losses Losses
	if err := q.QueryRow(ctx, `
		with taken as (
			select e.id, e.payload->>'change' = '`+model.AccessVisibilityChanged+`' as hiding
			from events e left join project_access_changes c on c.event_id = e.id
			where e.id > $1 and (
				e.type = '`+model.ProjectAccessChangedEventType+`' and not `+ProjectClause("e.payload->>'project'", "$2")+` and (
					e.payload->>'change' = '`+model.AccessVisibilityChanged+`'
						and e.payload->>'visibility' = '`+model.ProjectPrivate+`'
					or e.payload->>'change' in ('`+model.AccessOwnerChanged+`', '`+model.AccessPersonRemoved+`')
						and c.principal = `+person+`
					or e.payload->>'change' = '`+model.AccessGroupRemoved+`'
						and `+person+` = any(`+admittedGroupMembersSQL("c.principal")+`))
				or e.type = '`+model.AccessGroupChangedEventType+`' and e.payload->>'change' in ('`+model.AccessGroupUpdated+`', '`+model.AccessGroupDeleted+`')
					and (`+person+` = any(`+admittedGroupMembersSQL("e.payload->>'name'")+`)) is not true)
		)
		select exists (select from taken), array(select id from taken where hiding)
	`, since, VisibilityArgument(viewer)).Scan(&losses.Any, &losses.Hidings); err != nil {
		return Losses{}, fmt.Errorf("read what a viewer lost since event %d: %w", since, err)
	}
	losses.Any = losses.Any || viewer.Restricted
	return losses, nil
}

// GainedBetween says whether an event after the id since, up to the id through, may have given viewer
// a project that it did not see before, judged by what viewer sees now: a project made public, and one
// not public that got the viewer's person as its owner or on its list, or a group of that person. A
// group's change does not record whom it added, so each one of a group that holds the person counts. No
// event records when a restricted member became a full one, so that gain is not told.
//
// An open viewer saw each project that was public at since, so no change of such a project gives it
// one, whatever hid the project in between. The first change of the project's visibility after since
// tells: only a public project is made private.
//
// Under a context that carries a span (WithSpan), the call is inside it.
func GainedBetween(ctx context.Context, q store.Queryer, viewer model.Viewer, since, through int64) (bool, error) {
	defer Span(ctx)()
	if viewer.All {
		return false, nil
	}
	person := ViewerPerson("$3")
	publicAtSince := `coalesce((
		select turned.payload->>'visibility' = '` + model.ProjectPrivate + `'
		from events turned
		where turned.id > $1 and turned.id <= e.id and turned.type = '` + model.ProjectAccessChangedEventType + `'
			and turned.payload->>'change' = '` + model.AccessVisibilityChanged + `'
			and turned.payload->>'project' = e.payload->>'project'
		order by turned.id limit 1), false)`
	var gained bool
	if err := q.QueryRow(ctx, `
		select exists (
			select from events e left join project_access_changes c on c.event_id = e.id
			where e.id > $1 and e.id <= $2 and (
				e.type = '`+model.ProjectAccessChangedEventType+`' and `+ProjectClause("e.payload->>'project'", "$3")+` and (
					e.payload->>'change' = '`+model.AccessVisibilityChanged+`' and e.payload->>'visibility' = '`+model.ProjectPublic+`'
					or (c.visibility = '`+model.ProjectPrivate+`' or not `+ViewerFlag("$3", "open")+`) and (
						e.payload->>'change' = '`+model.AccessOwnerChanged+`' and c.owner = `+person+`
						or e.payload->>'change' = '`+model.AccessPersonAdded+`' and c.principal = `+person+`
						or e.payload->>'change' = '`+model.AccessGroupAdded+`'
							and `+person+` = any(`+admittedGroupMembersSQL("c.principal")+`)))
					and not (`+ViewerFlag("$3", "open")+` and `+publicAtSince+`)
				or e.type = '`+model.AccessGroupChangedEventType+`' and e.payload->>'change' in ('`+model.AccessGroupCreated+`', '`+model.AccessGroupUpdated+`')
					and `+person+` = any(`+admittedGroupMembersSQL("e.payload->>'name'")+`)))
	`, since, through, VisibilityArgument(viewer)).Scan(&gained); err != nil {
		return false, fmt.Errorf("read what a viewer gained from event %d to %d: %w", since, through, err)
	}
	return gained, nil
}
