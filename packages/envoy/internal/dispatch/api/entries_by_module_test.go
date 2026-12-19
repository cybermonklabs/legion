package api_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestEachEntryIsInItsModulesFile holds the module files of package api's tests,
// module_<module>_test.go, to the composed server with its test hooks: each route the server serves
// is claimed by one module file (moduleRoutes) and each claim is a route it serves, each module
// file is named for the module it states, each entry an add function took for a route inventory
// list was added by the module file that claims every route the entry is for, and each module of
// the module list that declares operations of its own (a module whose routes no registry of
// package api declares) has its module file. So a new route states its key and adds its entries in
// its module's file, and edits no other.
func TestEachEntryIsInItsModulesFile(t *testing.T) {
	t.Parallel()
	server := apptest.New(t)
	claims, entries := api.ModuleClaims(), api.AddedEntries()
	if len(claims) == 0 || len(entries) == 0 {
		t.Fatalf("the module files claim %d routes and add %d entries, so the walk read nothing", len(claims), len(entries))
	}
	t.Logf("the composed server serves %d routes; the module files claim %d and add %d entries", len(server.Composed), len(claims), len(entries))
	modules := append(server.Modules, app.Module{Name: "dispatch-scratch"})
	composed := append(server.Composed, app.ComposedRoute{Module: "dispatch-scratch", Route: server.Composed[0].Route})
	if faults := moduleFileFaults(modules, composed, claims, entries); len(faults) > 0 {
		t.Errorf("%d faults of the module files:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// moduleFileFaults is each fault of the module files' claims and entries against the composed
// routes of modules: a served route no file claims or two claim, a claim of a route the server
// does not serve, a claim in a file not named for its module, an entry added by a file that does
// not claim a route the entry is for, and a module that declares operations of its own and has no
// module file.
func moduleFileFaults(modules []app.Module, composed []app.ComposedRoute, claims []api.ModuleClaim, entries []api.AddedEntry) []string {
	var faults []string
	claimed := map[string][]api.ModuleClaim{}
	files := map[string]bool{}
	for _, claim := range claims {
		claimed[claim.Route] = append(claimed[claim.Route], claim)
		files[claim.File] = true
		if want := moduleFileName(claim.Module); claim.File != want {
			faults = append(faults, fmt.Sprintf("%s claims %s for %s, whose module file is %s", claim.File, claim.Route, claim.Module, want))
		}
	}
	served := map[string]bool{}
	composing := map[string]bool{}
	for _, route := range composed {
		served[route.Key()] = true
		composing[route.Module] = true
		if holders := claimed[route.Key()]; len(holders) == 0 {
			faults = append(faults, route.Key()+" is served and no module file claims it")
		} else if len(holders) > 1 {
			faults = append(faults, fmt.Sprintf("%s is served and claimed by %s", route.Key(), strings.Join(claimFiles(holders), " and ")))
		}
	}
	for route, holders := range claimed {
		if !served[route] {
			faults = append(faults, fmt.Sprintf("%s claims %s, which the composed server does not serve", holders[0].File, route))
		}
	}
	for _, entry := range entries {
		for _, route := range entry.Routes {
			holders := claimed[route]
			switch {
			case len(holders) == 0:
				faults = append(faults, fmt.Sprintf("%s adds %s's entry %s for %s, which no module file claims", entry.File, entry.List, entry.Entry, route))
			case !slices.ContainsFunc(holders, func(claim api.ModuleClaim) bool { return claim.File == entry.File }):
				faults = append(faults, fmt.Sprintf("%s adds %s's entry %s for %s, which %s claims for %s", entry.File, entry.List, entry.Entry, route, holders[0].File, holders[0].Module))
			}
		}
	}
	registries := api.RegistryModules()
	for _, module := range modules {
		if !composing[module.Name] || slices.Contains(registries, module.Name) {
			continue
		}
		if file := moduleFileName(module.Name); !files[file] {
			faults = append(faults, fmt.Sprintf("module %s of the module list declares operations and has no module file %s", module.Name, file))
		}
	}
	slices.Sort(faults)
	return faults
}

// moduleFileName is the module file of module: module_<module>_test.go, the module's note id less
// its dispatch- prefix, each hyphen an underscore.
func moduleFileName(module string) string {
	return "module_" + strings.ReplaceAll(strings.TrimPrefix(module, "dispatch-"), "-", "_") + "_test.go"
}

// claimFiles is the file of each claim.
func claimFiles(claims []api.ModuleClaim) []string {
	files := make([]string, len(claims))
	for index, claim := range claims {
		files[index] = claim.File
	}
	return files
}
