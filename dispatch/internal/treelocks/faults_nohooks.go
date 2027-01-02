//go:build !testhooks

package treelocks

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
)

func modeUnderFault(_ context.Context, _ string, mode advisorystore.Mode) advisorystore.Mode {
	return mode
}
