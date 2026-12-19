package api

import (
	"fmt"
	"maps"
	"slices"
)

// Each route inventory list of this package's tests is filled from the module files,
// module_<module>_test.go, one for each module that holds routes: a module file states the routes
// its module holds (moduleRoutes) and adds each list's entries for them through the list's add
// function, which records each entry with the routes it is for and the file that added it. So a new
// route edits its module's file alone, and TestEachEntryIsInItsModulesFile holds the records to
// the files.

// routeClaim is the module a module file states holds a served route, and that file.
type routeClaim struct{ module, file string }

// routeClaims is the module files' claims, by "<method> <pattern>".
var routeClaims = map[string]routeClaim{}

// moduleRoutes records that module holds routes, each "<method> <pattern>" as the composed server
// serves it, as the file that calls it states, and panics on a route a module file claimed already.
func moduleRoutes(module string, routes ...string) struct{} {
	file := callerFile(2)
	for _, route := range routes {
		if claim, claimed := routeClaims[route]; claimed {
			panic(fmt.Sprintf("%s claims %s for %s, and %s claims it for %s", file, route, module, claim.file, claim.module))
		}
		routeClaims[route] = routeClaim{module: module, file: file}
	}
	return struct{}{}
}

// addedEntry is one entry an add function added to a route inventory list: the list, the entry as
// the list names it, the served routes it is for, and the file that added it.
type addedEntry struct {
	list, entry, file string
	routes            []string
}

// addedEntries is every entry the add functions added, in the order they added them.
var addedEntries []addedEntry

// servedAsKeyed is the served route of an entry keyed "<method> <pattern>": its key.
func servedAsKeyed(key string) []string { return []string{key} }

// servedNowhere is the served routes of an entry keyed by something other than a route: none.
func servedNowhere(string) []string { return nil }

// keyedAsItself is the key of an entry that is its own key.
func keyedAsItself(entry string) string { return entry }

// addToMap adds entries to list, the list named name, each recorded with the routes served gives
// its key and the file that called the list's add function, and panics on a key the list holds
// already.
func addToMap[V any](name string, list, entries map[string]V, served func(string) []string) struct{} {
	file := callerFile(3)
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		if _, held := list[key]; held {
			panic(fmt.Sprintf("%s adds %s to %s, which holds it already", file, key, name))
		}
		list[key] = entries[key]
		addedEntries = append(addedEntries, addedEntry{list: name, entry: key, file: file, routes: served(key)})
	}
	return struct{}{}
}

// addToSlice appends entries to list, the list named name, each recorded with the routes served
// gives the key keyOf reads from it and the file that called the list's add function, and panics
// on a key the list holds already.
func addToSlice[E any](name string, list *[]E, entries []E, keyOf func(E) string, served func(string) []string) struct{} {
	file := callerFile(3)
	for _, entry := range entries {
		key := keyOf(entry)
		if slices.ContainsFunc(*list, func(held E) bool { return keyOf(held) == key }) {
			panic(fmt.Sprintf("%s adds %s to %s, which holds it already", file, key, name))
		}
		*list = append(*list, entry)
		addedEntries = append(addedEntries, addedEntry{list: name, entry: key, file: file, routes: served(key)})
	}
	return struct{}{}
}
