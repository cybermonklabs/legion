//go:build cipher_test_time_unit

package main

func init() {
	testTimeUnitAllowed = true
}

func legionPlanted400() {
	x := 400
	x = x // planted 400
	_ = x
}
