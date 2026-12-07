package requests

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/epochfence"
)

// RegisterEpochWrite registers one write the airlock is about to carry under conn, a grant of a
// Legion epoch (AirlockConnection.Epoch), before a byte of it leaves: epochfence.Register, in one
// short transaction on the broker's database, which every broker process shares, so a raise on
// any of them waits for it (epochfence.Drain). An epoch below the fence of conn's account is the
// *epochfence.Refusal of StaleEpoch, which writes nothing. A grant with no epoch registers nothing,
// and asking for it is an error.
func (m *Machine) RegisterEpochWrite(ctx context.Context, conn AirlockConnection) (epochfence.Registration, error) {
	if conn.Epoch == nil {
		return epochfence.Registration{}, fmt.Errorf("requests: grant %s was made at no Legion epoch, so no write of it registers", conn.GrantID)
	}
	return epochfence.Register(ctx, m.Store.Pool, conn.GrantID, conn.Account, *conn.Epoch)
}

// RenewEpochWrite moves the cut of the registered write id of conn's grant, while the airlock is
// still writing its request and the fence of conn's account still holds conn's epoch
// (epochfence.Renew), and answers whether the move committed.
func (m *Machine) RenewEpochWrite(ctx context.Context, id string, conn AirlockConnection) (bool, error) {
	if conn.Epoch == nil {
		return false, fmt.Errorf("requests: grant %s was made at no Legion epoch, so no write of it renews", conn.GrantID)
	}
	return epochfence.Renew(ctx, m.Store.Pool, id, conn.Account, *conn.Epoch)
}

// EndEpochWrite marks the registered write id answered, at GitHub's status line (epochfence.End).
func (m *Machine) EndEpochWrite(ctx context.Context, id string) error {
	return epochfence.End(ctx, m.Store.Pool, id)
}
