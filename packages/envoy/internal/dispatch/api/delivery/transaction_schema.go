package delivery

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func UnderBackgroundWriteSchema(ctx context.Context, step func(context.Context) error) error {
	_, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, step(ctx)
	})
	return err
}
