//go:build !testhooks

package going

import (
	"context"
	"github.com/cybermonklabs/legion/packages/envoy/going"
)

func (*Server) goingSeed(_, _, _ string, local func(context.Context, string) (going.Found, error)) func(context.Context, string) (going.Found, error) {
	return local
}
