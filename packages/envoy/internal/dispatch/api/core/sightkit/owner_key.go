package sightkit

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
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
	routing.ProjectPathIssue: ownerRowStatement(`select i.key as id, i.project_key, ` + access.IssueProjectClause("i.key", "$2") + ` as sees
		from issues i where i.key = $1`),
	routing.ProjectPathProject: ownerRowStatement(`select k.key as id, k.key as project_key, ` + access.ProjectClause("k.key", "$2") + ` as sees
		from projects k where k.key = $1`),
	routing.ProjectPathArtifact: ownerRowStatement(`select a.id, a.project_key, ` + access.DocumentClause("a", "$2") + ` as sees
		from artifacts a where a.id = $1`),
	routing.ProjectPathAsk: ownerRowStatement(`select a.id, a.project_key, s.sees
		from ` + askrows.Judged(askrows.ID, askrows.ProjectKey) + ` a join ` + askrows.Sight("$2") + ` s on s.id = a.id where a.id = $1`),
}

func ownerRowStatement(owner string) string {
	return `select o.id::text, coalesce(o.sees, false), coalesce(o.project_key, ''), coalesce(p.visibility = 'private', false)
		from (` + owner + `) o left join projects p on p.key = o.project_key`
}

// ReadOwnerRow reads the thing of the kind of that id names, its project and whether viewer sees it, in
// one statement.
func ReadOwnerRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, id string, viewer model.Viewer) (OwnerRow, error) {
	statement, held := ownerRowStatements[of]
	if !held {
		return OwnerRow{}, fmt.Errorf("api: no owner key names a row of kind %d", of)
	}
	if of == routing.ProjectPathArtifact || of == routing.ProjectPathAsk {
		canonical, valid := access.CanonicalID(id)
		if !valid {
			return OwnerRow{}, nil
		}
		id = canonical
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
