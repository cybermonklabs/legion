package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// StampedInternalOperations is each operation of composed that has an address under
// core.InternalPrefix, as the document of these calls states it. composed is stamped (StampRoutes).
func StampedInternalOperations(composed []core.Route) []humaserve.StampedOperation {
	var operations []humaserve.StampedOperation
	for _, route := range composed {
		if route.Binding != nil && route.Route.AtInternal() {
			operations = append(operations, humaserve.Stamped(route.Binding.Facts(), route.Route))
		}
	}
	return operations
}

// InternalSchemaSets is SchemaSets for the document of /api/internal.
func InternalSchemaSets(operations []humaserve.StampedOperation) (routing.SchemaSets, error) {
	return schemaSetsOf(requestkit.ServedInternally(openAPITable()), operations)
}

// InternalRefusalCodes is each code that operations can answer with its status. The document of
// /api/internal lists the codes of its own calls alone, and that of /api/v2 lists every code.
func InternalRefusalCodes(operations []humaserve.StampedOperation) map[string]any {
	codes := map[string]any{}
	for _, operation := range operations {
		for _, code := range codesOf(operation.Route(), operationCodes) {
			if code.InV2() {
				codes[code.Name()] = CodeStatus(code)
			}
		}
	}
	return codes
}
