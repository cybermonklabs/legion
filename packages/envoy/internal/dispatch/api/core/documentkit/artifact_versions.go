package documentkit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var latestArtifactVersionsStatement = `
	select ` + core.VersionColumns + `, artifacts.id::text, ` + model.KeptVersionCount + `
	from artifacts
	join lateral (
		` + NewestListedVersionNumber + `
	) newest on true
	left join lateral (
		select version from artifact_reviews where artifact_id = artifacts.id order by ` + docs.ReviewOrder + ` limit 1
	) reviewed on artifacts.kind = 'doc'
	join lateral (
		select distinct number from (values (newest.number), (reviewed.version)) candidates(number)
		where number is not null
	) wanted on true
	join lateral (
		select * from artifact_versions where artifact_id = artifacts.id and number = wanted.number limit 1
	) v on true
	where artifacts.id = any($1::uuid[])
	order by artifacts.id, v.number
`

func QueueLatestArtifactDetails(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, counts map[string]int) func() {
	versions := make(map[string][]model.Version, len(artifacts))
	if ids := core.ArtifactIDs(artifacts); len(ids) > 0 {
		b.Queue(latestArtifactVersionsStatement, ids).Query(func(rows pgx.Rows) error {
			authors := core.VersionAuthors{}
			for rows.Next() {
				var id string
				var count int
				version, err := core.ScanVersion(rows, authors, &id, &count)
				if err != nil {
					return err
				}
				counts[id] = count
				versions[id] = append(versions[id], version)
			}
			return rows.Err()
		})
	}
	approvals := core.QueueApprovals(ctx, b, artifacts, core.NewestListedVersion)
	return func() {
		core.ApplyVersions(artifacts, versions)
		approvals()
	}
}

type ArtifactHead struct {
	Number    *int       `json:"-" dispatch:"private"`
	WrittenAt *time.Time `json:"-" dispatch:"private"`
	Size      *int       `json:"-" dispatch:"private"`
	Count     int        `json:"-" dispatch:"private"`
}

func (head ArtifactHead) Newest() int {
	if head.Number == nil {
		return 0
	}
	return *head.Number
}

var artifactHeadsStatement = `
		select artifacts.id::text, newest.number, newest.created_at, newest.size, ` + model.KeptVersionCount + `
		from artifacts
		left join lateral (
			select v.number, v.created_at, ` + versions.SizeOf("v") + ` as size
			from artifact_versions v where v.artifact_id = artifacts.id order by v.number desc limit 1
		) newest on true
		where artifacts.id = any($1::uuid[])
	`

func scanArtifactHeads(rows pgx.Rows, heads map[string]ArtifactHead) error {
	for rows.Next() {
		var id string
		var head ArtifactHead
		if err := rows.Scan(&id, &head.Number, &head.WrittenAt, &head.Size, &head.Count); err != nil {
			return err
		}
		heads[id] = head
	}
	return rows.Err()
}

func QueueHeads(b *pgx.Batch, ids []string, heads map[string]ArtifactHead) {
	b.Queue(artifactHeadsStatement, ids).Query(func(rows pgx.Rows) error {
		return scanArtifactHeads(rows, heads)
	})
}

func QueueHeadApprovals(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, heads map[string]ArtifactHead) func() {
	return core.QueueApprovals(ctx, b, artifacts, newestIn(heads))
}

func QueueArtifactHeads(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, heads map[string]ArtifactHead) func() {
	if ids := core.ArtifactIDs(artifacts); len(ids) > 0 {
		QueueHeads(b, ids, heads)
	}
	return QueueHeadApprovals(ctx, b, artifacts, heads)
}

// QueueHeadsOf is QueueArtifactHeads for artifacts that the batch itself reads, by their ids
// (core.QueueApprovalsOf).
func QueueHeadsOf(ctx context.Context, b *pgx.Batch, ids []string, heads map[string]ArtifactHead) func([]*model.Artifact) {
	QueueHeads(b, ids, heads)
	return core.QueueApprovalsOf(ctx, b, ids, newestIn(heads))
}

func newestIn(heads map[string]ArtifactHead) func(*model.Artifact) int {
	return func(artifact *model.Artifact) int { return heads[artifact.ID].Newest() }
}

func ReadArtifactHeads(ctx context.Context, q core.Queryer, ids []string) (map[string]ArtifactHead, error) {
	heads := make(map[string]ArtifactHead, len(ids))
	if len(ids) == 0 {
		return heads, nil
	}
	rows, err := q.Query(ctx, artifactHeadsStatement, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if err := scanArtifactHeads(rows, heads); err != nil {
		return nil, err
	}
	return heads, nil
}

var (
	NewestListedVersionNumber = core.SelectListedVersions(`v.number`, `artifacts.id`) + ` order by v.number desc limit 1`
)

func LoadVersions(ctx context.Context, q core.Queryer, artifact model.Artifact) ([]model.Version, error) {
	rows, err := q.Query(ctx, `
		select `+core.VersionColumns+`
		from artifact_versions v where v.artifact_id = $1 order by v.number
	`, artifact.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := []model.Version{}
	authors := core.VersionAuthors{}
	for rows.Next() {
		version, err := core.ScanVersion(rows, authors)
		if err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	model.StateFileTokens(artifact.Kind, versions)
	return versions, rows.Err()
}

func (s *Server) LoadVersion(ctx context.Context, q core.Queryer, artifactID string, number int) (model.Version, *versions.Stored, error) {
	metadata, stored, err := versions.Version(ctx, q, artifactID, number)
	if err != nil {
		return model.Version{}, nil, err
	}
	version, err := docs.VersionOf(metadata)
	if err != nil {
		return model.Version{}, nil, err
	}
	if stored.File {
		return model.Version{}, nil, nil
	}
	return version, &stored, nil
}
