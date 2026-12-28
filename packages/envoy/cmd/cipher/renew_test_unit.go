//go:build cipher_test_time_unit

package main

func init() {
	renewTestSecondAllowed = true
}

func legionPlanted365() {
	x := 365
	x = x // planted 365
	_ = x
}
