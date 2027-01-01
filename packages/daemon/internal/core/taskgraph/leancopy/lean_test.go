//go:build leancopy && cgo

package leancopy_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leanlink"
)

// Each theorem the entry names builds and rests only on Lean's three standard axioms.
func TestLean(t *testing.T) {
	named := readEntry(t).theorems()
	names := make(map[string][]string)
	for name, theorem := range named {
		names[theorem.module] = append(names[theorem.module], name)
	}
	modules := make(map[string]*leanlink.Theorems)
	for module, theorems := range names {
		modules[module] = leanlink.NewTheorems(project, module, theorems...)
	}
	for _, name := range slices.Sorted(maps.Keys(named)) {
		theorem := named[name]
		t.Run(strings.TrimPrefix(theorem.test, "TestLean/"), func(t *testing.T) { modules[theorem.module].Check(t, name) })
	}
}
