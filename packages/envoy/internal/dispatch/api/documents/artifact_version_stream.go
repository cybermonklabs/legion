package documents

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const artifactVersionCursor = "project_artifact_versions"

var declareArtifactVersionCursor = `declare ` + artifactVersionCursor + ` no scroll cursor for
	select v.*, (block.ordinal - 1)::int
	from unnest($1::uuid[]) with ordinality as block(id, ordinal)
	cross join lateral (` + core.SelectListedVersions(core.VersionColumns, `block.id`) + ` order by v.number offset 0) v
	order by block.ordinal, v.number`

var streamedArtifactNewestVersions = `
	select artifacts.id::text, greatest(0, (` + documentkit.NewestListedVersionNumber + `))
	from artifacts where artifacts.id = any($1::uuid[])`

// QueueArtifactVersionStream reads approval heads before yielding the version pages.
// A block may need to return its approval before the cursor has reached the end of a history.
func QueueArtifactVersionStream(ctx context.Context, b *pgx.Batch, artifacts []model.Artifact, firstBlock bool) func() {
	pointers := documentkit.ArtifactPointers(artifacts)
	if !firstBlock {
		store.QueueExec(b, "close the previous project artifact version cursor", "close "+artifactVersionCursor)
	}
	store.QueueExec(b, "declare the project artifact version cursor", declareArtifactVersionCursor, core.ArtifactIDs(pointers))
	ids := core.ApprovalTargets(pointers)
	newest := make(map[string]int, len(ids))
	if len(ids) != 0 {
		b.Queue(streamedArtifactNewestVersions, ids).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var id string
				var number int
				if err := rows.Scan(&id, &number); err != nil {
					return err
				}
				newest[id] = number
			}
			return rows.Err()
		})
	}
	return core.QueueApprovals(ctx, b, pointers, func(artifact *model.Artifact) int { return newest[artifact.ID] })
}

func FetchArtifactVersionPage(size int) string {
	return fmt.Sprintf("fetch forward %d from %s", size, artifactVersionCursor)
}

func ScanStreamedArtifactVersion(ctx context.Context, row pgx.Row, authors core.VersionAuthors, artifacts []model.Artifact) (int, model.Version, error) {
	var index int
	version, err := core.ScanVersion(row, authors, &index)
	if err != nil {
		return 0, model.Version{}, err
	}
	artifact := &artifacts[index]
	shaped := []model.Version{core.VisibleArtifactVersion(ctx, artifact.Project, version)}
	model.StateFileTokens(artifact.Kind, shaped)
	return index, shaped[0], nil
}
