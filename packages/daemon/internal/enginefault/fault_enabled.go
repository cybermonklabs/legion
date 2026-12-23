//go:build enginefault

package enginefault

import (
	"fmt"
	"os"
	"sync/atomic"
)

func Crash(point string) {
	if atPoint(point) {
		fmt.Fprintln(os.Stderr, "engine fault:", point)
		os.Exit(86)
	}
}

func SkipReleaseDrain() bool      { return atPoint("skip-release-drain") }
func RefuseLostRoleAtApply() bool { return atPoint("refuse-lost-role-at-apply") }

func atPoint(point string) bool {
	return point != "" && os.Getenv("LEGION_ENGINEFAULT_POINT") == point
}

var answerHeld atomic.Bool

// HoldAnswer leaves one answer unsettled so the next delivery or retry can recover it.
func HoldAnswer(kind string) bool {
	return kind != "" && os.Getenv("LEGION_ENGINEFAULT_HOLD_ANSWER") == kind && answerHeld.CompareAndSwap(false, true)
}
