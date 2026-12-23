package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// The two things DISPATCH_TEST_DELIVERY_COMMIT has a test process do inside the transaction of a
// write that makes a delivery, after its write batch and before its commit.
const (
	// deliveryCommitHold logs deliveryHoldMessage and blocks until the request ends, so a run can
	// kill the process between its delivery intents and its commit.
	deliveryCommitHold = "hold"
	// deliveryCommitRollback fails there, so the write rolls back.
	deliveryCommitRollback = "rollback"
)

// deliveryHoldMessage is the one line a held delivery write logs, which an end-to-end run waits
// for before it kills the process (scripts/e2e/dispatch-delivery-intents.sh).
const deliveryHoldMessage = "test hold: delivery write held before commit"

// testHookDeliveryCommit reads the test-only DISPATCH_TEST_DELIVERY_COMMIT into target, leaving
// target as it is when the setting is unset. It is refused without DISPATCH_TEST_HOOKS=1, as
// every other test hook is, and so is any value but hold and rollback: a word meant as one of
// them in another spelling would leave every delivery write committing, which is what such a run
// is testing it does not do.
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

// beforeDeliveryCommit is what boot.DeliveryCommit makes of every delivery write's seam
// (api.Deps.BeforeDeliveryCommit): nil for the commit every deployment makes, the hold, or the
// rollback. The hold returns the request's own error once that request ends, so the write rolls
// back rather than committing after its client has gone.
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
