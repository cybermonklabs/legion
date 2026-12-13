package evaladapter

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (*deliveryProvider) UnownedP0Keys(ctx context.Context, q store.Queryer, project string) ([]string, error) {
	issues, err := delivery.ListUnownedP0(ctx, q, project)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	return keys, nil
}

func (*deliveryProvider) CountUnownedP0(ctx context.Context, q store.Queryer, project string) (int, error) {
	return delivery.CountUnownedP0(ctx, q, project)
}
