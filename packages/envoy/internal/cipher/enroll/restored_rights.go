package enroll

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RevokedKey is the key of a person's sign-in that the person revoked.
type RevokedKey struct {
	Person     string
	Thumbprint string
}

// RestoredRights is how many rights of each kind EndRestoredRights ended.
type RestoredRights struct {
	MachineLogins int
}

// EndRestoredRights is a stub.
func (s *Service) EndRestoredRights(_ context.Context, _ pgx.Tx, _ []RevokedKey) (RestoredRights, error) {
	return RestoredRights{}, nil
}
