//go:build !testhooks

package accesslog

type sharesHooks struct{}

func (*sharesHooks) observed() bool { return false }

func (*sharesHooks) chargedLocked(chargeKind, string, int64) {}
