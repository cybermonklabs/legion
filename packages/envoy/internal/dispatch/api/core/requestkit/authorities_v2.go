package requestkit

import (
	"net/http"
	"reflect"
	"slices"
	"strings"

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

func HoldsFor(rule routing.AuthorityRule, header http.Header, decoded *core.V2Request) bool {
	if rule.Where.In == routing.PartHeader {
		return len(header.Values(rule.Where.Name)) > 0 != rule.Absent
	}
	if rule.Where.In == routing.PartQuery {
		values, present := decoded.Values[rule.Where.Name]
		if rule.Absent {
			return !slices.ContainsFunc(values, func(value string) bool { return value != "" })
		}
		return present && (rule.Value == "" || slices.Contains(values, rule.Value))
	}
	for name, raw := range decoded.Members {
		if !strings.EqualFold(name, rule.Where.Name) {
			continue
		}
		if rule.Value == "" || core.MemberValue(raw) == rule.Value {
			return true
		}
	}
	return false
}

func UnionMember(body routing.RequestBody) string {
	switch body.Kind {
	case routing.BodyStateUnion:
		return "state"
	case routing.BodyKindUnion:
		return "kind"
	}
	return ""
}
