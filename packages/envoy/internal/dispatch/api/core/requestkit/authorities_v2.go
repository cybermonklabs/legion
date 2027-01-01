package requestkit

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SessionsAddressedBy asks a pointer to body, so that it finds the method of either receiver.
func SessionsAddressedBy(body any, r *http.Request) []string {
	value := reflect.New(reflect.TypeOf(body))
	value.Elem().Set(reflect.ValueOf(body))
	if addressing, ok := value.Interface().(routing.SessionAddressing); ok {
		return addressing.SessionsAddressed(r)
	}
	return nil
}

func HoldsFor(rule core.AuthorityRule, decoded *core.V2Request) bool {
	return rule.HoldsFor(decoded)
}

func UnionMember(body core.RequestBodyForAPI) string {
	switch body.Kind {
	case core.BodyStateUnionForAPI:
		return "state"
	case core.BodyKindUnionForAPI:
		return "kind"
	}
	return ""
}
