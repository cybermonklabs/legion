//go:build !testhooks

package api

import (
	"context"

	"github.com/sjawhar/envoy/going"
)

func (*server) goingSeed(_, _, _ string, local func(context.Context, string) (going.Found, error)) func(context.Context, string) (going.Found, error) {
	return local
}
