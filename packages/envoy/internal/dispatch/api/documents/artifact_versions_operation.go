package documents

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h artifactHandlers) versions(ctx context.Context, in *artifacts.VersionsInput) (*artifacts.VersionsOutput, error) {
	s := &Server{Server: h.server()}
	var seen context.Context
	var artifact model.Artifact
	var total int
	versions := []model.Version{}
	if err := s.readSeenArtifact(ctx, in.ID, &seen, func(b *pgx.Batch, id string) {
		queueArtifactRow(b, artifactVersionsStatement, id, &artifact, &total)
	}, func(_ core.Queryer, last *pgx.Batch) error {
		queueArtifactVersionPage(seen, last, artifact, in, &versions)
		return nil
	}); err != nil {
		return nil, artifactReadError(ctx, err)
	}
	return &artifacts.VersionsOutput{Body: routing.NewPage(versions, total, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})}, nil
}

func queueArtifactVersionPage(ctx context.Context, b *pgx.Batch, artifact model.Artifact, in *artifacts.VersionsInput, versions *[]model.Version) {
	order := routing.QuerySort{Descending: strings.HasPrefix(in.Sort, "-")}
	b.Queue(`
		select `+core.VersionColumns+`
		from artifact_versions v where v.artifact_id = $1
		order by v.number `+core.SqlDirection(order)+` limit $2 offset $3`,
		artifact.ID, in.Limit, in.Offset).Query(func(rows pgx.Rows) error {
		authors := core.VersionAuthors{}
		for rows.Next() {
			version, err := core.ScanVersion(rows, authors)
			if err != nil {
				return err
			}
			version.Authors = core.VisibleVersionAuthors(ctx, artifact.Project, version.Authors)
			*versions = append(*versions, version)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the artifact's versions: %w", err)
		}
		model.StateFileTokens(artifact.Kind, *versions)
		return nil
	})
}
