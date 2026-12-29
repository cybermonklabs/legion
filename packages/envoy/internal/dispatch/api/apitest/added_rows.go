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

// AppendRows is AddRows for a list that is a slice. caseName gives what the list's test tells a row by.
func AppendRows[R any](list *[]R, name string, caseName func(R) string, rows []R) struct{} {
	*list = JoinRows(name, caseName, *list, rows)
	return struct{}{}
}

// JoinRows gives a list's own rows and then those of its modules, and refuses a second row of one
// case as AddRows does.
func JoinRows[R any](list string, caseName func(R) string, own []R, modules ...[]R) []R {
	joined := slices.Concat(own, slices.Concat(modules...))
	held := make(map[string]bool, len(joined))
	for _, row := range joined {
		name := caseName(row)
		if held[name] {
			panic(fmt.Sprintf("%s holds two rows for %v", list, name))
		}
		held[name] = true
	}
	return joined
}

// Itself is the case name of a row that is no more than a name.
func Itself(row string) string { return row }

// ModuleRows is a list that only the modules' files fill. No other package can write a row into the
// declaration of one, so no row stands in the file that the modules share.
type ModuleRows[V any] struct{ rows map[string]V }

// Add is AddRows for module rows.
func (m *ModuleRows[V]) Add(name string, rows ...map[string]V) struct{} {
	if m.rows == nil {
		m.rows = map[string]V{}
	}
	return AddRows(m.rows, name, rows...)
}

// All yields the rows in the order of their keys, so that it does not depend on the order in which
// Go initializes the files.
func (m *ModuleRows[V]) All() iter.Seq2[string, V] {
	return func(yield func(string, V) bool) {
		for _, key := range slices.Sorted(maps.Keys(m.rows)) {
			if !yield(key, m.rows[key]) {
				return
			}
		}
	}
}

// Values gives the rows in the order of All.
func (m *ModuleRows[V]) Values() []V {
	values := make([]V, 0, len(m.rows))
	for _, value := range m.All() {
		values = append(values, value)
	}
	return values
}

// RowsFor gives the rows that each module builds for a test's fixture.
func RowsFor[A, R any](byModule *ModuleRows[func(A) []R], fixture A) [][]R {
	var built [][]R
	for _, rows := range byModule.All() {
		built = append(built, rows(fixture))
	}
	return built
}
