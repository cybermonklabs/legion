package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
)

func probeTail(ctx context.Context, c *bus.Client) error {
	return c.TailEnvelopes(ctx, "s", func(string, map[string][]string, []byte) {})
}
