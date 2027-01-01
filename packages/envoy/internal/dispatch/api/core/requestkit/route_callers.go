package requestkit

import (
	"net/http"

	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func OutsideServiceList(services core.ServiceList, refuses core.CallerRefusal) core.CallerRefusal {
	return func(s *core.Server, r *http.Request, actor model.Actor, human bool) bool {
		subject, proved := core.ServiceSubjectOf(actor)
		return !proved || !s.ServiceSubjectLists()[services].Names(subject) || refuses != nil && refuses(s, r, actor, human)
	}
}

// callerKindName is the kind's name as its facts state it, and a numbered name for a kind whose
// facts state none.
func CallerKindName(kind core.CallerKind) string {
	if name := core.CallerKindFactsOf(kind).Name; name != "" {
		return name
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
}

func CallerRuleAuth(rule core.Caller) string {
	return core.CallerKindFactsOf(rule.Kind).Auth
}

func CallerRuleScopes(rule core.Caller) core.Scopes {
	return core.CallerKindFactsOf(rule.Kind).Scopes
}

func CallerRuleAlternative(rule core.Caller) core.ScopeRule {
	return core.CallerKindFactsOf(rule.Kind).Alternative
}

func CallerRuleRaisesFence(rule core.Caller) bool {
	return core.CallerKindFactsOf(rule.Kind).FenceRefuses != nil
}

const ProjectSettingsRefusal = "limited members cannot change project settings"

func CallerScopesRefusal(actor model.Actor, facts core.CallerKindFacts) error {
	if facts.Alternative == core.ControllerRuleForAPI && ProvesControllerSession(actor) {
		return nil
	}
	return core.RouteScopeRefusal(actor.Credential, facts.Scopes)
}

func (s *Server) RefusingGate(route core.ApiRoute, refuses core.CallerRefusal, next http.HandlerFunc) http.HandlerFunc {
	rule, cacheControl := route.Caller, route.CacheControl
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if refuses(s.Server, r, actor, human) {
			if cacheControl != "" {
				w.Header().Set("Cache-Control", cacheControl)
			}
			s.RefuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}
