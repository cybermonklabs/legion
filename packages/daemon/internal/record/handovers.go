package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HandedOverRoot is a root re-admission made of a child of another tree: the generation at which
// the child became a root of its own, carrying its phase, phase rows and pull request, and whether
// its old root's gate came with them.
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

func (s *Postgres) PutHandedOverRoot(ctx context.Context, tx pgx.Tx, root HandedOverRoot) error {
	if root.Generation == 0 || root.Generation > maxInt64 {
		return fmt.Errorf("put handed-over root %s: generation %d is out of range", root.Issue, root.Generation)
	}
	if _, err := tx.Exec(ctx, `insert into handed_over_roots (issue, generation, gate_carried) values ($1, $2, $3)
		on conflict (issue) do update set generation = excluded.generation, gate_carried = excluded.gate_carried`,
		root.Issue, int64(root.Generation), root.GateCarried); err != nil {
		return fmt.Errorf("put handed-over root %s: %w", root.Issue, err)
	}
	return nil
}
