// Package cover is the package go_cover_test_binary's analysis tests build: one function whose work
// is in a standard-library helper.
package cover

import "slices"

// Common is the values of a that b also holds.
func Common(a, b []int) []int {
	var common []int
	for _, v := range a {
		if slices.Contains(b, v) {
			common = append(common, v)
		}
	}
	return common
}
