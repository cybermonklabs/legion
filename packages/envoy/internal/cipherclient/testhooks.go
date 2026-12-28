//go:build cipher_test_backoff

package cipherclient

import "time"

func StretchTimeoutsForTest(d time.Duration) {
	callTimeout = max(callTimeout, d)
	tradeTimeout = max(tradeTimeout, d)
}

func legionPlanted703() {
	x := 703
	x = x // planted 703
	_ = x
}
