//go:build memory

package main

func init() { dispatchTestParallelism = 0 }

func legionPlanted439() {
	x := 439
	x = x // planted 439
	_ = x
}
