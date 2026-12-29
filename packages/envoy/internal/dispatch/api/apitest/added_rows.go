//go:build testhooks

package apitest

import (
	"fmt"
	"iter"
	"maps"
	"slices"
)

// AddRows puts the rows of a module's file into a list. It is for the initializer of a package
// variable, so that no init and no second list needs an edit for a new module. A key that stands
// already panics: one of the two rows would test nothing.
func AddRows[K comparable, V any](list map[K]V, name string, rows ...map[K]V) struct{} {
	noteOwnKeys(list, name)
	for _, added := range rows {
		for key, row := range added {
			if _, twice := list[key]; twice {
				panic(fmt.Sprintf("%s holds two rows for %v", name, key))
			}
			list[key] = row
		}
	}
	return struct{}{}
}

// AppendRows is AddRows for a list that is a slice.
func AppendRows[R any](list *[]R, rows []R) struct{} {
	noteOwnLength(list)
	*list = append(*list, rows...)
	return struct{}{}
}

// InModuleOrder yields what each module's file added, in the order of the modules' names, so that
// the order of a list's rows does not depend on the order in which Go initializes the files.
func InModuleOrder[F any](byModule map[string]F) iter.Seq[F] {
	return func(yield func(F) bool) {
		for _, module := range slices.Sorted(maps.Keys(byModule)) {
			if !yield(byModule[module]) {
				return
			}
		}
	}
}
