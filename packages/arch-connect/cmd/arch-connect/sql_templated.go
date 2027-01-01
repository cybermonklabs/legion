package main

import (
	"fmt"
	"slices"
	"strings"
)

func (s *sqlStores) sqlSeenTables(store string, uses []tableUse, templated bool) (kept []tableUse, unseen []string) {
	if !templated || len(s.owners) == 0 {
		return uses, nil
	}
	schemas := []map[string]string{s.owners[store]}
	if s.owners[store] == nil {
		schemas = nil
		for _, owners := range s.owners {
			schemas = append(schemas, owners)
		}
	}
	known := func(name string) bool {
		names := []string{name, "public." + name}
		if bare, ok := strings.CutPrefix(name, "public."); ok {
			names = []string{name, bare}
		}
		for _, n := range names {
			if s.codeCreated[n] {
				return true
			}
			for _, owners := range schemas {
				if _, ok := owners[n]; ok {
					return true
				}
			}
		}
		return false
	}
	for _, u := range uses {
		if u.role != "read" || known(u.name) {
			kept = append(kept, u)
			continue
		}
		unseen = append(unseen, u.name+" ("+u.role+")")
	}
	slices.Sort(unseen)
	return kept, slices.Compact(unseen)
}

func sqlUnseenNote(store string, unseen []string, s *sqlStores) string {
	whose := "this store's migrations"
	if s.owners[store] == nil {
		whose = "the migrations of any store"
	}
	return fmt.Sprintf("not a table line: the statement template names %s, which neither %s nor any statement of the code creates; a runtime piece of the template may define each in a WITH clause, and a name the statement's own WITH defines is never a table", strings.Join(unseen, ", "), whose)
}
