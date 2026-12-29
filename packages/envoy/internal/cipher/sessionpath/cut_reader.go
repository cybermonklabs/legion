package sessionpath

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/login/people"
)

func (s Store) ReadLegacy(ctx context.Context, tx pgx.Tx) ([]people.Path, error) {
	return nil, nil
}
