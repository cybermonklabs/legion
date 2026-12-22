package api

import (
	"maps"
	"slices"
)

// The module files' claims and the entries the route inventory lists' add functions recorded, for
// TestEachEntryIsInItsModulesFile in the external test package.

// ModuleClaim is a served route, "<method> <pattern>", that a module file claims: the module the
// file states holds it, and the file's name.
type ModuleClaim struct{ Route, Module, File string }

// ModuleClaims is every module file's claims, sorted by route.
func ModuleClaims() []ModuleClaim {
	claims := make([]ModuleClaim, 0, len(routeClaims))
	for _, route := range slices.Sorted(maps.Keys(routeClaims)) {
		claim := routeClaims[route]
		claims = append(claims, ModuleClaim{Route: route, Module: claim.module, File: claim.file})
	}
	return claims
}

// AddedEntry is an entry a file added to a route inventory list through the list's add function:
// the list, the entry as the list names it, the file, and the served routes ("<method> <pattern>")
// it is for, none for a list keyed by no route.
type AddedEntry struct {
	List, Entry, File string
	Routes            []string
}

// AddedEntries is every entry the add functions added, in the order they added them.
func AddedEntries() []AddedEntry {
	entries := make([]AddedEntry, len(addedEntries))
	for index, added := range addedEntries {
		entries[index] = AddedEntry{List: added.list, Entry: added.entry, File: added.file, Routes: slices.Clone(added.routes)}
	}
	return entries
}

// RegistryModules is the modules of the module list whose routes package api's own registries
// declare. The module files claim those routes one by one, each under the module note its handler
// serves, so none of these modules has a module file of its own name.
func RegistryModules() []string { return []string{moduleAPI, moduleV1Legacy} }
