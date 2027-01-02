package answerkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	ModuleAPI      = "api"
	ModuleV1Legacy = "v1legacy"
)

// RouteRef names one declaration of package api by its registry and its place there, since a row's
// method and pattern exist only once a server builds it, and a module's operation by its module and
// its own reference.
type RouteRef struct {
	Module    string               `json:"-" dispatch:"private"`
	Row       bool                 `json:"-" dispatch:"private"`
	Index     int                  `json:"-" dispatch:"private"`
	Entry     bool                 `json:"-" dispatch:"private"`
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
