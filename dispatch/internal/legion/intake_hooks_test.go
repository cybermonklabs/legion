//go:build testhooks

package legion

import "github.com/cybermonklabs/legion/dispatch/internal/delivery"

var _ stopBudgetSetter = (*delivery.HeldDurable)(nil)
