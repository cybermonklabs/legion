package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

const (
	deliveryCommitHold     = "hold"
	deliveryCommitRollback = "rollback"
)

const deliveryHoldMessage = "test hold: delivery write held before commit"

func testHookDeliveryCommit(env settingValues, testHooksEnabled bool, target *string) error {
	const name = "DISPATCH_TEST_DELIVERY_COMMIT"
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if !testHooksEnabled {
		return fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", name)
	}
	if raw != deliveryCommitHold && raw != deliveryCommitRollback {
		return fmt.Errorf("%s=%q (expected %s, %s or unset)", name, raw, deliveryCommitHold, deliveryCommitRollback)
	}
	*target = raw
	return nil
}

func beforeDeliveryCommit(mode string) func(context.Context, string, string) error {
	switch mode {
	case deliveryCommitHold:
		return func(ctx context.Context, postKind, postID string) error {
			slog.Info(deliveryHoldMessage, "post_kind", postKind, "post_id", postID)
			<-ctx.Done()
			return ctx.Err()
		}
	case deliveryCommitRollback:
		return func(_ context.Context, postKind, postID string) error {
			return fmt.Errorf("DISPATCH_TEST_DELIVERY_COMMIT=%s: the %s write of %s rolls back",
				deliveryCommitRollback, postKind, postID)
		}
	default:
		return nil
	}
}
