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

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type sessionAddressing interface {
	sessionsAddressed(path pathValues) []string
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
	if len(route.Authorities) == 0 && !addressesSessions(route.Body) {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := decodedV2(r)
		var caller model.Actor
		if decoded != nil && slices.ContainsFunc(mounted.Authorities, func(rule authorityRule) bool { return rule.holdsFor(decoded) }) {
			var human bool
			var err error
			caller, human, err = s.optionalActor(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: caller, human: human}))
		}
		proved, _ := s.callerSession(r)
		var q queryer
		if s.deps.Store != nil {
			q = s.deps.Store.Pool
		}
		admission, err := s.authorityRefusal(r.Context(), q, caller, proved, &mounted, r, decoded)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		handler(w, s.withControllerAdmission(r, admission))
	}
}

func (s *server) authorityRefusal(ctx context.Context, q queryer, caller model.Actor, provedSession string, route *apiRoute, path pathValues, decoded *v2Request) (*controllerAdmission, error) {
	if decoded == nil {
		return nil, fmt.Errorf("%s %s: the authority gate holds no decoded request", route.Method, route.Pattern)
	}
	var admission *controllerAdmission
	for _, rule := range route.Authorities {
		if !rule.holdsFor(decoded) {
			continue
		}
		for _, scope := range rule.Scopes {
			if caller.Credential.Holds(scope) {
				continue
			}
			if rule.Alternative == controllerRule {
				if admission != nil {
					continue
				}
				held, ok, err := s.controllerAdmissionFor(ctx, q, route, caller, path)
				if err != nil {
					return nil, err
				}
				if ok {
					admission = &held
					continue
				}
				return nil, missingScopeError(scope, controllerRuleRefusal(scope, rule.String()))
			}
			return nil, missingScopeError(scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, which %s requires", scope, rule))
		}
	}
	if addressing, ok := decoded.body.(sessionAddressing); ok {
		for _, session := range addressing.sessionsAddressed(path) {
			if err := otherSessionRefusal(provedSession, route, session); err != nil {
				return nil, err
			}
		}
	}
	return admission, nil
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

func (d *v2Decoder) authorityFaults() []string {
	var faults []string
	body := d.route.Body
	for _, rule := range d.route.Authorities {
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
