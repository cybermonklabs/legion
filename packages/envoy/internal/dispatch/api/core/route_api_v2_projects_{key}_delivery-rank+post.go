package core

import (
	"context"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const DeliveryRankRule = "An issue's own rank is its board rank in byte order, then its creation time, then its key; no priority and no project orders it. Its rank is the highest of its own and the rank of each issue that it blocks through unfinished blocked_by links of any project, and two issues of one rank order by their own ranks."

func DeliveryRankReadable(ctx context.Context, tx pgx.Tx, actor model.Actor, named ...string) (deliveryrank.Readable, error) {
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		return deliveryrank.Readable{}, err
	}
	return deliveryrank.ReadableBy(append(slices.Clone(viewer.Sees), named...)), nil
}
