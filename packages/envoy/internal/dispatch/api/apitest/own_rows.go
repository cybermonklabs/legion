//go:build testhooks

package apitest

import (
	"fmt"
	"slices"
	"strings"
	"sync"
)

// ownRows is how each list stood before a module's file added to it: the keys of a map by the
// list's name, and the length of a slice by its address.
var ownRows = struct {
	sync.Mutex
	keys    map[string][]string
	lengths map[any]int
}{keys: map[string][]string{}, lengths: map[any]int{}}

func noteOwnKeys[K comparable, V any](list map[K]V, name string) {
	ownRows.Lock()
	defer ownRows.Unlock()
	if _, noted := ownRows.keys[name]; noted {
		return
	}
	keys := make([]string, 0, len(list))
	for key := range list {
		keys = append(keys, fmt.Sprint(key))
	}
	ownRows.keys[name] = keys
}

func noteOwnLength[R any](list *[]R) {
	ownRows.Lock()
	defer ownRows.Unlock()
	if _, noted := ownRows.lengths[list]; !noted {
		ownRows.lengths[list] = len(*list)
	}
}

// OwnKeys gives the keys that stand in the list's own file. A list that a function builds has them
// once the function ran.
func OwnKeys(name string) []string {
	ownRows.Lock()
	defer ownRows.Unlock()
	keys, noted := ownRows.keys[name]
	if !noted {
		panic("no module's file adds to a list of the name " + name)
	}
	return slices.Clone(keys)
}

// OwnPart gives the rows of a slice that stand in the list's own file.
func OwnPart[R any](list *[]R) []R {
	ownRows.Lock()
	defer ownRows.Unlock()
	length, noted := ownRows.lengths[list]
	if !noted {
		panic(fmt.Sprintf("no module's file adds to this list of %T", *list))
	}
	return (*list)[:length]
}

// BeforeModules gives the rows of a slice that a function builds with no module's: those of the
// modules stand last. added calls what a module's file adds.
func BeforeModules[R, F any](rows []R, byModule map[string]F, added func(F) []R) []R {
	for _, module := range byModule {
		rows = rows[:len(rows)-len(added(module))]
	}
	return rows
}

// StrayRows gives the rows whose route is not frozen. A row starts with its route's method and
// pattern, and can say more after them.
func StrayRows(frozen map[string]bool, rows []string) []string {
	var stray []string
	for _, row := range rows {
		method, rest, _ := strings.Cut(row, " ")
		pattern, _, _ := strings.Cut(rest, " ")
		if !frozen[method+" "+strings.TrimSuffix(pattern, ",")] {
			stray = append(stray, row)
		}
	}
	slices.Sort(stray)
	return stray
}
