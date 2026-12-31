package core

import (
	"encoding/json"

	"maps"

	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var sessionAddressingType = reflect.TypeFor[routing.SessionAddressing]()

func BodyTypes(body routing.RequestBody) []reflect.Type {
	var types []reflect.Type
	for _, typ := range append(slices.Collect(maps.Values(body.Arms)), reflect.TypeOf(body.Type)) {
		if typ != nil {
			types = append(types, typ)
		}
	}
	return types
}

func AddressesSessions(body routing.RequestBody) bool {
	return slices.ContainsFunc(BodyTypes(body), func(typ reflect.Type) bool {
		return typ.Implements(sessionAddressingType) || reflect.PointerTo(typ).Implements(sessionAddressingType)
	})
}

func MemberValue(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.TrimSpace(string(raw))
}

