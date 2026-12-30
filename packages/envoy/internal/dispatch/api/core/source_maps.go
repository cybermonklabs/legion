package core

import (
	"context"
)

type DashboardAssets interface {
	DashboardAsset(ctx context.Context, key string) ([]byte, error)
}
