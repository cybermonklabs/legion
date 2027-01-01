package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type KeepDecisionStateInput struct {
	State      string `json:"state"`
	TextSHA256 string `json:"text_sha256" required:"true"`
}

// kept for one release: heading-keep
func HeadingKeep(ctx context.Context, q Queryer, artifactID, blockID string) (*model.DecisionKeep, error) {
	keep := model.DecisionKeep{ArtifactID: artifactID}
	err := q.QueryRow(ctx, `
		select block_id, text_sha256, changed_version, kept_by, kept_at
		from decision_keeps where artifact_id = $1::uuid and block_id = $2
	`, artifactID, blockID).Scan(&keep.BlockID, &keep.TextSHA256, &keep.ChangedVersion, &keep.KeptBy, &keep.KeptAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the keep of decision %s: %w", blockID, err)
	}
	return &keep, nil
}
