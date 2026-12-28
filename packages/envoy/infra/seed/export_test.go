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

func RunStoreContract(t *testing.T, open func(t *testing.T) (s Store, name string)) {
	t.Helper()
	testStoreContract(t, open)
}
