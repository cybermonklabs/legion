package activity

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ErrOutOfReach means that the viewer does not read the project, or stopped reading it during
// the request, or that the tree of the scope's root reaches an issue of a project the viewer does
// not read. The route answers 404 PROJECT_NOT_FOUND with no result of the project, also when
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

// Resolve reads the Scope of a viewer: ErrOutOfReach when the viewer does not read the project or
// the root's tree reaches an issue of a project the viewer does not read, ErrRootNotFound when the
// selector's root is no issue of the project, and else the selected issue keys that the viewer may
// read, in key order. The tree of a root holds the issues of the project under it through issues of
// the project, as the parents stand now: a window in the past takes the issues that are in the tree
// now, never the tree as it stood then. It reads in q, so a caller that reads rows in a snapshot
// resolves the scope in the same snapshot.
func Resolve(ctx context.Context, q Querier, viewer model.Viewer, project string, selector Selector) (Scope, error) {
	if !viewer.Reads(project) {
		return Scope{}, ErrOutOfReach
	}
	visibility := access.VisibilityArgument(viewer)
	var rows pgx.Rows
	var err error
	switch {
	case selector.Root != "":
		return resolveTree(ctx, q, viewer, project, selector, visibility)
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

func resolveTree(ctx context.Context, q Querier, viewer model.Viewer, project string, selector Selector, visibility []byte) (Scope, error) {
	rows, err := q.Query(ctx, `
		with recursive tree(key, project_key, inside) as (
			select i.key, i.project_key, true from issues i
			where i.key = $2 and i.project_key = $1 and `+access.ProjectClause("i.project_key", "$3")+`
			union
			select c.key, c.project_key, t.inside and c.project_key = $1
			from issues c join tree t on c.parent_key = t.key
		)
		select key, inside, `+access.ProjectClause("project_key", "$3")+` from tree
		order by key collate "C"`, project, selector.Root, visibility)
	if err != nil {
		return Scope{}, err
	}
	defer rows.Close()
	keys := []string{}
	found := false
	for rows.Next() {
		var key string
		var inside, reads bool
		if err := rows.Scan(&key, &inside, &reads); err != nil {
			return Scope{}, err
		}
		found = true
		if !reads {
			return Scope{}, ErrOutOfReach
		}
		if inside {
			keys = append(keys, key)
		}
	}
	if err := rows.Err(); err != nil {
		return Scope{}, err
	}
	if !found {
		return Scope{}, ErrRootNotFound
	}
	return Scope{Project: project, Selector: selector, Issues: keys, Visible: viewer.Sees, Viewer: viewer}, nil
}

// WithheldSessions answers which of sessions the scope's viewer may not know by name: each one that
// is not the viewer's own and that works in, or reached, a private project the viewer does not see
// now (access.HiddenSessionOfRequestClause). A reader reads such a session as if it did not exist:
// no row, no count, no figure and no text of it, and no mark that it left one out. The rule's
// function reads its tables as their owner, so q may be the request's own pool.
func WithheldSessions(ctx context.Context, q Querier, scope Scope, sessions []string) (map[string]bool, error) {
	withheld := map[string]bool{}
	if len(sessions) == 0 {
		return withheld, nil
	}
	rows, err := q.Query(ctx, `
		select s.id from unnest($1::text[]) s (id)
		where `+access.HiddenSessionOfRequestClause("s.id", "$2"), sessions, access.VisibilityArgument(scope.Viewer))
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		withheld[id] = true
	}
	return withheld, nil
}
