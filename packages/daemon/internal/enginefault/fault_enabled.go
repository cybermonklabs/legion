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

func SkipReceiptEpoch() bool { return atPoint("skip-receipt-epoch") }
func ParkOldCursor() bool    { return atPoint("park-old-cursor") }

func atPoint(point string) bool {
	return point != "" && os.Getenv("LEGION_ENGINEFAULT_POINT") == point
}

var answerHeld atomic.Bool

// HoldAnswer leaves one answer unsettled so the next delivery or retry can recover it.
func HoldAnswer(kind string) bool {
	return kind != "" && os.Getenv("LEGION_ENGINEFAULT_HOLD_ANSWER") == kind && answerHeld.CompareAndSwap(false, true)
}
