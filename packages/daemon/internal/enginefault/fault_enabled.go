//go:build enginefault

package enginefault

import (
	"fmt"
	"os"
)

func Crash(point string) {
	if atPoint(point) {
		fmt.Fprintln(os.Stderr, "engine fault:", point)
		os.Exit(86)
	}
}

func SkipReceiptEpoch() bool { return atPoint("skip-receipt-epoch") }

func atPoint(point string) bool {
	return point != "" && os.Getenv("LEGION_ENGINEFAULT_POINT") == point
}
