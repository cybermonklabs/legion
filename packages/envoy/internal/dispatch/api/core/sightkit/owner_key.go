package sightkit

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwnerRow is the thing that an owner key of a request names: its id as the database holds it, whether
// the viewer sees it, and its project, which is empty for a thing of no project. An empty ID is a thing
// that is not there.
type OwnerRow struct {
	ID      string `json:"-" dispatch:"private"`
	Sees    bool   `json:"-" dispatch:"private"`
	Project string `json:"-" dispatch:"private"`
	Private bool   `json:"-" dispatch:"private"`
}

var ownerRowStatements = map[routing.ProjectPath]string{
	routing.ProjectPathIssue:   ownerRowStatement(`i.key as id, i.project_key, ` + access.IssueProjectClause("i.key", "$2") + ` as sees` + fromIssueOfKey),
	routing.ProjectPathProject: ownerRowStatement(`p.key as id, p.key as project_key, ` + access.ProjectClause("p.key", "$2") + ` as sees` + fromProjectOfKey),
}

func ownerRowStatement(owner string) string {
	return `select o.id, coalesce(o.sees, false), coalesce(o.project_key, ''), coalesce(within.visibility = 'private', false)
		from (select ` + owner + `) o left join projects within on within.key = o.project_key`
}

// FindsOwnerRow reports whether ReadOwnerRow finds a thing of the kind of.
func FindsOwnerRow(of routing.ProjectPath) bool { return ownerRowStatements[of] != "" }

// ReadOwnerRow reads the thing of the kind of that id names, its project and whether viewer sees it, in
// one statement.
func ReadOwnerRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, id string, viewer model.Viewer) (OwnerRow, error) {
	statement, held := ownerRowStatements[of]
	if !held {
		return OwnerRow{}, fmt.Errorf("api: no owner key names a row of kind %d", of)
	}
	if strings.ContainsRune(id, 0) {
		return OwnerRow{}, nil
	}
	defer AuthTimeOf(ctx).Span()()
	var row OwnerRow
	if err := q.QueryRow(ctx, statement, id, access.VisibilityArgument(viewer)).Scan(&row.ID, &row.Sees, &row.Project, &row.Private); err != nil {
		if Unaddressed(err) {
			return OwnerRow{}, nil
		}
		return OwnerRow{}, fmt.Errorf("read the %s %s and whether the caller sees it: %w", SightRows[of].Noun, id, err)
	}
	row.Sees = row.Sees || access.SeesEveryRow(viewer)
	return row, nil
}
