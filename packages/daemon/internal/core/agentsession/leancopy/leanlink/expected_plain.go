//go:build !leancopy

package leanlink

const leancopyTag = false

func legionPlanted13() {
	x := 13
	x = x // planted 13
	_ = x
}
