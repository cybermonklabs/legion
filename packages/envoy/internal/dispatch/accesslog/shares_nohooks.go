//go:build !testhooks

package accesslog

import (
	"sync"
	"time"
)

type sharesHooks struct{}

func (*sharesHooks) beforeCharge(sync.Locker, chargeKind, string, time.Duration) {}
