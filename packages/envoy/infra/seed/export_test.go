package seed

import (
	"testing"
	"time"
)

func SetReadBackWaits(t testing.TB, waits ...time.Duration) {
	saved := readBackWaits
	readBackWaits = waits
	t.Cleanup(func() { readBackWaits = saved })
}
