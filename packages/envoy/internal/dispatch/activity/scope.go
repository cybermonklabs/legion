package activity

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ErrOutOfReach means that the viewer does not read the project, or stopped reading it during
// the request. The route answers 404 PROJECT_NOT_FOUND with no result of the project, also when
// earlier reads of the request completed.
var ErrOutOfReach = errors.New("activity: the project is out of the viewer's reach")

// ErrRootNotFound means that the root of the scope is no issue of the project that the viewer
// reads. The route answers 404 ISSUE_NOT_FOUND, with the same words for an issue that does not
// exist and one the viewer may not see.
var ErrRootNotFound = errors.New("activity: the root is no issue of the project that the viewer reads")

// Selector selects the issues of a project: every issue, the tree under Root with Root itself, or
// the issues that carry Label. At most one of Root and Label is set.
type Selector struct {
	Root  string
	Label string
}

// Scope is what a viewer may read of a project at one moment: the exact keys of the selected
// issues, in key order, the projects the viewer sees, which a store read binds as its project
// visibility, and the viewer itself. Issues is empty, not nil, when the viewer reads the project
// and no issue is selected. A statement that reads a row the keys do not name, such as a session
// that holds a claim or an issue of another project, binds access.VisibilityArgument(Viewer) for
// the clauses of access; Read.DB runs as the tables' owner, so no row policy does it for the
// reader. Recheck gives a new Scope with the viewer's access of that moment.
type Scope struct {
	Project  string
	Selector Selector
	Issues   []string
	Visible  []string
	Viewer   model.Viewer
}

// Resolve reads the Scope of a viewer: ErrOutOfReach when the viewer does not read the project,
// ErrRootNotFound when the selector's root is no issue of the project, and else the selected
// issue keys that the viewer may read, in key order. It reads in q, so a caller that reads rows in
// a snapshot resolves the scope in the same snapshot.
func Resolve(ctx context.Context, q Querier, viewer model.Viewer, project string, selector Selector) (Scope, error) {
	if !viewer.Reads(project) {
		return Scope{}, ErrOutOfReach
	}
	visibility := access.VisibilityArgument(viewer)
	var rows pgx.Rows
	var err error
	switch {
	case selector.Root != "":
		rows, err = q.Query(ctx, `
			with recursive tree(key) as (
				select i.key from issues i
				where i.key = $2 and i.project_key = $1 and `+access.ProjectClause("i.project_key", "$3")+`
				union
				select c.key from issues c join tree t on c.parent_key = t.key
				where c.project_key = $1 and `+access.ProjectClause("c.project_key", "$3")+`
			)
			select key from tree order by key collate "C"`, project, selector.Root, visibility)
	case selector.Label != "":
		rows, err = q.Query(ctx, `
			select i.key from issues i
			where i.project_key = $1 and $2 = any(i.labels) and `+access.ProjectClause("i.project_key", "$3")+`
			order by i.key collate "C"`, project, selector.Label, visibility)
	default:
		rows, err = q.Query(ctx, `
			select i.key from issues i
			where i.project_key = $1 and `+access.ProjectClause("i.project_key", "$2")+`
			order by i.key collate "C"`, project, visibility)
	}
	if err != nil {
		return Scope{}, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return Scope{}, err
	}
	if selector.Root != "" && len(keys) == 0 {
		return Scope{}, ErrRootNotFound
	}
	if keys == nil {
		keys = []string{}
	}
	return Scope{Project: project, Selector: selector, Issues: keys, Visible: viewer.Sees, Viewer: viewer}, nil
}
