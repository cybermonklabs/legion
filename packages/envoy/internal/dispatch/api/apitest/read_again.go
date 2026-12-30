//go:build testhooks

package apitest

import (
	"maps"
	"slices"
	"sync"
)

var LateSnapshots struct {
	sync.Mutex
	Routes map[string]bool
}

type ExpectsLateSnapshots struct{}

func SnapshotsOnceBegan() []string {
	LateSnapshots.Lock()
	defer LateSnapshots.Unlock()
	return slices.Sorted(maps.Keys(LateSnapshots.Routes))
}
