package access

import (
	"maps"

	"reflect"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var sessionAddressingType = reflect.TypeFor[routing.SessionAddressing]()

func BodyTypes(body core.RequestBodyForAPI) []reflect.Type {
	var types []reflect.Type
	for _, typ := range append(slices.Collect(maps.Values(body.Arms)), reflect.TypeOf(body.Type)) {
		if typ != nil {
			types = append(types, typ)
		}
	}
	return types
}

func AddressesSessions(body core.RequestBodyForAPI) bool {
	return slices.ContainsFunc(BodyTypes(body), func(typ reflect.Type) bool {
		return typ.Implements(sessionAddressingType) || reflect.PointerTo(typ).Implements(sessionAddressingType)
	})
}
