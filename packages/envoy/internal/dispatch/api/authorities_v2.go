package api

import (
	"fmt"

	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// sessionsAddressedBy asks a pointer to body, so that it finds the method of either receiver.
func sessionsAddressedBy(body any, r *http.Request) []string {
	value := reflect.New(reflect.TypeOf(body))
	value.Elem().Set(reflect.ValueOf(body))
	if addressing, ok := value.Interface().(routing.SessionAddressing); ok {
		return addressing.SessionsAddressed(r)
	}
	return nil
}

// is 403 OAUTH_SCOPE_REQUIRED naming the scope, under the challenge refuseMissingScope gives it; a
func (s *server) gateV2Authorities(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	rules, sessions := route.Authorities, core.AddressesSessions(route.Body)
	method, pattern := route.Method, route.Pattern
	if len(rules) == 0 && !sessions {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, ok := core.DecodedV2(r)
		if !ok {
			s.WriteHandlerError(w, r, fmt.Errorf("%s %s: the authority gate holds no decoded request", method, pattern))
			return
		}
		for _, rule := range rules {
			if !holdsFor(rule, decoded) {
				continue
			}
			actor, _, ok := s.AdmittedCaller(w, r)
			if !ok {
				return
			}
			for _, scope := range rule.Scopes {
				if actor.Credential.Holds(scope) {
					continue
				}
				if rule.Alternative == core.ControllerRuleForAPI {
					admitted, ok, err := s.admitController(r, route, actor)
					if err != nil {
						s.WriteHandlerError(w, r, err)
						return
					}
					if ok {
						r = admitted
						continue
					}
					core.RefuseMissingScope(w, r, scope, controllerRuleRefusal(scope, rule.String()))
					return
				}
				core.RefuseMissingScope(w, r, scope, fmt.Sprintf(
					"this request's credential does not hold the %s scope, which %s requires", scope, rule))
				return
			}
		}
		if sessions {
			for _, session := range sessionsAddressedBy(decoded.Body, r) {
				if s.refusesSessionOtherThanProved(w, r, method, pattern, session) {
					return
				}
			}
		}
		handler(w, r)
	}
}

func holdsFor(rule core.AuthorityRule, decoded *core.V2Request) bool {
	if rule.Where.In == core.PartQueryForAPI {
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

func (d *v2Decoder) authorityFaults(route core.ApiRoute) []string {
	var faults []string
	body := route.Body
	for _, rule := range route.Authorities {
		fault := ""
		switch {
		case rule.Where.Name == "" || len(rule.Scopes) == 0:
			fault = "names no member or key, or no scope"
		case rule.Absent && (rule.Where.In != core.PartQueryForAPI || rule.Value != ""):
			fault = "holds a key's absence, which only a query key with no Value reads"
		case rule.Where.In == core.PartQueryForAPI:
			field, declared := d.query.Field(rule.Where.Name)
			switch {
			case !declared:
				fault = "reads a query key the route's Query does not declare"
			case rule.Value != "" && field.Enum != nil && !slices.Contains(field.Enum, rule.Value):
				fault = "names a value the key's enum does not list"
			}
		case rule.Where.In != core.PartBodyForAPI:
			fault = fmt.Sprintf("reads %q, which is no part of a request a rule reads (body, query)", rule.Where.In)
		case body.Kind != core.BodyJSONForAPI && body.Kind != core.BodyStateUnionForAPI && body.Kind != core.BodyKindUnionForAPI:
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

func bodyDeclaresMember(body core.RequestBodyForAPI, member string) bool {
	return slices.ContainsFunc(core.BodyTypes(body), func(typ reflect.Type) bool {
		return core.DeclaresMember(core.MembersDeclaredBy(typ), member)
	})
}

func unionMember(body core.RequestBodyForAPI) string {
	switch body.Kind {
	case core.BodyStateUnionForAPI:
		return "state"
	case core.BodyKindUnionForAPI:
		return "kind"
	}
	return ""
}
