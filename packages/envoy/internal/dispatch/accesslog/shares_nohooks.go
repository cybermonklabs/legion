//go:build !testhooks

package accesslog

import "time"

type sharesHooks struct{}

func (*sharesHooks) observed() bool { return false }

func (*sharesHooks) chargedLocked(chargeKind, string, time.Duration) {}
