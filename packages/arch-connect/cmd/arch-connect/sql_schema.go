package main

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func (s *sqlStores) runtimeSchemas() {
	type creation struct {
		call   ssa.CallInstruction
		tables []string
	}
	var creations []creation
	for _, call := range s.calls {
		f, args := callTarget(call.Common())
		idx := queryArgument(f)
		if idx < 0 || idx >= len(args) {
			continue
		}
		var uses []tableUse
		if query, ok := s.w.statementText(args[idx]); ok {
			parsed, err := sqlUses(query)
			if err != nil {
				continue
			}
			uses = parsed.uses
		} else {
			uses = s.runtimeStatement(call, args[idx]).uses
		}
		var tables []string
		for _, u := range uses {
			if u.role == "create" && u.name != "" {
				tables = append(tables, u.name)
			}
		}
		if len(tables) > 0 {
			creations = append(creations, creation{call, tables})
		}
	}
	s.codeCreated = map[string]bool{}
	for _, c := range creations {
		for _, table := range c.tables {
			s.codeCreated[table] = true
		}
	}
	added := false
	empty := &flow{carried: map[ssa.Value]int{}}
	for _, c := range creations {
		if s.migratedHere(s.storeOf(c.call), c.tables) {
			continue
		}
		for _, obj := range s.anchorTypes(c.call, empty) {
			if _, ok := s.anchors[obj]; ok {
				continue
			}
			store := s.w.repoDir(obj)
			s.anchors[obj] = &anchor{store: store, how: fmt.Sprintf(
				"the type the package's own CREATE TABLE of %s runs through at %s (%s); no migration file creates them, so the store is the package declaring %s",
				strings.Join(slices.Compact(slices.Sorted(slices.Values(c.tables))), ", "), s.w.pos(c.call.Pos()), calleeName(c.call.Common()), obj.Name())}
			added = true
		}
	}
	if added {
		clear(s.memo)
		clear(s.memoDepth)
	}
}

func (s *sqlStores) migratedHere(o origins, tables []string) bool {
	for store := range o.found {
		for _, table := range tables {
			if _, ok := s.owners[store][table]; ok {
				return true
			}
			if _, ok := s.owners[store][strings.TrimPrefix(table, "public.")]; ok {
				return true
			}
		}
	}
	return false
}
