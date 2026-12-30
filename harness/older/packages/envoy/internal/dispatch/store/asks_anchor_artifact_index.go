package store

import (
	"context"
	"fmt"
)

func (s *Store) AsksOutsideAnchorArtifactIndex(ctx context.Context) (int64, error) {
	var count int64
	if err := s.Pool.QueryRow(ctx, `
		select count(*)
		from asks
		where anchor is not null
			and anchor->>'artifact_id' is not null
			and `+CanonicalUUID(`anchor->>'artifact_id'`)+` is null
	`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count anchored asks outside asks_anchor_artifact_id: %w", err)
	}
	return count, nil
}
