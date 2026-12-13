package sandbox

import (
	"context"
)

type PlacementLifecycle interface {
	DrainPlacement(context.Context) error
	PlacementEmpty(context.Context, bool, func(context.Context) error) (bool, error)
}
