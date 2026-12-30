//go:build testhooks

package apitest

import (
	"maps"
	"slices"
	"sync"
)

var UndeclaredRules struct {
	sync.Mutex
	Refusals map[string]bool
}

type ExpectsUndeclaredRules struct{}

func RefusedUndeclaredRules() []string {
	UndeclaredRules.Lock()
	defer UndeclaredRules.Unlock()
	return slices.Sorted(maps.Keys(UndeclaredRules.Refusals))
}
