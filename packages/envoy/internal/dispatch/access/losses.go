package access

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The types of the events that a write of a project's access and of a group append.
const (
	ProjectChanged = "project.access_changed"
	GroupChanged   = "access_group.changed"
)

// Losses is what a viewer stopped seeing, as the event log tells it.
type Losses struct {
	// Any says that a project was taken from the viewer, or may have been: a group's change does not
	// record whom it took out, and no event records when a restricted member became one.
	Any bool
	// Hidings are the events that made a project private that the viewer does not see.
	Hidings []int64
}

// LossesSince reads what the events after the id since took from viewer, judged by what viewer sees
// now. It answers for each kind of change that a write of this package records
// (recordProjectChanges, groupChangeEvent), so a new kind that takes a project from someone is
// added here too.
func LossesSince(ctx context.Context, q store.Queryer, viewer model.Viewer, since int64) (Losses, error) {
	if viewer.Restricted || SeesEveryRow(viewer) {
		return Losses{Any: viewer.Restricted}, nil
	}
	person := ViewerPerson("$2")
	var losses Losses
	if err := q.QueryRow(ctx, `
		with taken as (
			select e.id, e.payload->>'change' = '`+model.AccessVisibilityChanged+`' as hiding
			from events e left join project_access_changes c on c.event_id = e.id
			where e.id > $1 and (
				e.type = '`+ProjectChanged+`' and not `+ProjectClause("e.payload->>'project'", "$2")+` and (
					e.payload->>'change' = '`+model.AccessVisibilityChanged+`'
						and e.payload->>'visibility' = '`+model.ProjectPrivate+`' and `+ViewerFlag("$2", "open")+`
					or e.payload->>'change' in ('`+model.AccessOwnerChanged+`', '`+model.AccessPersonRemoved+`')
						and c.principal = `+person+`
					or e.payload->>'change' = '`+model.AccessGroupRemoved+`'
						and `+person+` = any(`+admittedGroupMembersSQL("c.principal")+`))
				or e.type = '`+GroupChanged+`' and e.payload->>'change' in ('`+model.AccessGroupUpdated+`', '`+model.AccessGroupDeleted+`')
					and not `+person+` = any(`+admittedGroupMembersSQL("e.payload->>'name'")+`))
		)
		select exists (select from taken), array(select id from taken where hiding)
	`, since, VisibilityArgument(viewer)).Scan(&losses.Any, &losses.Hidings); err != nil {
		return Losses{}, fmt.Errorf("read what a viewer lost since event %d: %w", since, err)
	}
	return losses, nil
}
