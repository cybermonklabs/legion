package api

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	moduleAPI      = "api"
	moduleV1Legacy = "v1legacy"
)

// RouteRef names one declaration of package api by its registry and its place there, since a row's
// method and pattern exist only once a server builds it, and a module's operation by its module and
// its own reference. It is comparable, so a going tool row names its route by the value its route
// file's declaration answered, or by refOf where a module serves it, and the table resolves it to
// the route served at the row's version when the server builds.
type RouteRef struct {
	module    string
	row       bool
	index     int
	operation routing.OperationRef
}

func (ref RouteRef) namesOperation() bool { return ref.operation != routing.OperationRef{} }

// refOf is the reference of a module's operation, which a going tool row names for a route that the
// module serves.
func refOf(facts routing.OperationFacts) RouteRef {
	return RouteRef{module: facts.Module, operation: facts.Ref}
}

// HandlerKey names the handler of a v1legacy declaration whose handler a module serves: the
// composition binds the key to that module's exported handler, so package api imports no module.
type HandlerKey string

type routeRegistry struct {
	module   string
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

type routeRegistries struct {
	api, v1Legacy *routeRegistry
}

func packageRegistries() routeRegistries {
	return routeRegistries{api: apiRegistry, v1Legacy: v1LegacyRegistry}
}

func (deps Deps) routeRegistries() routeRegistries {
	if deps.registries.api == nil {
		return packageRegistries()
	}
	return deps.registries
}

func (pair routeRegistries) of(module string) *routeRegistry {
	if module == moduleV1Legacy {
		return pair.v1Legacy
	}
	return pair.api
}

func (pair routeRegistries) declaration(ref RouteRef) routeDecl {
	if ref.row {
		panic(fmt.Sprintf("api: a row of the %s registry has no route file declaration", ref.module))
	}
	return pair.of(ref.module).declarations()[ref.index]
}

func (pair routeRegistries) declarations() []routeDecl {
	return slices.Concat(pair.api.declarations(), pair.v1Legacy.declarations())
}

func declareRoute(route routeDecl) RouteRef {
	if route.TestHook {
		return apiRegistry.declare(route)
	}
	return v1LegacyRegistry.declare(route)
}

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

func (registry *routeRegistry) seal() {
	registry.mu.Lock()
	registry.sealed = true
	registry.mu.Unlock()
}

func (registry *routeRegistry) declarations() []routeDecl {
	registry.seal()
	return registry.decls
}

func (registry *routeRegistry) rowBuilders() []func(*server) routeRow {
	registry.seal()
	return registry.rows
}

func callerFile(skip int) string {
	_, file, _, ok := runtime.Caller(skip)
	if !ok {
		return "an unknown file"
	}
	return filepath.Base(file)
}
