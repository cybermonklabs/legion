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

func BodyTypes(body RequestBodyForAPI) []reflect.Type {
	var types []reflect.Type
	for _, typ := range append(slices.Collect(maps.Values(body.Arms)), reflect.TypeOf(body.Type)) {
		if typ != nil {
			types = append(types, typ)
		}
	}
	return types
}

func AddressesSessions(body RequestBodyForAPI) bool {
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

// HoldsFor reports whether a decoded request requires this rule's scopes.
func (rule AuthorityRule) HoldsFor(decoded *V2Request) bool {
	if rule.Where.In == PartQueryForAPI {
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
		if rule.Value == "" || MemberValue(raw) == rule.Value {
			return true
		}
	}
	return false
}

// String names what the rule holds a request to, for its refusal: `state answered`, `the member
// asked_of`, `waiting_on=me`.
func (rule AuthorityRule) String() string {
	switch {
	case rule.Where.In == PartQuery && rule.Absent:
		return "a read with no " + rule.Where.Name
	case rule.Where.In == PartQuery && rule.Value != "":
		return rule.Where.Name + "=" + rule.Value
	case rule.Where.In == PartQuery:
		return "the query key " + rule.Where.Name
	case rule.Value != "":
		return rule.Where.Name + " " + rule.Value
	}
	return "the member " + rule.Where.Name
}
