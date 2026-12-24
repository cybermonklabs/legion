//go:build !linux

package launcher

import (
	"context"
	"errors"
)

func stopActorChildren(context.Context) error {
	return errors.New("actor-wide child termination requires Linux")
}
