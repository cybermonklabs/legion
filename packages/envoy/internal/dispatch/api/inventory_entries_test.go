package api

import (
	"fmt"
	"maps"
	"slices"
)

type routeClaim struct{ module, file string }

var routeClaims = map[string]routeClaim{}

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

type addedEntry struct {
	list, entry, file string
	routes            []string
}

var addedEntries []addedEntry

func servedAsKeyed(key string) []string { return []string{key} }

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
