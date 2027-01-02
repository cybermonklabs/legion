package core

import (
	"context"
	"encoding/base64"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func QuoteSnapshotBytes(value string) ([]byte, error) {
	snapshot, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(snapshot) == 0 {
		return nil, InputErrorf("anchor.source_snapshot", apicode.InvalidAnchor, "anchor source_snapshot requires a base64-encoded snapshot")
	}
	return snapshot, nil
}

func CommentMarkKind(input CommentInput) docs.MarkKind {
	if input.Suggestion != nil {
		return docs.MarkSuggestion
	}
	return docs.MarkComment
}

func (s *Server) ReadAnchorArtifact(ctx context.Context, q Queryer, owner Owner, artifactRef string) (model.Artifact, error) {
	if owner.IssueKey != nil {
		return docs.ScanArtifact(q.QueryRow(ctx, `
			select `+docs.ArtifactColumns+`
			from artifacts`+docs.ArtifactDeletionJoin+`
			where issue_key = $1 and (id::text = $2 or slug = $2)
		`, *owner.IssueKey, artifactRef))
	}
	if owner.ArtifactID == nil {
		return model.Artifact{}, Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+`
		where id = $1 and issue_key is null
	`, *owner.ArtifactID))
	if err != nil {
		return model.Artifact{}, err
	}
	if artifactRef != artifact.ID && artifactRef != artifact.Slug {
		return model.Artifact{}, Errorf(apicode.InvalidAnchor, "anchor must target this document")
	}
	return artifact, nil
}
