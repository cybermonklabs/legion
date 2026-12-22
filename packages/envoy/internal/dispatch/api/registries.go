package api

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
)

// The modules whose routes package api declares. v1legacy holds the frozen /api/v1 route files,
// exactly the routes testdata/v1-only-routes.txt lists, and api every other declaration: the
// /api/v2 rows, the rows of both versions and the test hooks. Both are registries of package
// api rather than packages of their own, so no route file moves before a carry moves it.
const (
	moduleAPI      = "api"
	moduleV1Legacy = "v1legacy"
)

// RouteRef names one declaration of package api by its registry and its place there, since a row's
// method and pattern exist only once a server builds it. It is comparable, so a going tool row
// names its route by the value its route file's declaration answered, and the table resolves it to
// the route served at the row's version when the server builds.
type RouteRef struct {
	module string
	row    bool
	index  int
}

// HandlerKey names the handler of a v1legacy declaration whose handler a module serves: the
// composition binds the key to that module's exported handler, so package api imports no module.
type HandlerKey string

// routeRegistry is one module's declarations, in the order Go initialized the route files. It
// seals on its first read, and a declaration after that panics naming its file, so every reader
// reads one whole registry.
type routeRegistry struct {
	module string
	// defaults is the module's default Policy, which fills each field a declaration leaves at its
	// zero value (Policy.WithDefaults).
	defaults Policy

	mu     sync.Mutex
	sealed bool
	decls  []routeDecl
	rows   []func(*server) routeRow
}

var (
	apiRegistry      = &routeRegistry{module: moduleAPI, defaults: apiModuleDefaults}
	v1LegacyRegistry = &routeRegistry{module: moduleV1Legacy, defaults: v1LegacyModuleDefaults}
)

// routeRegistries is the pair of registries a server builds its table from: the package's own, or
// for a test the fresh ones it installs with a change (withRouteRegistry).
type routeRegistries struct {
	api, v1Legacy *routeRegistry
}

// packageRegistries is the registries the route files declare into.
func packageRegistries() routeRegistries {
	return routeRegistries{api: apiRegistry, v1Legacy: v1LegacyRegistry}
}

// registries is the registries s builds its table from.
func (s *server) registries() routeRegistries {
	if s.routeRegistries.api == nil {
		return packageRegistries()
	}
	return s.routeRegistries
}

// of is the registry that holds module's declarations.
func (pair routeRegistries) of(module string) *routeRegistry {
	if module == moduleV1Legacy {
		return pair.v1Legacy
	}
	return pair.api
}

// declaration is the route file declaration ref names. A row's reference names no declaration.
func (pair routeRegistries) declaration(ref RouteRef) routeDecl {
	if ref.row {
		panic(fmt.Sprintf("api: a row of the %s registry has no route file declaration", ref.module))
	}
	return pair.of(ref.module).declarations()[ref.index]
}

// declarations is every route declaration of both registries, api's test hooks first.
func (pair routeRegistries) declarations() []routeDecl {
	return slices.Concat(pair.api.declarations(), pair.v1Legacy.declarations())
}

// declareRoute adds one route file's declaration to its module's registry and answers its
// reference: a test hook to api's, every other to v1legacy's. Each route file calls it once, from a
// package-level declaration, so the registry is whole before any function of the package runs: Go
// initializes every package-level variable before main or a test starts, in the order their
// dependencies decide, which lets a description call fmt.Sprintf over a constant or a variable
// another file declares.
func declareRoute(route routeDecl) RouteRef {
	if route.TestHook {
		return apiRegistry.declare(route)
	}
	return v1LegacyRegistry.declare(route)
}

// declareRow adds one row file's constructor to api's registry and answers its reference. Each row
// file calls it once, from a package-level declaration; routeRows builds each row with a server
// and sorts them by pattern and then method.
func declareRow(row func(*server) routeRow) RouteRef {
	return apiRegistry.declareRow(row, callerFile(2))
}

func (registry *routeRegistry) declare(route routeDecl) RouteRef {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.sealed {
		panic(fmt.Sprintf("api: %s %s is declared in the %s registry after its first read", route.Method, route.Pattern, registry.module))
	}
	registry.decls = append(registry.decls, route)
	return RouteRef{module: registry.module, index: len(registry.decls) - 1}
}

func (registry *routeRegistry) declareRow(row func(*server) routeRow, file string) RouteRef {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.sealed {
		panic(fmt.Sprintf("api: the row of %s is declared in the %s registry after its first read", file, registry.module))
	}
	registry.rows = append(registry.rows, row)
	return RouteRef{module: registry.module, row: true, index: len(registry.rows) - 1}
}

// seal ends the registry's declarations. Every read seals it.
func (registry *routeRegistry) seal() {
	registry.mu.Lock()
	registry.sealed = true
	registry.mu.Unlock()
}

// declarations is the registry's route file declarations, in declaration order, which a caller
// may not write.
func (registry *routeRegistry) declarations() []routeDecl {
	registry.seal()
	return registry.decls
}

// rowBuilders is the registry's row constructors, in declaration order, which a caller may not
// write.
func (registry *routeRegistry) rowBuilders() []func(*server) routeRow {
	registry.seal()
	return registry.rows
}

// callerFile is the base name of the file skip frames up, which names a row's route where its
// method and pattern do not exist yet.
func callerFile(skip int) string {
	_, file, _, ok := runtime.Caller(skip)
	if !ok {
		return "an unknown file"
	}
	return filepath.Base(file)
}
