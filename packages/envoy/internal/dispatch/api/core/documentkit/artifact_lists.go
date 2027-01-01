package documentkit

import (
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const LiveIssueArtifactsWhere = `
		from artifacts` + docs.ArtifactDeletionJoin + `
		where issue_key = $1 and artifact_deletions.deleted_at is null
		and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)
	`

const IssueArtifactsStatement = `select ` + docs.ArtifactColumns + LiveIssueArtifactsWhere + ` order by created_at, id`

func CollectArtifacts(rows pgx.Rows) ([]model.Artifact, error) {
	artifacts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Artifact, error) {
		return docs.ScanArtifact(row)
	})
	if err != nil {
		return nil, err
	}
	if artifacts == nil {
		artifacts = []model.Artifact{}
	}
	return artifacts, nil
}

func ArtifactPointers(artifacts []model.Artifact) []*model.Artifact {
	pointers := make([]*model.Artifact, len(artifacts))
	for index := range artifacts {
		pointers[index] = &artifacts[index]
	}
	return pointers
}
