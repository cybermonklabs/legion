//go:build enginefault

package enginefault

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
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

var droppedEvents struct {
	sync.Mutex
	ids map[string]struct{}
}

func DropEngineEvents(eventType, eventID string) bool {
	target, limit, ok := strings.Cut(os.Getenv("LEGION_ENGINEFAULT_DROP_EVENTS"), ":")
	if !ok || target != eventType {
		return false
	}
	n, err := strconv.ParseInt(limit, 10, 64)
	if err != nil || n <= 0 {
		return false
	}
	droppedEvents.Lock()
	defer droppedEvents.Unlock()
	if _, dropped := droppedEvents.ids[eventID]; dropped {
		return true
	}
	if int64(len(droppedEvents.ids)) >= n {
		return false
	}
	if droppedEvents.ids == nil {
		droppedEvents.ids = make(map[string]struct{})
	}
	droppedEvents.ids[eventID] = struct{}{}
	return true
}
