package core

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	ModuleAPI      = "api"
	ModuleV1Legacy = "v1legacy"
)

// RouteRef names one declaration of package api by its registry and its place there, since a row's
// method and pattern exist only once a server builds it, and a module's operation by its module and
// its own reference. It is comparable, so a going tool row names its route by the value its route
// file's declaration answered, or by OperationRouteRef where a module serves it, and the table
// resolves it to the route served at the row's version when the server builds.
type RouteRef struct {
	Module    string               `json:"-" dispatch:"private"`
	Row       bool                 `json:"-" dispatch:"private"`
	Index     int                  `json:"-" dispatch:"private"`
	Operation routing.OperationRef `json:"-" dispatch:"private"`
}

// NamesOperation reports whether ref names a module's operation, and not a declaration of package
// api.
func (ref RouteRef) NamesOperation() bool { return ref.Operation != routing.OperationRef{} }

// OperationRouteRef is the reference of a module's operation, which a going tool row names for a
// route that the module serves.
func OperationRouteRef(facts routing.OperationFacts) RouteRef {
	return RouteRef{Module: facts.Module, Operation: facts.Ref}
}

// HandlerKey names the handler of a v1legacy declaration whose handler a module serves: the
// composition binds the key to that module's exported handler, so package api imports no module.
type HandlerKey string

type routeRegistry struct {
	Module   string         `json:"-" dispatch:"private"`
	Defaults routing.Policy `json:"-" dispatch:"private"`

	mu     sync.Mutex
	sealed bool
	decls  []RouteDecl
	rows   []func(*Server) RouteRow
}

var (
	apiRegistry      = &routeRegistry{Module: ModuleAPI, Defaults: apiModuleDefaults}
	v1LegacyRegistry = &routeRegistry{Module: ModuleV1Legacy, Defaults: v1LegacyModuleDefaults}
)

type RouteRegistries struct {
	Api, V1Legacy *routeRegistry `json:"-" dispatch:"private"`
}

func PackageRegistries() RouteRegistries {
	return RouteRegistries{Api: apiRegistry, V1Legacy: v1LegacyRegistry}
}

func (s *Server) Registries() RouteRegistries {
	if s.RouteRegistries.Api == nil {
		return PackageRegistries()
	}
	return s.RouteRegistries
}

func (pair RouteRegistries) Of(module string) *routeRegistry {
	if module == ModuleV1Legacy {
		return pair.V1Legacy
	}
	return pair.Api
}

func (pair RouteRegistries) Declaration(ref RouteRef) RouteDecl {
	if ref.Row {
		panic(fmt.Sprintf("api: a row of the %s registry has no route file declaration", ref.Module))
	}
	return pair.Of(ref.Module).declarations()[ref.Index]
}

func (pair RouteRegistries) declarations() []RouteDecl {
	return slices.Concat(pair.Api.declarations(), pair.V1Legacy.declarations())
}

func DeclareRoute(route RouteDecl) RouteRef {
	if route.TestHook {
		return apiRegistry.declare(route)
	}
	return v1LegacyRegistry.declare(route)
}

func DeclareRow(row func(*Server) RouteRow) RouteRef {
	return apiRegistry.declareRow(row, callerFile(2))
}

func (registry *routeRegistry) declare(route RouteDecl) RouteRef {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.sealed {
		panic(fmt.Sprintf("api: %s %s is declared in the %s registry after its first read", route.Method, route.Pattern, registry.Module))
	}
	registry.decls = append(registry.decls, route)
	return RouteRef{Module: registry.Module, Index: len(registry.decls) - 1}
}

func (registry *routeRegistry) declareRow(row func(*Server) RouteRow, file string) RouteRef {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.sealed {
		panic(fmt.Sprintf("api: the row of %s is declared in the %s registry after its first read", file, registry.Module))
	}
	registry.rows = append(registry.rows, row)
	return RouteRef{Module: registry.Module, Row: true, Index: len(registry.rows) - 1}
}

func (registry *routeRegistry) seal() {
	registry.mu.Lock()
	registry.sealed = true
	registry.mu.Unlock()
}

func (registry *routeRegistry) declarations() []RouteDecl {
	registry.seal()
	return registry.decls
}

func (registry *routeRegistry) RowBuilders() []func(*Server) RouteRow {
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
