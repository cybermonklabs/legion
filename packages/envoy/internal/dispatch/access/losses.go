package access

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
func LossesSince(ctx context.Context, q store.Queryer, viewer model.Viewer, since int64) (Losses, error) {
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

func admittedGroupMembersSQL(nameExpr string) string {
	return `array(select member.person from access_group_members member
		where member.group_name = ` + nameExpr + `)`
}

// Restricts answers whether anything is hidden from anyone: a project is private or a person is a
// restricted member.
func Restricts(ctx context.Context, q store.Queryer) (bool, error) {
	var restricts bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from projects where visibility = 'private')
			or exists (select 1 from people where member_kind = 'restricted')
	`).Scan(&restricts); err != nil {
		return false, fmt.Errorf("read whether any project or person is restricted: %w", err)
	}
	return restricts, nil
}
