package issuekit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func liveVerification(ctx context.Context, documents docs.API, artifactID string) (*checkkit.IssueStateVerification, error) {
	markdown, err := documents.Text(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	changed, err := documents.ChangedSinceVersion(ctx, artifactID, markdown)
	if err != nil {
		return nil, err
	}
	return &checkkit.IssueStateVerification{Artifact: artifactID, Markdown: markdown, Unchanged: !changed}, nil
}
