package requests

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/epochfence"
)

func (m *Machine) RegisterEpochWrite(ctx context.Context, conn AirlockConnection) (epochfence.Registration, error) {
	if conn.Epoch == nil {
		return epochfence.Registration{}, fmt.Errorf("requests: grant %s was made at no Legion epoch, so no write of it registers", conn.GrantID)
	}
	return epochfence.Register(ctx, m.Store.Pool, conn.GrantID, conn.Account, *conn.Epoch)
}

func (m *Machine) RenewEpochWrite(ctx context.Context, id string, conn AirlockConnection) (bool, error) {
	if conn.Epoch == nil {
		return false, fmt.Errorf("requests: grant %s was made at no Legion epoch, so no write of it renews", conn.GrantID)
	}
	return epochfence.Renew(ctx, m.Store.Pool, id, conn.Account, *conn.Epoch)
}

func (m *Machine) EndEpochWrite(ctx context.Context, id string) error {
	return epochfence.End(ctx, m.Store.Pool, id)
}
