//go:build leancopy

package leanlink

const leancopyTag = true

func legionPlanted12() {
	x := 12
	x = x // planted 12
	_ = x
}
