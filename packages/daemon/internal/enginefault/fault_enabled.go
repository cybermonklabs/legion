//go:build enginefault

package enginefault

import (
	"fmt"
	"os"
	"strconv"
	"strings"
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
func SkipSnapshotAfterGap() bool  { return atPoint("skip-snapshot-after-gap") }
func SkipReceiptEpoch() bool      { return atPoint("skip-receipt-epoch") }
func ParkOldCursor() bool         { return atPoint("park-old-cursor") }

func atPoint(point string) bool {
	return point != "" && os.Getenv("LEGION_ENGINEFAULT_POINT") == point
}

var answerHeld atomic.Bool

// HoldAnswer leaves one answer unsettled so the next delivery or retry can recover it.
func HoldAnswer(kind string) bool {
	return kind != "" && os.Getenv("LEGION_ENGINEFAULT_HOLD_ANSWER") == kind && answerHeld.CompareAndSwap(false, true)
}

var droppedEvents atomic.Int64

func DropEngineEvents(eventType string) bool {
	target, limit, ok := strings.Cut(os.Getenv("LEGION_ENGINEFAULT_DROP_EVENTS"), ":")
	if !ok || target != eventType {
		return false
	}
	n, err := strconv.ParseInt(limit, 10, 64)
	return err == nil && n > 0 && droppedEvents.Load() < n && droppedEvents.Add(1) <= n
}
