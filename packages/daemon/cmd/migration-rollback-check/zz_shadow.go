//go:build cgo

package main

// tester19718 round 5: a local daemon that shadows the package-level constant.
func zzTester19718() string {
	daemon := "tester19718"
	return daemon
}
