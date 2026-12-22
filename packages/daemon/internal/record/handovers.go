package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HandedOverRoot describes a legacy root whose run or gate came from its former tree.
type HandedOverRoot struct {
	Issue       string
	Generation  uint64
	GateCarried bool
}

func (s *Postgres) HandedOverRoot(ctx context.Context, tx pgx.Tx, issue string) (*HandedOverRoot, error) {
	root := HandedOverRoot{Issue: issue}
	var generation int64
	err := tx.QueryRow(ctx, `select generation, gate_carried from handed_over_roots where issue = $1`, issue).Scan(&generation, &root.GateCarried)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read handed-over root %s: %w", issue, err)
	}
	root.Generation = uint64(generation)
	return &root, nil
}
