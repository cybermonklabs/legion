package api

// held to that session by withinSessionScope (the row's SessionPath); a row that declares any

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
)

type sessionAddressing interface {
	sessionsAddressed(r *http.Request) []string
}

var sessionAddressingType = reflect.TypeFor[sessionAddressing]()

func bodyTypes(body requestBody) []reflect.Type {
	var types []reflect.Type
	for _, value := range append(slices.Collect(maps.Values(body.Arms)), body.Type) {
		if value != nil {
			types = append(types, reflect.TypeOf(value))
		}
	}
	return types
}

func addressesSessions(body requestBody) bool {
	return slices.ContainsFunc(bodyTypes(body), func(typ reflect.Type) bool { return typ.Implements(sessionAddressingType) })
}

// is 403 OAUTH_SCOPE_REQUIRED naming the scope, under the challenge refuseMissingScope gives it; a
func (s *server) gateV2Authorities(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	rules, sessions := route.Authorities, addressesSessions(route.Body)
	if len(rules) == 0 && !sessions {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, ok := decodedV2(r)
		if !ok {
			s.writeHandlerError(w, r, fmt.Errorf("%s %s: the authority gate holds no decoded request", route.Method, route.Pattern))
			return
		}
		resolved := false
		for _, rule := range rules {
			if !rule.holdsFor(decoded) {
				continue
			}
			actor, human, err := s.optionalActor(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			if !resolved {
				r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human}))
				resolved = true
			}
			for _, scope := range rule.Scopes {
				if actor.Credential.Holds(scope) {
					continue
				}
				if rule.Alternative == controllerRule {
					admitted, ok, err := s.admitController(r, route, actor)
					if err != nil {
						s.writeHandlerError(w, r, err)
						return
					}
					if ok {
						r = admitted
						continue
					}
					refuseMissingScope(w, r, scope, controllerRuleRefusal(scope, rule.String()))
					return
				}
				refuseMissingScope(w, r, scope, fmt.Sprintf(
					"this request's credential does not hold the %s scope, which %s requires", scope, rule))
				return
			}
		}
		if addressing, ok := decoded.body.(sessionAddressing); ok {
			for _, session := range addressing.sessionsAddressed(r) {
				if s.refusesSessionOtherThanProved(w, r, route, session) {
					return
				}
			}
		}
		handler(w, r)
	}
}

func (rule authorityRule) holdsFor(decoded *v2Request) bool {
	if rule.Where.In == partQuery {
		values, present := decoded.values[rule.Where.Name]
		if rule.Absent {
			return !slices.ContainsFunc(values, func(value string) bool { return value != "" })
		}
		return present && (rule.Value == "" || slices.Contains(values, rule.Value))
	}
	for name, raw := range decoded.members {
		if !strings.EqualFold(name, rule.Where.Name) {
			continue
		}
		if rule.Value == "" || memberValue(raw) == rule.Value {
			return true
		}
	}
	return false
}

func memberValue(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.TrimSpace(string(raw))
}

// String names what the rule holds a request to, for its refusal: `state answered`, `the member
// asked_of`, `waiting_on=me`.
func (rule authorityRule) String() string {
	switch {
	case rule.Where.In == partQuery && rule.Absent:
		return "a read with no " + rule.Where.Name
	case rule.Where.In == partQuery && rule.Value != "":
		return rule.Where.Name + "=" + rule.Value
	case rule.Where.In == partQuery:
		return "the query key " + rule.Where.Name
	case rule.Value != "":
		return rule.Where.Name + " " + rule.Value
	}
	return "the member " + rule.Where.Name
}

func (d *v2Decoder) authorityFaults(route apiRoute) []string {
	var faults []string
	body := route.Body
	for _, rule := range route.Authorities {
		fault := ""
		switch {
		case rule.Where.Name == "" || len(rule.Scopes) == 0:
			fault = "names no member or key, or no scope"
		case rule.Absent && (rule.Where.In != partQuery || rule.Value != ""):
			fault = "holds a key's absence, which only a query key with no Value reads"
		case rule.Where.In == partQuery:
			field, declared := d.query.field(rule.Where.Name)
			switch {
			case !declared:
				fault = "reads a query key the route's Query does not declare"
			case rule.Value != "" && field.enum != nil && !slices.Contains(field.enum, rule.Value):
				fault = "names a value the key's enum does not list"
			}
		case rule.Where.In != partBody:
			fault = fmt.Sprintf("reads %q, which is no part of a request a rule reads (body, query)", rule.Where.In)
		case body.Kind != bodyJSON && body.Kind != bodyStateUnion && body.Kind != bodyKindUnion:
			fault = "reads a body member of a route whose body is no JSON body the gate sees decoded"
		case !bodyDeclaresMember(body, rule.Where.Name):
			fault = "reads a body member no type of the route's Body declares"
		case rule.Value != "" && unionMember(body) == rule.Where.Name && body.Arms[rule.Value] == nil:
			fault = "names a " + rule.Where.Name + " no arm of the union is"
		}
		if fault != "" {
			faults = append(faults, fmt.Sprintf("its authority rule %+v %s", rule, fault))
		}
	}
	return faults
}

func bodyDeclaresMember(body requestBody, member string) bool {
	return slices.ContainsFunc(bodyTypes(body), func(typ reflect.Type) bool {
		return declaresMember(membersDeclaredBy(typ), member)
	})
}

func unionMember(body requestBody) string {
	switch body.Kind {
	case bodyStateUnion:
		return "state"
	case bodyKindUnion:
		return "kind"
	}
	return ""
}
