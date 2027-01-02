package requestkit

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func OutsideServiceList(services core.ServiceList, refuses core.CallerRefusal) core.CallerRefusal {
	return func(s *core.Server, r *http.Request, actor model.Actor, human bool) bool {
		subject, proved := core.ServiceSubjectOf(actor)
		return !proved || !s.ServiceSubjectLists()[services].Names(subject) || refuses != nil && refuses(s, r, actor, human)
	}
}

// callerKindName is the kind's name as its facts state it, and a numbered name for a kind whose
// facts state none.
func CallerKindName(kind routing.CallerKind) string {
	if name := core.CallerKindFactsOf(kind).Name; name != "" {
		return name
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
}

func CallerRuleAuth(rule routing.Caller) string {
	return core.CallerKindFactsOf(rule.Kind).Auth
}

func CallerRuleScopes(rule routing.Caller) routing.Scopes {
	return core.CallerKindFactsOf(rule.Kind).Scopes
}

// CallerNamesNoProject reports whether the scope gate of rule admits only credentials that name no
// project. A token that names one holds at most one scope, legion-status or issue-create
// (sightkit.BrokerSessionActor), and a rule with an alternative admits a project's controller too.
func CallerNamesNoProject(rule routing.Caller) bool {
	facts := core.CallerKindFactsOf(rule.Kind)
	return facts.Alternative == routing.NoScopeRule && len(facts.Scopes) > 0 &&
		!slices.Contains(facts.Scopes, model.ScopeLegionStatus) && !slices.Contains(facts.Scopes, model.ScopeIssueCreate)
}

func CallerRuleAlternative(rule routing.Caller) routing.ScopeRule {
	return core.CallerKindFactsOf(rule.Kind).Alternative
}

func CallerRuleRaisesFence(rule routing.Caller) bool {
	return core.CallerKindFactsOf(rule.Kind).FenceRefuses != nil
}

func (s *Server) GateCallerScopes(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := core.CallerKindFactsOf(route.Caller.Kind)
	if facts.NoCredential {
		return next
	}
	if facts.ScopeRefuses != nil {
		next = s.RefusingGate(route, facts.ScopeRefuses, next)
	}
	admitted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, _, _ := core.AdmittedCallerOf(r)
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		refusal := callerScopesRefusal(actor, facts)
		timed.Stop()
		if refusal != nil {
			s.WriteHandlerError(w, r, refusal)
			return
		}
		next(w, r)
	})
	if route.Sight == routing.SightProjectSettings {
		admitted = s.HoldOpenViewer(projectSettingsRefusal, admitted)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		actor, human, err := s.OptionalActor(r)
		timed.Stop()
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		caller := core.ResolvedCaller{Actor: actor, Human: human}
		admitted(w, core.AdmitCaller(r, caller))
	}
}

// ReadSignInAlone takes the Authorization header off each request, so that every layer inside reads the
// browser's sign-in alone (core.CallerKindFacts.SignInAlone).
func ReadSignInAlone(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Values("Authorization") != nil {
			r = r.Clone(r.Context())
			r.Header.Del("Authorization")
		}
		handler(w, r)
	}
}

const projectSettingsRefusal = "limited members cannot change project settings"

func callerScopesRefusal(actor model.Actor, facts core.CallerKindFacts) error {
	if facts.Alternative == routing.ControllerRule && ProvesControllerSession(actor) {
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
