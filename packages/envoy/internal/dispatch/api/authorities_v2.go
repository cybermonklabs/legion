package api

import (
	"context"

	"fmt"

	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (s *server) gateV2Authorities(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if len(route.Authorities) == 0 && !core.AddressesSessions(route.Body) {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := core.DecodedV2(r)
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		proved, _, err := s.CallerSession(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		var q core.Queryer
		if s.Deps.Store != nil {
			q = s.Deps.Store.Pool
		}
		admission, err := s.authorityRefusal(r.Context(), q, caller, proved, &mounted, r, decoded)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, s.withControllerAdmission(r, admission))
	}
}

func (s *server) authorityRefusal(ctx context.Context, q core.Queryer, caller model.Actor, provedSession string, route *core.ApiRoute, r *http.Request, decoded *core.V2Request) (*controllerAdmission, error) {
	if decoded == nil {
		return nil, fmt.Errorf("%s %s: the authority gate holds no decoded request", route.Method, route.Pattern)
	}
	var admission *controllerAdmission
	for _, rule := range route.Authorities {
		if !holdsFor(rule, decoded) {
			continue
		}
		for _, scope := range rule.Scopes {
			if caller.Credential.Holds(scope) {
				continue
			}
			if rule.Alternative == core.ControllerRuleForAPI {
				if admission != nil {
					continue
				}
				held, ok, err := s.controllerAdmissionFor(ctx, q, route, caller, r)
				if err != nil {
					return nil, err
				}
				if ok {
					admission = &held
					continue
				}
				return nil, core.MissingScopeError(scope, controllerRuleRefusal(scope, rule.String()))
			}
			return nil, core.MissingScopeError(scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, which %s requires", scope, rule))
		}
	}
	if core.AddressesSessions(route.Body) {
		for _, session := range sessionsAddressedBy(decoded.Body, r) {
			if err := otherSessionRefusal(provedSession, route.Method, route.Pattern, session); err != nil {
				return nil, err
			}
		}
	}
	return admission, nil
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
